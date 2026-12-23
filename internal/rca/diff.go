package rca

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/magnuscloud/k-vista/internal/redact"
)

// sensitiveName matches env var and key names whose values must never be
// shown, even from a ConfigMap.
var sensitiveName = regexp.MustCompile(`(?i)(pass|pwd|secret|token|apikey|api_key|access_key|private|credential|auth|cert|signing)`)

// maskValue hides a value whose name looks sensitive, and the credentials
// inside any other value (a URL or connection string with a password).
func maskValue(name, v string) string {
	if sensitiveName.MatchString(name) {
		if v == "" {
			return ""
		}
		return "•••• (hidden)"
	}
	return redact.Text(v)
}

// diffTemplates lists what changed in the pod template from a to b.
func diffTemplates(a, b corev1.PodTemplateSpec) []Change {
	var out []Change
	add := func(field, container, key, from, to string) {
		if from != to {
			out = append(out, Change{Field: field, Container: container, Key: key, From: from, To: to})
		}
	}
	ac, bc := containerMap(a.Spec), containerMap(b.Spec)
	for _, name := range unionKeys(ac, bc) {
		x, okA := ac[name]
		y, okB := bc[name]
		switch {
		case !okA:
			add("container", name, "", "", "added ("+y.Image+")")
			continue
		case !okB:
			add("container", name, "", "present ("+x.Image+")", "removed")
			continue
		}
		add("image", name, "", x.Image, y.Image)
		add("command", name, "", strings.Join(x.Command, " "), strings.Join(y.Command, " "))
		add("args", name, "", strings.Join(x.Args, " "), strings.Join(y.Args, " "))
		ea, eb := envMap(x.Env), envMap(y.Env)
		for _, k := range unionKeys(ea, eb) {
			add("env", name, k, ea[k], eb[k])
		}
		add("envFrom", name, "", envFrom(x.EnvFrom), envFrom(y.EnvFrom))
		ra, rb := resources(x.Resources), resources(y.Resources)
		for _, k := range unionKeys(ra, rb) {
			add("resources", name, k, ra[k], rb[k])
		}
		add("probe", name, "liveness", probe(x.LivenessProbe), probe(y.LivenessProbe))
		add("probe", name, "readiness", probe(x.ReadinessProbe), probe(y.ReadinessProbe))
		add("probe", name, "startup", probe(x.StartupProbe), probe(y.StartupProbe))
		add("ports", name, "", ports(x.Ports), ports(y.Ports))
	}
	add("volumes", "", "", volumes(a.Spec), volumes(b.Spec))
	add("serviceAccount", "", "", a.Spec.ServiceAccountName, b.Spec.ServiceAccountName)
	add("nodeSelector", "", "", kv(a.Spec.NodeSelector), kv(b.Spec.NodeSelector))
	add("tolerations", "", "", fmt.Sprint(len(a.Spec.Tolerations)), fmt.Sprint(len(b.Spec.Tolerations)))
	return out
}

func containerMap(s corev1.PodSpec) map[string]corev1.Container {
	m := map[string]corev1.Container{}
	for _, c := range s.InitContainers {
		m["init:"+c.Name] = c
	}
	for _, c := range s.Containers {
		m[c.Name] = c
	}
	return m
}

func unionKeys[V any](a, b map[string]V) []string {
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	return sortedKeys(set)
}

// envValue renders an env var without ever revealing a Secret's value.
func envValue(e corev1.EnvVar) string {
	if e.ValueFrom == nil {
		return maskValue(e.Name, e.Value)
	}
	switch f := e.ValueFrom; {
	case f.SecretKeyRef != nil:
		return fmt.Sprintf("from Secret %s key %s", f.SecretKeyRef.Name, f.SecretKeyRef.Key)
	case f.ConfigMapKeyRef != nil:
		return fmt.Sprintf("from ConfigMap %s key %s", f.ConfigMapKeyRef.Name, f.ConfigMapKeyRef.Key)
	case f.FieldRef != nil:
		return "from field " + f.FieldRef.FieldPath
	case f.ResourceFieldRef != nil:
		return "from resource " + f.ResourceFieldRef.Resource
	}
	return "(computed)"
}

func envMap(env []corev1.EnvVar) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		m[e.Name] = envValue(e)
	}
	return m
}

func envFrom(l []corev1.EnvFromSource) string {
	var out []string
	for _, e := range l {
		switch {
		case e.ConfigMapRef != nil:
			out = append(out, "ConfigMap "+e.ConfigMapRef.Name)
		case e.SecretRef != nil:
			out = append(out, "Secret "+e.SecretRef.Name)
		}
	}
	return strings.Join(out, ", ")
}

func resources(r corev1.ResourceRequirements) map[string]string {
	m := map[string]string{}
	for k, v := range r.Requests {
		m["requests."+string(k)] = v.String()
	}
	for k, v := range r.Limits {
		m["limits."+string(k)] = v.String()
	}
	return m
}

func probe(p *corev1.Probe) string {
	if p == nil {
		return ""
	}
	var s string
	switch h := p.ProbeHandler; {
	case h.HTTPGet != nil:
		s = fmt.Sprintf("httpGet %s:%s", h.HTTPGet.Path, h.HTTPGet.Port.String())
	case h.TCPSocket != nil:
		s = "tcpSocket :" + h.TCPSocket.Port.String()
	case h.Exec != nil:
		s = "exec " + strings.Join(h.Exec.Command, " ")
	case h.GRPC != nil:
		s = fmt.Sprintf("grpc :%d", h.GRPC.Port)
	}
	return fmt.Sprintf("%s delay=%ds timeout=%ds period=%ds failures=%d", s, p.InitialDelaySeconds, p.TimeoutSeconds, p.PeriodSeconds, p.FailureThreshold)
}

func ports(l []corev1.ContainerPort) string {
	var out []string
	for _, p := range l {
		out = append(out, fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol))
	}
	return strings.Join(out, ",")
}

func volumes(s corev1.PodSpec) string {
	var out []string
	for _, v := range s.Volumes {
		switch {
		case v.ConfigMap != nil:
			out = append(out, v.Name+"=ConfigMap "+v.ConfigMap.Name)
		case v.Secret != nil:
			out = append(out, v.Name+"=Secret "+v.Secret.SecretName)
		case v.PersistentVolumeClaim != nil:
			out = append(out, v.Name+"=PVC "+v.PersistentVolumeClaim.ClaimName)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

func kv(m map[string]string) string {
	var out []string
	for _, k := range sortedKeys(m) {
		out = append(out, k+"="+m[k])
	}
	return strings.Join(out, ",")
}

// DiffTemplates lists what changed in the pod template from a to b, with
// sensitive values masked (for the "what changed" timeline).
func DiffTemplates(a, b corev1.PodTemplateSpec) []Change { return diffTemplates(a, b) }
