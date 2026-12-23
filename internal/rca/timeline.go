package rca

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/metrics"
	"github.com/magnuscloud/k-vista/internal/redact"
)

// The "what changed" timeline puts what the cluster (and, where K-Vista can
// reach it, the cloud account) remembers about a workload on one time line:
// rollouts and what each one changed, pod restarts and why they ended,
// condition changes, events, node changes, edits to its ConfigMaps and
// Secrets, and Prometheus history. Everything is read from the servers when
// it is asked for; nothing is kept on this machine.

// Timeline is the history of one workload, newest first.
type Timeline struct {
	Target      Target    `json:"target"`
	Context     string    `json:"context,omitempty"`
	GeneratedAt time.Time `json:"generatedAt"`
	// From is the start of the window the timeline covers.
	From time.Time `json:"from"`
	// Since is when the workload's current problem began, from server
	// timestamps; nil when it is healthy.
	Since        *time.Time `json:"since,omitempty"`
	SinceFrom    string     `json:"sinceFrom,omitempty"`
	SinceAtLeast bool       `json:"sinceAtLeast,omitempty"`
	// Summary is one or two sentences on what changed before the problem.
	Summary string       `json:"summary"`
	Entries []Entry      `json:"entries"`
	Sources []SourceInfo `json:"sources"`
	Notes   []string     `json:"notes,omitempty"`
}

// Entry is one thing that happened.
type Entry struct {
	At  time.Time  `json:"at"`
	End *time.Time `json:"end,omitempty"` // for something that went on for a while
	// Source is rollout, pod, event, node, config, autoscaler, job,
	// prometheus, cloudtrail or activitylog.
	Source string `json:"source"`
	// Kind is change, failure, recovery or info.
	Kind   string `json:"kind"`
	Object string `json:"object,omitempty"` // Kind/name
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Count  int32  `json:"count,omitempty"`
	Actor  string `json:"actor,omitempty"` // who made the change, when the server says
	// Suspect marks a change shortly before the problem began.
	Suspect bool `json:"suspect,omitempty"`
}

// Entry kinds.
const (
	KindChange   = "change"
	KindFailure  = "failure"
	KindRecovery = "recovery"
	KindInfo     = "info"
)

// SourceInfo says what one source gave.
type SourceInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	// State is ok, empty, denied, unavailable or skipped.
	State   string `json:"state"`
	Entries int    `json:"entries"`
	Note    string `json:"note,omitempty"`
}

// Source states.
const (
	StateOK          = "ok"
	StateEmpty       = "empty"
	StateDenied      = "denied"
	StateUnavailable = "unavailable"
	StateSkipped     = "skipped"
)

// Ranger runs a PromQL range query (metrics.Service implements it).
type Ranger interface {
	Range(ctx context.Context, expr string, d, step time.Duration) ([]metrics.Result, error)
}

// CloudHistory is a cloud account's record of changes (AWS CloudTrail,
// Azure Activity Log).
type CloudHistory interface {
	Name() string
	Label() string
	Changes(ctx context.Context, q CloudQuery) ([]Entry, error)
}

// CloudQuery is what a cloud history is asked about: the cluster and the
// nodes the workload's pods run on.
type CloudQuery struct {
	From, To time.Time
	Nodes    []NodeRef
}

// NodeRef is one node: its name, cloud provider ID and labels.
type NodeRef struct {
	Name       string            `json:"name"`
	ProviderID string            `json:"providerId,omitempty"`
	Labels     map[string]string `json:"-"`
}

// SourceError is a source that could not be read, with the state to show.
type SourceError struct {
	State string // denied or unavailable
	Note  string
}

func (e *SourceError) Error() string { return e.Note }

// TimelineOptions configures BuildTimeline.
type TimelineOptions struct {
	Context string
	// Window is how far back to look (default 7 days, at most 90).
	Window time.Duration
	Now    func() time.Time
	// Metrics is the cluster's Prometheus, if it has one.
	Metrics Ranger
	// Cloud are the cloud histories K-Vista can read for this cluster.
	Cloud []CloudHistory
	// Skipped are sources that do not apply to this cluster, with why.
	Skipped []SourceInfo
}

// DefaultWindow is how far back the timeline looks unless asked otherwise.
const DefaultWindow = 7 * 24 * time.Hour

// MaxWindow caps the window: Prometheus rarely keeps more, and CloudTrail
// LookupEvents keeps 90 days.
const MaxWindow = 90 * 24 * time.Hour

const (
	maxEntries   = 400
	maxPodsShown = 25
	// suspectBefore is how long before a problem a change is suspect.
	suspectBefore = 6 * time.Hour
	suspectAfter  = 10 * time.Minute
)

