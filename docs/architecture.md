# K-Vista architecture

This document describes how the code is organised and the decisions that later phases build on.

## One engine, two interfaces

The CLI and the web UI share the same engine (`internal/inspect`). The CLI calls it in-process; the UI calls it through the HTTP API (`internal/api`). This keeps behaviour identical across interfaces: a pod the CLI reports as `Critical` is `Critical` in the UI too.

`kvista serve` embeds the compiled UI (`web/dist`) into the binary with `go:embed`, so a release is a single file with no runtime dependencies.

## Engine (`internal/inspect`)

The `Inspector` wraps a `kubernetes.Interface`. Each view method (`Nodes`, `Pods`, `Deployments`, `Events`) lists resources and converts them to small, UI-friendly structs. `Health` composes those views into a cluster summary with per-namespace roll-ups and a list of `Finding`s sorted by severity.

### Health classification

Every resource gets a `Status`: `Healthy`, `Warning`, `Critical` or `Unknown`.

| Resource | Critical | Warning |
|---|---|---|
| Node | `Ready` is not `True` | Memory/Disk/PID pressure, network unavailable, or cordoned |
| Pod | `Failed`; container reason in CrashLoopBackOff, ImagePullBackOff, ErrImagePull, CreateContainerConfigError, OOMKilled, etc.; Pending and Unschedulable | Pending (other); running but not all containers ready; 5 or more restarts |
| Deployment | 0 available replicas (desired > 0) | Fewer available than desired |

A namespace takes the worst status of its pods and deployments; the cluster takes the worst of all findings.

Each `Finding` carries its Warning events as evidence. Findings about workloads (Deployment, StatefulSet, DaemonSet, Job, CronJob, Pod) link to a root-cause analysis.

## Root-cause analysis (`internal/rca`)

`rca.Diagnose` resolves a target (with no kind it tries Deployment, StatefulSet, DaemonSet, CronJob, Job, Pod), then:

1. **Detect**: classifies the workload's pods with the same `inspect` converters as the health view, and reads the controller's status (available replicas, `ProgressDeadlineExceeded`, Job failure).
2. **Collect** (`collect.go`, `diagnose.go`): logs of up to three failing pods, current and previous run, reduced to de-duplicated error lines plus a tail (`logs.go`); events for the workload, its ReplicaSets, pods, claims and nodes; the rollout history from ReplicaSets (Deployments) or ControllerRevisions (StatefulSets, DaemonSets) with a pod template diff (`diff.go`); and related objects. Secrets are read for key names only and the data is dropped at once; values with sensitive names and URL credentials are masked everywhere, and so are credentials written in log lines, events and messages (`internal/redact`). A permission error becomes a note, never a failure.
3. **Match** (`rules.go`): an ordered list of rules over a flattened `facts` view. Each returns causes with a confidence (High when the evidence states the cause or two independent sources agree, Medium for one clear signal, Low for a correlation), citations of the form *source / ref / text*, and fixes. Later rules see earlier causes, so a failing probe or a stuck rollout is demoted or dropped when a certain cause already explains it. No match means the verdict `unknown`.
4. **Recommend**: fixes are text (`kubectl` commands for the operator to review). Nothing is executed.

`rca.Engine` wraps an `*inspect.Inspector` so the demo cluster and the CLI can diagnose directly; `connect.Manager` exposes the same `Diagnose` for the active context. `internal/report` turns health and RCA reports into one document model rendered as Markdown or PDF (go-pdf/fpdf, no external tools). `internal/explain` is the optional AI hook: a provider receives only the report JSON and fixed instructions to stay within it; the API route and the UI button exist only when a provider is configured.

## Assessments (`internal/assess`)

`assess.Run` lists what the checks need once, in parallel (namespaces, pods, Services, EndpointSlices, Warning events, Ingresses and IngressClasses, NetworkPolicies, workload controllers, ResourceQuotas, LimitRanges, RBAC), then runs 37 deterministic checks in three areas:

