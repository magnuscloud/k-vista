package rca

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/magnuscloud/k-vista/internal/inspect"
)

// Options tune a diagnosis.
type Options struct {
	// Context is the kubeconfig context, for the report header.
	Context string
	// Now is the clock (tests); zero means time.Now.
	Now time.Time
}

// Diagnose detects the symptom, collects the evidence, matches the rules
// and returns the report, with credentials in it hidden. It only reads from
// the cluster.
func Diagnose(ctx context.Context, src Source, t Target, o Options) (*Report, error) {
	rep, err := diagnose(ctx, src, t, o)
	if err != nil {
		return nil, err
	}
	redactReport(rep)
	return rep, nil
}

func diagnose(ctx context.Context, src Source, t Target, o Options) (*Report, error) {
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	if t.Kind != "" {
		k := NormalizeKind(t.Kind)
		if k == "" {
			return nil, fmt.Errorf("cannot diagnose kind %q (use Deployment, StatefulSet, DaemonSet, Job, CronJob or Pod)", t.Kind)
		}
		t.Kind = k
	}
	cs := src.Clientset()
	w, err := resolve(ctx, cs, t)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Target:      Target{Kind: w.kind, Namespace: w.namespace, Name: w.name},
		Context:     o.Context,
		GeneratedAt: o.Now.UTC(),
		Status:      inspect.StatusHealthy,
		Symptoms:    []string{},
		Causes:      []Cause{},
		Checked:     []string{},
		Evidence:    Evidence{Pods: []PodEvidence{}, Events: []inspect.EventInfo{}, Workload: w.status, Rollout: w.rollout},
	}
	c := &collector{src: src, cs: cs, rep: rep, w: w}

	// 1. Detect.
	infos := make([]inspect.PodInfo, len(w.pods))
	for i := range w.pods {
		infos[i] = inspect.PodInfoOf(&w.pods[i])
	}
	order := make([]int, len(infos))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return rank(infos[order[a]].Status) > rank(infos[order[b]].Status) })
	unhealthy := 0
	for _, i := range order {
		p := infos[i]
		if p.Status == inspect.StatusHealthy {
			continue
		}
		unhealthy++
		rep.Status = worse(rep.Status, p.Status)
		if unhealthy <= maxPods {
			s := "pod " + p.Name + " is " + firstNonEmpty(p.Reason, p.Phase)
			if p.Message != "" {
				s += ": " + p.Message
			}
			rep.Symptoms = append(rep.Symptoms, s)
		}
	}
	if unhealthy > maxPods {
		rep.Symptoms = append(rep.Symptoms, fmt.Sprintf("%d more pods are unhealthy", unhealthy-maxPods))
	}
	if ws := w.status; ws != nil && w.kind != "Pod" {
		switch w.kind {
		case "Job", "CronJob":
			for _, cond := range ws.Conditions {
				if strings.HasPrefix(cond, "Failed") {
					rep.Status = worse(rep.Status, inspect.StatusCritical)
					rep.Symptoms = append(rep.Symptoms, "job "+cond)
				}
			}
		default:
			if ws.Desired > 0 && ws.Available < ws.Desired {
				sev := inspect.StatusWarning
				if ws.Available == 0 {
					sev = inspect.StatusCritical
				}
				rep.Status = worse(rep.Status, sev)
				rep.Symptoms = append(rep.Symptoms, fmt.Sprintf("%d of %d replicas available", ws.Available, ws.Desired))
			}
			for _, cond := range ws.Conditions {
				if strings.Contains(cond, "ProgressDeadlineExceeded") || strings.Contains(cond, "ReplicaFailure") {
					rep.Symptoms = append(rep.Symptoms, "rollout: "+cond)
				}
			}
		}
	}
	if len(w.pods) == 0 && w.kind != "CronJob" && (w.status == nil || w.status.Desired > 0) {
		rep.Symptoms = append(rep.Symptoms, "no pods exist for this workload")
		rep.Status = worse(rep.Status, inspect.StatusWarning)
	}

	// 2. Collect evidence.
	for n, i := range order {
		p := &w.pods[i]
		pe := PodEvidence{Pod: infos[i], Logs: []ContainerLog{}, Resources: podResources(p)}
		if infos[i].Status != inspect.StatusHealthy && n < maxPods {
			pe.Logs = c.logs(ctx, p, infos[i])
		}
		if n < maxPods || infos[i].Status != inspect.StatusHealthy && n < 2*maxPods {
			rep.Evidence.Pods = append(rep.Evidence.Pods, pe)
		}
	}
	// A pod can look healthy while the app inside retries a dependency
	// forever (no probe, no exit). Read one pod's current log to catch it.
	if len(rep.Symptoms) == 0 && len(w.pods) > 0 && len(rep.Evidence.Pods) > 0 {
		pe := &rep.Evidence.Pods[0]
		p := &w.pods[order[0]]
		for _, ci := range pe.Pod.Containers {
			text, err := src.Logs(ctx, inspect.LogRequest{Namespace: p.Namespace, Pod: p.Name, Container: ci.Name, TailLines: logTailLines, LimitBytes: logLimitBytes})
			if err != nil {
				continue
			}
			cl := reduceLog(ci.Name, false, text)
			n := 0
			for _, e := range cl.ErrorLines {
				if dependencyError.MatchString(e.Text) {
					n += 1 + e.Repeat
				}
			}
			if n >= 3 {
				pe.Logs = append(pe.Logs, cl)
				rep.Status = worse(rep.Status, inspect.StatusWarning)
				rep.Symptoms = append(rep.Symptoms, fmt.Sprintf("pod %s is running, but its log shows %d connection errors: the app is failing to reach a dependency (no probe catches it)", p.Name, n))
			}
		}
	}
	c.related(ctx)
	c.events(ctx)
	c.hosts(ctx)

	// 3 and 4. Match rules; each cause carries its fixes.
	if len(rep.Symptoms) == 0 {
		rep.Verdict = VerdictHealthy
		rep.Summary = w.kind + " " + w.name + " looks healthy: no failing pods, no unavailable replicas."
		return rep, nil
	}
	runRules(rep, w)
	if len(rep.Causes) == 0 {
		rep.Verdict = VerdictUnknown
		rep.Summary = "No rule matched the evidence, so the cause is unknown. K-Vista does not guess: review the error lines and events below."
	} else {
		rep.Verdict = VerdictFound
		top := rep.Causes[0]
		rep.Summary = fmt.Sprintf("Probable cause (%s confidence): %s.", strings.ToLower(string(top.Confidence)), top.Title)
	}
	return rep, nil
}

