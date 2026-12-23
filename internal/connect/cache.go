package connect

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/magnuscloud/k-vista/internal/assess"
	"github.com/magnuscloud/k-vista/internal/rca"
)

// The assessment lists about twenty kinds of object across the whole cluster
// (pods, services, RBAC, events, ...). Over an SSM tunnel that takes many
// seconds, and three pages ask for it, so it is kept: a recent result is
// returned at once and, when it is getting old, refreshed in the background.
const (
	assessRefreshAfter = 90 * time.Second // older results are refreshed behind the reply
	assessMaxAge       = 10 * time.Minute // older than this, wait for a fresh run
)

// swr is a keyed cache that answers from a recent result and refreshes an
// ageing one behind the reply. Concurrent calls for a key share one run, and
// a run is not tied to the request that started it, so a page change does not
// throw the work away.
type swr[T any] struct {
	mu       sync.Mutex
	entries  map[string]*swrEntry[T]
	inflight map[string]chan struct{}
}

// clear forgets every kept result. A run still in progress finishes under its
// own key.
func (c *swr[T]) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries != nil {
		c.entries = map[string]*swrEntry[T]{}
	}
}

type swrEntry[T any] struct {
	val        T
	at         time.Time
	refreshing bool
}

func (c *swr[T]) get(ctx context.Context, key string, refreshAfter, maxAge time.Duration, run func(context.Context) (T, error)) (T, error) {
	var zero T
	if Forced(ctx) {
		// A Refresh click: run now, replacing what is kept.
		v, err := run(context.WithoutCancel(ctx))
		if err == nil {
			c.mu.Lock()
			if c.entries == nil {
				c.entries, c.inflight = map[string]*swrEntry[T]{}, map[string]chan struct{}{}
			}
			c.entries[key] = &swrEntry[T]{val: v, at: time.Now()}
			c.mu.Unlock()
		}
		return v, err
	}
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries, c.inflight = map[string]*swrEntry[T]{}, map[string]chan struct{}{}
		}
		if e := c.entries[key]; e != nil && time.Since(e.at) < maxAge {
			if time.Since(e.at) > refreshAfter && !e.refreshing {
				e.refreshing = true
				go func() {
					bg, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
					defer cancel()
					v, err := run(bg)
					c.mu.Lock()
					defer c.mu.Unlock()
					if err == nil {
						c.entries[key] = &swrEntry[T]{val: v, at: time.Now()}
					} else {
						e.refreshing = false
					}
				}()
			}
			v := e.val
			c.mu.Unlock()
			return v, nil
		}
		if wait, busy := c.inflight[key]; busy {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return zero, ctx.Err()
			}
		}
		done := make(chan struct{})
		c.inflight[key] = done
		c.mu.Unlock()

		type result struct {
			v   T
			err error
		}
		ch := make(chan result, 1)
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			v, err := run(bg)
			c.mu.Lock()
			if err == nil {
				c.entries[key] = &swrEntry[T]{val: v, at: time.Now()}
			}
			delete(c.inflight, key)
			c.mu.Unlock()
			close(done)
			ch <- result{v, err}
		}()
		select {
		case r := <-ch:
			return r.v, r.err
		case <-ctx.Done():
			return zero, ctx.Err()
		}
	}
}

func assessKey(cluster string, o assess.Options) string {
	return fmt.Sprintf("%s|%s|%t", cluster, o.Area, o.IncludeSystem)
}

// Assess runs the networking, security and configuration assessment on the
// current cluster (read-only), through the cache.
func (m *Manager) Assess(ctx context.Context, o assess.Options) (*assess.Report, error) {
	in, key, err := m.currentKeyed()
	if err != nil {
		return nil, err
	}
	return m.assessC.get(ctx, assessKey(key, o), assessRefreshAfter, assessMaxAge,
		func(ctx context.Context) (*assess.Report, error) { return assess.Run(ctx, in, o) })
}

// Root-cause results change as pods do, so they are refreshed sooner.
const (
	rcaRefreshAfter = 20 * time.Second
	rcaMaxAge       = 5 * time.Minute
)

// Diagnose finds the root cause for one workload, through the cache: the
// page asks for it several times in a few seconds, and each run reads the
// workload's pods, events and logs.
func (m *Manager) Diagnose(ctx context.Context, t rca.Target) (*rca.Report, error) {
	in, key, err := m.currentKeyed()
	if err != nil {
		return nil, err
	}
	return m.rcaC.get(ctx, key+"|"+t.String(), rcaRefreshAfter, rcaMaxAge,
		func(ctx context.Context) (*rca.Report, error) { return rca.Engine{Inspector: in}.Diagnose(ctx, t) })
}

// prewarmAssess computes the assessment of the cluster that just became
// active, so the first visit to Networking or Security finds it ready.
func (m *Manager) prewarmAssess() {
	go func() {
		// Let the cluster's own caches load first: the two compete for the
		// same tunnel.
		if in, err := m.Current(); err == nil {
			for i := 0; i < 120 && !in.CacheSynced() && m.Informers; i++ {
				time.Sleep(500 * time.Millisecond)
			}
		}
		if in, err := m.Current(); err == nil {
			// The resource explorer's catalog of API types, so its page opens ready.
			if ex := in.Explorer(); ex != nil {
				bg, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				_, _ = ex.Types(bg)
				cancel()
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, _ = m.Assess(ctx, assess.Options{})
	}()
}

type forcedKey struct{}

// WithForce marks a request that wants fresh data, not a kept result.
func WithForce(ctx context.Context) context.Context { return context.WithValue(ctx, forcedKey{}, true) }

// Forced reports whether ctx came from WithForce.
func Forced(ctx context.Context) bool { v, _ := ctx.Value(forcedKey{}).(bool); return v }
