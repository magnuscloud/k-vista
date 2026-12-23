// Package appctl lets the K-Vista UI quit and update the K-Vista running
// on this computer.
//
// The kvista.cjs launcher starts the engine (bin/kvista) and watches it. It
// tells the engine where the git clone is through the environment. Quit
// makes the engine exit with code 0, and the launcher exits too. Update
// fast-forwards the clone to main, builds the new engine to
// bin/kvista-next, checks it starts, then exits with RestartCode; the
// launcher puts the new binary in place and starts it.
//
// A K-Vista started some other way (make run) can quit
// too, but Update explains how to update it instead.
package appctl

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/magnuscloud/k-vista/internal/setupapi"
)

// What the launcher puts in the engine's environment.
const (
	// EnvRoot is the folder with kvista.cjs (the git clone).
	EnvRoot = "KVISTA_LAUNCHER_ROOT"
	// EnvNode is the Node.js the launcher runs on.
	EnvNode = "KVISTA_NODE"
	// EnvSupervisor is the launcher's process id.
	EnvSupervisor = "KVISTA_SUPERVISOR_PID"
	// EnvBackground is "1" when the launcher runs in the background.
	EnvBackground = "KVISTA_BACKGROUND"
)

// RestartCode is the exit code that asks the launcher to start the new
// binary (bin/kvista-next) in place of this one.
const RestartCode = 75

// Prefix is where Handler is mounted.
const Prefix = "/api/v1/app"

// Status is GET /api/v1/app: who is running, and what Quit and Update can do.
type Status struct {
	App        string      `json:"app"`
	PID        int         `json:"pid"`
	Supervisor int         `json:"supervisor,omitempty"`
	Instance   string      `json:"instance"`
	Version    string      `json:"version"`
	Background bool        `json:"background"`
	Quit       bool        `json:"quit"`
	Update     UpdateState `json:"update"`
}

// Controller answers the app endpoints and tells serve when to exit.
type Controller struct {
	instance    string
	version     string
	supervisor  int
	background  bool
	unavailable string // why Update can't run, when upd is nil
	upd         *Updater
	exit        chan int
	once        sync.Once
	delay       time.Duration
}

// Options configure a Controller (see FromEnv).
type Options struct {
	Version    string
	Root       string // the git clone; empty when not started by the launcher
	Node       string // node executable for builds
	Supervisor int
	Background bool
}

// FromEnv reads what the launcher passed in the environment.
func FromEnv(version string) *Controller {
	sup, _ := strconv.Atoi(os.Getenv(EnvSupervisor))
	return New(Options{
		Version:    version,
		Root:       os.Getenv(EnvRoot),
		Node:       os.Getenv(EnvNode),
		Supervisor: sup,
		Background: os.Getenv(EnvBackground) == "1",
	})
}

// New returns a Controller.
func New(o Options) *Controller {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	c := &Controller{
		instance:   hex.EncodeToString(b),
		version:    o.Version,
		supervisor: o.Supervisor,
		background: o.Background,
		exit:       make(chan int, 1),
		delay:      300 * time.Millisecond,
	}
	if o.Root == "" {
		c.unavailable = "K-Vista updates itself only when it is started with node kvista.cjs ui from a git clone. This one was started another way: pull the latest code, rebuild it (make build), and start it again."
	} else {
		c.upd = launcherUpdater(o, c.restart)
	}
	return c
}

// Exit receives the exit code once Quit or Update asks K-Vista to stop.
func (c *Controller) Exit() <-chan int { return c.exit }

func (c *Controller) stop(code int) {
	c.once.Do(func() {
		// After the answer has gone out.
		time.AfterFunc(c.delay, func() { c.exit <- code })
	})
}

func (c *Controller) restart() { c.stop(RestartCode) }

// Updater is nil when this K-Vista can't update itself.
func (c *Controller) Updater() *Updater { return c.upd }

// CheckEvery checks main now and then, so the UI can show that an update is
// waiting. It returns when ctx ends.
func (c *Controller) CheckEvery(ctx context.Context, first, every time.Duration) {
	if c.upd == nil {
		return
	}
	t := time.NewTimer(first)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.upd.Check(ctx)
			t.Reset(every)
		}
	}
}

// Status is what GET /api/v1/app answers.
func (c *Controller) Status() Status {
	s := Status{App: "kvista", PID: os.Getpid(), Supervisor: c.supervisor, Instance: c.instance, Version: c.version,
		Background: c.background, Quit: true}
	if c.upd != nil {
		s.Update = c.upd.State()
	} else {
		s.Update = UpdateState{Kind: "unavailable", Message: c.unavailable, Current: c.version, Commits: []Commit{}}
	}
	return s
}

