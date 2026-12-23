package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// guarded returns a server with setup (including the Wayfinder tunnel
// routes) and Quit/Update mounted as stubs that count the requests that
// reach them.
func guarded(t *testing.T, opts ...Option) (http.Handler, *int) {
	t.Helper()
	reached := 0
	stub := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached++
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	ui := fstest.MapFS{"index.html": {Data: []byte("<html>K-Vista</html>")}}
	opts = append([]Option{WithSetup(stub), WithApp(stub)}, opts...)
	return NewServer(&stubInspector{}, ui, nil, opts...).Handler(), &reached
}

func send(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Every route that changes something, the Wayfinder tunnel ones included.
var writeRoutes = []string{
	"/api/v1/setup/wayfinder/tunnel",
	"/api/v1/setup/wayfinder/program",
	"/api/v1/setup/kubeconfig-folder",
	"/api/v1/setup/connect",
	"/api/v1/setup/aws/login",
	"/api/v1/app/quit",
	"/api/v1/app/update/apply",
	"/api/v1/app/update/check",
}

var readRoutes = []string{
	"/api/v1/info",
	"/api/v1/pods",
	"/api/v1/setup/contexts",
	"/api/v1/setup/wayfinder/tunnel?context=a",
	"/api/v1/app",
}

func TestOwnPageIsServed(t *testing.T) {
	h, reached := guarded(t)
	for _, p := range readRoutes {
		if rec := send(h, localRequest(http.MethodGet, p)); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d %s", p, rec.Code, rec.Body)
		}
	}
	for _, p := range writeRoutes {
		req := localRequest(http.MethodPost, p)
		req.Header.Set("Origin", "http://127.0.0.1:8080")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if rec := send(h, req); rec.Code != http.StatusOK {
			t.Errorf("POST %s = %d %s", p, rec.Code, rec.Body)
		}
	}
	if want := 3 + len(writeRoutes); *reached != want {
		t.Errorf("reached the handlers %d times, want %d", *reached, want)
	}
}

func TestViteDevServerPasses(t *testing.T) {
	// Vite on :5173 proxies /api with the browser's own Host and Origin.
	h, _ := guarded(t)
	req := localRequest(http.MethodPost, "/api/v1/setup/wayfinder/tunnel")
	req.Host = "localhost:5173"
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if rec := send(h, req); rec.Code != http.StatusOK {
		t.Fatalf("POST through Vite = %d %s", rec.Code, rec.Body)
	}
}

func TestForeignHostIsRefused(t *testing.T) {
	h, reached := guarded(t)
	// DNS rebinding: the attacker's name now points at 127.0.0.1, so the
	// browser sends it as Host, and its page counts as same-origin.
	for _, host := range []string{"evil.example", "evil.example:8080", "127.0.0.1.nip.io:8080", "localhost.evil.example", ""} {
		for _, p := range readRoutes {
			req := localRequest(http.MethodGet, p)
			req.Host = host
			if rec := send(h, req); rec.Code != http.StatusForbidden {
				t.Errorf("GET %s with Host %q = %d", p, host, rec.Code)
			}
		}
		for _, p := range writeRoutes {
			req := localRequest(http.MethodPost, p)
			req.Host = host
			req.Header.Set("Origin", "http://"+host)
			if rec := send(h, req); rec.Code != http.StatusForbidden {
				t.Errorf("POST %s with Host %q = %d", p, host, rec.Code)
			}
		}
	}
	if *reached != 0 {
		t.Fatalf("%d refused requests reached a handler", *reached)
	}
}

func TestForeignOriginIsRefused(t *testing.T) {
	h, reached := guarded(t)
	for _, origin := range []string{"https://evil.example", "http://localhost:3000", "http://127.0.0.1:9999", "null", "file://"} {
		for _, p := range append(append([]string{}, readRoutes...), writeRoutes...) {
			method := http.MethodPost
			if !contains(writeRoutes, p) {
				method = http.MethodGet
			}
			req := localRequest(method, p)
			req.Header.Set("Origin", origin)
			rec := send(h, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "refused") {
				t.Errorf("%s %s from %s = %d %s", method, p, origin, rec.Code, rec.Body)
			}
		}
	}
	if *reached != 0 {
		t.Fatalf("%d refused requests reached a handler", *reached)
	}
}

func TestCrossSiteFetchIsRefused(t *testing.T) {
	// <img src> or <script src> from another site sends no Origin, but
	// browsers mark it with Sec-Fetch-Site.
	h, reached := guarded(t)
	for _, site := range []string{"cross-site", "same-site"} {
		for _, p := range readRoutes {
			req := localRequest(http.MethodGet, p)
			req.Header.Set("Sec-Fetch-Site", site)
			if rec := send(h, req); rec.Code != http.StatusForbidden {
				t.Errorf("GET %s %s = %d", p, site, rec.Code)
			}
		}
	}
	if *reached != 0 {
		t.Fatalf("%d refused requests reached a handler", *reached)
	}
}

func TestWritesNeedThePagesHeader(t *testing.T) {
	// A plain HTML form can post to 127.0.0.1 without a preflight, but it
	// can't add X-KVista-Request or send JSON.
	h, reached := guarded(t)
	for _, p := range writeRoutes {
		for _, ct := range []string{"application/x-www-form-urlencoded", "text/plain", "multipart/form-data"} {
			req := httptest.NewRequest(http.MethodPost, p, strings.NewReader("{}"))
			req.Host = "127.0.0.1:8080"
			req.Header.Set("Content-Type", ct)
			if rec := send(h, req); rec.Code != http.StatusForbidden {
				t.Errorf("POST %s as %s = %d", p, ct, rec.Code)
			}
		}
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader("{}"))
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Content-Type", "application/json")
		if rec := send(h, req); rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without X-KVista-Request = %d", p, rec.Code)
		}
	}
	if *reached != 0 {
		t.Fatalf("%d refused requests reached a handler", *reached)
	}
}

func TestLocalHostsAreAllowed(t *testing.T) {
	h, _ := guarded(t)
	for _, host := range []string{"127.0.0.1:8080", "LOCALHOST:8080", "[::1]:8080", "localhost:8080", "app.localhost:8080"} {
		req := localRequest(http.MethodGet, "/api/v1/info")
		req.Host = host
		if rec := send(h, req); rec.Code != http.StatusOK {
			t.Errorf("Host %q = %d", host, rec.Code)
		}
	}
}

func TestUIAndHealthzAreNotGuarded(t *testing.T) {
	// The page itself holds nothing; only the API answers are guarded.
	h, _ := guarded(t)
	for _, p := range []string{"/", "/healthz"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "10.1.2.3:8080"
		if rec := send(h, req); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", p, rec.Code)
		}
	}
	rec := send(h, localRequest(http.MethodGet, "/api/v1/info"))
	if got := rec.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Errorf("Cross-Origin-Resource-Policy = %q", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