// tl is one timeline being built.
type tl struct {
	cs      kubernetes.Interface
	t       *Timeline
	w       *workload
	from    time.Time
	now     time.Time
	entries []Entry
	k8s     *SourceInfo
	evs     *SourceInfo
	// failed are pods that are not healthy now, for the workload's age.
	since inspect.Since
}

// BuildTimeline reads the history of one workload from the cluster (and the
// cloud histories in o). Read-only.
func BuildTimeline(ctx context.Context, src Source, target Target, o TimelineOptions) (*Timeline, error) {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	win := o.Window
	if win <= 0 {
		win = DefaultWindow
	}
	if win > MaxWindow {
		win = MaxWindow
	}
	cs := src.Clientset()
	w, err := resolve(ctx, cs, target)
	if err != nil {
		return nil, err
	}
	b := &tl{cs: cs, w: w, now: now().UTC()}
	b.from = b.now.Add(-win)
	b.t = &Timeline{Target: Target{Kind: w.kind, Namespace: w.namespace, Name: w.name}, Context: o.Context, GeneratedAt: b.now, From: b.from}
	b.k8s = &SourceInfo{Name: "kubernetes", Label: "Kubernetes objects", State: StateOK}
	b.evs = &SourceInfo{Name: "events", Label: "Kubernetes events", State: StateOK,
		Note: "The cluster keeps events for about an hour unless it is set to keep them longer."}

	b.controller(ctx)
	b.rollouts()
	b.autoscalers(ctx)
	nodes := b.pods()
	b.claims(ctx)
	b.configs(ctx)
	b.events(ctx, nodes)
	nodeRefs := b.nodes(ctx, nodes)
	b.k8s.Entries = b.count("rollout", "pod", "node", "config", "autoscaler", "job", "condition")
	b.evs.Entries = b.count("event")
	b.k8s.State = stateOf(b.k8s)
	b.evs.State = stateOf(b.evs)
	b.t.Sources = append(b.t.Sources, *b.k8s, *b.evs)

	b.prometheus(ctx, o.Metrics, win)
	for _, c := range o.Cloud {
		b.cloud(ctx, c, nodeRefs)
	}
	b.t.Sources = append(b.t.Sources, o.Skipped...)

	b.finish()
	return b.t, nil
}

func stateOf(s *SourceInfo) string {
	if s.State != StateOK {
		return s.State
	}
	if s.Entries == 0 {
		return StateEmpty
	}
	return StateOK
}

func (b *tl) count(sources ...string) int {
	n := 0
	for _, e := range b.entries {
		for _, s := range sources {
			if e.Source == s {
				n++
			}
		}
	}
	return n
}

func (b *tl) note(format string, a ...any) {
	n := fmt.Sprintf(format, a...)
	for _, x := range b.t.Notes {
		if x == n {
			return
		}
	}
	b.t.Notes = append(b.t.Notes, n)
}

// readErr notes a read that failed and reports whether it did.
func (b *tl) readErr(s *SourceInfo, what string, err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		b.note("No permission to read %s, so that part of the history is missing.", what)
		if s.State == StateOK {
			s.State = StateDenied
			s.Note = "Some objects could not be read: no permission."
		}
	} else if !apierrors.IsNotFound(err) {
		b.note("Could not read %s: %v", what, err)
	}
	return true
}

// in says whether t falls in the window.
func (b *tl) in(t time.Time) bool {
	return !t.IsZero() && !t.Before(b.from) && !t.After(b.now.Add(time.Minute))
}

func (b *tl) add(e Entry) {
	if !b.in(e.At) {
		return
	}
	e.At = e.At.UTC()
	b.entries = append(b.entries, e)
}

// ---- the workload itself ---------------------------------------------------

