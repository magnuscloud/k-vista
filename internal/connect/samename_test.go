package connect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/magnuscloud/k-vista/internal/assess"
	"github.com/magnuscloud/k-vista/internal/fleet"
	"github.com/magnuscloud/k-vista/internal/kube"
	"github.com/magnuscloud/k-vista/internal/onboard"
)

// namespaceServer is an API server with one namespace and nothing else. It
// counts the NetworkPolicy lists, which only an assessment asks for.
func namespaceServer(t *testing.T, ns string, assessed *atomic.Int32) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		dir, res := r.URL.Path[:strings.LastIndex(r.URL.Path, "/")], r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if res == "version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"31","gitVersion":"v1.31.2"}`))
			return
		}
		kinds := map[string]string{"namespaces": "NamespaceList", "networkpolicies": "NetworkPolicyList", "pods": "PodList",
			"services": "ServiceList", "nodes": "NodeList", "events": "EventList", "deployments": "DeploymentList", "resourcequotas": "ResourceQuotaList",
			"jobs": "JobList", "cronjobs": "CronJobList", "statefulsets": "StatefulSetList", "daemonsets": "DaemonSetList",
			"replicasets": "ReplicaSetList", "persistentvolumeclaims": "PersistentVolumeClaimList"}
		if kinds[res] == "" {
			http.NotFound(w, r)
			return
		}
		if res == "networkpolicies" {
			assessed.Add(1)
		}
		items := ""
		if res == "namespaces" {
			items = `{"metadata":{"name":"` + ns + `"}}`
		}
		gv := strings.TrimPrefix(strings.TrimPrefix(dir, "/apis/"), "/api/")
		_, _ = w.Write([]byte(`{"kind":"` + kinds[res] + `","apiVersion":"` + gv + `","metadata":{"resourceVersion":"1"},"items":[` + items + `]}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Two kubeconfig folders can each hold a prod.yaml for different clusters:
// nothing kept for the first may be shown for the second.
func TestSameNameInAnotherFolderSharesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBECONFIG", filepath.Join(dir, "none"))
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	m := New(kube.Options{}, onboard.PathsIn(filepath.Join(dir, "kvista")), nil)
	defer m.Close()

	open := func(client string) (saved string, r *assess.Report) {
		t.Helper()
		var assessed atomic.Int32
		folder := filepath.Join(dir, client)
		_ = os.Mkdir(folder, 0o700)
		writeKubeconfig(t, filepath.Join(folder, "prod.yaml"), map[string]string{"prod": namespaceServer(t, client+"-ns", &assessed)}, "prod")
		m.SetFolder(folder, "saved")
		before := m.CacheContext()
		if err := m.Use(context.Background(), ""); err != nil {
			t.Fatal(err)
		}
		if m.ContextName() != "prod" || m.CacheContext() != before {
			t.Fatalf("context %q, saved data under %q then %q", m.ContextName(), before, m.CacheContext())
		}
		r, err := m.Assess(context.Background(), assess.Options{})
		if err != nil {
			t.Fatal(err)
		}
		again, _ := m.Assess(context.Background(), assess.Options{})
		if again != r {
			t.Fatal("a second call for the same cluster must come from the cache")
		}
		if assessed.Load() == 0 {
			t.Fatalf("%s's cluster was never read, so its assessment is another cluster's", client)
		}
		list, err := m.Namespaces(context.Background())
		if err != nil || len(list) != 1 || list[0].Name != client+"-ns" {
			t.Fatalf("%s namespaces = %+v, %v", client, list, err)
		}
		return m.CacheContext(), r
	}
	savedA, a := open("acme")
	genA := m.folderGen.Load()
	savedB, b := open("globex")
	if a == b {
		t.Fatal("globex was shown acme's assessment")
	}
	if savedA == savedB {
		t.Fatalf("saved data of both clusters is kept under %q", savedA)
	}

	// A scan or check that began before the change must not land after it.
	m.store(genA, fleet.Cluster{Context: "prod", Version: "old"})
	m.setCheck(genA, ClusterCheck{Context: "prod", State: "failed"})
	if m.fleetCache["prod"].Version == "old" || m.Checks()["prod"].State == "failed" {
		t.Fatal("a result from the previous folder was kept")
	}
}
