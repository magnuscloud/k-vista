// Package api exposes the K-Vista engine over a read-only HTTP/JSON API
// and serves the bundled web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/magnuscloud/k-vista/internal/connect"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magnuscloud/k-vista/internal/assess"
	"github.com/magnuscloud/k-vista/internal/explain"
	"github.com/magnuscloud/k-vista/internal/finops"
	"github.com/magnuscloud/k-vista/internal/fleet"
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/live"
	"github.com/magnuscloud/k-vista/internal/rca"
	"github.com/magnuscloud/k-vista/internal/report"
	"github.com/magnuscloud/k-vista/internal/setupapi"
	"github.com/magnuscloud/k-vista/internal/version"
)

// Inspector is the subset of the engine the API depends on. It is an
// interface so the server can be tested without a cluster.
type Inspector interface {
	Health(ctx context.Context) (*inspect.ClusterHealth, error)
	Nodes(ctx context.Context) ([]inspect.NodeInfo, error)
	Pods(ctx context.Context, namespace string) ([]inspect.PodInfo, error)
	Deployments(ctx context.Context, namespace string) ([]inspect.DeploymentInfo, error)
	Events(ctx context.Context, f inspect.EventFilter) ([]inspect.EventInfo, error)
}

// Server wires HTTP routes to the engine.
type Server struct {
	insp    Inspector
	ui      fs.FS // may be nil when the UI was not built
	log     *slog.Logger
	timeout time.Duration
	live    *live.Hub          // nil when live updates are off
	setup   http.Handler       // local onboarding API; nil when not offered
	app     http.Handler       // Quit and Update (appctl); nil when not offered
	explain *explain.Explainer // nil: "Explain this" is hidden
	snaps   *Snapshots         // nil: nothing is saved to disk
	slots   chan struct{}      // concurrent log streams
	slotsMu sync.Once
}

func (s *Server) logSlots() chan struct{} {
	s.slotsMu.Do(func() { s.slots = make(chan struct{}, maxLogStreams) })
	return s.slots
}

// Diagnoser is the root-cause engine. The cluster connection manager and
// rca.Engine implement it.
type Diagnoser interface {
	Diagnose(ctx context.Context, t rca.Target) (*rca.Report, error)
	DiagnoseAll(ctx context.Context, h *inspect.ClusterHealth, max int) []*rca.Report
}

// Timeliner reads one workload's "what changed" history from the cluster
// (and cloud) on demand. The connection manager and rca.Engine implement it.
type Timeliner interface {
	Timeline(ctx context.Context, t rca.Target, window time.Duration) (*rca.Timeline, error)
}

// Assessor runs the networking, security and configuration assessment.
type Assessor interface {
	Assess(ctx context.Context, o assess.Options) (*assess.Report, error)
}

// NamespaceViewer lists namespaces and describes one (read-only). The
// cluster connection manager and inspect.Inspector implement it.
type NamespaceViewer interface {
	Namespaces(ctx context.Context) ([]inspect.NamespaceInfo, error)
	Namespace(ctx context.Context, name string) (*inspect.NamespaceDetail, error)
	NamespaceSection(ctx context.Context, name, section string) (any, error)
}

// FinOpser estimates the cluster's cost and finds savings (read-only). The
// settings are the person's pricing choices for the current cluster.
type FinOpser interface {
	FinOps(ctx context.Context) (*finops.Report, error)
	FinOpsSettings() (string, finops.Settings)
	SetFinOpsSettings(s finops.Settings) error
}

// Fleet summarises every cluster K-Vista can reach.
type Fleet interface {
	Fleet(ctx context.Context, scan bool) (*fleet.Overview, error)
}

// WithExplainer enables "Explain this" with a configured AI provider.
func WithExplainer(e *explain.Explainer) Option { return func(s *Server) { s.explain = e } }

// Option configures a Server.
type Option func(*Server)

// WithSetup mounts the local onboarding API (AWS SSO sign-in, EKS
// discovery, context switching) under /api/v1/setup/. It writes local
// files only, never to a cluster.
func WithSetup(h http.Handler) Option { return func(s *Server) { s.setup = h } }

// AppPrefix is where WithApp's handler is mounted.
const AppPrefix = "/api/v1/app"

// WithApp mounts Quit and Update (see package appctl) at /api/v1/app. Its
// POSTs stop or update K-Vista itself on this machine, never the cluster.
func WithApp(h http.Handler) Option { return func(s *Server) { s.app = h } }