func (b *tl) controller(ctx context.Context) {
	w, get := b.w, metav1.GetOptions{}
	kind, name, ns := w.ctrlKind, w.ctrlName, w.namespace
	obj := kind + "/" + name
	var meta *metav1.ObjectMeta
	switch kind {
	case "Deployment":
		d, err := b.cs.AppsV1().Deployments(ns).Get(ctx, name, get)
		if b.readErr(b.k8s, "the deployment", err) {
			break
		}
		meta = &d.ObjectMeta
		for _, c := range d.Status.Conditions {
			b.deploymentCondition(obj, c)
		}
		b.since = inspect.DeploymentSince(d)
	case "StatefulSet":
		s, err := b.cs.AppsV1().StatefulSets(ns).Get(ctx, name, get)
		if !b.readErr(b.k8s, "the statefulset", err) {
			meta = &s.ObjectMeta
		}
	case "DaemonSet":
		d, err := b.cs.AppsV1().DaemonSets(ns).Get(ctx, name, get)
		if !b.readErr(b.k8s, "the daemonset", err) {
			meta = &d.ObjectMeta
		}
	case "Job":
		j, err := b.cs.BatchV1().Jobs(ns).Get(ctx, name, get)
		if !b.readErr(b.k8s, "the job", err) {
			meta = &j.ObjectMeta
			b.job(j)
			b.since = inspect.JobSince(j, b.failedPods())
		}
	case "CronJob":
		c, err := b.cs.BatchV1().CronJobs(ns).Get(ctx, name, get)
		if b.readErr(b.k8s, "the cronjob", err) {
			break
		}
		meta = &c.ObjectMeta
		jobs, err := b.cs.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
		if b.readErr(b.k8s, "jobs", err) {
			break
		}
		var mine []*batchv1.Job
		for i := range jobs.Items {
			j := &jobs.Items[i]
			if ownedBy(j.OwnerReferences, "CronJob", name) {
				mine = append(mine, j)
				b.w.objects["Job/"+j.Name] = true
				b.job(j)
			}
		}
		b.since = inspect.CronSince(c, mine)
		if c.Spec.Suspend != nil && *c.Spec.Suspend {
			b.note("The CronJob is suspended now.")
		}
	case "Pod":
		p, err := b.cs.CoreV1().Pods(ns).Get(ctx, name, get)
		if !b.readErr(b.k8s, "the pod", err) {
			meta = &p.ObjectMeta
		}
	}
	if meta == nil {
		return
	}
	b.add(Entry{At: meta.CreationTimestamp.Time, Source: "rollout", Kind: KindChange, Object: obj, Title: kind + " created"})
	b.managed(obj, kind, meta)
}

// managed adds the last write of each field manager: managedFields keep
// only each manager's latest change, with its time.
func (b *tl) managed(obj, kind string, meta *metav1.ObjectMeta) {
	for _, f := range meta.ManagedFields {
		if f.Time == nil || f.Subresource == "status" || f.Time.Equal(&meta.CreationTimestamp) {
			continue
		}
		mgr := f.Manager
		title := kind + " changed"
		switch {
		case f.Subresource == "scale":
			title = kind + " scaled"
		case strings.Contains(mgr, "rollout"):
			title = kind + " restarted or rolled back"
		}
		// Controllers write their own fields all the time; that is not a change
		// anyone made.
		if mgr == "kube-controller-manager" && f.Subresource == "" {
			continue
		}
		b.add(Entry{At: f.Time.Time, Source: "config", Kind: KindChange, Object: obj, Title: title, Actor: mgr,
			Detail: "Last write by " + mgr + " (Kubernetes keeps only each writer's latest change)."})
	}
}

func (b *tl) deploymentCondition(obj string, c appsv1.DeploymentCondition) {
	t := c.LastTransitionTime.Time
	detail := strings.TrimSpace(c.Reason + ": " + c.Message)
	switch {
	case c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionFalse:
		b.add(Entry{At: t, Source: "condition", Kind: KindFailure, Object: obj, Title: "Deployment lost minimum availability", Detail: detail})
	case c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionTrue:
		b.add(Entry{At: t, Source: "condition", Kind: KindRecovery, Object: obj, Title: "Deployment available", Detail: detail})
	case c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse:
		b.add(Entry{At: t, Source: "condition", Kind: KindFailure, Object: obj, Title: "Rollout stopped progressing", Detail: detail})
	case c.Type == appsv1.DeploymentReplicaFailure && c.Status == corev1.ConditionTrue:
		b.add(Entry{At: t, Source: "condition", Kind: KindFailure, Object: obj, Title: "Deployment could not create pods", Detail: detail})
	}
}

func (b *tl) job(j *batchv1.Job) {
	obj := "Job/" + j.Name
	if j.Status.StartTime != nil {
		b.add(Entry{At: j.Status.StartTime.Time, Source: "job", Kind: KindInfo, Object: obj, Title: "Job " + j.Name + " started"})
	}
	for _, c := range j.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobFailed:
			b.add(Entry{At: c.LastTransitionTime.Time, Source: "job", Kind: KindFailure, Object: obj, Title: "Job " + j.Name + " failed", Detail: strings.TrimSpace(c.Reason + ": " + c.Message)})
		case batchv1.JobComplete:
			b.add(Entry{At: c.LastTransitionTime.Time, Source: "job", Kind: KindRecovery, Object: obj, Title: "Job " + j.Name + " completed"})
		}
	}
}