- **Networking** (`network.go`): Service selectors that match no pod (with the label values that do exist, to show a typo), Services with no ready endpoints (linked to the failing workload for root cause), target ports the pods do not declare, LoadBalancers with no address (with the Service's Warning events) or open to every source, cluster DNS (kube-dns) missing, down or single-replica, Ingress backends that do not exist, use a port the Service lacks or have no ready endpoints, unknown IngressClasses, missing TLS Secrets (existence only), conflicting host and path, Ingresses no controller admitted, namespaces without NetworkPolicy, policies that select nothing, and Services whose every backend is isolated by deny-all ingress policies.
- **Security and RBAC** (`security.go`, `rbac.go`): privileged containers, host namespaces, hostPath (High for `/`, system paths and runtime sockets), dangerous capabilities, `runAsUser: 0`, non-root not enforced, the Restricted baseline (no privilege escalation, drop ALL, read-only root, seccomp), workloads whose ServiceAccount is bound to cluster-admin, cluster-admin and wildcard grants, cluster-wide Secret read, escalate/bind/impersonate, and bindings to anonymous or all users.
- **Configuration** (`config.go`): missing requests and memory limits (unless a LimitRange supplies defaults), Service backends without a readiness probe, mutable image tags, namespaces without a ResourceQuota, quotas at 90% or 100%, and namespaces without a Pod Security Admission `enforce` level.

Workload checks run once per controller template (Deployment, StatefulSet, DaemonSet, CronJob, standalone Job, unowned Pod), not per pod. System namespaces (`kube-*`, `*-system`) and platform RBAC (`system:`, `eks:`, `aks-` and bootstrap-labelled roles) are left out unless `IncludeSystem` is set, so a managed cluster's own add-ons do not drown the application findings. Every finding carries the check, severity, the object, a sentence in words, evidence (field paths and values, matching objects, events), a suggested fix and, where useful, a kubectl command; nothing is applied. A list K-Vista may not read marks the checks that need it as skipped instead of passed.

## Multi-cluster view (`internal/fleet`)

`fleet.Scan` reads one cluster's health and assessment into a summary; `fleet.ScanAll` does that for many in parallel (3 at a time, 90 s each). `connect.Manager.Fleet` lists every context: the active cluster is refreshed on request (at most once a minute); `scan=1` starts a background scan of all of them. Warm clusters are read through their open connection; others get a short-lived client, and an SSM tunnel for private EKS clusters, closed after the scan. Scanning never switches the active cluster. An unreachable cluster is reported with its error. In demo mode the fleet is the demo cluster plus two synthetic ones (`demo.Fleet`).

## API (`internal/api`)

- Go 1.22+ `net/http` routing with method patterns (`GET /api/v1/...`).
- A `readOnly` middleware rejects every non-GET/HEAD request with `405`, except `POST` to the local setup API when it is mounted (it writes K-Vista's own files, never a cluster). Write endpoints in later phases will be added behind an approval workflow, not by relaxing this guard.
- Each request gets a 30-second timeout; engine errors map to `502`, timeouts to `504`.
- Unknown `/api/*` paths return JSON `404`; other paths fall back to the SPA's `index.html`.

## Live updates (`internal/live`)

`kvista serve` starts shared informers for nodes, pods, deployments and events. Their handlers record which kinds changed; a 500 ms debounce turns bursts (such as a rollout) into one notification. `GET /api/v1/watch` streams these as Server-Sent Events (`event: change`, `data: {"kinds":["pods"]}`) with a heartbeat every 20 s. The stream carries no cluster data: views re-fetch through the normal read endpoints, so there is one code path for what the UI shows. The UI subscribes once (`web/src/lib/live.tsx`), re-fetches views whose kinds changed, highlights rows whose status signature changed, and falls back to polling when the stream is down.

## Cluster access (`internal/kube`)

Standard kubeconfig loading rules (`--kubeconfig`, `$KUBECONFIG`, `~/.kube/config`) with an optional `--context`, falling back to the in-cluster service account. Client-side rate limits (20 QPS, burst 40) keep K-Vista from adding load to a cluster that may already be struggling.

## AWS onboarding (`internal/onboard`, `internal/connect`, `internal/setupapi`)

K-Vista can build cluster access from an AWS SSO sign-in, following Wayfinder's approach (isolated AWS config, `aws eks get-token` in the kubeconfig, SSM port forwarding through a bastion, no keys):

- **Sign-in** uses the IAM Identity Center device authorization flow (`ssooidc` RegisterClient, StartDeviceAuthorization, CreateToken). The token is cached in the AWS CLI's format and place (`~/.aws/sso/cache/<sha1("kvista")>.json`), so `aws eks get-token` and `aws ssm start-session` reuse the same sign-in, and it is refreshed with its refresh token.
- **Accounts and roles** come from `sso:ListAccounts` and `sso:ListAccountRoles`. Role credentials (`sso:GetRoleCredentials`) are held in memory only. AWS clients are built by hand, never from `~/.aws` or environment credentials.
- **Discovery** runs a bounded worker pool (6 accounts x 6 regions): `ec2:DescribeRegions` for the enabled regions, `eks:ListClusters` and `DescribeCluster`, `eks:ListAccessEntries` to check the SSO role is mapped, and for private endpoints `ec2:DescribeInstances` and `ssm:DescribeInstanceInformation` to rank bastion hosts. Errors in one account or region are reported, not fatal.
- **Configure** writes `~/.kvista/aws/config` (sso-session plus one profile per account and role) and `~/.kvista/kubeconfig` (exec plugin `aws eks get-token` with `AWS_CONFIG_FILE`/`AWS_PROFILE`; SSM clusters point at `127.0.0.1:<port>` with `tls-server-name`).
- **`connect.Manager`** implements the API's `Inspector` by delegating to the current cluster. `Use(context)` opens the SSM tunnel when the context needs one, probes the API server, and only then swaps, so a failed switch keeps the working connection. A dropped tunnel is reopened on the next request.
- **`setupapi`** exposes this to the UI under `/api/v1/setup/`, mounted only on loopback listeners, with Host, header and Origin checks. Long steps (sign-in approval, discovery) run in the background and the UI polls their status.

All of these are interfaces over the AWS SDK, so the tests run against fakes; nothing in CI talks to AWS.

## Demo mode (`internal/demo`)

`--demo` swaps the real clientset for client-go's fake clientset seeded with a synthetic cluster that exhibits common failures (CrashLoopBackOff, OOMKilled, ImagePullBackOff, Unschedulable, CreateContainerConfigError, a failed Job, node pressure, NotReady node). Each failing Deployment has a rollout history and synthetic container logs (`scenarios.go`), so every RCA rule family has a story; the Job shows the `unknown` verdict. It supports offline demos, UI development and smoke tests. All demo data is labelled as synthetic.

## Web UI (`web/`)

React 19 + TypeScript built with Vite. No component library: a small set of components (`Page`, `StatusBadge`, filters) and one stylesheet keep the bundle small and easy to restyle. Views auto-refresh every 30 seconds. The namespace filter lives in the URL (`?ns=`) so views are linkable.

## Extending to later phases

| Phase | Where it plugs in |
|---|---|
| 2 – Diagnostics & RCA | Done: `internal/rca`, `internal/report`. New failure modes are new entries in `rules`. |
| 2 – "Explain this" | Register an `explain.Provider` (Bedrock, Azure OpenAI, Anthropic, local model); the UI button appears when `/api/v1/info` reports `explain: true`. |
| 3 – Assessments | Done: `internal/assess` (networking, security, configuration), `internal/fleet` and `connect.Manager.Fleet` (multi-cluster). New checks are an entry in `checks.go` plus a function in the area's file. |
| 4 – AI assistant | Natural-language questions answered over the same evidence bundles. |
| 5 – Remediation | `internal/remediate` with a separate opt-in RBAC role, an approval queue, dry-run previews and an audit log. The RCA `Fix` entries become proposed actions. |
