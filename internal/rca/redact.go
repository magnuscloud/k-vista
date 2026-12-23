package rca

import (
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/redact"
)

// redactReport hides credentials in every free text of a finished report:
// what the cluster's messages say, and what the rules quoted from them. It
// runs last so the rules match on the original messages. Slices that may be
// shared with a cache are copied before they are changed.
func redactReport(r *Report) {
	r.Symptoms = redactAll(r.Symptoms)
	r.Notes = redactAll(r.Notes)
	r.Summary = redact.Text(r.Summary)
	for i := range r.Causes {
		c := &r.Causes[i]
		c.Title, c.Explanation = redact.Text(c.Title), redact.Text(c.Explanation)
		for j := range c.Citations {
			c.Citations[j].Ref, c.Citations[j].Text = redact.Text(c.Citations[j].Ref), redact.Text(c.Citations[j].Text)
		}
		for j := range c.Fixes {
			f := &c.Fixes[j]
			f.Title, f.Detail, f.Command = redact.Text(f.Title), redact.Text(f.Detail), redact.Text(f.Command)
		}
	}
	e := &r.Evidence
	if e.Workload != nil {
		w := *e.Workload
		w.Conditions = redactAll(w.Conditions)
		e.Workload = &w
	}
	for i := range e.Pods {
		p := &e.Pods[i]
		p.Pod.Message = redact.Text(p.Pod.Message)
		p.Pod.Containers = append([]inspect.ContainerInfo(nil), p.Pod.Containers...)
		for j := range p.Pod.Containers {
			p.Pod.Containers[j].Message = redact.Text(p.Pod.Containers[j].Message)
		}
		for j := range p.Logs { // the lines were redacted as they were read
			p.Logs[j].Error = redact.Text(p.Logs[j].Error)
		}
	}
	e.Events = append([]inspect.EventInfo{}, e.Events...)
	for i := range e.Events {
		e.Events[i].Message = redact.Text(e.Events[i].Message)
	}
	if e.Rollout != nil {
		ro := *e.Rollout
		ro.Current.ChangeCause = redact.Text(ro.Current.ChangeCause)
		if ro.Previous != nil {
			prev := *ro.Previous
			prev.ChangeCause = redact.Text(prev.ChangeCause)
			ro.Previous = &prev
		}
		ro.History = append([]Revision{}, ro.History...)
		for i := range ro.History {
			ro.History[i].ChangeCause = redact.Text(ro.History[i].ChangeCause)
		}
		ro.Changes = append([]Change{}, ro.Changes...)
		for i := range ro.Changes {
			ro.Changes[i].From, ro.Changes[i].To = redact.Text(ro.Changes[i].From), redact.Text(ro.Changes[i].To)
		}
		e.Rollout = &ro
	}
}

func redactAll(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = redact.Text(s)
	}
	return out
}