func (b *tl) failedPods() []corev1.Pod {
	var out []corev1.Pod
	for _, p := range b.w.pods {
		if p.Status.Phase == corev1.PodFailed {
			out = append(out, p)
		}
	}
	return out
}

// ---- rollouts --------------------------------------------------------------

func (b *tl) rollouts() {
	revs := b.w.revs
	for i, r := range revs {
		e := Entry{At: r.r.CreatedAt, Source: "rollout", Kind: KindChange, Object: b.w.ctrlKind + "/" + b.w.ctrlName,
			Title: fmt.Sprintf("Rollout: revision %d", r.r.Number), Actor: r.r.ChangeCause}
		if r.r.ChangeCause != "" {
			e.Actor = ""
			e.Detail = "Change cause: " + r.r.ChangeCause + ". "
		}
		if i+1 < len(revs) {
			ch := diffTemplates(revs[i+1].tpl, r.tpl)
			e.Detail += describeChanges(ch)
			if len(ch) == 0 {
				e.Detail += "Same pod template as the revision before (a restart or a rollback)."
			}
		} else if len(r.r.Images) > 0 {
			e.Detail += "Images: " + strings.Join(r.r.Images, ", ")
		}
		e.Detail = strings.TrimSpace(e.Detail)
		b.add(e)
	}
}

// describeChanges puts template changes in one line.
func describeChanges(ch []Change) string {
	var parts []string
	for i, c := range ch {
		if i == 6 {
			parts = append(parts, fmt.Sprintf("and %d more", len(ch)-i))
			break
		}
		what := c.Field
		if c.Key != "" {
			what += " " + c.Key
		}
		if c.Container != "" {
			what += " (" + c.Container + ")"
		}
		switch {
		case c.From == "":
			parts = append(parts, what+" added: "+c.To)
		case c.To == "":
			parts = append(parts, what+" removed")
		default:
			parts = append(parts, what+": "+c.From+" → "+c.To)
		}
	}
	return strings.Join(parts, "; ")
}

// ---- autoscalers -----------------------------------------------------------

func (b *tl) autoscalers(ctx context.Context) {
	if b.w.ctrlKind != "Deployment" && b.w.ctrlKind != "StatefulSet" {
		return
	}
	l, err := b.cs.AutoscalingV2().HorizontalPodAutoscalers(b.w.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsForbidden(err) {
			b.note("No permission to read horizontal pod autoscalers, so scaling changes are missing.")
		}
		return
	}
	for i := range l.Items {
		h := &l.Items[i]
		if h.Spec.ScaleTargetRef.Kind != b.w.ctrlKind || h.Spec.ScaleTargetRef.Name != b.w.ctrlName {
			continue
		}
		obj := "HorizontalPodAutoscaler/" + h.Name
		b.w.objects[obj] = true
		if h.Status.LastScaleTime != nil {
			b.add(Entry{At: h.Status.LastScaleTime.Time, Source: "autoscaler", Kind: KindChange, Object: obj,
				Title: fmt.Sprintf("Autoscaler scaled to %d replicas", h.Status.DesiredReplicas), Actor: "horizontal-pod-autoscaler"})
		}
		for _, c := range h.Status.Conditions {
			if c.Type == autoscalingv2.ScalingLimited && c.Status == corev1.ConditionTrue {
				b.add(Entry{At: c.LastTransitionTime.Time, Source: "autoscaler", Kind: KindInfo, Object: obj, Title: "Autoscaler at its replica limit", Detail: c.Message})
			}
			if c.Type == autoscalingv2.AbleToScale && c.Status == corev1.ConditionFalse {
				b.add(Entry{At: c.LastTransitionTime.Time, Source: "autoscaler", Kind: KindFailure, Object: obj, Title: "Autoscaler cannot scale", Detail: c.Message})
			}
		}
	}
}

// ---- pods ------------------------------------------------------------------

