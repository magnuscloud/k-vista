package rca_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/magnuscloud/k-vista/internal/demo"
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/rca"
	"github.com/magnuscloud/k-vista/internal/report"
)

// A password in a log line, an event or a container's last message must not
// reach the report, its exports or the timeline.
func TestCredentialsNeverReachTheReport(t *testing.T) {
	ctx := context.Background()
	const pw = "S3cretPw"
	cs := demo.Clientset()
	pods, err := cs.CoreV1().Pods("application-dev").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		for j := range p.Status.ContainerStatuses {
			if term := p.Status.ContainerStatuses[j].LastTerminationState.Terminated; term != nil {
				term.Message = "exit: password=" + pw
			}
		}
		if _, err := cs.CoreV1().Pods(p.Namespace).UpdateStatus(ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := cs.CoreV1().Events("application-dev").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range evs.Items {
		e := &evs.Items[i]
		e.Message += " (token=" + pw + ")"
		if _, err := cs.CoreV1().Events(e.Namespace).Update(ctx, e, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	logs := func(context.Context, inspect.LogRequest) (string, error) {
		return "ERROR cannot connect to postgres://app:" + pw + "@payments-db-v2.application-dev.svc.cluster.local:5432/x: no such host\n" +
			// Cut in the middle of the password: nothing of it may be left.
			"ERROR " + strings.Repeat("x", 375) + " password=" + pw + pw, nil
	}
	in := inspect.New(cs, demo.ContextName, "demo").WithLogs(logs)
	target := rca.Target{Kind: "Deployment", Namespace: "application-dev", Name: "payment-service"}
	r, err := rca.Engine{Inspector: in}.Diagnose(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	tl, err := rca.Engine{Inspector: in}.Timeline(ctx, target, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	h, err := in.Health(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rj, _ := json.Marshal(r)
	tj, _ := json.Marshal(tl)
	for name, text := range map[string]string{
		"report": string(rj), "timeline": string(tj), "RCA export": string(report.RCADoc(r).Markdown()),
		"health export": string(report.HealthDoc(h, []*rca.Report{r}, nil).Markdown()),
	} {
		if i := strings.Index(text, "S3cret"); i >= 0 {
			t.Errorf("%s shows the password: …%s…", name, text[max(0, i-80):min(len(text), i+40)])
		}
	}
	if !strings.Contains(string(rj), "app:****@payments-db-v2") || !strings.Contains(string(rj), "token=****") {
		t.Error("the rest of the evidence must stay")
	}
	if len(r.Causes) == 0 || !strings.HasPrefix(r.Causes[0].ID, "dependency.") {
		t.Errorf("masking must not hide the cause: %+v", r.Causes)
	}
}
