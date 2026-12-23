package connect

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/magnuscloud/k-vista/internal/kube"
	"github.com/magnuscloud/k-vista/internal/onboard"
	"sync"
	"time"
)

// ClusterCheck is the last connection check of one cluster context.
type ClusterCheck struct {
	Context string `json:"context"`
	State   string `json:"state"` // checking, ok, failed
	Message string `json:"message,omitempty"`
	// Reason sorts a failure: signin_expired, tunnel_closed, unreachable,
	// denied, no_tool or error. Empty unless State is failed.
	Reason    string    `json:"reason,omitempty"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	TookMS    int64     `json:"tookMs,omitempty"`
}

// setCheck keeps a check result, unless the kubeconfig folder changed since
// generation gen: the name may mean another cluster now.
func (m *Manager) setCheck(gen uint64, c ClusterCheck) {
	m.checkMu.Lock()
	defer m.checkMu.Unlock()
	if m.folderGen.Load() != gen {
		return
	}
	if m.checkMap == nil {
		m.checkMap = map[string]ClusterCheck{}
	}
	m.checkMap[c.Context] = c
}

// Checks returns the last check of every context that has one.
func (m *Manager) Checks() map[string]ClusterCheck {
	m.checkMu.Lock()
	defer m.checkMu.Unlock()
	out := make(map[string]ClusterCheck, len(m.checkMap))
	for k, v := range m.checkMap {
		out[k] = v
	}
	return out
}

// CheckClusters connects to each context in the background, four at a time
// (the SSM tunnel, the AWS token and the API server answering), and keeps
// the connection open, so picking a cluster later is instant. It is
// read-only. Contexts that are already being connected are skipped.
func (m *Manager) CheckClusters(contexts []string) {
	gen := m.folderGen.Load()
	if m.FolderOnly() {
		// Only the folder's clusters exist now; AWS setup asks to check
		// its saved ones, which are left out.
		list, _, _ := kube.Contexts(m.KubeOptions())
		known := map[string]bool{}
		for _, c := range list {
			known[c.Name] = true
		}
		kept := contexts[:0:0]
		for _, c := range contexts {
			if known[c] {
				kept = append(kept, c)
			}
		}
		contexts = kept
	}
	servers := map[string]string{}
	if list, _, err := kube.Contexts(m.KubeOptions()); err == nil {
		for _, c := range list {
			servers[c.Name] = c.Server
		}
	}
	var todo []string
	for _, c := range contexts {
		if cur, ok := m.Checks()[c]; ok && cur.State == "checking" {
			continue
		}
		m.setCheck(gen, ClusterCheck{Context: c, State: "checking"})
		todo = append(todo, c)
	}
	if len(todo) == 0 {
		return
	}
	go func() {
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for _, name := range todo {
			wg.Add(1)
			sem <- struct{}{}
			go func(name string) {
				defer wg.Done()
				defer func() { <-sem }()
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				start := time.Now()
				err := m.warmOne(ctx, name)
				res := ClusterCheck{Context: name, State: "ok", CheckedAt: time.Now().UTC(), TookMS: time.Since(start).Milliseconds()}
				if err != nil {
					res.State, res.Message = "failed", m.explainFor(name, err).Error()
					res.Reason = failureReason(servers[name], err)
				}
				m.setCheck(gen, res)
			}(name)
		}
		wg.Wait()
	}()
}

// explainConnect adds a next step to the usual Kubernetes-side failures.
func explainConnect(err error) string {
	msg := err.Error()
	switch {
	case contains(msg, "Unauthorized", "You must be logged in"):
		return "The API server did not accept your role. Ask the cluster owner to add an EKS access entry for it. (" + msg + ")"
	case contains(msg, "Forbidden"):
		return "Your role signed in but may not read this cluster. Ask the cluster owner for read access. (" + msg + ")"
	case contains(msg, "expired", "Token has expired", "SSO session"):
		return "Your AWS sign-in has expired. Sign in again above."
	}
	return msg
}

// failureReason sorts a failed connection to a cluster whose API server is
// server, from the error itself (not the explained message):
//
//   - port_shared: the server is on this machine and something answers
//     there, but with another cluster's certificate: the local port belongs
//     to another cluster's tunnel (Wayfinder reuses port 16443), so this
//     cluster's own tunnel is closed;
//   - tunnel_closed: the server is on this machine (a local tunnel, such as
//     Wayfinder's SSM tunnel) and nothing answers there;
//   - no_tool: the sign-in command (aws, az, kubelogin…) is not installed;
//   - signin_expired: the sign-in command failed or said the sign-in ended;
//   - denied: the API server answered but refused these credentials;
//   - unreachable: the API server did not answer;
//   - error: anything else.
func failureReason(server string, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case kube.IsLoopback(server) && otherCertificate(msg):
		return "port_shared"
	case contains(msg, "executable file not found", "not found in %PATH%", "no such file or directory") && contains(msg, "exec", "getting credentials"):
		return "no_tool"
	case contains(msg, "getting credentials", "exec plugin", "exec: ", "Token has expired", "token has expired", "SSO session", "expired"):
		return "signin_expired"
	case kube.IsLoopback(server) && contains(msg, "refused", "connectex", "EOF", "reset by peer", "no answer", "i/o timeout", "deadline exceeded"):
		return "tunnel_closed"
	case contains(msg, "Unauthorized", "You must be logged in", "Forbidden"):
		return "denied"
	case contains(msg, "no answer", "i/o timeout", "timeout", "no such host", "connection refused", "unreachable", "dial tcp", "deadline exceeded", "EOF", "connectex"):
		return "unreachable"
	}
	return "error"
}

// otherCertificate reports whether a TLS error says the server's certificate
// is for other names than the one asked for ("x509: certificate is valid for
// A, B, not C").
func otherCertificate(msg string) bool {
	return contains(msg, "certificate is valid for", "certificate is not valid for any names")
}

func contains(s string, subs ...string) bool {
	for _, x := range subs {
		for i := 0; i+len(x) <= len(s); i++ {
			if s[i:i+len(x)] == x {
				return true
			}
		}
	}
	return false
}

// warmOne makes sure the context has a live, pinned connection: an existing
// one is pinged, otherwise its tunnel and client are opened. The connection
// stays open (the keep-alive loop looks after it) until Close.
func (m *Manager) warmOne(ctx context.Context, name string) error {
	gen := m.folderGen.Load()
	m.mu.RLock()
	existing := m.conns[name]
	m.mu.RUnlock()
	if existing != nil && (existing.tunnel == nil || tunnelAlive(existing.tunnel)) {
		m.mu.Lock()
		existing.pinned = true
		m.mu.Unlock()
		if c, err := kube.New(withContext(m.KubeOptions(), name)); err == nil {
			// A fresh client proves the credentials still work; the open
			// connection is kept.
			if err := probe(ctx, c); err != nil {
				return err
			}
		}
		return nil
	}
	if existing != nil {
		m.drop(existing)
	}
	var cluster *onboard.Cluster
	var tunnel *onboard.Tunnel
	if st, err := m.awsState(); err == nil {
		if c := st.ClusterByContext(name); c != nil {
			cc := *c
			cluster = &cc
			if c.Access == onboard.AccessSSM {
				t, err := onboard.StartTunnelAuto(ctx, m.paths, cc)
				if err != nil {
					return err
				}
				tunnel = t
				if t.Bastion != "" && t.Bastion != cc.Bastion {
					m.rememberBastion(cc.ID, t.Bastion)
					cluster.Bastion = t.Bastion
				}
			}
		}
	}
	opts := withContext(m.KubeOptions(), name)
	c, err := kube.New(opts)
	if err == nil {
		err = probe(ctx, c)
	}
	if err == nil && m.folderGen.Load() != gen {
		err = errFolderChanged
	}
	if err != nil {
		tunnel.Stop()
		return err
	}
	cn := &conn{name: c.ContextName, insp: c.Inspector(), tunnel: tunnel, cluster: cluster,
		clientset: c.Clientset, pinned: true, lastUsed: time.Now(), id: clusterID(opts, name), gen: gen}
	m.mu.Lock()
	if dup := m.conns[name]; dup != nil { // opened meanwhile by Use
		m.mu.Unlock()
		tunnel.Stop()
		m.mu.Lock()
		dup.pinned = true
		m.mu.Unlock()
		return nil
	}
	m.conns[cn.name] = cn
	if name != cn.name {
		m.conns[name] = cn
	}
	m.mu.Unlock()
	m.queueInformers()
	m.keepAliveOnce.Do(func() { go m.keepAlive() })
	return nil
}

func withContext(o kube.Options, name string) kube.Options {
	o.Context = name
	return o
}

// keepAlive looks after every open connection that runs through an SSM
// tunnel. Every few seconds it checks the tunnel still accepts connections;
// a dead one is closed together with its informers (which would otherwise
// retry against a refused port and flood the log) and reopened, backing off
// while AWS refuses. It also pings live connections every few minutes: SSM
// ends a tunnel that sits idle for 20 minutes.
func (m *Manager) keepAlive() {
	for range time.Tick(15 * time.Second) {
		m.mu.RLock()
		var all []*conn
		seen := map[*conn]bool{}
		for _, c := range m.conns {
			if (c.pinned || c == m.active) && !seen[c] {
				seen[c] = true
				all = append(all, c)
			}
		}
		m.mu.RUnlock()
		for _, c := range all {
			m.upkeep(c)
		}
	}
}

func (m *Manager) upkeep(c *conn) {
	m.mu.RLock()
	t, cluster := c.tunnel, c.cluster
	m.mu.RUnlock()
	if t == nil || cluster == nil {
		if c.clientset != nil && time.Since(c.lastPing) > 4*time.Minute {
			c.lastPing = time.Now()
			_, _ = c.clientset.Discovery().ServerVersion()
		}
		return
	}
	if tunnelAlive(t) && onboard.PortOpen(t.Port) {
		c.failures = 0
		if c.clientset != nil && time.Since(c.lastPing) > 4*time.Minute {
			c.lastPing = time.Now()
			_, _ = c.clientset.Discovery().ServerVersion()
		}
		return
	}
	// Dead: stop the informers first, so they stop retrying.
	m.mu.Lock()
	stop := c.stop
	c.stop = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
	if time.Now().Before(c.nextTry) {
		return
	}
	m.log.Info("SSM tunnel is down; reopening", "context", c.name)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	t.Stop()
	nt, err := onboard.StartTunnelAuto(ctx, m.paths, *cluster)
	if err != nil {
		c.failures++
		back := 15 * time.Second << min(c.failures, 5)
		if back > 5*time.Minute {
			back = 5 * time.Minute
		}
		c.nextTry = time.Now().Add(back)
		m.log.Warn("could not reopen the SSM tunnel", "context", c.name, "err", err, "retry_in", back.String())
		m.setCheck(c.gen, ClusterCheck{Context: c.name, State: "failed", Message: err.Error(), Reason: "tunnel_closed", CheckedAt: time.Now().UTC()})
		return
	}
	c.failures = 0
	m.mu.Lock()
	c.tunnel = nt
	m.mu.Unlock()
	m.setCheck(c.gen, ClusterCheck{Context: c.name, State: "ok", CheckedAt: time.Now().UTC()})
	m.startInformers(c)
}

// explainFor adds to a failure what to try next. A cluster set to Direct
// that cannot be reached over the network is told to use the SSM tunnel.
func (m *Manager) explainFor(name string, err error) error {
	if err == nil {
		return nil
	}
	if h := m.folderHint(name, err); h != "" {
		return errors.New(h)
	}
	st, serr := m.awsState()
	if serr == nil {
		if c := st.ClusterByContext(name); c != nil && c.Access == onboard.AccessDirect &&
			contains(err.Error(), "no answer", "i/o timeout", "timeout", "no such host", "connection refused", "unreachable", "dial tcp", "deadline exceeded", "EOF") {
			return fmt.Errorf("%s cannot be reached directly from this machine. Its API endpoint may be private. Open Configure on this cluster and choose \"SSM tunnel\" with a bastion host, then Save. (%v)", c.Name, err)
		}
	}
	return errors.New(explainConnect(err))
}

// queueInformers starts the WATCH-fed caches of the saved clusters one at a
// time, after the cluster in use has loaded its own. Loading every cluster's
// pods, events and the rest at once over several SSM tunnels starves them
// all: list responses time out half-read and nothing finishes. Waiting a
// turn finishes each, and switching to a saved cluster is then instant.
func (m *Manager) queueInformers() {
	if !m.Informers || !m.informersBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer m.informersBusy.Store(false)
		for round := 0; round < 3; round++ {
			m.mu.RLock()
			var todo []*conn
			seen := map[*conn]bool{}
			for _, c := range m.conns {
				if c.pinned && c.stop == nil && !seen[c] {
					seen[c] = true
					todo = append(todo, c)
				}
			}
			active := m.active
			m.mu.RUnlock()
			if len(todo) == 0 {
				return
			}
			if active != nil {
				waitSynced(active, 2*time.Minute)
			}
			for _, c := range todo {
				m.startInformers(c)
				waitSynced(c, 2*time.Minute)
			}
		}
	}()
}

// waitSynced waits until the connection's caches have loaded, up to max.
func waitSynced(c *conn, max time.Duration) {
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if c.insp.CacheSynced() || c.clientset == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// folderHint says what to do when a cluster from the kubeconfig folder
// cannot be reached, or "" for other contexts and other failures.
func (m *Manager) folderHint(name string, err error) string {
	if err == nil || name == "" {
		return ""
	}
	list, _, lerr := kube.Contexts(m.KubeOptions())
	if lerr != nil {
		return ""
	}
	var ctx *kube.Context
	for i := range list {
		if list[i].Name == name && list[i].File != "" {
			ctx = &list[i]
			break
		}
	}
	if ctx == nil {
		return ""
	}
	return explainFolder(*ctx, err)
}

// explainFolder words a connection failure for a context from a kubeconfig
// folder file, or returns "" when it has nothing to add.
func explainFolder(c kube.Context, err error) string {
	msg := err.Error()
	switch {
	case kube.IsLoopback(c.Server) && otherCertificate(msg):
		addr := c.Server
		if u, perr := url.Parse(c.Server); perr == nil && u.Host != "" {
			addr = u.Host
		}
		return fmt.Sprintf("Port %s on this machine is shared: %s (from %s) points at it, but another cluster's tunnel holds it now, so the answer came with that cluster's certificate. "+
			"Wayfinder gives each new tunnel port 16443 when it is free and keeps that port in the cluster's file after the tunnel closes, so several files can point at the same port. "+
			"This cluster's own tunnel is closed: choose Open tunnel and Wayfinder gives it a free port. (%v)",
			addr, c.Name, c.File, err)
	case kube.IsLoopback(c.Server) && contains(msg, "refused", "connectex", "EOF", "reset by peer", "no answer", "i/o timeout"):
		addr := c.Server
		if u, perr := url.Parse(c.Server); perr == nil && u.Host != "" {
			addr = u.Host
		}
		return fmt.Sprintf("%s (from %s) points at %s on this machine, which is a local tunnel, and nothing is answering there now. "+
			"If this cluster comes from Wayfinder, choose Open tunnel on K-Vista's Kubeconfig folder page, or open it in Wayfinder (node wayfinder.cjs kube <account> <cluster>), and keep that window open while you use K-Vista, then try again. (%v)",
			c.Name, c.File, addr, err)
	case contains(msg, "getting credentials", "exec plugin", "executable file not found", "exec: "):
		return fmt.Sprintf("%s (from %s) signs in by running a command such as aws eks get-token, and that failed. "+
			"Sign in to that cloud again (for example aws sso login, az login, or through Wayfinder), then try again. (%v)", c.Name, c.File, err)
	case contains(msg, "expired", "Token has expired", "SSO session"):
		return fmt.Sprintf("The cloud sign-in that %s (from %s) uses has expired. Sign in again (for example aws sso login, az login, or through Wayfinder), then try again. (%v)", c.Name, c.File, err)
	}
	return ""
}
