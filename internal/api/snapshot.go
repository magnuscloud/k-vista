package api

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Snapshots keeps the last good answer of the read-only list views on disk,
// per cluster, so that after a restart (or while the cluster is still
// connecting over an SSM tunnel) the pages show the last saved data at once
// and refresh behind it. What is saved is what the pages already show:
// nodes, pods, deployments, events, health, the assessment and every
// namespace's detail (including ConfigMap and Secret names, keys and sizes).
// Kubernetes Secret and ConfigMap values are never sent to the browser, and pod logs, RCA and reports
// are not saved. Files are private to the user (0600).
type Snapshots struct {
	dir string
	mu  sync.Mutex
}

// snapshotMaxAge: older snapshots are deleted when K-Vista starts.
const snapshotMaxAge = 14 * 24 * time.Hour

// NewSnapshots uses dir, creating it, and removes stale files.
func NewSnapshots(dir string) *Snapshots {
	_ = os.MkdirAll(dir, 0o700)
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, e := d.Info(); e == nil && time.Since(fi.ModTime()) > snapshotMaxAge {
				_ = os.Remove(p)
			}
		}
		return nil
	})
	return &Snapshots{dir: dir}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9]+`)

func (s *Snapshots) file(cluster, key string) string {
	h := sha1.Sum([]byte(cluster))
	name := unsafeName.ReplaceAllString(cluster, "-")
	if len(name) > 40 {
		name = name[len(name)-40:]
	}
	k := sha1.Sum([]byte(key))
	return filepath.Join(s.dir, strings.Trim(name, "-")+"-"+hex.EncodeToString(h[:4]), hex.EncodeToString(k[:8])+".json")
}

type snapshotFile struct {
	At   time.Time       `json:"at"`
	Body json.RawMessage `json:"body"`
}

// Load returns a saved response and when it was taken.
func (s *Snapshots) Load(cluster, key string) ([]byte, time.Time, bool) {
	b, err := os.ReadFile(s.file(cluster, key))
	if err != nil {
		return nil, time.Time{}, false
	}
	var f snapshotFile
	if json.Unmarshal(b, &f) != nil || len(f.Body) == 0 {
		return nil, time.Time{}, false
	}
	return f.Body, f.At, true
}

// Save stores a response (atomically, readable only by the user).
func (s *Snapshots) Save(cluster, key string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.file(cluster, key)
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	b, err := json.Marshal(snapshotFile{At: time.Now().UTC(), Body: body})
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

// WithSnapshots saves and serves the list views through s.
func WithSnapshots(s *Snapshots) Option { return func(sv *Server) { sv.snaps = s } }

// CachedHeader tells the page that a response is saved data, and when it was
// taken.
const CachedHeader = "X-KVista-Cached-At"

// snapWait is how long the live answer gets before a saved one is served.
const snapWait = 350 * time.Millisecond

// cacheContext names the cluster saved data belongs to now, or "".
func (s *Server) cacheContext() string {
	if c, ok := s.insp.(interface{ CacheContext() string }); ok {
		return c.CacheContext()
	}
	return ""
}

type memResponse struct {
	hdr    http.Header
	status int
	buf    bytes.Buffer
}

func (m *memResponse) Header() http.Header         { return m.hdr }
func (m *memResponse) WriteHeader(code int)        { m.status = code }
func (m *memResponse) Write(b []byte) (int, error) { return m.buf.Write(b) }

// snap wraps a list view: the live answer is served when it arrives within
// a moment (and saved); otherwise the saved one is served at once, marked,
// while the live one finishes in the background and is saved for next time.
func (s *Server) snap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cluster := ""
		if s.snaps != nil {
			cluster = s.cacheContext()
		}
		if cluster == "" {
			h(w, r)
			return
		}
		key := r.URL.Path + "?" + r.URL.Query().Encode()
		body, at, have := s.snaps.Load(cluster, key)

		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		rec := &memResponse{hdr: http.Header{}, status: http.StatusOK}
		done := make(chan struct{})
		go func() {
			defer cancel()
			defer close(done)
			h(rec, r.WithContext(bg))
			if rec.status == http.StatusOK && rec.buf.Len() > 0 && s.cacheContext() == cluster {
				s.snaps.Save(cluster, key, bytes.TrimSpace(rec.buf.Bytes()))
			}
		}()

		serveLive := func() {
			for k, v := range rec.hdr {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.status)
			_, _ = w.Write(rec.buf.Bytes())
		}
		serveSaved := func() {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set(CachedHeader, at.Format(time.RFC3339))
			_, _ = w.Write(body)
		}
		if !have || r.Header.Get("Cache-Control") == "no-cache" {
			// No saved copy, or the person asked for fresh data: wait for it.
			select {
			case <-done:
				serveLive()
			case <-r.Context().Done():
			}
			return
		}
		select {
		case <-done:
			if rec.status == http.StatusOK {
				serveLive()
			} else {
				serveSaved() // not connected (yet): the saved data is better than an error
			}
		case <-time.After(snapWait):
			serveSaved()
		case <-r.Context().Done():
		}
	}
}
