package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/magnuscloud/k-vista/internal/inspect"
)

type switchingInsp struct {
	slowInsp
	cluster atomic.Value
}

func (s *switchingInsp) CacheContext() string { return s.cluster.Load().(string) }
func (s *switchingInsp) Health(context.Context) (*inspect.ClusterHealth, error) {
	s.cluster.Store("b") // the cluster is switched while the answer is read
	return &inspect.ClusterHealth{Context: "b"}, nil
}

func TestSnapshotIsNotSavedUnderAnotherCluster(t *testing.T) {
	insp := &switchingInsp{}
	insp.cluster.Store("a")
	snaps := NewSnapshots(t.TempDir())
	h := NewServer(insp, nil, nil, WithSnapshots(snaps)).Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Host = "127.0.0.1"
	h.ServeHTTP(httptest.NewRecorder(), req)
	time.Sleep(50 * time.Millisecond)
	if _, _, ok := snaps.Load("a", "/api/v1/health?"); ok {
		t.Fatal("cluster b's answer was saved for cluster a")
	}
}
