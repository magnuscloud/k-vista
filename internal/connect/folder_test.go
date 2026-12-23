package connect

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magnuscloud/k-vista/internal/kube"
	"github.com/magnuscloud/k-vista/internal/onboard"
)

// closedPort is a local port nothing listens on, like a Wayfinder tunnel
// whose window was closed.
func closedPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestKubeconfigFolderAtRuntime(t *testing.T) {
	srv := fakeAPIServer(t)
	dir := t.TempDir()
	t.Setenv("KUBECONFIG", filepath.Join(dir, "none"))
	folder := filepath.Join(dir, "kubeconfigs")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	// Two clients' files with the same context name, as Wayfinder writes them.
	writeKubeconfig(t, filepath.Join(folder, "acme--prod-eks.yaml"), map[string]string{"prod-eks": srv.URL}, "prod-eks")
	writeKubeconfig(t, filepath.Join(folder, "globex--prod-eks.yaml"), map[string]string{"prod-eks": "https://" + closedPort(t)}, "prod-eks")

	m := New(kube.Options{}, onboard.PathsIn(filepath.Join(dir, "kvista")), nil)
	defer m.Close()
	if list, err := m.Contexts(); err == nil && len(list) != 0 {
		t.Fatalf("before a folder is set: %+v", list)
	}

	m.SetFolder(folder, "saved")
	if d, s := m.Folder(); d != folder || s != "saved" {
		t.Fatalf("Folder() = %q %q", d, s)
	}
	list, err := m.Contexts()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ContextInfo{}
	for _, c := range list {
		got[c.Name] = c
	}
	if c := got["acme--prod-eks"]; c.Source != "folder" || c.File != "acme--prod-eks.yaml" {
		t.Fatalf("acme = %+v (all %+v)", c, list)
	}
	if c := got["globex--prod-eks"]; c.Source != "folder" || c.File != "globex--prod-eks.yaml" {
		t.Fatalf("globex = %+v", c)
	}

	// "" connects to the folder's first cluster.
	if err := m.Use(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if m.ContextName() != "acme--prod-eks" {
		t.Fatalf("connected to %q", m.ContextName())
	}

	// A closed tunnel says what to do.
	err = m.Use(context.Background(), "globex--prod-eks")
	if err == nil || !strings.Contains(err.Error(), "local tunnel") || !strings.Contains(err.Error(), "Wayfinder") || !strings.Contains(err.Error(), "globex--prod-eks.yaml") {
		t.Fatalf("closed tunnel: %v", err)
	}
	if m.ContextName() != "acme--prod-eks" {
		t.Fatalf("failed switch dropped the connection: %q", m.ContextName())
	}

	// The fleet view shows which file each cluster came from.
	ov, err := m.Fleet(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range ov.Clusters {
		if c.Source != "folder" || !strings.HasSuffix(c.File, ".yaml") {
			t.Errorf("fleet cluster %+v", c)
		}
	}

	m.SetFolder("", "saved")
	if d, s := m.Folder(); d != "" || s != "" {
		t.Fatalf("cleared: %q %q", d, s)
	}
}

func TestExplainFolder(t *testing.T) {
	c := kube.Context{Name: "acme--prod-eks", File: "acme--prod-eks.yaml", Server: "https://localhost:6443"}
	tunnel := explainFolder(c, errors.New("Get \"https://localhost:6443/version\": dial tcp [::1]:6443: connectex: No connection could be made because the target machine actively refused it."))
	if !strings.Contains(tunnel, "localhost:6443") || !strings.Contains(tunnel, "node wayfinder.cjs kube") {
		t.Errorf("tunnel: %s", tunnel)
	}
	c.Server = "https://localhost:16443"
	shared := explainFolder(c, errors.New("Get \"https://localhost:16443/version\": tls: failed to verify certificate: x509: certificate is valid for A.eks.amazonaws.com, kubernetes, not B.eks.amazonaws.com"))
	if !strings.Contains(shared, "Port localhost:16443 on this machine is shared") || !strings.Contains(shared, "Open tunnel") {
		t.Errorf("shared port: %s", shared)
	}
	c.Server = "https://ABC.gr7.eu-west-1.eks.amazonaws.com"
	if s := explainFolder(c, errors.New("x509: certificate is valid for a, not b")); s != "" {
		t.Errorf("not a local tunnel, got %s", s)
	}
	if s := explainFolder(c, errors.New("dial tcp: connection refused")); s != "" {
		t.Errorf("not a local tunnel, got %s", s)
	}
	signin := explainFolder(c, errors.New("getting credentials: exec: executable aws failed with exit code 255"))
	if !strings.Contains(signin, "Sign in to that cloud again") {
		t.Errorf("exec: %s", signin)
	}
}

func TestFolderHidesOtherKubeconfigs(t *testing.T) {
	srv := fakeAPIServer(t)
	dir := t.TempDir()
	own := filepath.Join(dir, "config")
	writeKubeconfig(t, own, map[string]string{"mine": srv.URL}, "mine")
	t.Setenv("KUBECONFIG", own)
	paths := onboard.PathsIn(filepath.Join(dir, "kvista"))
	if err := os.MkdirAll(filepath.Dir(paths.Kubeconfig), 0o700); err != nil {
		t.Fatal(err)
	}
	writeKubeconfig(t, paths.Kubeconfig, map[string]string{"aws-prod": srv.URL}, "")
	folder := filepath.Join(dir, "kubeconfigs")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKubeconfig(t, filepath.Join(folder, "acme--prod-eks.yaml"), map[string]string{"prod-eks": srv.URL}, "prod-eks")

	m := New(kube.Options{}, paths, nil)
	defer m.Close()
	names := func() []string {
		list, err := m.Contexts()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.Name)
		}
		return out
	}
	if got := names(); len(got) != 2 {
		t.Fatalf("without a folder: %v", got)
	}
	if err := m.Use(context.Background(), "mine"); err != nil {
		t.Fatal(err)
	}

	// Setting the folder leaves only its clusters and drops the connection
	// to a cluster outside it.
	m.SetFolder(folder, "saved")
	if got := names(); len(got) != 1 || got[0] != "acme--prod-eks" {
		t.Fatalf("with a folder: %v", got)
	}
	if m.ContextName() != "" {
		t.Fatalf("still connected to %q", m.ContextName())
	}
	if err := m.Use(context.Background(), "mine"); err == nil {
		t.Fatal("connected to a cluster outside the folder")
	}
	if err := m.Use(context.Background(), ""); err != nil || m.ContextName() != "acme--prod-eks" {
		t.Fatalf("first folder cluster: %q %v", m.ContextName(), err)
	}
	// Checks asked for clusters outside the folder (AWS setup's) are skipped.
	m.CheckClusters([]string{"aws-prod", "acme--prod-eks"})
	if _, ok := m.Checks()["aws-prod"]; ok {
		t.Fatal("checked a cluster outside the folder")
	}
	ov, err := m.Fleet(context.Background(), false)
	if err != nil || len(ov.Clusters) != 1 {
		t.Fatalf("fleet: %+v %v", ov, err)
	}

	// An empty folder gives no clusters and says why.
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	m.SetFolder(empty, "saved")
	if got := names(); len(got) != 0 {
		t.Fatalf("empty folder: %v", got)
	}
	err = m.Use(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "has no files") {
		t.Fatalf("empty folder connect: %v", err)
	}

	// Clearing the folder brings the other kubeconfigs back.
	m.SetFolder("", "saved")
	if got := names(); len(got) != 2 {
		t.Fatalf("cleared: %v", got)
	}
	if err := m.Use(context.Background(), ""); err != nil || m.ContextName() != "mine" {
		t.Fatalf("cleared connect: %q %v", m.ContextName(), err)
	}
}