// NewServer returns a Server. ui may be nil.
func NewServer(insp Inspector, ui fs.FS, log *slog.Logger, opts ...Option) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{insp: insp, ui: ui, log: log, timeout: 90 * time.Second}
	for _, o := range opts {
		o(s)
	}
	return s
}

// SetupPrefix is where WithSetup's handler is mounted.
const SetupPrefix = "/api/v1/setup/"

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /api/v1/info", s.info)
	mux.HandleFunc("GET /api/v1/health", s.snap(s.health))
	mux.HandleFunc("GET /api/v1/nodes", s.snap(s.nodes))
	mux.HandleFunc("GET /api/v1/pods", s.snap(s.pods))
	mux.HandleFunc("GET /api/v1/deployments", s.snap(s.deployments))
	mux.HandleFunc("GET /api/v1/events", s.snap(s.events))
	mux.HandleFunc("GET /api/v1/namespaces", s.snap(s.namespaces))
	mux.HandleFunc("GET /api/v1/namespaces/{name}", s.snap(s.namespace))
	mux.HandleFunc("GET /api/v1/namespaces/{name}/{section}", s.snap(s.namespaceSection))
	mux.HandleFunc("GET /api/v1/explore/types", s.snap(s.exploreTypes))
	mux.HandleFunc("GET /api/v1/explore/list", s.exploreList)
	mux.HandleFunc("GET /api/v1/explore/describe", s.exploreDescribe)
	mux.HandleFunc("GET /api/v1/explore/yaml", s.exploreYAML)
	mux.HandleFunc("GET /api/v1/metrics/status", s.metricsStatus)
	mux.HandleFunc("GET /api/v1/metrics/chart", s.metricsChart)
	mux.HandleFunc("GET /api/v1/logs", s.logs)
	mux.HandleFunc("GET /api/v1/watch", s.watch)
	mux.HandleFunc("GET /api/v1/rca", s.rca)
	mux.HandleFunc("GET /api/v1/timeline", s.timeline)
	mux.HandleFunc("GET /api/v1/report", s.report)
	mux.HandleFunc("GET /api/v1/assess", s.snap(s.assess))
	mux.HandleFunc("GET /api/v1/clusters", s.clusters)
	mux.HandleFunc("GET /api/v1/finops", s.finops)
	mux.HandleFunc("GET /api/v1/finops/settings", s.finopsSettings)
	// Saving pricing settings writes one small local file, never the
	// cluster; like the setup API it is for a browser on this machine.
	mux.Handle("POST "+finopsSettingsPath, setupapi.LocalOnly(http.HandlerFunc(s.finopsSave)))
	if s.explain.Enabled() {
		mux.HandleFunc("GET /api/v1/explain", s.explainRCA)
	}
	if s.setup != nil {
		mux.Handle(SetupPrefix, s.setup)
	}
	if s.app != nil {
		mux.Handle(AppPrefix, s.app)
		mux.Handle(AppPrefix+"/", s.app)
	}
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, errors.New("unknown API endpoint"))
	})
	mux.Handle("/", s.uiHandler())
	return s.logRequests(securityHeaders(s.guard(s.readOnly(mux))))
}

// readOnly rejects every method that could change state. Nothing in the API
// writes to a cluster; future remediation endpoints will be added behind an
// explicit approval workflow rather than by relaxing this guard. The
// exceptions are the local setup API, which writes K-Vista's own files on this
// machine (kubeconfig, AWS config), and Quit and Update, which stop or update
// K-Vista itself; both have their own loopback-only checks.
func (s *Server) readOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == finopsSettingsPath {
			next.ServeHTTP(w, r)
			return
		}
		if s.setup != nil && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, SetupPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		// Quit and Update act on K-Vista itself, with their own loopback checks.
		if s.app != nil && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, AppPrefix+"/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(w, http.StatusMethodNotAllowed, errors.New("K-Vista is read-only"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		// Other sites can't embed K-Vista's answers (<script>, <img>) either.
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

// Unwrap lets http.ResponseController reach Flush on the real writer (SSE).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start))
		}
	})
}

func (s *Server) ctx(r *http.Request) (context.Context, context.CancelFunc) {
	ctx := r.Context()
	if r.Header.Get("Cache-Control") == "no-cache" {
		ctx = connect.WithForce(ctx) // the page's Refresh button: skip kept results
	}
	return context.WithTimeout(ctx, s.timeout)
}

