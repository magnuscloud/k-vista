package connect

import (
	"context"
	"errors"
	"time"

	"github.com/magnuscloud/k-vista/internal/fleet"
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/kube"
	"github.com/magnuscloud/k-vista/internal/onboard"
)

// fleetStale is how old the active cluster's summary may get before a
// plain (non-scan) request refreshes it.
const fleetStale = time.Minute

// Fleet summarises every context. With scan, every cluster is read in the
// background (warm ones through their open connection, others through a
// short-lived one, SSM tunnel included); the call returns at once with
// Scanning set, and later calls return the results.
func (m *Manager) Fleet(ctx context.Context, scan bool) (*fleet.Overview, error) {
	gen := m.folderGen.Load()
	list, err := m.Contexts()
	if err != nil {
		return nil, err
	}
	clusters := make([]fleet.Cluster, len(list))
	m.fleetMu.Lock()
	if m.fleetCache == nil {
		m.fleetCache = map[string]fleet.Cluster{}
	}
	activeIdx := -1
	for i, c := range list {
		cl := m.fleetCache[c.Name]
		cl.Context, cl.Source, cl.File, cl.Access, cl.Account, cl.Region = c.Name, c.Source, c.File, c.Access, c.Account, c.Region
		cl.Server, cl.Active, cl.Switchable = c.Server, c.Active, true
		clusters[i] = cl
		if c.Active {
			activeIdx = i
		}
	}
	started := false
	if scan && !m.fleetScanning {
		m.fleetScanning, started = true, true
	}
	scanning := m.fleetScanning
	m.fleetMu.Unlock()

	if started {
		go m.scanFleet(gen, list)
	} else if !scanning && activeIdx >= 0 {
		// Keep the cluster in use current without a full scan, in the
		// background: the page gets what is known at once.
		c := clusters[activeIdx]
		if (!c.Scanned || c.ScannedAt == nil || time.Since(*c.ScannedAt) > fleetStale) && m.activeScan.CompareAndSwap(false, true) {
			go func() {
				defer m.activeScan.Store(false)
				bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				fleet.Scan(bg, &c, func(context.Context) (*inspect.Inspector, func(), error) {
					in, err := m.Current()
					if err == nil && in.ContextName() != c.Context {
						err = errors.New("another cluster was chosen while this one was being read")
					}
					return in, nil, err
				})
				m.store(gen, c)
			}()
		}
	}
	o := fleet.Summarise(clusters)
	o.Scanning = scanning
	return o, nil
}

// store keeps a scan result, unless the kubeconfig folder changed since
// generation gen: the name may mean another cluster now.
func (m *Manager) store(gen uint64, c fleet.Cluster) {
	c.Active = false
	m.fleetMu.Lock()
	defer m.fleetMu.Unlock()
	if m.folderGen.Load() != gen {
		return
	}
	if m.fleetCache == nil {
		m.fleetCache = map[string]fleet.Cluster{}
	}
	m.fleetCache[c.Context] = c
}

func (m *Manager) scanFleet(gen uint64, list []ContextInfo) {
	defer func() {
		m.fleetMu.Lock()
		m.fleetScanning = false
		m.fleetMu.Unlock()
	}()
	for _, c := range m.scanContexts(context.Background(), list) {
		m.store(gen, c)
	}
}

// ScanAll scans every context now and waits for the result (the CLI).
func (m *Manager) ScanAll(ctx context.Context) (*fleet.Overview, error) {
	list, err := m.Contexts()
	if err != nil {
		return nil, err
	}
	return fleet.Summarise(m.scanContexts(ctx, list)), nil
}

func (m *Manager) scanContexts(ctx context.Context, list []ContextInfo) []fleet.Cluster {
	clusters := make([]fleet.Cluster, len(list))
	opens := make([]fleet.Open, len(list))
	for i, c := range list {
		clusters[i] = fleet.Cluster{Context: c.Name, Source: c.Source, File: c.File, Access: c.Access, Account: c.Account, Region: c.Region, Server: c.Server, Switchable: true}
		name := c.Name
		opens[i] = func(ctx context.Context) (*inspect.Inspector, func(), error) { return m.openForScan(ctx, name) }
	}
	fleet.ScanAll(ctx, clusters, opens, 3, 90*time.Second)
	return clusters
}

// openForScan reads a cluster without switching to it: a warm connection
// is reused; otherwise a client (and SSM tunnel) is opened and closed
// after the scan.
func (m *Manager) openForScan(ctx context.Context, name string) (*inspect.Inspector, func(), error) {
	m.mu.RLock()
	warm := m.conns[name]
	m.mu.RUnlock()
	if warm != nil && (warm.tunnel == nil || tunnelAlive(warm.tunnel)) {
		return warm.insp, nil, nil
	}
	opts := m.KubeOptions()
	opts.Context = name
	var tunnel *onboard.Tunnel
	if st, err := m.awsState(); err == nil {
		if c := st.ClusterByContext(name); c != nil && c.Access == onboard.AccessSSM {
			t, err := onboard.StartTunnelAuto(ctx, m.paths, *c)
			if err != nil {
				return nil, nil, err
			}
			tunnel = t
		}
	}
	c, err := kube.New(opts)
	if err == nil {
		err = probe(ctx, c)
	}
	if err != nil {
		tunnel.Stop()
		if h := m.folderHint(name, err); h != "" {
			err = errors.New(h)
		}
		return nil, nil, err
	}
	return c.Inspector(), func() { tunnel.Stop() }, nil
}