func TestExplicitKubeconfigWinsOverFolder(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "config")
	writeKubeconfig(t, own, map[string]string{"mine": "https://127.0.0.1:1"}, "mine")
	folder := filepath.Join(dir, "kubeconfigs")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKubeconfig(t, filepath.Join(folder, "a.yaml"), map[string]string{"x": "https://127.0.0.1:2"}, "x")
	m := New(kube.Options{Kubeconfig: own, Folder: folder}, onboard.PathsIn(filepath.Join(dir, "kvista")), nil)
	defer m.Close()
	if m.FolderOnly() {
		t.Fatal("folder-only despite --kubeconfig")
	}
	list, err := m.Contexts()
	if err != nil || len(list) != 1 || list[0].Name != "mine" {
		t.Fatalf("%+v %v", list, err)
	}
}

func TestFailureReason(t *testing.T) {
	cases := []struct {
		server, msg, want string
	}{
		{"https://localhost:6443", "Get \"https://localhost:6443/version\": dial tcp [::1]:6443: connectex: No connection could be made because the target machine actively refused it.", "tunnel_closed"},
		{"https://127.0.0.1:4443", "dial tcp 127.0.0.1:4443: connect: connection refused", "tunnel_closed"},
		{"https://localhost:16443", "Get \"https://localhost:16443/version\": tls: failed to verify certificate: x509: certificate is valid for 5B76C8.gr7.eu-central-1.eks.amazonaws.com, kubernetes, kubernetes.default, not BDEFC8.gr7.eu-central-1.eks.amazonaws.com", "port_shared"},
		{"https://x.example", "tls: failed to verify certificate: x509: certificate is valid for y.example, not x.example", "error"},
		{"https://ABC.gr7.eu-west-1.eks.amazonaws.com", "Get \"https://ABC/version\": getting credentials: exec: executable aws failed with exit code 255", "signin_expired"},
		{"https://ABC.gr7.eu-west-1.eks.amazonaws.com", "Error when retrieving token from sso: Token has expired and refresh failed", "signin_expired"},
		{"https://x.example", "getting credentials: exec: executable aws not found\n\nexec: \"aws\": executable file not found in %PATH%", "no_tool"},
		{"https://x.example", "the server has asked for the client to provide credentials (Unauthorized)", "denied"},
		{"https://x.example", "Forbidden: User cannot list namespaces", "denied"},
		{"https://x.example", "Get \"https://x.example/version\": dial tcp 10.0.0.5:443: i/o timeout", "unreachable"},
		{"https://x.example", "dial tcp: lookup x.example: no such host", "unreachable"},
		{"https://x.example", "something odd", "error"},
	}
	for _, c := range cases {
		if got := failureReason(c.server, errors.New(c.msg)); got != c.want {
			t.Errorf("%q: got %s, want %s", c.msg, got, c.want)
		}
	}
	if failureReason("https://x.example", nil) != "" {
		t.Error("no error should give no reason")
	}
}
