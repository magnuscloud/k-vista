package appctl

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, file, body, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "add", file)
	run(t, dir, "commit", "-q", "-m", msg)
}

// repos makes a remote, the user's clone (local) and a second clone that
// pushes new commits (upstream).
func repos(t *testing.T) (local, upstream string) {
	t.Helper()
	needGit(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	upstream = filepath.Join(root, "upstream")
	local = filepath.Join(root, "local")
	run(t, root, "init", "-q", "--bare", "-b", "main", remote)
	run(t, root, "init", "-q", "-b", "main", upstream)
	commit(t, upstream, "kvista.cjs", "// v1\n", "first")
	run(t, upstream, "remote", "add", "origin", remote)
	run(t, upstream, "push", "-q", "origin", "main")
	run(t, root, "clone", "-q", remote, local)
	return local, upstream
}

func TestCheckStates(t *testing.T) {
	local, upstream := repos(t)
	u := &Updater{Dir: local, Current: "v1"}
	ctx := context.Background()

	if s := u.Check(ctx); s.Kind != "current" || s.Available {
		t.Fatalf("fresh clone: %+v", s)
	}

	commit(t, upstream, "kvista.cjs", "// v2\n", "second change")
	commit(t, upstream, "README.md", "hi\n", "third change")
	run(t, upstream, "push", "-q", "origin", "main")
	s := u.Check(ctx)
	if s.Kind != "available" || !s.Can || s.Behind != 2 || len(s.Commits) != 2 || s.Commits[0].Subject != "third change" || s.Latest == "" {
		t.Fatalf("behind: %+v", s)
	}

	// A changed tracked file blocks the update.
	if err := os.WriteFile(filepath.Join(local, "kvista.cjs"), []byte("// mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := u.Check(ctx); s.Kind != "dirty" || s.Can || !strings.Contains(s.Message, "kvista.cjs") {
		t.Fatalf("dirty: %+v", s)
	}
	run(t, local, "checkout", "-q", "--", "kvista.cjs")

	// A commit of its own: diverged.
	commit(t, local, "notes.txt", "x\n", "mine")
	if s := u.Check(ctx); s.Kind != "diverged" || s.Can || s.Ahead != 1 {
		t.Fatalf("diverged: %+v", s)
	}
	run(t, local, "reset", "-q", "--hard", "HEAD~1")

	// Another branch is left alone.
	run(t, local, "checkout", "-q", "-b", "feature")
	if s := u.Check(ctx); s.Kind != "branch" || !strings.Contains(s.Message, `"feature"`) {
		t.Fatalf("branch: %+v", s)
	}
	run(t, local, "checkout", "-q", "main")
}

func TestCheckNotGit(t *testing.T) {
	needGit(t)
	u := &Updater{Dir: t.TempDir(), Current: "v1"}
	if s := u.Check(context.Background()); s.Kind != "not-git" {
		t.Fatalf("got %+v", s)
	}
	u = &Updater{Dir: t.TempDir(), Git: func(context.Context, ...string) GitResult {
		return GitResult{Code: -1, Missing: exec.ErrNotFound}
	}}
	if s := u.Check(context.Background()); s.Kind != "no-git" {
		t.Fatalf("got %+v", s)
	}
}

func waitKind(t *testing.T, u *Updater, kinds ...string) UpdateState {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s := u.State()
		for _, k := range kinds {
			if s.Kind == k {
				return s
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state never reached %v: %+v", kinds, u.State())
	return UpdateState{}
}

func TestApplyBuildsAndRestarts(t *testing.T) {
	local, upstream := repos(t)
	commit(t, upstream, "kvista.cjs", "// v2\n", "second")
	run(t, upstream, "push", "-q", "origin", "main")
	want := run(t, upstream, "rev-parse", "HEAD")

	var restarted atomic.Bool
	u := &Updater{Dir: local, Current: "v1",
		Build:   func(context.Context) error { return nil },
		Verify:  func(context.Context) (string, error) { return "v2", nil },
		Restart: func() { restarted.Store(true) },
	}
	s, err := u.Start(context.Background())
	if err != nil || s.Kind != "updating" {
		t.Fatalf("start: %v %+v", err, s)
	}
	s = waitKind(t, u, "restarting", "error")
	if s.Kind != "restarting" || s.Latest != "v2" || !restarted.Load() {
		t.Fatalf("after: %+v restarted=%v", s, restarted.Load())
	}
	if got := run(t, local, "rev-parse", "HEAD"); got != want {
		t.Fatalf("HEAD = %s, want %s", got, want)
	}
	// While restarting, checks keep the state.
	if s := u.Check(context.Background()); s.Kind != "restarting" {
		t.Fatalf("check while restarting: %+v", s)
	}
}

func TestApplyRollsBackFailedBuild(t *testing.T) {
	local, upstream := repos(t)
	before := run(t, local, "rev-parse", "HEAD")
	commit(t, upstream, "kvista.cjs", "// broken\n", "broken")
	run(t, upstream, "push", "-q", "origin", "main")

	discarded := false
	u := &Updater{Dir: local, Current: "v1",
		Build:   func(context.Context) error { return errors.New("go build failed") },
		Discard: func() { discarded = true },
		Restart: func() { t.Error("must not restart") },
	}
	if _, err := u.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := waitKind(t, u, "error", "restarting")
	if s.Kind != "error" || !strings.Contains(s.Message, "go build failed") || !strings.Contains(s.Message, "stayed on v1") || !discarded {
		t.Fatalf("after: %+v discarded=%v", s, discarded)
	}
	if got := run(t, local, "rev-parse", "HEAD"); got != before {
		t.Fatalf("HEAD = %s, want rolled back to %s", got, before)
	}
	// A new check offers the update again.
	if s := u.Check(context.Background()); s.Kind != "available" {
		t.Fatalf("check after failure: %+v", s)
	}
}

func TestStartRefusesWhenNothingToDo(t *testing.T) {
	local, _ := repos(t)
	u := &Updater{Dir: local, Current: "v1"}
	s, err := u.Start(context.Background())
	if err == nil || s.Kind != "current" {
		t.Fatalf("got %v %+v", err, s)
	}
}

func post(h http.Handler, path string, local bool) *httptest.ResponseRecorder {
	return postBody(h, path, local, `{"confirm":true}`)
}

func postBody(h http.Handler, path string, local bool, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host = "127.0.0.1:9100"
	if local {
		req.Header.Set("X-KVista-Request", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestQuit(t *testing.T) {
	c := New(Options{Version: "v1"})
	c.delay = time.Millisecond
	h := c.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, Prefix, nil))
	var st Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.App != "kvista" || !st.Quit || st.Update.Kind != "unavailable" || st.Instance == "" {
		t.Fatalf("status: %v %s", err, rec.Body)
	}

	if rec := post(h, Prefix+"/quit", false); rec.Code != http.StatusForbidden {
		t.Fatalf("quit without the page's header = %d", rec.Code)
	}
	for _, body := range []string{"{}", `{"confirm":false}`, "", "not json"} {
		if rec := postBody(h, Prefix+"/quit", true, body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "needsConfirm") {
			t.Fatalf("quit without confirm (%q) = %d %s", body, rec.Code, rec.Body)
		}
	}
	select {
	case <-c.Exit():
		t.Fatal("an unconfirmed quit stopped K-Vista")
	case <-time.After(20 * time.Millisecond):
	}
	if rec := post(h, Prefix+"/quit", true); rec.Code != http.StatusOK {
		t.Fatalf("quit = %d %s", rec.Code, rec.Body)
	}
	select {
	case code := <-c.Exit():
		if code != 0 {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("quit did not stop K-Vista")
	}
}

func TestNotLauncherExplainsUpdate(t *testing.T) {
	c := New(Options{Version: "v1"})
	if st := c.Status(); st.Update.Kind != "unavailable" || !strings.Contains(st.Update.Message, "node kvista.cjs ui") {
		t.Fatalf("status: %+v", st)
	}
	c = New(Options{Version: "v1", Root: "/src"})
	if c.Updater() == nil {
		t.Fatal("launcher-started K-Vista should be able to update")
	}
}

func TestUpdateRestartExitCode(t *testing.T) {
	local, upstream := repos(t)
	commit(t, upstream, "kvista.cjs", "// v2\n", "second")
	run(t, upstream, "push", "-q", "origin", "main")
	c := New(Options{Version: "v1", Root: local})
	c.delay = time.Millisecond
	c.upd.Build = func(context.Context) error { return nil }
	c.upd.Verify = func(context.Context) (string, error) { return "v2", nil }
	if rec := postBody(c.Handler(), Prefix+"/update/apply", true, "{}"); rec.Code != http.StatusBadRequest {
		t.Fatalf("apply without confirm = %d %s", rec.Code, rec.Body)
	}
	if s := c.upd.State(); s.Kind == "updating" || s.Kind == "restarting" {
		t.Fatalf("an unconfirmed update started: %+v", s)
	}
	rec := post(c.Handler(), Prefix+"/update/apply", true)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("apply = %d %s", rec.Code, rec.Body)
	}
	select {
	case code := <-c.Exit():
		if code != RestartCode {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("update did not restart K-Vista")
	}
}

func TestGitError(t *testing.T) {
	r := GitResult{Code: 128, Err: "warning: x\nfatal: unable to access 'https://github.com/': Could not resolve host\n"}
	if got := gitError(r); got != "unable to access 'https://github.com/': Could not resolve host" {
		t.Fatalf("got %q", got)
	}
	if got := gitError(GitResult{Code: 1}); got != "git exited with code 1" {
		t.Fatalf("got %q", got)
	}
}

func TestCheckReadsVersionFromMain(t *testing.T) {
	local, upstream := repos(t)
	u := &Updater{Dir: local, Current: "0.5.0+aaaaaaa"}
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(upstream, "internal", "version"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit(t, upstream, "internal/version/version.go", "package version\n\nconst Version = \"0.6.0\"\n", "new feature (0.6.0)")
	run(t, upstream, "push", "-q", "origin", "main")
	hash := run(t, upstream, "rev-parse", "--short", "HEAD")
	if s := u.Check(ctx); s.Latest != "0.6.0+"+hash {
		t.Fatalf("latest: got %q, want %q", s.Latest, "0.6.0+"+hash)
	}
}
