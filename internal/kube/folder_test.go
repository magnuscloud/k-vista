package kube

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wayfinderFile is a kubeconfig the way Wayfinder writes one (JSON, one
// context, exec sign-in with the client's AWS profile, SSM tunnel on
// localhost).
func wayfinderFile(ctx, port string) string {
	return `{
  "apiVersion": "v1", "kind": "Config", "current-context": "` + ctx + `",
  "clusters": [{"name": "` + ctx + `", "cluster": {"server": "https://localhost:` + port + `", "tls-server-name": "abc.gr7.eu-west-1.eks.amazonaws.com", "certificate-authority-data": "Zm9v"}}],
  "contexts": [{"name": "` + ctx + `", "context": {"cluster": "` + ctx + `", "user": "` + ctx + `"}}],
  "users": [{"name": "` + ctx + `", "user": {"exec": {"apiVersion": "client.authentication.k8s.io/v1beta1", "command": "aws",
    "args": ["eks", "get-token", "--cluster-name", "main"], "env": [{"name": "AWS_PROFILE", "value": "prod"}], "interactiveMode": "Never"}}}]
}
`
}

const twoContexts = `apiVersion: v1
kind: Config
current-context: default
clusters:
- name: default
  cluster:
    server: https://10.0.0.1:6443
    certificate-authority: certs/ca.crt
- name: other
  cluster:
    server: https://10.0.0.2:6443
contexts:
- name: default
  context: {cluster: default, user: admin}
- name: staging
  context: {cluster: other, user: admin, namespace: apps}
users:
- name: admin
  user: {token: abc}
`

const single = `apiVersion: v1
kind: Config
clusters:
- name: default
  cluster: {server: https://10.9.9.9:6443}
contexts:
- name: default
  context: {cluster: default, user: default}
users:
- name: default
  user: {token: t}
`

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadFolderNamesAndSkips(t *testing.T) {
	dir := t.TempDir()
	// Two Wayfinder clients with the same account and cluster names.
	write(t, dir, "acme--prod-eks.yaml", wayfinderFile("prod-eks", "6443"))
	write(t, dir, "globex--prod-eks.yaml", wayfinderFile("prod-eks", "6444"))
	write(t, dir, "lab.yaml", twoContexts)
	write(t, dir, "edge", single)
	write(t, dir, "README.md", "# my clusters\n\nThese are mine.\n")
	write(t, dir, "notes.txt", "not: [valid")
	write(t, dir, "acme--prod-eks.yaml.tmp", wayfinderFile("half", "1"))
	write(t, dir, ".hidden", single)
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub"), "deep.yaml", single)

	f, err := LoadFolder(dir, map[string]bool{"edge": true}) // "edge" is in the person's own kubeconfig
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, ff := range f.Files {
		if ff.Skipped != "" {
			got[ff.Name] = "skip: " + ff.Skipped
		} else {
			got[ff.Name] = strings.Join(ff.Contexts, ",")
		}
	}
	want := map[string]string{
		"acme--prod-eks.yaml":   "acme--prod-eks",
		"globex--prod-eks.yaml": "globex--prod-eks",
		"lab.yaml":              "lab/default,lab/staging",
		"edge":                  "edge-2",
		"README.md":             "skip: not a kubeconfig",
		"notes.txt":             "skip: not a kubeconfig",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("files: got %v", got)
	}
	// Each context keeps its own cluster and user, even with equal names in
	// different files.
	a, g := f.Config.Contexts["acme--prod-eks"], f.Config.Contexts["globex--prod-eks"]
	if a.Cluster == g.Cluster || a.AuthInfo == g.AuthInfo {
		t.Fatalf("clusters or users clash: %+v %+v", a, g)
	}
	if s := f.Config.Clusters[a.Cluster].Server; s != "https://localhost:6443" {
		t.Errorf("acme server = %s", s)
	}
	if s := f.Config.Clusters[g.Cluster].Server; s != "https://localhost:6444" {
		t.Errorf("globex server = %s", s)
	}
	if env := f.Config.AuthInfos[a.AuthInfo].Exec.Env; len(env) != 1 || env[0].Value != "prod" {
		t.Errorf("exec env lost: %+v", env)
	}
	if ns := f.Config.Contexts["lab/staging"].Namespace; ns != "apps" {
		t.Errorf("namespace = %q", ns)
	}
	// Relative certificate paths are relative to the file.
	if ca := f.Config.Clusters[f.Config.Contexts["lab/default"].Cluster].CertificateAuthority; ca != filepath.Join(dir, "certs", "ca.crt") {
		t.Errorf("certificate path = %s", ca)
	}
	if f.Origin["lab/staging"] != "lab.yaml" || f.Original["lab/staging"] != "staging" {
		t.Errorf("origin = %q %q", f.Origin["lab/staging"], f.Original["lab/staging"])
	}
}

func TestLoadFolderErrors(t *testing.T) {
	if _, err := LoadFolder(filepath.Join(t.TempDir(), "missing"), nil); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing folder: %v", err)
	}
	dir := t.TempDir()
	write(t, dir, "config", single)
	if _, err := LoadFolder(filepath.Join(dir, "config"), nil); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("file instead of folder: %v", err)
	}
}

