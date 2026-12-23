// Package kube builds Kubernetes API clients for K-Vista.
//
// K-Vista works with any conformant cluster (EKS, AKS, GKE, on-prem). It
// authenticates with whatever the kubeconfig provides, so access is always bounded by the caller's Kubernetes RBAC.
package kube

import (
	"errors"
	"fmt"
	"net/url"
	"sort"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/magnuscloud/k-vista/internal/explore"
	"github.com/magnuscloud/k-vista/internal/inspect"
	"github.com/magnuscloud/k-vista/internal/metrics"
)

// Options selects which cluster to talk to.
type Options struct {
	// Kubeconfig is an explicit kubeconfig path. Empty means the default
	// loading rules ($KUBECONFIG, then ~/.kube/config).
	Kubeconfig string
	// Context overrides the kubeconfig's current-context.
	Context string
	// Extra kubeconfig files merged after the default ones (K-Vista's own
	// ~/.kvista/kubeconfig, written by `kvista aws configure`). Ignored when
	// Kubeconfig or Folder is set.
	Extra []string
	// Folder is a folder of kubeconfig files, each context named after its
	// file (see LoadFolder). When it is set, its clusters are the only ones
	// K-Vista uses: the person's own kubeconfig and Extra are left out.
	// An explicit Kubeconfig file wins over it. Never written to.
	Folder string
}

// FolderOnly reports whether the kubeconfig folder is the only source of
// clusters: a folder is set and no explicit kubeconfig file overrides it.
func (o Options) FolderOnly() bool { return o.Folder != "" && o.Kubeconfig == "" }

// FolderError says why a kubeconfig folder gives no cluster to connect to:
// it cannot be read, or no file in it is a kubeconfig with a context.
type FolderError struct {
	Dir     string
	Err     error // reading the folder failed; nil when it was read
	Skipped int   // files that are not usable kubeconfigs
}

func (e *FolderError) Error() string {
	const tail = " K-Vista lists only the clusters in your kubeconfig folder while one is set. " +
		"Choose another folder or stop using it under Manage, Kubeconfig folder."
	if e.Err != nil {
		return e.Err.Error() + "." + tail
	}
	what := "no files"
	if e.Skipped > 0 {
		what = fmt.Sprintf("no kubeconfig files with a cluster (%d other file", e.Skipped)
		if e.Skipped > 1 {
			what += "s"
		}
		what += " skipped)"
	}
	return fmt.Sprintf("the kubeconfig folder %s has %s.", e.Dir, what) + tail
}

func (e *FolderError) Unwrap() error { return e.Err }

// Client bundles the typed clientset with metadata about the connection.
type Client struct {
	Clientset   kubernetes.Interface
	ContextName string
	Host        string
	// Config is the REST configuration the clientset was built from, for
	// clients of other kinds (discovery, dynamic) that share its credentials
	// and transport.
	Config *rest.Config
}

// New returns a client. It connects with the kubeconfig that opts selects.
func New(opts Options) (*Client, error) {
	cfg, ctxName, err := restConfig(opts)
	if err != nil {
		return nil, err
	}
	return fromConfig(cfg, ctxName)
}

// NewFromRest returns a client for a cluster whose configuration K-Vista
// built itself (for example, an AKS cluster signed in with Microsoft Entra).
// name is the context name the client reports.
func NewFromRest(cfg *rest.Config, name string) (*Client, error) {
	if cfg == nil {
		return nil, errors.New("no cluster configuration")
	}
	c := rest.CopyConfig(cfg)
	return fromConfig(c, name)
}

func fromConfig(cfg *rest.Config, ctxName string) (*Client, error) {
	cfg.UserAgent = "kvista"
	// Conservative client-side rate limits: K-Vista is read-heavy and must
	// never put pressure on the API server it is diagnosing.
	cfg.QPS = 20
	cfg.Burst = 40

	if isLoopback(cfg.Host) {
		// An SSM tunnel: many large responses multiplexed over one HTTP/2
		// connection through it break with "stream error ... INTERNAL_ERROR".
		// One response per connection (HTTP/1.1) is what the tunnel carries well.
		cfg.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	// The typed clients speak protobuf: a fraction of the size of JSON and
	// quicker to decode, which matters most for big pod lists over a tunnel.
	// cfg itself stays JSON for the explorer's dynamic and raw requests.
	pcfg := rest.CopyConfig(cfg)
	pcfg.AcceptContentTypes = "application/vnd.kubernetes.protobuf,application/json"
	pcfg.ContentType = "application/vnd.kubernetes.protobuf"
	cs, err := kubernetes.NewForConfig(pcfg)
	if err != nil {
		return nil, fmt.Errorf("creating clientset: %w", err)
	}
	return &Client{Clientset: cs, ContextName: ctxName, Host: cfg.Host, Config: cfg}, nil
}

// load builds the client config and, when the kubeconfig folder is the
// source, the file each context came from and why the folder gives no
// cluster (nil when it gives some).
func load(opts Options) (clientcmd.ClientConfig, *Folder, error) {
	overrides := &clientcmd.ConfigOverrides{CurrentContext: opts.Context}
	if opts.FolderOnly() {
		// The folder alone: no ~/.kube/config, $KUBECONFIG or K-Vista's own
		// kubeconfig, so names never need to step around theirs.
		cfg := clientcmdapi.NewConfig()
		f, err := LoadFolder(opts.Folder, nil)
		var ferr error
		switch {
		case err != nil:
			ferr = &FolderError{Dir: ExpandPath(opts.Folder), Err: err}
		case len(f.Config.Contexts) == 0:
			fe := &FolderError{Dir: f.Dir}
			for _, ff := range f.Files {
				if ff.Skipped != "" {
					fe.Skipped++
				}
			}
			ferr = fe
		default:
			cfg = mergeFolder(cfg, f)
		}
		return clientcmd.NewNonInteractiveClientConfig(*cfg, "", overrides, nil), f, ferr
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		rules.ExplicitPath = opts.Kubeconfig
	} else {
		rules.Precedence = append(rules.Precedence, opts.Extra...)
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides), nil, nil
}

// Context is a kubeconfig context K-Vista can switch to.
type Context struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	Server    string `json:"server"`
	Namespace string `json:"namespace,omitempty"`
	Current   bool   `json:"current"`
	// File is the kubeconfig folder file the context came from, and
	// Original its name in that file; both empty for other contexts.
	File     string `json:"file,omitempty"`
	Original string `json:"original,omitempty"`
}