// pods adds each pod's start, container terminations and readiness, and
// returns the nodes the pods run on.
func (b *tl) pods() map[string]bool {
	pods := append([]corev1.Pod{}, b.w.pods...)
	sort.Slice(pods, func(i, j int) bool { return pods[i].CreationTimestamp.After(pods[j].CreationTimestamp.Time) })
	if len(pods) > maxPodsShown {
		b.note("Only the %d newest of %d pods are shown.", maxPodsShown, len(pods))
		pods = pods[:maxPodsShown]
	}
	nodes := map[string]bool{}
	var oldest inspect.Since
	for i := range pods {
		p := &pods[i]
		obj := "Pod/" + p.Name
		if p.Spec.NodeName != "" {
			nodes[p.Spec.NodeName] = true
		}
		start := p.CreationTimestamp.Time
		title := "Pod " + p.Name + " created"
		if p.Spec.NodeName != "" {
			title += " on " + p.Spec.NodeName
		}
		b.add(Entry{At: start, Source: "pod", Kind: KindInfo, Object: obj, Title: title})
		for _, c := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			if t := c.LastTerminationState.Terminated; t != nil {
				b.add(terminated(obj, c.Name, t, c.RestartCount))
			}
			if t := c.State.Terminated; t != nil && t.ExitCode != 0 {
				b.add(terminated(obj, c.Name, t, 0))
			}
			if wt := c.State.Waiting; wt != nil && wt.Reason != "" && wt.Reason != "ContainerCreating" && wt.Reason != "PodInitializing" {
				b.note("Container %s in %s is waiting now: %s.", c.Name, p.Name, wt.Reason)
			}
		}
		for _, c := range p.Status.Conditions {
			t := c.LastTransitionTime.Time
			switch {
			case c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse:
				b.add(Entry{At: t, Source: "pod", Kind: KindFailure, Object: obj, Title: "Pod " + p.Name + " could not be scheduled", Detail: c.Message})
			case c.Type == corev1.PodReady && c.Status == corev1.ConditionFalse && t.After(start.Add(time.Minute)):
				b.add(Entry{At: t, Source: "pod", Kind: KindFailure, Object: obj, Title: "Pod " + p.Name + " stopped being ready", Detail: strings.TrimSpace(c.Reason + " " + c.Message)})
			case c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue:
				b.add(Entry{At: t, Source: "pod", Kind: KindRecovery, Object: obj, Title: "Pod " + p.Name + " ready"})
			}
		}
		if st := inspect.PodInfoOf(p).Status; st == inspect.StatusWarning || st == inspect.StatusCritical {
			if s := inspect.PodSince(p); !s.IsZero() && (oldest.IsZero() || s.At.Before(oldest.At)) {
				oldest = s
			}
		}
	}
	// A workload with no age of its own takes its oldest unhealthy pod's.
	if b.since.IsZero() && !oldest.IsZero() {
		b.since = oldest
		if b.w.kind != "Pod" {
			b.since.From = "its oldest unhealthy pod: " + oldest.From
		}
	}
	return nodes
}

func terminated(obj, container string, t *corev1.ContainerStateTerminated, restarts int32) Entry {
	reason := t.Reason
	if reason == "" {
		reason = "Error"
	}
	e := Entry{At: t.FinishedAt.Time, Source: "pod", Kind: KindFailure, Object: obj,
		Title: fmt.Sprintf("Container %s ended: %s (exit code %d)", container, reason, t.ExitCode)}
	if reason == "Completed" && t.ExitCode == 0 {
		e.Kind = KindInfo
	}
	if t.Message != "" {
		e.Detail = firstLine(t.Message)
	}
	if restarts > 0 {
		e.Count = restarts
		e.Detail = strings.TrimSpace(fmt.Sprintf("Restarted %d times in total. %s", restarts, e.Detail))
	}
	return e
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// ---- claims and config -----------------------------------------------------

func (b *tl) claims(ctx context.Context) {
	for _, v := range b.w.template.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		name := v.PersistentVolumeClaim.ClaimName
		pvc, err := b.cs.CoreV1().PersistentVolumeClaims(b.w.namespace).Get(ctx, name, metav1.GetOptions{})
		if b.readErr(b.k8s, "persistentvolumeclaims", err) {
			continue
		}
		obj := "PersistentVolumeClaim/" + name
		b.w.objects[obj] = true
		b.add(Entry{At: pvc.CreationTimestamp.Time, Source: "config", Kind: KindChange, Object: obj, Title: "Volume claim " + name + " created"})
		for _, c := range pvc.Status.Conditions {
			if c.Status == corev1.ConditionTrue {
				b.add(Entry{At: c.LastTransitionTime.Time, Source: "condition", Kind: KindInfo, Object: obj, Title: "Volume claim " + name + ": " + string(c.Type), Detail: c.Message})
			}
		}
	}
}

// configs adds when the ConfigMaps and Secrets the pods use last changed.
// Only times and writers are read out, never values.
func (b *tl) configs(ctx context.Context) {
	cms, secrets := references(b.w.template.Spec)
	for _, name := range sortedKeys(cms) {
		cm, err := b.cs.CoreV1().ConfigMaps(b.w.namespace).Get(ctx, name, metav1.GetOptions{})
		if b.readErr(b.k8s, "configmaps", err) {
			continue
		}
		b.configChanged("ConfigMap", name, &cm.ObjectMeta)
	}
	for _, name := range sortedKeys(secrets) {
		s, err := b.cs.CoreV1().Secrets(b.w.namespace).Get(ctx, name, metav1.GetOptions{})
		if b.readErr(b.k8s, "secrets", err) {
			continue
		}
		b.configChanged("Secret", name, &s.ObjectMeta)
	}
}