func TestFolderReplacesOwnKubeconfig(t *testing.T) {
	home := t.TempDir()
	own := filepath.Join(home, "config")
	write(t, home, "config", strings.ReplaceAll(single, "default", "mine")+"current-context: mine\n")
	t.Setenv("KUBECONFIG", own)
	extra := filepath.Join(home, "kvista-kubeconfig")
	write(t, home, "kvista-kubeconfig", strings.ReplaceAll(single, "default", "aws-saved"))
	dir := t.TempDir()
	write(t, dir, "acme--prod-eks.yaml", wayfinderFile("prod-eks", "6443"))
	write(t, dir, "mine.yaml", single) // the same name as the own context

	list, current, err := Contexts(Options{Folder: dir, Extra: []string{extra}})
	if err != nil {
		t.Fatal(err)
	}
	if current != "acme--prod-eks" {
		t.Errorf("current = %s, want the folder's first", current)
	}
	byName := map[string]Context{}
	for _, c := range list {
		byName[c.Name] = c
	}
	if len(list) != 2 {
		t.Fatalf("want only the folder's 2 clusters, got %+v", list)
	}
	// The folder's file keeps its plain name: the own kubeconfig is not loaded.
	if c := byName["mine"]; c.File != "mine.yaml" || c.Server != "https://10.9.9.9:6443" {
		t.Errorf("folder's mine: %+v", c)
	}
	if c := byName["acme--prod-eks"]; c.File != "acme--prod-eks.yaml" || c.Original != "prod-eks" || c.Server != "https://localhost:6443" {
		t.Errorf("wayfinder context: %+v", c)
	}

	// A client for a folder context uses that file's cluster and sign-in.
	cfg, name, err := restConfig(Options{Folder: dir, Context: "acme--prod-eks"})
	if err != nil {
		t.Fatal(err)
	}
	if name != "acme--prod-eks" || cfg.Host != "https://localhost:6443" || cfg.ExecProvider == nil || cfg.TLSClientConfig.ServerName != "abc.gr7.eu-west-1.eks.amazonaws.com" {
		t.Errorf("rest config: %s %s %+v", name, cfg.Host, cfg.TLSClientConfig)
	}
	// A context from the own kubeconfig cannot be picked while the folder is set.
	if _, _, err := restConfig(Options{Folder: dir, Context: "aws-saved"}); err == nil {
		t.Error("connected to a context outside the folder")
	}

	// Without a folder, the own kubeconfig and Extra are back.
	list, current, err = Contexts(Options{Extra: []string{extra}})
	if err != nil || current != "mine" || len(list) != 2 {
		t.Fatalf("no folder: %q %+v %v", current, list, err)
	}

	// An explicit kubeconfig file wins over the folder for that run.
	list, current, err = Contexts(Options{Folder: dir, Kubeconfig: own})
	if err != nil || current != "mine" || len(list) != 1 || list[0].File != "" {
		t.Fatalf("explicit kubeconfig: %q %+v %v", current, list, err)
	}
}

func TestFolderOnlyPicksFirstContext(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	dir := t.TempDir()
	write(t, dir, "b.yaml", single)
	write(t, dir, "a.yaml", single)
	_, current, err := Contexts(Options{Folder: dir})
	if err != nil || current != "a" {
		t.Fatalf("current = %q, %v", current, err)
	}
	// An empty folder gives no cluster, and says why, without falling back
	// to another kubeconfig.
	empty := t.TempDir()
	write(t, empty, "notes.txt", "hello: [\n")
	list, _, err := Contexts(Options{Folder: empty})
	if err != nil || len(list) != 0 {
		t.Fatalf("empty folder contexts: %+v %v", list, err)
	}
	_, _, err = restConfig(Options{Folder: empty})
	var fe *FolderError
	if !errors.As(err, &fe) || fe.Skipped != 1 || !strings.Contains(err.Error(), "1 other file skipped") {
		t.Fatalf("empty folder: %v", err)
	}
	_, _, err = restConfig(Options{Folder: filepath.Join(empty, "gone")})
	if !errors.As(err, &fe) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing folder: %v", err)
	}
}