// Contexts lists the contexts K-Vista can use, sorted by name, and the name
// of the current one: the kubeconfig folder's alone when one is set,
// otherwise the merged kubeconfig. A folder with nothing usable in it gives
// an empty list (FolderStatus on the folder page says why).
func Contexts(opts Options) ([]Context, string, error) {
	cc, folder, _ := load(opts)
	raw, err := cc.RawConfig()
	if err != nil {
		return nil, "", fmt.Errorf("loading kubeconfig: %w", err)
	}
	current := raw.CurrentContext
	if opts.Context != "" {
		current = opts.Context
	}
	out := make([]Context, 0, len(raw.Contexts))
	for name, c := range raw.Contexts {
		ctx := Context{Name: name, Cluster: c.Cluster, Namespace: c.Namespace, Current: name == current}
		if cl, ok := raw.Clusters[c.Cluster]; ok {
			ctx.Server = cl.Server
		}
		if folder != nil {
			ctx.File, ctx.Original = folder.Origin[name], folder.Original[name]
		}
		out = append(out, ctx)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, current, nil
}

func restConfig(opts Options) (*rest.Config, string, error) {
	loader, _, ferr := load(opts)
	if ferr != nil {
		// Only the folder's clusters count, so there is no falling back to
		// another kubeconfig.
		return nil, "", ferr
	}

	cfg, err := loader.ClientConfig()
	if err == nil {
		raw, _ := loader.RawConfig()
		name := raw.CurrentContext
		if opts.Context != "" {
			name = opts.Context
		}
		return cfg, name, nil
	}

	if clientcmd.IsEmptyConfig(err) {
		return nil, "", ErrNoKubeconfig
	}
	return nil, "", fmt.Errorf("loading kubeconfig: %w", err)
}

// ErrNoKubeconfig means no kubeconfig was found, so there is nothing to connect to.
var ErrNoKubeconfig = errors.New("no Kubernetes cluster configured: no kubeconfig found " +
	"(connect your EKS clusters with Connect AWS in the UI or `kvista aws login`, set KUBECONFIG, " +
	"pass --kubeconfig or --context, or use --demo for the sample cluster)")

// isLoopback reports whether the API server address is this machine, as it
// is for a cluster reached through a local SSM tunnel.
func isLoopback(host string) bool {
	u, err := url.Parse(host)
	if err != nil || u.Host == "" {
		return false
	}
	h := u.Hostname()
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// Inspector returns the read-only inspector for this connection, with the
// resource explorer attached.
func (c *Client) Inspector() *inspect.Inspector {
	in := inspect.New(c.Clientset, c.ContextName, c.Host)
	if c.Config != nil {
		if be, err := explore.NewKubeBackend(c.Config); err == nil {
			in.WithExplorer(explore.New(be))
		}
		if hc, err := rest.HTTPClientFor(c.Config); err == nil {
			if base, _, err := rest.DefaultServerUrlFor(c.Config); err == nil {
				in.WithCharts(metrics.New(c.ContextName, hc, base, metrics.DefaultConfig()))
			}
		}
	}
	return in
}

// IsLoopback reports whether an API server URL points at this machine, as
// one reached through a local tunnel does.
func IsLoopback(host string) bool { return isLoopback(host) }

// ReadFolder loads opts.Folder the way the connection does, with the names
// its contexts get.
func ReadFolder(opts Options) (*Folder, error) {
	if opts.Folder == "" {
		return nil, errors.New("no kubeconfig folder set")
	}
	return LoadFolder(opts.Folder, nil)
}

// AuthFor returns how a context signs in (its kubeconfig user) and its API
// server address, from the same kubeconfig K-Vista connects with.
func AuthFor(opts Options, context string) (*clientcmdapi.AuthInfo, string, error) {
	cc, _, _ := load(opts)
	raw, err := cc.RawConfig()
	if err != nil {
		return nil, "", fmt.Errorf("loading kubeconfig: %w", err)
	}
	c, ok := raw.Contexts[context]
	if !ok {
		return nil, "", fmt.Errorf("no context %q in the kubeconfig", context)
	}
	server := ""
	if cl, ok := raw.Clusters[c.Cluster]; ok {
		server = cl.Server
	}
	return raw.AuthInfos[c.AuthInfo], server, nil
}
