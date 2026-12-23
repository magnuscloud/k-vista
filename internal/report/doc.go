// Package report renders health and root-cause reports as Markdown and
// PDF. Both formats are built from one document model, so they always say
// the same thing.
package report

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/magnuscloud/k-vista/internal/assess"
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/rca"
	"github.com/magnuscloud/k-vista/internal/redact"
)

// Block is one element of a document.
type Block struct {
	Kind   string // heading, para, bullet, code, table, quote
	Level  int    // heading level (1-4); bullet indent
	Text   string
	Lines  []string   // code
	Header []string   // table
	Rows   [][]string // table
	Tone   string     // critical, warning, healthy, unknown: for PDF colour
}

// Doc is an ordered list of blocks.
type Doc struct {
	Title  string
	Blocks []Block
}

func (d *Doc) h(level int, text string) {
	d.Blocks = append(d.Blocks, Block{Kind: "heading", Level: level, Text: text})
}
func (d *Doc) p(text string) { d.Blocks = append(d.Blocks, Block{Kind: "para", Text: text}) }
func (d *Doc) quote(text, tone string) {
	d.Blocks = append(d.Blocks, Block{Kind: "quote", Text: text, Tone: tone})
}
func (d *Doc) li(level int, text string) {
	d.Blocks = append(d.Blocks, Block{Kind: "bullet", Level: level, Text: text})
}
func (d *Doc) code(lines ...string) { d.Blocks = append(d.Blocks, Block{Kind: "code", Lines: lines}) }
func (d *Doc) table(header []string, rows [][]string) {
	if len(rows) > 0 {
		d.Blocks = append(d.Blocks, Block{Kind: "table", Header: header, Rows: rows})
	}
}

const readOnlyNote = "K-Vista is read-only: these fixes are suggestions and were not applied."

// HealthDoc builds the cluster report: the health summary, its findings,
// the root-cause analysis of each failing workload and, when a is not nil,
// the networking, security and configuration assessment.
func HealthDoc(h *inspect.ClusterHealth, rcas []*rca.Report, a *assess.Report) *Doc {
	d := &Doc{Title: "K-Vista health report"}
	d.h(1, "K-Vista health report: "+dash(h.Context))
	d.p(fmt.Sprintf("Generated %s · cluster %s · Kubernetes %s", stamp(h.GeneratedAt), dash(h.Server), dash(h.Version)))
	d.quote(fmt.Sprintf("Overall status: %s, %d findings, %d diagnosed below.", h.Status, len(h.Findings), len(rcas)), tone(h.Status))

	d.h(2, "Summary")
	rows := [][]string{
		{"Nodes", fmt.Sprintf("%d total, %d ready, %d not ready, %d under pressure, %d cordoned", h.Nodes.Total, h.Nodes.Ready, h.Nodes.NotReady, h.Nodes.Pressure, h.Nodes.Cordoned)},
		{"Pods", fmt.Sprintf("%d total, %d running, %d pending, %d failed, %d unhealthy, %d restarts", h.Pods.Total, h.Pods.Running, h.Pods.Pending, h.Pods.Failed, h.Pods.Unhealthy, h.Pods.Restarts)},
		{"Deployments", fmt.Sprintf("%d total, %d available, %d degraded, %d unavailable", h.Deployments.Total, h.Deployments.Available, h.Deployments.Degraded, h.Deployments.Unavailable)},
		{"Jobs", fmt.Sprintf("%d total, %d active, %d succeeded, %d failed; %d CronJobs", h.Jobs.Total, h.Jobs.Active, h.Jobs.Succeeded, h.Jobs.Failed, h.Jobs.CronJobs)},
		{"Volume claims", fmt.Sprintf("%d total, %d bound, %d pending, %d lost", h.Volumes.Total, h.Volumes.Bound, h.Volumes.Pending, h.Volumes.Lost)},
		{"Warning events", fmt.Sprint(h.WarningEvents)},
	}
	if len(h.Unreadable) > 0 {
		rows = append(rows, []string{"Not readable", strings.Join(h.Unreadable, ", ")})
	}
	d.table([]string{"Area", "State"}, rows)

	d.h(2, "Findings")
	if len(h.Findings) == 0 {
		d.p("No problems detected.")
	}
	var fr [][]string
	for _, f := range h.Findings {
		fr = append(fr, []string{string(f.Severity), f.Kind + " " + f.Name, redact.Text(f.Message)})
	}
	d.table([]string{"Severity", "Resource", "Finding"}, fr)

	if len(rcas) > 0 {
		d.h(2, "Root-cause analysis")
		var sr [][]string
		for _, r := range rcas {
			conf := "-"
			if len(r.Causes) > 0 {
				conf = string(r.Causes[0].Confidence)
			}
			sr = append(sr, []string{r.Target.Kind + " " + r.Target.Namespace + "/" + r.Target.Name, verdict(r), conf})
		}
		d.table([]string{"Workload", "Probable cause", "Confidence"}, sr)
		for _, r := range rcas {
			rcaBlocks(d, r, 3, false)
		}
	}
	if a != nil {
		d.h(2, "Assessment")
		assessBlocks(d, a, 3, false)
	}
	footer(d)
	return d
}