func TestFolderNeverWritesFiles(t *testing.T) {
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "none"))
	dir := t.TempDir()
	write(t, dir, "a.yaml", single)
	before, _ := os.ReadFile(filepath.Join(dir, "a.yaml"))
	if _, _, err := Contexts(Options{Folder: dir}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := restConfig(Options{Folder: dir, Context: "a"}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "a.yaml"))
	entries, _ := os.ReadDir(dir)
	if string(before) != string(after) || len(entries) != 1 {
		t.Fatalf("folder changed: %d entries", len(entries))
	}
}

func TestExpandPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	t.Setenv("KV_TEST_DIR", "/srv/kube")
	cases := map[string]string{
		"":                            "",
		"  ~/.wayfinder/kubeconfigs ": filepath.Join(home, ".wayfinder", "kubeconfigs"),
		`"/tmp/my configs"`:           "/tmp/my configs",
		"$KV_TEST_DIR/a":              "/srv/kube/a",
		"%KV_TEST_DIR%/b":             "/srv/kube/b",
		"/tmp/x/../y":                 "/tmp/y",
	}
	for in, want := range cases {
		if got := ExpandPath(in); got != want {
			t.Errorf("ExpandPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFolderSettingAndResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv(FolderEnv, "")
	if d, s := ResolveFolder("", home); d != "" || s != "" {
		t.Fatalf("nothing set: %q %q", d, s)
	}
	if err := SaveFolderSetting(home, "/data/kube"); err != nil {
		t.Fatal(err)
	}
	if d, s := ResolveFolder("", home); d != "/data/kube" || s != "saved" {
		t.Fatalf("saved: %q %q", d, s)
	}
	t.Setenv(FolderEnv, "/env/kube")
	if d, s := ResolveFolder("", home); d != "/env/kube" || s != "env" {
		t.Fatalf("env: %q %q", d, s)
	}
	if d, s := ResolveFolder("/flag/kube", home); d != "/flag/kube" || s != "flag" {
		t.Fatalf("flag: %q %q", d, s)
	}
	if err := SaveFolderSetting(home, ""); err != nil {
		t.Fatal(err)
	}
	if LoadFolderSetting(home) != "" {
		t.Fatal("setting not forgotten")
	}
}

// TestTunnelPortPin: while a tunnel K-Vista had Wayfinder open is up, its
// port wins over the one in the file (Wayfinder rewrites every file at
// 16443 after a sign-in), and the file itself is never touched.
func TestTunnelPortPin(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "acme--dev-eks.json", wayfinderFile("acme--dev-eks", "16443"))
	write(t, dir, "plain.yaml", single)
	file := filepath.Join(dir, "acme--dev-eks.json")
	SetTunnelPort(file, 50123)
	defer SetTunnelPort(file, 0)
	// Pinning a file without local clusters changes nothing.
	SetTunnelPort(filepath.Join(dir, "plain.yaml"), 50124)
	defer SetTunnelPort(filepath.Join(dir, "plain.yaml"), 0)

	f, err := LoadFolder(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	cl := f.Config.Clusters["acme--dev-eks.json/acme--dev-eks"]
	if cl == nil || cl.Server != "https://localhost:50123" || cl.TLSServerName != "abc.gr7.eu-west-1.eks.amazonaws.com" {
		t.Fatalf("pinned cluster: %+v", cl)
	}
	if got := f.Config.Clusters["plain.yaml/default"].Server; got != "https://10.9.9.9:6443" {
		t.Fatalf("remote cluster changed: %s", got)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "localhost:16443") {
		t.Fatal("the file was changed")
	}

	SetTunnelPort(file, 0)
	f, _ = LoadFolder(dir, nil)
	if got := f.Config.Clusters["acme--dev-eks.json/acme--dev-eks"].Server; got != "https://localhost:16443" {
		t.Fatalf("after the window closed: %s", got)
	}
}
