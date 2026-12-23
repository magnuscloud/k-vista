package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"time"
)

// nsSections are the lazily loaded tabs of a namespace's detail.
var nsSections = []string{"config", "network", "storage", "access", "usage"}

// namespaceRefresh is how often the saved namespace details are refreshed
// while K-Vista stays connected to the same cluster.
const namespaceRefresh = 10 * time.Minute

// SnapshotNamespaces keeps every namespace's detail, with all its tabs,
// saved on disk for the connected cluster: once the cluster is connected it
// reads them in the background (read-only lists; Secret values are never
// read out) and then refreshes them every few minutes. The next sign-in or
// restart opens any namespace from that saved copy at once, marked with when
// it was taken, and the live data replaces it as it arrives. It returns when
// ctx ends and does nothing without a snapshot directory.
func (s *Server) SnapshotNamespaces(ctx context.Context) {
	cc, ok := s.insp.(interface{ CacheContext() string })
	v, vok := s.insp.(NamespaceViewer)
	if s.snaps == nil || !ok || !vok {
		return
	}
	last, lastAt := "", time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		cluster := cc.CacheContext()
		if cluster == "" || (cluster == last && time.Since(lastAt) < namespaceRefresh) {
			continue
		}
		if c, ok := s.insp.(interface{ ConnectionError() error }); ok && c.ConnectionError() != nil {
			continue
		}
		if in, ok := s.insp.(interface{ CacheSynced() bool }); ok && !in.CacheSynced() {
			continue // let the cluster's own caches load first: they share the tunnel
		}
		if s.snapshotNamespaces(ctx, cluster, v) {
			last, lastAt = cluster, time.Now()
		} else {
			time.Sleep(30 * time.Second)
		}
	}
}

func (s *Server) snapshotNamespaces(ctx context.Context, cluster string, v NamespaceViewer) bool {
	lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	list, err := v.Namespaces(lctx)
	cancel()
	if err != nil {
		return false
	}
	// Application namespaces before system ones.
	sort.SliceStable(list, func(i, j int) bool { return !isSystemNS(list[i].Name) && isSystemNS(list[j].Name) })
	for _, n := range list {
		paths := []string{"/api/v1/namespaces/" + n.Name}
		for _, sec := range nsSections {
			paths = append(paths, "/api/v1/namespaces/"+n.Name+"/"+sec)
		}
		for _, p := range paths {
			if ctx.Err() != nil {
				return false
			}
			if cc, ok := s.insp.(interface{ CacheContext() string }); !ok || cc.CacheContext() != cluster {
				return false // switched to another cluster meanwhile
			}
			s.saveGET(ctx, cluster, p)
		}
	}
	return true
}

// saveGET runs one of this server's own namespace handlers directly (one at
// a time, so the tunnel is not flooded) and saves a good answer under the
// key the snap wrapper uses for the same request.
func (s *Server) saveGET(ctx context.Context, cluster, path string) {
	rctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rest := strings.Split(strings.TrimPrefix(path, "/api/v1/namespaces/"), "/")
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(rctx)
	req.SetPathValue("name", rest[0])
	rec := &memResponse{hdr: http.Header{}, status: http.StatusOK}
	if len(rest) > 1 {
		req.SetPathValue("section", rest[1])
		s.namespaceSection(rec, req)
	} else {
		s.namespace(rec, req)
	}
	if rec.status == http.StatusOK && rec.buf.Len() > 0 && s.cacheContext() == cluster {
		s.snaps.Save(cluster, req.URL.Path+"?"+req.URL.Query().Encode(), bytes.TrimSpace(rec.buf.Bytes()))
	}
}

func isSystemNS(n string) bool {
	return strings.HasPrefix(n, "kube-") || strings.HasSuffix(n, "-system")
}