func (s *Server) info(w http.ResponseWriter, _ *http.Request) {
	body := map[string]any{
		"name":      "K-Vista",
		"version":   version.Version,
		"commit":    version.Commit,
		"readOnly":  true,
		"connected": true,
		"live":      s.live != nil,
		"setup":     s.setup != nil,
		"rca":       true,
		"explain":   s.explain.Enabled(),
	}
	_, body["assess"] = s.insp.(Assessor)
	_, body["clusters"] = s.insp.(Fleet)
	_, body["finops"] = s.insp.(FinOpser)
	_, body["timeline"] = s.insp.(Timeliner)
	_, body["namespaces"] = s.insp.(NamespaceViewer)
	_, body["explore"] = s.insp.(currentInspector)
	_, body["charts"] = s.insp.(currentInspector)
	if u, ok := s.insp.(inspect.Unavailable); ok {
		body["connected"] = false
		body["connectionError"] = u.Reason.Error()
	} else if c, ok := s.insp.(interface{ ConnectionError() error }); ok {
		if err := c.ConnectionError(); err != nil {
			body["connected"] = false
			body["connectionError"] = err.Error()
		}
	}
	if c, ok := s.insp.(interface{ ContextName() string }); ok {
		body["context"] = c.ContextName()
	}
	if c, ok := s.insp.(interface{ Connecting() string }); ok {
		if name := c.Connecting(); name != "" {
			body["connecting"] = name
		}
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	respond(w, s.log, func() (any, error) { return s.insp.Health(ctx) })
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	respond(w, s.log, func() (any, error) { return s.insp.Nodes(ctx) })
}

func (s *Server) pods(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	ns := r.URL.Query().Get("namespace")
	respond(w, s.log, func() (any, error) { return s.insp.Pods(ctx, ns) })
}

func (s *Server) deployments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	ns := r.URL.Query().Get("namespace")
	respond(w, s.log, func() (any, error) { return s.insp.Deployments(ctx, ns) })
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	q := r.URL.Query()
	f := inspect.EventFilter{
		Namespace:   q.Get("namespace"),
		WarningOnly: strings.EqualFold(q.Get("type"), "warning"),
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, errors.New("limit must be a non-negative integer"))
			return
		}
		f.Limit = n
	}
	respond(w, s.log, func() (any, error) { return s.insp.Events(ctx, f) })
}

func respond(w http.ResponseWriter, log *slog.Logger, fn func() (any, error)) {
	v, err := fn()
	if err != nil {
		if inspect.IsNotConnected(err) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error(), "code": "no_cluster"})
			return
		}
		log.Info("engine error", "err", err)
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeError(w, status, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// uiHandler serves the single-page app, falling back to index.html for
// client-side routes.
func (s *Server) uiHandler() http.Handler {
	if s.ui == nil {
		return http.HandlerFunc(noUI)
	}
	if _, err := fs.Stat(s.ui, "index.html"); err != nil {
		return http.HandlerFunc(noUI)
	}
	files := http.FileServer(http.FS(s.ui))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if _, err := fs.Stat(s.ui, p); err == nil {
				files.ServeHTTP(w, r)
				return
			}
		}
		// SPA fallback.
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/"
		files.ServeHTTP(w, r2)
	})
}

func noUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("K-Vista API is running. The web UI was not bundled into this build; run `make build` to include it, or use the API under /api/v1/.\n"))
}

// diagnoser returns the root-cause engine, or writes why there is none.
func (s *Server) diagnoser(w http.ResponseWriter, ctx context.Context) (Diagnoser, bool) {
	if d, ok := s.insp.(Diagnoser); ok {
		return d, true
	}
	// Not connected: answer the same way the other views do.
	if _, err := s.insp.Health(ctx); err != nil {
		respond(w, s.log, func() (any, error) { return nil, err })
		return nil, false
	}
	writeError(w, http.StatusNotImplemented, errors.New("root-cause analysis is not available"))
	return nil, false
}

func targetOf(r *http.Request) (rca.Target, error) {
	q := r.URL.Query()
	t := rca.Target{Namespace: q.Get("namespace"), Name: q.Get("name")}
	if k := q.Get("kind"); k != "" {
		if t.Kind = rca.NormalizeKind(k); t.Kind == "" {
			return t, errors.New("unknown kind " + strconv.Quote(k))
		}
	}
	if t.Namespace == "" || t.Name == "" {
		return t, errors.New("namespace and name are required")
	}
	return t, nil
}

