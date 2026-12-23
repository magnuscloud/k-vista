package connect

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/magnuscloud/k-vista/internal/finops"
	"github.com/magnuscloud/k-vista/internal/onboard"
)

// FinOps results are heavy (every pod and node, a day of Prometheus data)
// and three pages ask for them, so they are kept like the assessment is.
const (
	finopsRefreshAfter = 2 * time.Minute
	finopsMaxAge       = 15 * time.Minute
)

type finopsState struct {
	once   sync.Once
	cfg    *finops.Config
	prices *finops.PriceBook
}

func (m *Manager) finopsInit() {
	m.fo.once.Do(func() {
		m.fo.cfg = finops.ConfigIn(m.paths.Home)
		m.fo.prices = finops.DefaultPriceBook()
	})
}

// FinOps estimates the current cluster's cost and finds savings (read-only),
// through the cache. The key includes the settings, so changing them takes
// effect at once.
func (m *Manager) FinOps(ctx context.Context) (*finops.Report, error) {
	in, key, err := m.currentKeyed()
	if err != nil {
		return nil, err
	}
	m.finopsInit()
	set := m.fo.cfg.Get(in.ContextName())
	sb, _ := json.Marshal(set)
	return m.finopsC.get(ctx, key+"|"+string(sb), finopsRefreshAfter, finopsMaxAge,
		func(ctx context.Context) (*finops.Report, error) {
			o := finops.Options{Settings: set, Prices: m.fo.prices}
			// Live AWS prices use the AWS sign-in K-Vista already has for this
			// cluster; without one the built-in table is used.
			if api, err := onboard.PriceAPIForContext(m.paths, in.ContextName()); err == nil {
				o.AWS = api
			} else {
				o.AWSNote = "Live AWS prices need a cluster added with Connect AWS (" + err.Error() + ")."
			}
			return finops.Run(ctx, in, o)
		})
}

// FinOpsSettings returns the current cluster's pricing settings.
func (m *Manager) FinOpsSettings() (string, finops.Settings) {
	in, err := m.Current()
	if err != nil {
		return "", finops.Settings{}
	}
	m.finopsInit()
	return in.ContextName(), m.fo.cfg.Get(in.ContextName())
}

// SetFinOpsSettings saves the current cluster's pricing settings.
func (m *Manager) SetFinOpsSettings(s finops.Settings) error {
	in, err := m.Current()
	if err != nil {
		return err
	}
	m.finopsInit()
	return m.fo.cfg.Set(in.ContextName(), s)
}