func rank(s inspect.Status) int {
	switch s {
	case inspect.StatusCritical:
		return 3
	case inspect.StatusWarning:
		return 2
	case inspect.StatusUnknown:
		return 1
	}
	return 0
}

func worse(a, b inspect.Status) inspect.Status {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func podResources(p *corev1.Pod) []ContainerResources {
	var out []ContainerResources
	for _, c := range p.Spec.Containers {
		r := ContainerResources{Container: c.Name}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			r.CPURequest = q.String()
		}
		if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			r.MemoryRequest = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
			r.CPULimit = q.String()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			r.MemoryLimit = q.String()
		}
		if r != (ContainerResources{Container: c.Name}) {
			out = append(out, r)
		}
	}
	return out
}

// logs reads the current and previous log of each troubled container.
func (c *collector) logs(ctx context.Context, p *corev1.Pod, info inspect.PodInfo) []ContainerLog {
	var out []ContainerLog
	for _, ci := range info.Containers {
		troubled := !ci.Ready || ci.RestartCount > 0 || (ci.State == "Terminated" && ci.Reason != "Completed")
		if !troubled {
			continue
		}
		// A container that never started has no log.
		if ci.State == "Waiting" && ci.RestartCount == 0 && ci.LastReason == "" {
			continue
		}
		read := func(previous bool) {
			text, err := c.src.Logs(ctx, inspect.LogRequest{Namespace: p.Namespace, Pod: p.Name, Container: ci.Name, Previous: previous, TailLines: logTailLines, LimitBytes: logLimitBytes})
			cl := reduceLog(ci.Name, previous, text)
			if err != nil {
				cl.Error = err.Error()
				if strings.Contains(strings.ToLower(cl.Error), "forbidden") {
					c.note("no permission to read pod logs (pods/log); log evidence is missing")
				}
			}
			out = append(out, cl)
		}
		if ci.State != "Waiting" {
			read(false)
		}
		if ci.RestartCount > 0 || ci.LastReason != "" {
			read(true)
		}
	}
	return out
}