func (s *Server) rca(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	t, err := targetOf(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	d, ok := s.diagnoser(w, ctx)
	if !ok {
		return
	}
	rep, err := d.Diagnose(ctx, t)
	if errors.Is(err, rca.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	respond(w, s.log, func() (any, error) { return rep, err })
}

// timeline is one workload's "what changed" history. days picks the
// window (1 to 90, default 7).
func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	// Cloud histories can take a few calls each.
	ctx, cancel := context.WithTimeout(r.Context(), 2*s.timeout)
	defer cancel()
	t, err := targetOf(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	window := rca.DefaultWindow
	if d := r.URL.Query().Get("days"); d != "" {
		n, err := strconv.Atoi(d)
		if err != nil || n < 1 || n > 90 {
			writeError(w, http.StatusBadRequest, errors.New("days must be a whole number from 1 to 90"))
			return
		}
		window = time.Duration(n) * 24 * time.Hour
	}
	tl, ok := s.insp.(Timeliner)
	if !ok {
		if _, err := s.insp.Health(ctx); err != nil {
			respond(w, s.log, func() (any, error) { return nil, err })
			return
		}
		writeError(w, http.StatusNotImplemented, errors.New("the timeline is not available"))
		return
	}
	res, err := tl.Timeline(ctx, t, window)
	if errors.Is(err, rca.ErrNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	respond(w, s.log, func() (any, error) { return res, err })
}

// report exports the health report (or one workload's RCA when a target
// is given) as Markdown or PDF.
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*s.timeout)
	defer cancel()
	q := r.URL.Query()
	format := q.Get("format")
	if format == "" {
		format = "md"
	}
	if format != "md" && format != "pdf" {
		writeError(w, http.StatusBadRequest, errors.New("format must be md or pdf"))
		return
	}
	d, ok := s.diagnoser(w, ctx)
	if !ok {
		return
	}
	var doc *report.Doc
	name := "kvista-report"
	if q.Get("scope") == "finops" {
		f, ok := s.insp.(FinOpser)
		if !ok {
			writeError(w, http.StatusNotImplemented, errors.New("FinOps is not available"))
			return
		}
		rep, err := f.FinOps(ctx)
		if err != nil {
			respond(w, s.log, func() (any, error) { return nil, err })
			return
		}
		doc = report.FinOpsDoc(rep)
		name = "kvista-finops"
		if rep.Context != "" {
			name += "-" + rep.Context
		}
	} else if q.Get("scope") == "assessment" {
		o, err := assessOptions(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		a, ok := s.assessor(w, ctx)
		if !ok {
			return
		}
		rep, err := a.Assess(ctx, o)
		if err != nil {
			respond(w, s.log, func() (any, error) { return nil, err })
			return
		}
		doc = report.AssessmentDoc(rep)
		name = "kvista-assessment"
		if o.Area != "" {
			name += "-" + string(o.Area)
		}
		if rep.Context != "" {
			name += "-" + rep.Context
		}
	} else if q.Get("name") != "" {
		t, err := targetOf(r)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		rep, err := d.Diagnose(ctx, t)
		if errors.Is(err, rca.ErrNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		if err != nil {
			respond(w, s.log, func() (any, error) { return nil, err })
			return
		}
		doc = report.RCADoc(rep)
		name = "kvista-rca-" + t.Namespace + "-" + t.Name
	} else {
		h, err := s.insp.Health(ctx)
		if err != nil {
			respond(w, s.log, func() (any, error) { return nil, err })
			return
		}
		var ar *assess.Report
		if a, ok := s.insp.(Assessor); ok {
			// The assessment is part of the report; if it fails the
			// health report is still useful.
			if rep, err := a.Assess(ctx, assess.Options{}); err == nil {
				ar = rep
			} else {
				s.log.Info("assessment for report failed", "err", err)
			}
		}
		doc = report.HealthDoc(h, d.DiagnoseAll(ctx, h, 15), ar)
		if h.Context != "" {
			name += "-" + h.Context
		}
	}
	name = safeFilename(name + "-" + time.Now().UTC().Format("20060102-1504"))
	var body []byte
	ctype := "text/markdown; charset=utf-8"
	if format == "pdf" {
		var err error
		if body, err = doc.PDF(); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		ctype = "application/pdf"
	} else {
		body = append(doc.Markdown(), '\n')
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store")
	disp := "attachment"
	if q.Get("inline") == "1" {
		disp = "inline"
	}
	w.Header().Set("Content-Disposition", disp+`; filename="`+name+"."+format+`"`)
	_, _ = w.Write(body)
}

func safeFilename(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			b[i] = '-'
		}
	}
	return string(b)
}

func (s *Server) explainRCA(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*s.timeout)
	defer cancel()
	t, err := targetOf(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	d, ok := s.diagnoser(w, ctx)
	if !ok {
		return
	}
	rep, err := d.Diagnose(ctx, t)
	if err != nil {
		respond(w, s.log, func() (any, error) { return nil, err })
		return
	}
	text, err := s.explain.Explain(ctx, rep)
	respond(w, s.log, func() (any, error) {
		return map[string]string{"provider": s.explain.P.Name(), "markdown": text}, err
	})
}

func assessOptions(r *http.Request) (assess.Options, error) {
	q := r.URL.Query()
	o := assess.Options{IncludeSystem: q.Get("system") == "1" || q.Get("system") == "true"}
	if a := q.Get("area"); a != "" {
		o.Area = assess.Area(strings.ToLower(a))
		switch o.Area {
		case assess.Network, assess.Security, assess.Config:
		default:
			return o, errors.New("area must be network, security or config")
		}
	}
	return o, nil
}

// assessor returns the assessment engine, or writes why there is none.
func (s *Server) assessor(w http.ResponseWriter, ctx context.Context) (Assessor, bool) {
	if a, ok := s.insp.(Assessor); ok {
		return a, true
	}
	if _, err := s.insp.Health(ctx); err != nil {
		respond(w, s.log, func() (any, error) { return nil, err })
		return nil, false
	}
	writeError(w, http.StatusNotImplemented, errors.New("assessments are not available"))
	return nil, false
}

func (s *Server) assess(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	o, err := assessOptions(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	a, ok := s.assessor(w, ctx)
	if !ok {
		return
	}
	respond(w, s.log, func() (any, error) { return a.Assess(ctx, o) })
}

// clusters is the multi-cluster view. scan=1 starts a background scan of
// every context (read-only); poll without it for the results.
func (s *Server) clusters(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	f, ok := s.insp.(Fleet)
	if !ok {
		writeError(w, http.StatusNotImplemented, errors.New("the multi-cluster view is not available"))
		return
	}
	scan := r.URL.Query().Get("scan") == "1"
	respond(w, s.log, func() (any, error) { return f.Fleet(ctx, scan) })
}

// namespaceViewer returns the namespace views, or writes why there are none.
func (s *Server) namespaceViewer(w http.ResponseWriter, ctx context.Context) (NamespaceViewer, bool) {
	if v, ok := s.insp.(NamespaceViewer); ok {
		return v, true
	}
	if _, err := s.insp.Health(ctx); err != nil {
		respond(w, s.log, func() (any, error) { return nil, err })
		return nil, false
	}
	writeError(w, http.StatusNotImplemented, errors.New("the namespace view is not available"))
	return nil, false
}

// namespaces lists every namespace with its health and counts.
func (s *Server) namespaces(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	v, ok := s.namespaceViewer(w, ctx)
	if !ok {
		return
	}
	respond(w, s.log, func() (any, error) { return v.Namespaces(ctx) })
}

// namespace describes one namespace: workloads, pods, services, events,
// quotas, limits and the health findings scoped to it.
func (s *Server) namespace(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	v, ok := s.namespaceViewer(w, ctx)
	if !ok {
		return
	}
	d, err := v.Namespace(ctx, r.PathValue("name"))
	if errors.Is(err, inspect.ErrNamespaceNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	respond(w, s.log, func() (any, error) { return d, err })
}

// namespaceSection serves one lazily loaded tab of the namespace detail:
// config, network, storage, access or usage.
func (s *Server) namespaceSection(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := s.ctx(r)
	defer cancel()
	v, ok := s.namespaceViewer(w, ctx)
	if !ok {
		return
	}
	res, err := v.NamespaceSection(ctx, r.PathValue("name"), r.PathValue("section"))
	if errors.Is(err, inspect.ErrUnknownSection) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	respond(w, s.log, func() (any, error) { return res, err })
}
