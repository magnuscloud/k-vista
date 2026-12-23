package api

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// guard protects every /api/ route, reads and writes alike, from web pages
// other than K-Vista's own:
//
//   - The Host header must be localhost or an IP address. A page that rebinds its own DNS name to 127.0.0.1
//     (DNS rebinding) still sends its own name as Host, so it is refused.
//   - A request a browser marks as coming from another site (Sec-Fetch-Site)
//     or from another origin (Origin) is refused.
//   - A request that can change something (anything but GET and HEAD) must
//     carry X-KVista-Request: 1 and a JSON body. A page on another site can't
//     send those without a CORS preflight, which K-Vista never approves.
//
// The UI is served from the same origin, and the Vite dev server proxies
// /api with the browser's own Host and Origin, so both pass. Routes that
// write on this machine (setup, Quit, Update, pricing settings) also keep
// their own stricter loopback-only check (setupapi.LocalOnly).
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		if err := s.checkRequest(r); err != nil {
			s.log.Info("refused request", "method", r.Method, "path", r.URL.Path, "host", r.Host, "origin", r.Header.Get("Origin"), "reason", err)
			writeError(w, http.StatusForbidden, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

var (
	errForeignHost   = errors.New("K-Vista's API only answers at localhost or an IP address (open K-Vista at http://127.0.0.1)")
	errCrossSite     = errors.New("cross-site request refused")
	errCrossOrigin   = errors.New("cross-origin request refused")
	errMissingHeader = errors.New("missing X-KVista-Request header or JSON body")
)

func (s *Server) checkRequest(r *http.Request) error {
	if !hostAllowed(r.Host) {
		return errForeignHost
	}
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "", "same-origin", "none":
	default: // same-site (another port or subdomain) or cross-site
		return errCrossSite
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return errCrossOrigin
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if r.Header.Get("X-KVista-Request") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			return errMissingHeader
		}
	}
	return nil
}

// hostAllowed reports whether the API may answer a request sent to host
// (the Host header, with or without a port). DNS rebinding needs a DNS name
// the attacker controls, so IP addresses are safe to allow.
func hostAllowed(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	if h == "" {
		return false
	}
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || net.ParseIP(h) != nil
}