// events keeps the events about the workload, its pods and their nodes.
func (c *collector) events(ctx context.Context) {
	evs, err := c.src.Events(ctx, inspect.EventFilter{Namespace: c.w.namespace})
	if c.readErr("events", err) {
		return
	}
	nodes := map[string]bool{}
	for _, p := range c.w.pods {
		if p.Spec.NodeName != "" {
			nodes["Node/"+p.Spec.NodeName] = true
		}
	}
	keep := func(e inspect.EventInfo) bool {
		return c.w.objects[e.Object] || nodes[e.Object] && c.nodeEventRelevant(e)
	}
	var out []inspect.EventInfo
	for _, e := range evs {
		if keep(e) {
			out = append(out, e)
		}
	}
	if len(nodes) > 0 {
		if all, err := c.src.Events(ctx, inspect.EventFilter{WarningOnly: true}); err == nil {
			for _, e := range all {
				if nodes[e.Object] && e.Namespace != c.w.namespace && c.nodeEventRelevant(e) {
					out = append(out, e)
				}
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Type == corev1.EventTypeWarning) != (out[j].Type == corev1.EventTypeWarning) {
			return out[i].Type == corev1.EventTypeWarning
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	if len(out) > 40 {
		out = out[:40]
	}
	if out == nil {
		out = []inspect.EventInfo{}
	}
	c.rep.Evidence.Events = out
}

var (
	hostPatterns = []*regexp.Regexp{
		regexp.MustCompile(`dial tcp:? (?:lookup )?\[?([A-Za-z0-9][A-Za-z0-9.:-]*?)\]?:(\d{1,5})\b`),
		regexp.MustCompile(`lookup ([A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9])`),
		regexp.MustCompile(`host name "([^"]+)"`),
		regexp.MustCompile(`(?i)(?:ENOTFOUND|UnknownHostException:|bad address|could not resolve host:?)\s*'?([A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9])(?::(\d{2,5}))?`),
		regexp.MustCompile(`(?i)(?:host|server|address|endpoint)[ =:"']+([A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9])(?::(\d{2,5}))?`),
		regexp.MustCompile(`(?i)(?:connect(?:ing)? to|connection to|reach|at)\s+["'(]?(?:[a-z]+://)?(?:[^@\s/]+@)?([A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9]):(\d{2,5})`),
		regexp.MustCompile(`(?:[a-z]+://)(?:[^@\s/]+@)?([A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9])(?::(\d{2,5}))?`),
		regexp.MustCompile(`\b([a-z0-9][a-z0-9-]*(?:\.[a-z0-9-]+)*):(\d{2,5})\b`),
	}
	endpointName = regexp.MustCompile(`(?i)(host|url|uri|addr|address|endpoint|server|dsn|broker|upstream)`)
)

// extractHost finds the host (and port) a log line is about.
func extractHost(line string) (host, port string) {
	for _, re := range hostPatterns {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		h := strings.TrimSuffix(m[1], ".")
		if h == "" || strings.EqualFold(h, "tcp") || strings.EqualFold(h, "the") {
			continue
		}
		p := ""
		if len(m) > 2 {
			p = m[2]
		}
		return strings.ToLower(h), p
	}
	return "", ""
}

// hostOfValue reads the host out of an env/config value such as
// "payments-db:5432", "postgres://u:p@db.ns.svc:5432/app" or "db.ns".
func hostOfValue(v string) (host, port string) {
	v = strings.TrimSpace(v)
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	if i := strings.LastIndex(v, "@"); i >= 0 {
		v = v[i+1:]
	}
	if i := strings.IndexAny(v, "/?"); i >= 0 {
		v = v[:i]
	}
	host, port = v, ""
	if i := strings.LastIndex(v, ":"); i > 0 {
		host, port = v[:i], v[i+1:]
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`).MatchString(host) {
		return "", ""
	}
	return strings.ToLower(host), port
}

// hosts looks up the endpoints the error lines mention.
func (c *collector) hosts(ctx context.Context) {
	seen := map[string]bool{}
	for _, pe := range c.rep.Evidence.Pods {
		for _, l := range pe.Logs {
			for _, e := range l.ErrorLines {
				if !dependencyError.MatchString(e.Text) {
					continue
				}
				h, p := extractHost(e.Text)
				if h == "" || seen[h] {
					continue
				}
				seen[h] = true
				c.rep.Evidence.Related.Hosts = append(c.rep.Evidence.Related.Hosts, c.lookupHost(ctx, h, p))
			}
		}
	}
}

// nodeLevel are node events about the node as a whole; other node events
// (a process OOM-killed in another pod) belong to some other workload.
var nodeLevel = map[string]bool{
	"NodeNotReady": true, "NodeHasMemoryPressure": true, "NodeHasDiskPressure": true, "NodeHasInsufficientPID": true,
	"EvictionThresholdMet": true, "Rebooted": true, "KubeletNotReady": true, "NodeNotSchedulable": true,
	"FreeDiskSpaceFailed": true, "ImageGCFailed": true, "ContainerGCFailed": true, "NodeNetworkUnavailable": true,
}

func (c *collector) nodeEventRelevant(e inspect.EventInfo) bool {
	if nodeLevel[e.Reason] {
		return true
	}
	for _, p := range c.w.pods {
		if strings.Contains(e.Message, p.Name) {
			return true
		}
	}
	return false
}