// RCADoc builds the report for one diagnosis.
func RCADoc(r *rca.Report) *Doc {
	d := &Doc{Title: "K-Vista root-cause analysis"}
	rcaBlocks(d, r, 1, true)
	footer(d)
	return d
}

func footer(d *Doc) {
	d.p("K-Vista reads the cluster only (GET/LIST). Secret values are never read; only the names of a Secret's keys appear in this report. The causes come from deterministic rules matched against the evidence shown; no AI model was used.")
}

func verdict(r *rca.Report) string {
	switch r.Verdict {
	case rca.VerdictHealthy:
		return "Healthy"
	case rca.VerdictUnknown:
		return "Unknown: no rule matched"
	}
	return r.Causes[0].Title
}

func rcaBlocks(d *Doc, r *rca.Report, level int, full bool) {
	t := r.Target
	d.h(level, fmt.Sprintf("%s %s/%s", t.Kind, t.Namespace, t.Name))
	meta := "Generated " + stamp(r.GeneratedAt)
	if r.Context != "" {
		meta += " · context " + r.Context
	}
	d.p(meta + " · status " + string(r.Status))
	d.quote(r.Summary, tone(r.Status))
	if len(r.Symptoms) > 0 {
		d.h(level+1, "Symptoms")
		for _, s := range r.Symptoms {
			d.li(0, s)
		}
	}
	if len(r.Causes) > 0 {
		d.h(level+1, "Probable causes")
		for i, c := range r.Causes {
			d.h(level+2, fmt.Sprintf("%d. %s", i+1, c.Title))
			d.p(fmt.Sprintf("Confidence: %s · Category: %s · Rule: %s", c.Confidence, c.Category, c.ID))
			d.p(c.Explanation)
			if len(c.Citations) > 0 {
				d.p("Evidence:")
				for _, cit := range c.Citations {
					d.li(0, fmt.Sprintf("[%s] %s: %s", cit.Source, cit.Ref, cit.Text))
				}
			}
			if len(c.Fixes) > 0 {
				d.p("Suggested fixes (" + readOnlyNote + "):")
				for _, f := range c.Fixes {
					line := f.Title
					if f.Detail != "" {
						line += ". " + f.Detail
					}
					d.li(0, line)
					if f.Command != "" {
						d.code(f.Command)
					}
				}
			}
		}
	}
	ev := r.Evidence
	d.h(level+1, "Evidence collected")
	if ro := ev.Rollout; ro != nil {
		d.h(level+2, "Rollout history")
		var rows [][]string
		for _, rev := range ro.History {
			cur := ""
			if rev.Name == ro.Current.Name {
				cur = " (current)"
			}
			rows = append(rows, []string{fmt.Sprint(rev.Number) + cur, rev.Name, stamp(rev.CreatedAt), strings.Join(rev.Images, ", "), fmt.Sprintf("%d/%d", rev.Ready, rev.Replicas)})
		}
		d.table([]string{"Revision", "Name", "Created", "Images", "Ready"}, rows)
		if ro.Previous != nil {
			if len(ro.Changes) == 0 {
				d.p(fmt.Sprintf("Revision %d → %d: no pod template changes found.", ro.Previous.Number, ro.Current.Number))
			} else {
				d.p(fmt.Sprintf("What changed from revision %d to %d:", ro.Previous.Number, ro.Current.Number))
				var cr [][]string
				for _, c := range ro.Changes {
					what := c.Field
					if c.Key != "" {
						what += " " + c.Key
					}
					cr = append(cr, []string{what, c.Container, dash(c.From), dash(c.To)})
				}
				d.table([]string{"Field", "Container", "From", "To"}, cr)
			}
		}
	}
	if len(ev.Pods) > 0 {
		d.h(level+2, "Pods")
		var rows [][]string
		for _, pe := range ev.Pods {
			p := pe.Pod
			rows = append(rows, []string{p.Name, string(p.Status), dash(p.Reason), fmt.Sprint(p.Restarts), dash(p.Node), dash(p.Message)})
		}
		d.table([]string{"Pod", "Status", "Reason", "Restarts", "Node", "Detail"}, rows)
		for _, pe := range ev.Pods {
			for _, l := range pe.Logs {
				run := "current run"
				if l.Previous {
					run = "previous run"
				}
				title := fmt.Sprintf("Log: %s / %s (%s)", pe.Pod.Name, l.Container, run)
				switch {
				case l.Error != "":
					d.p(title + ": not available (" + l.Error + ")")
				case len(l.ErrorLines) > 0:
					d.p(fmt.Sprintf("%s: %d error lines of %d read", title, len(l.ErrorLines), l.Lines))
					var lines []string
					for _, e := range l.ErrorLines {
						s := fmt.Sprintf("%4d  %s", e.N, e.Text)
						if e.Repeat > 0 {
							s += fmt.Sprintf("  (×%d more)", e.Repeat)
						}
						lines = append(lines, s)
					}
					d.code(lines...)
				case full && len(l.Tail) > 0:
					d.p(title + ": no error lines; last lines:")
					d.code(l.Tail...)
				case l.Lines == 0:
					d.p(title + ": empty")
				}
			}
		}
	}
	if len(ev.Events) > 0 {
		d.h(level+2, "Events")
		var rows [][]string
		limit := 12
		if full {
			limit = 40
		}
		for i, e := range ev.Events {
			if i == limit {
				break
			}
			rows = append(rows, []string{e.Type, e.Reason, e.Object, fmt.Sprint(e.Count), e.Message})
		}
		d.table([]string{"Type", "Reason", "Object", "Count", "Message"}, rows)
	}
	rel := ev.Related
	if len(rel.Services)+len(rel.ConfigMaps)+len(rel.Secrets)+len(rel.Claims)+len(rel.Nodes)+len(rel.Hosts) > 0 {
		d.h(level+2, "Related objects")
		var rows [][]string
		for _, s := range rel.Services {
			rows = append(rows, []string{"Service", s.Namespace + "/" + s.Name, fmt.Sprintf("ports %s; %d ready, %d not ready endpoints", dash(s.Ports), s.Ready, s.NotReady)})
		}
		for _, h := range rel.Hosts {
			state := "external endpoint"
			if h.InCluster {
				state = "no such Service"
				if h.Exists {
					state = fmt.Sprintf("Service %s, %d ready endpoints", h.Service, h.Ready)
				}
			}
			name := h.Host
			if h.Port != "" {
				name += ":" + h.Port
			}
			rows = append(rows, []string{"Host in logs", name, state})
		}
		for _, c := range rel.ConfigMaps {
			state := "missing"
			if c.Exists {
				state = "keys: " + dash(strings.Join(c.Keys, ", "))
				if !c.UpdatedAt.IsZero() {
					state += "; updated " + stamp(c.UpdatedAt)
				}
			}
			if len(c.Missing) > 0 {
				state += "; missing keys: " + strings.Join(c.Missing, ", ")
			}
			rows = append(rows, []string{"ConfigMap", c.Name, state})
		}
		for _, s := range rel.Secrets {
			state := "missing"
			switch {
			case s.Exists && s.Readable:
				state = "key names: " + dash(strings.Join(s.Keys, ", ")) + " (values not read)"
			case s.Exists:
				state = "exists (keys not readable with these credentials)"
			}
			if len(s.Missing) > 0 {
				state += "; missing keys: " + strings.Join(s.Missing, ", ")
			}
			rows = append(rows, []string{"Secret", s.Name, state})
		}
		for _, c := range rel.Claims {
			rows = append(rows, []string{"Volume claim", c.Name, c.Phase + storage(c.StorageClass)})
		}
		for _, n := range rel.Nodes {
			state := "Ready"
			if !n.Ready {
				state = "NotReady"
			}
			if len(n.Conditions) > 0 {
				state += ", " + strings.Join(n.Conditions, ", ")
			}
			rows = append(rows, []string{"Node", n.Name, state})
		}
		d.table([]string{"Kind", "Name", "State"}, rows)
	}
	if full && len(r.Checked) > 0 {
		d.h(level+1, "What K-Vista checked")
		for _, c := range r.Checked {
			d.li(0, c)
		}
	}
	if len(r.Notes) > 0 {
		d.h(level+1, "Notes")
		notes := append([]string{}, r.Notes...)
		sort.Strings(notes)
		for _, n := range notes {
			d.li(0, n)
		}
	}
}

func storage(sc string) string {
	if sc == "" {
		return ""
	}
	return " (" + sc + ")"
}

func tone(s inspect.Status) string { return strings.ToLower(string(s)) }

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