func (b *tl) configChanged(kind, name string, m *metav1.ObjectMeta) {
	obj := kind + "/" + name
	b.add(Entry{At: m.CreationTimestamp.Time, Source: "config", Kind: KindChange, Object: obj, Title: kind + " " + name + " created"})
	for _, f := range m.ManagedFields {
		if f.Time == nil || f.Time.Equal(&m.CreationTimestamp) || f.Subresource != "" {
			continue
		}
		b.add(Entry{At: f.Time.Time, Source: "config", Kind: KindChange, Object: obj, Title: kind + " " + name + " changed", Actor: f.Manager,
			Detail: "Pods read it at start, so the change applies to pods started after it (unless mounted as a volume)."})
	}
}

// ---- events ----------------------------------------------------------------

// events adds the events about the workload, its pods and related objects
// (all types, not only warnings), and node warnings.
func (b *tl) events(ctx context.Context, nodes map[string]bool) {
	l, err := b.cs.CoreV1().Events(b.w.namespace).List(ctx, metav1.ListOptions{})
	if b.readErr(b.evs, "events", err) {
		return
	}
	for i := range l.Items {
		ev := &l.Items[i]
		if !b.w.objects[ev.InvolvedObject.Kind+"/"+ev.InvolvedObject.Name] {
			continue
		}
		b.event(ev)
	}
	if len(nodes) == 0 {
		return
	}
	// Node events are recorded in the default namespace.
	nl, err := b.cs.CoreV1().Events(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.kind=Node"})
	if err != nil {
		return
	}
	for i := range nl.Items {
		ev := &nl.Items[i]
		if ev.InvolvedObject.Kind == "Node" && nodes[ev.InvolvedObject.Name] && ev.Type == corev1.EventTypeWarning {
			b.event(ev)
		}
	}
}

func (b *tl) event(ev *corev1.Event) {
	first, last := ev.FirstTimestamp.Time, ev.LastTimestamp.Time
	if first.IsZero() {
		first = ev.EventTime.Time
	}
	if last.IsZero() || last.Before(first) {
		last = first
	}
	kind := KindInfo
	switch {
	case ev.Type == corev1.EventTypeWarning:
		kind = KindFailure
	case ev.Reason == "ScalingReplicaSet" || ev.Reason == "SuccessfulRescale":
		kind = KindChange
	}
	e := Entry{At: first, Source: "event", Kind: kind, Object: ev.InvolvedObject.Kind + "/" + ev.InvolvedObject.Name,
		Title: ev.Reason, Detail: firstLine(ev.Message), Actor: ev.Source.Component}
	if e.Actor == "" {
		e.Actor = ev.ReportingController
	}
	if ev.Count > 1 {
		e.Count = ev.Count
	}
	if last.After(first) {
		l := last.UTC()
		e.End = &l
	}
	if !b.in(e.At) && e.End != nil && b.in(*e.End) {
		e.At = b.from
		e.Detail = strings.TrimSpace(e.Detail + " (first seen " + first.UTC().Format("2 Jan 15:04 MST") + ", before this window)")
	}
	b.add(e)
}

// ---- nodes -----------------------------------------------------------------

func (b *tl) nodes(ctx context.Context, names map[string]bool) []NodeRef {
	var refs []NodeRef
	for _, name := range sortedKeys(names) {
		n, err := b.cs.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsForbidden(err) {
				b.note("No permission to read nodes, so node changes are missing.")
			}
			refs = append(refs, NodeRef{Name: name})
			continue
		}
		refs = append(refs, NodeRef{Name: name, ProviderID: n.Spec.ProviderID, Labels: n.Labels})
		obj := "Node/" + name
		b.add(Entry{At: n.CreationTimestamp.Time, Source: "node", Kind: KindChange, Object: obj, Title: "Node " + name + " joined the cluster"})
		for _, c := range n.Status.Conditions {
			t := c.LastTransitionTime.Time
			switch {
			case c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue:
				b.add(Entry{At: t, Source: "node", Kind: KindFailure, Object: obj, Title: "Node " + name + " not ready", Detail: c.Message})
			case c.Type == corev1.NodeReady && t.After(n.CreationTimestamp.Add(5*time.Minute)):
				b.add(Entry{At: t, Source: "node", Kind: KindRecovery, Object: obj, Title: "Node " + name + " ready again"})
			case c.Type != corev1.NodeReady && c.Status == corev1.ConditionTrue:
				b.add(Entry{At: t, Source: "node", Kind: KindFailure, Object: obj, Title: "Node " + name + ": " + string(c.Type), Detail: c.Message})
			}
		}
		for _, tn := range n.Spec.Taints {
			if tn.TimeAdded != nil {
				b.add(Entry{At: tn.TimeAdded.Time, Source: "node", Kind: KindInfo, Object: obj, Title: "Node " + name + " tainted " + tn.Key + ":" + string(tn.Effect)})
			}
		}
		if n.Spec.Unschedulable {
			b.note("Node %s is cordoned now (Kubernetes does not record when).", name)
		}
	}
	return refs
}