// Handler serves GET /api/v1/app and the POSTs under it. POSTs only come
// from a page on this computer (setupapi.LocalOnly, and the API server's own
// Host and Origin guard). Quit and Update also need {"confirm": true} in the
// body, which the UI sends only from the button in its confirmation dialog
// and the launcher sends for `kvista.cjs stop`.
func (c *Controller) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Prefix, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, c.Status()) })
	mux.Handle("POST "+Prefix+"/quit", setupapi.LocalOnly(http.HandlerFunc(c.quit)))
	mux.Handle("POST "+Prefix+"/update/check", setupapi.LocalOnly(http.HandlerFunc(c.check)))
	mux.Handle("POST "+Prefix+"/update/apply", setupapi.LocalOnly(http.HandlerFunc(c.apply)))
	mux.HandleFunc(Prefix+"/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown API endpoint"})
	})
	return mux
}

// errNotConfirmed answers a Quit or Update that wasn't confirmed.
var errNotConfirmed = errors.New(`confirm first: send {"confirm": true} (the Quit and Update dialogs do this)`)

// confirmed reports whether the request body is {"confirm": true}.
func confirmed(w http.ResponseWriter, r *http.Request) bool {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || !in.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": errNotConfirmed.Error(), "needsConfirm": true})
		return false
	}
	return true
}

func (c *Controller) quit(w http.ResponseWriter, r *http.Request) {
	if !confirmed(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	c.stop(0)
}

func (c *Controller) check(w http.ResponseWriter, r *http.Request) {
	if c.upd != nil {
		c.upd.Check(r.Context())
	}
	writeJSON(w, http.StatusOK, c.Status().Update)
}

func (c *Controller) apply(w http.ResponseWriter, r *http.Request) {
	if !confirmed(w, r) {
		return
	}
	if c.upd == nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": c.unavailable, "update": c.Status().Update})
		return
	}
	s, err := c.upd.Start(r.Context())
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "update": s})
		return
	}
	writeJSON(w, http.StatusAccepted, s)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// NextBinary is where an update builds the new engine; the launcher moves
// it over bin/kvista when K-Vista restarts.
func NextBinary(root string) string {
	name := "kvista-next"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(root, "bin", name)
}

var versionLine = regexp.MustCompile(`(?m)^kvista (\S+)`)

// launcherUpdater builds with `node kvista.cjs build --out bin/kvista-next`
// and checks the result with `bin/kvista-next version`.
func launcherUpdater(o Options, restart func()) *Updater {
	next := NextBinary(o.Root)
	node := o.Node
	if node == "" {
		node = "node"
	}
	return &Updater{
		Dir:     o.Root,
		Current: o.Version,
		Build: func(ctx context.Context) error {
			_ = os.Remove(next)
			cmd := exec.CommandContext(ctx, node, filepath.Join(o.Root, "kvista.cjs"), "build", "--force", "--out", next)
			cmd.Dir = o.Root
			hideWindow(cmd)
			tail := &tailBuffer{max: 4096}
			// The build's output also goes to the log (or the terminal).
			cmd.Stdout = io.MultiWriter(os.Stderr, tail)
			cmd.Stderr = cmd.Stdout
			if err := cmd.Run(); err != nil {
				if line := tail.lastLine(); line != "" {
					return errors.New(line)
				}
				return err
			}
			if _, err := os.Stat(next); err != nil {
				return fmt.Errorf("the build wrote no %s", filepath.Base(next))
			}
			return nil
		},
		Verify: func(ctx context.Context) (string, error) {
			vctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(vctx, next, "version")
			hideWindow(cmd)
			out, err := cmd.CombinedOutput()
			m := versionLine.FindSubmatch(out)
			if err != nil || m == nil {
				line := lastLine(string(out))
				if line == "" && err != nil {
					line = err.Error()
				}
				if line == "" {
					line = "no version printed"
				}
				return "", errors.New(line)
			}
			return string(m[1]), nil
		},
		Discard: func() { _ = os.Remove(next) },
		Restart: restart,
	}
}

// tailBuffer keeps the end of what is written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if t.buf.Len() > t.max {
		b := t.buf.Bytes()[t.buf.Len()-t.max:]
		t.buf = *bytes.NewBuffer(append([]byte{}, b...))
	}
	return len(p), nil
}

func (t *tailBuffer) lastLine() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return lastLine(t.buf.String())
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return clip(strings.TrimSpace(lines[len(lines)-1]), 300)
}