// ---- Prometheus ------------------------------------------------------------

var promName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)

func (b *tl) prometheus(ctx context.Context, m Ranger, win time.Duration) {
	si := SourceInfo{Name: "prometheus", Label: "Prometheus", State: StateOK}
	defer func() { b.t.Sources = append(b.t.Sources, si) }()
	if m == nil {
		si.State, si.Note = StateSkipped, "No Prometheus connection for this cluster."
		return
	}
	ns := b.w.namespace
	if !promName.MatchString(ns) || !promName.MatchString(b.w.ctrlName) {
		si.State, si.Note = StateSkipped, "The workload's name cannot be used in a query."
		return
	}
	step := stepFor(win)
	pods := metrics.WorkloadPods(b.w.ctrlKind, b.w.ctrlName)
	if b.w.kind == "Pod" {
		pods = regexp.QuoteMeta(b.w.name)
	}
	restarts := fmt.Sprintf(`sum(increase(kube_pod_container_status_restarts_total{namespace=%q,pod=~%q}[%s]))`, ns, pods, promDuration(step))
	res, err := m.Range(ctx, restarts, win, step)
	if err != nil {
		si.State, si.Note = StateUnavailable, promErr(err)
		return
	}
	n := 0
	for _, r := range runs(res, 0.5) {
		e := Entry{At: r.start, Source: "prometheus", Kind: KindFailure, Object: b.w.ctrlKind + "/" + b.w.ctrlName,
			Title: fmt.Sprintf("Containers restarted about %d times", int(math.Round(r.sum))), Detail: "From kube_pod_container_status_restarts_total."}
		if r.end.After(r.start) {
			end := r.end
			e.End = &end
		}
		b.add(e)
		n++
		// A run of restarts still going on now may be older than what the
		// pods remember (they are replaced).
		if b.now.Sub(r.end) <= 2*step && !b.since.IsZero() && r.start.Before(b.since.At) {
			b.since = inspect.Since{At: r.start, From: "Prometheus: containers have been restarting since then"}
		}
	}
	if b.w.ctrlKind == "Deployment" {
		const metric = "kube_deployment_status_replicas_unavailable"
		expr := fmt.Sprintf(`max(%s{namespace=%q,deployment=%q})`, metric, ns, b.w.ctrlName)
		if res, err := m.Range(ctx, expr, win, step); err == nil {
			for _, r := range runs(res, 0.5) {
				e := Entry{At: r.start, Source: "prometheus", Kind: KindFailure, Object: b.w.ctrlKind + "/" + b.w.ctrlName,
					Title: fmt.Sprintf("Up to %d replicas unavailable", int(math.Round(r.max))), Detail: "From " + metric + "."}
				if r.end.After(r.start) {
					end := r.end
					e.End = &end
				}
				b.add(e)
				n++
			}
		}
	}
	si.Entries = n
	if n == 0 {
		si.State = StateEmpty
	}
}

func promErr(err error) string {
	if errors.Is(err, metrics.ErrNoPrometheus) {
		return "No Prometheus found in this cluster."
	}
	return "Prometheus did not answer: " + err.Error()
}

// stepFor keeps a window near 200 points.
func stepFor(win time.Duration) time.Duration {
	s := (win / 200).Truncate(time.Minute)
	if s < 5*time.Minute {
		s = 5 * time.Minute
	}
	return s
}

func promDuration(d time.Duration) string { return fmt.Sprintf("%dm", int(d.Minutes())) }

// run is a stretch of samples above a threshold.
type run struct {
	start, end time.Time
	sum, max   float64
}

// runs joins consecutive samples at or above min into stretches.
func runs(res []metrics.Result, min float64) []run {
	var out []run
	for _, r := range res {
		var cur *run
		var prev float64
		for i, p := range r.Points {
			at := time.Unix(int64(p[0]), 0).UTC()
			v := p[1]
			if math.IsNaN(v) || v < min {
				if cur != nil {
					out = append(out, *cur)
					cur = nil
				}
				continue
			}
			// A gap of more than one step ends a run.
			if cur != nil && i > 0 && p[0]-prev > 1.5*(r.Points[1][0]-r.Points[0][0]) {
				out = append(out, *cur)
				cur = nil
			}
			if cur == nil {
				cur = &run{start: at}
			}
			cur.end, cur.sum = at, cur.sum+v
			if v > cur.max {
				cur.max = v
			}
			prev = p[0]
		}
		if cur != nil {
			out = append(out, *cur)
		}
	}
	return out
}

// ---- cloud -----------------------------------------------------------------

func (b *tl) cloud(ctx context.Context, c CloudHistory, nodes []NodeRef) {
	si := SourceInfo{Name: c.Name(), Label: c.Label(), State: StateOK}
	es, err := c.Changes(ctx, CloudQuery{From: b.from, To: b.now, Nodes: nodes})
	if err != nil {
		var se *SourceError
		if errors.As(err, &se) {
			si.State, si.Note = se.State, se.Note
		} else {
			si.State, si.Note = StateUnavailable, err.Error()
		}
	}
	for _, e := range es {
		before := len(b.entries)
		b.add(e)
		si.Entries += len(b.entries) - before
	}
	if si.State == StateOK && si.Entries == 0 {
		si.State = StateEmpty
	}
	b.t.Sources = append(b.t.Sources, si)
}

// ---- finishing -------------------------------------------------------------

func (b *tl) finish() {
	t := b.t
	if !b.since.IsZero() {
		at := b.since.At.UTC()
		t.Since, t.SinceFrom, t.SinceAtLeast = &at, b.since.From, b.since.AtLeast
	}
	es := b.entries
	sort.SliceStable(es, func(i, j int) bool { return es[i].At.After(es[j].At) })
	// The same event can come from two places (a pod's start and its event);
	// drop exact repeats.
	seen := map[string]bool{}
	out := es[:0]
	for _, e := range es {
		e.Title, e.Detail = redact.Text(e.Title), redact.Text(e.Detail)
		k := e.At.Format(time.RFC3339) + "|" + e.Object + "|" + e.Title
		if seen[k] {
			continue
		}
		seen[k] = true
		if t.Since != nil && e.Kind == KindChange && !e.At.Before(t.Since.Add(-suspectBefore)) && !e.At.After(t.Since.Add(suspectAfter)) {
			e.Suspect = true
		}
		out = append(out, e)
	}
	if len(out) > maxEntries {
		b.note("Only the newest %d entries are shown.", maxEntries)
		out = out[:maxEntries]
	}
	t.Entries = out
	if t.Entries == nil {
		t.Entries = []Entry{}
	}
	t.Summary = b.summary()
}

func (b *tl) summary() string {
	t := b.t
	var suspects []string
	changes := 0
	for _, e := range t.Entries {
		if e.Kind == KindChange {
			changes++
		}
		if e.Suspect && len(suspects) < 3 {
			suspects = append(suspects, strings.TrimSuffix(e.Title, "."))
		}
	}
	window := span(b.now.Sub(b.from))
	if t.Since == nil {
		if changes == 0 {
			return fmt.Sprintf("No problem now, and no changes in the last %s.", window)
		}
		return fmt.Sprintf("No problem now. %d changes in the last %s.", changes, window)
	}
	when := "about " + span(b.now.Sub(*t.Since)) + " ago"
	if t.SinceAtLeast {
		when = "at least " + span(b.now.Sub(*t.Since)) + " ago"
	}
	s := "The problem started " + when + "."
	nSuspect := 0
	for _, e := range t.Entries {
		if e.Suspect {
			nSuspect++
		}
	}
	switch {
	case nSuspect == 0:
		s += " Nothing changed in the 6 hours before it that the cluster or cloud remembers."
	case nSuspect == 1:
		s += " One change landed shortly before it: " + suspects[0] + "."
	default:
		s += fmt.Sprintf(" %d changes landed shortly before it: %s.", nSuspect, strings.Join(suspects, "; "))
	}
	return s
}

// span writes a duration in a few words: 45 minutes, 3 hours, 2 days.
func span(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case d < 2*time.Minute:
		return "a minute"
	case d < 2*time.Hour:
		return plural(int(d.Minutes()), "minute")
	case d < 48*time.Hour:
		return plural(int(d.Hours()), "hour")
	default:
		return plural(int(d.Hours()/24), "day")
	}
}
