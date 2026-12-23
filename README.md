<p align="center"><img src="docs/brand/kvista-logo-light.svg" alt="K-Vista" width="240"></p>

# K-Vista

**Intelligent Kubernetes Operations**

K-Vista is a Kubernetes engineering accelerator. It connects to a cluster, assesses its health, diagnoses operational problems, identifies root causes and recommends (and, with explicit approval, executes) corrective actions.

It is built for DevOps, SRE and platform engineering teams who today troubleshoot by running a dozen `kubectl` commands and stitching the results together by hand. K-Vista runs those investigations for them, through a **web UI** and a **CLI** backed by the same Go engine.

> **Status: Phase 3.** Read-only cluster health with live views, AWS SSO/EKS onboarding, evidence-based root-cause analysis, networking/security/configuration assessments, a multi-cluster view, and Markdown/PDF reports. K-Vista does not modify your cluster.

## Upgrading from ClusterSight or Kurix

K-Vista was called ClusterSight, and before that Kurix. The command is now `kvista` (launcher `node kvista.cjs`), and `clustersight` and `kurix` commands no longer exist. Your setup carries over:

- If `~/.kvista` does not exist but `~/.clustersight` or `~/.kurix` does, K-Vista keeps using that folder in place, so your AWS sign-in, pasted STS keys, kubeconfig contexts and FinOps and Prometheus settings stay as they are. `CLUSTERSIGHT_HOME` and `KURIX_HOME` still work if `KVISTA_HOME` is not set.
- On first run it renames its own AWS sso-session and profiles from `clustersight` or `kurix` to `kvista` in those files, copies the AWS CLI's cached SSO sign-in to the new session name, and points kubeconfig contexts at the new `kvista` binary. Your own `~/.aws` and `~/.kube/config` are not changed.
- Re-run the desktop shortcut snippet below to get a K-Vista shortcut, and delete the old ClusterSight or Kurix one.
- The code now lives at https://github.com/magnuscloud/k-vista. The old kurix and clustersight addresses redirect there, so an existing clone keeps pulling without changes.

## Prerequisites

Check these before the first `node kvista.cjs ui`. Commands are for Windows PowerShell (open a **new** window after installing so PATH refreshes).

- [ ] **Git**: to clone and update. `winget install --id Git.Git -e`
- [ ] **Node.js 18+**: runs the `kvista.cjs` launcher. `winget install --id OpenJS.NodeJS.LTS -e`
- [ ] **Go 1.26+** (Go 1.21 or later also works: it downloads the version go.mod asks for): the launcher builds the engine on first run and after a `git pull` that changed code. `winget install --id GoLang.Go -e`
- [ ] **AWS CLI v2** *(EKS only)*: EKS tokens and SSM tunnels. `winget install --id Amazon.AWSCLI -e`
- [ ] **Session Manager plugin** *(private EKS clusters only)*: `winget install --id Amazon.SessionManagerPlugin -e`
- [ ] **AWS access** *(EKS only)*: an AWS SSO (IAM Identity Center) start URL, or a pasted STS session. A read-only role is enough (`ReadOnlyAccess` or `ViewOnlyAccess` + EKS read). For private clusters the role also needs `ssm:StartSession` on the bastion and `ssm:TerminateSession` on its own sessions.
- [ ] **Cluster RBAC**: the identity K-Vista uses (EKS access entry, `aws-auth` mapping, or your kubeconfig user) needs read-only access: `get`, `list`, `watch`, plus `get` on `pods/log`. K-Vista never writes.
- [ ] **Azure CLI** *(optional, AKS)*: only to create the kubeconfig and credentials for AKS. `winget install --id Microsoft.AzureCLI -e`, then `az aks get-credentials -g <rg> -n <cluster>`
- [ ] **metrics-server** *(optional, in the cluster)*: enables the CPU and memory usage views. Without it those views are empty and everything else works.
- [ ] **kubectl** *(optional)*: not used by K-Vista. Handy for running the suggested fixes yourself. `winget install --id Kubernetes.kubectl -e`
- [ ] **A kubeconfig** *(only if you skip Connect AWS)*: K-Vista uses your current context. No cluster? Run `node kvista.cjs ui --demo`.

Verify:

```powershell
git --version; node --version; go version
aws --version; session-manager-plugin --version   # EKS only
```

---

## Quick start

```bash
git clone https://github.com/magnuscloud/k-vista kvista && cd kvista
node kvista.cjs ui --demo        # try it with a built-in sample cluster
node kvista.cjs ui               # your current kubeconfig context
```

`ui` opens K-Vista in your browser at http://127.0.0.1:9100 (from WSL, your Windows browser). Already set up? Update and start:

```bash
git pull; node kvista.cjs ui
```

### Run it in the background

```bash
node kvista.cjs ui --background   # starts K-Vista with no window and returns; -b for short
node kvista.cjs stop              # stops it (--port if you started it on another port)
```

In the background K-Vista keeps running after you close the terminal, and writes its log to `state/ui.log` in K-Vista's folder (`~/.kvista`, or `KVISTA_HOME`). Running `ui` again while it runs just opens the browser; if the code has changed since, it restarts K-Vista on the new version.

### Update and Quit in the UI

The top bar has two buttons:

- **Update** checks `main` on GitHub for a newer K-Vista, lists what changed, and on **Update and restart** pulls it (fast-forward only), rebuilds and restarts. The page reloads by itself. If the build fails, your clone goes back to where it was and K-Vista keeps running the old version. It shows **Update (N new)** when it finds new commits; it checks a few seconds after start and then every 6 hours.
- **Quit** stops K-Vista (and any SSM tunnels it opened). Start it again with `node kvista.cjs ui` or your shortcut.

Update works only when K-Vista was started with `node kvista.cjs ui` from a git clone on branch `main` with no uncommitted changes to tracked files; otherwise the button explains what is in the way. It needs `git` on your PATH and uses your normal git sign-in without asking for a password. In a container (the Docker image or the in-cluster deployment) both buttons are hidden, because you update by deploying a newer image.

### Version

The version (now **0.6.0**) shows at the top of the UI, beside the name, as `v0.5.0`; hover it to see the commit. `node kvista.cjs --version` (or `version`) prints it with the commit it was built from, for example `kvista 0.5.0+029325f`. The Update dialog names the version waiting on `main`, and after an update the top of the page shows the new one.

The number is kept by hand in `internal/version/version.go`. Raise it with every change pushed to `main`: the third number for fixes, the second for features. End the commit subject with it in brackets, like `Add region picker (0.6.0)`.

The first run (and the first run after a `git pull` that changed the code) builds the engine, so you need **Go 1.26+** and **Node.js 18+** on your PATH. After that, start-up is instant.

No kubeconfig yet? Use **Connect AWS** in the UI (see [below](#connect-amazon-eks-through-aws-sso)): sign in with AWS SSO and K-Vista finds your EKS clusters and sets up access.

Tearing down a test cluster: `eksctl delete cluster` needs to reach the Kubernetes API, so turn public endpoint access back on first (`eksctl utils update-cluster-vpc-config --cluster <name> --public-access=true --approve`), or the delete fails with "cannot list Kubernetes Services … no such host".

---

## Desktop shortcut

`node kvista.cjs ui` starts K-Vista and opens your browser by itself, so a shortcut only has to run it from the repo folder.

**Windows (PowerShell).** Run this once from the repo folder. It puts a **K-Vista** icon on your Desktop that starts K-Vista in the background, with no terminal window left open:

```powershell
$repo = (Get-Location).Path
$lnk  = Join-Path ([Environment]::GetFolderPath("Desktop")) "K-Vista.lnk"
$sh   = (New-Object -ComObject WScript.Shell).CreateShortcut($lnk)
$sh.TargetPath       = (Get-Command node).Source
$sh.Arguments        = 'kvista.cjs ui --background'
$sh.WindowStyle      = 7
$sh.WorkingDirectory = $repo
$sh.IconLocation     = "$repo\docs\brand\kvista.ico,0"
$sh.Description      = "K-Vista - Intelligent Kubernetes Operations"
$sh.Save()
```

The icon is `docs/brand/kvista.ico` in the repo, so keep the repo where it is (move it and you re-run the snippet). If the icon still looks blank, press F5 on the Desktop or run `ie4uinit.exe -show` to refresh the icon cache. Re-running the snippet safely overwrites the old shortcut.

Double-click it: K-Vista starts in the background and the browser opens at http://127.0.0.1:9100. Double-click again later and it just opens the browser. Use **Quit** in the UI (or `node kvista.cjs stop`) to stop it, and **Update** to get the latest version. The first launch after an update takes longer while the engine is rebuilt.

- Prefer a terminal window you close to stop K-Vista? Set `TargetPath` to `cmd.exe`, `Arguments` to `'/k node kvista.cjs ui'`, and leave out `WindowStyle`.
- For the demo cluster, add `--demo` (`'kvista.cjs ui --background --demo'`).
- Prefer a taskbar pin? Right-click the shortcut, then **Show more options**, then **Pin to taskbar**.
- If you see "node is not recognized", install Node.js (see [Prerequisites](#prerequisites)) and open a new window.

**macOS.** Create `~/Desktop/K-Vista.command` with the lines below, then run `chmod +x ~/Desktop/K-Vista.command`. Double-click opens Terminal and starts K-Vista.

```bash
#!/bin/bash
cd "/path/to/kvista" && node kvista.cjs ui
```

**Linux.** Create `~/Desktop/kvista.desktop` (then right-click, **Allow launching**):

```ini
[Desktop Entry]
Type=Application
Name=K-Vista
Exec=node kvista.cjs ui --background
Path=/path/to/kvista
Terminal=false
```

On macOS and Linux you can also add `--background` to the `.command` file so the Terminal window can be closed.

**WSL.** Make the shortcut target `wsl.exe` with arguments `--cd /path/to/kvista -e node kvista.cjs ui` instead of `cmd.exe`, and keep that window open while you use K-Vista.

---

## Connect Amazon EKS through AWS SSO

K-Vista can set up cluster access for you, in the same way as Wayfinder: sign in once with your organisation's AWS SSO (IAM Identity Center), and K-Vista

1. lists the **AWS accounts and roles** your sign-in can use (you pick the role per account; a read-only one is enough),
2. scans every account and enabled region (or the regions you name) to find **which accounts have EKS clusters**,
3. **discovers the clusters** (version, status, public or private endpoint, whether your SSO role has an EKS access entry) and, for private clusters, **bastion hosts** reachable through AWS Systems Manager,
4. **configures access**: one kubeconfig context per cluster, plus an SSM port-forward tunnel through the bastion for private endpoints, which K-Vista opens itself when you connect.

### Prerequisites (where K-Vista runs)

| Tool | Needed for | Windows (PowerShell) |
|---|---|---|
| AWS CLI **v2** | EKS tokens (`aws eks get-token`) and SSM tunnels | `winget install --id Amazon.AWSCLI -e` |
| Session Manager plugin | Tunnels to private clusters | `winget install --id Amazon.SessionManagerPlugin -e` |

Open a new PowerShell window after installing. Sign-in and discovery work without them (K-Vista calls AWS directly); connecting to a cluster needs them. The **Connect AWS** page checks both. K-Vista also looks in the installers' default folders if they are not on PATH yet.

### In the UI

```powershell
node kvista.cjs ui
```

Open **Connect AWS** (also linked from the "No cluster connected" page):

1. **Sign in to AWS**, either way (or both):
   - **AWS SSO**: enter your start URL (e.g. `https://my-org.awsapps.com/start`) and the Identity Center region, then approve the code in the browser tab that opens.
   - **Paste STS credentials**: paste the temporary keys from your access portal's "Access keys" page (PowerShell, bash, cmd or credentials-file lines) or the JSON from `aws sts get-session-token`. K-Vista checks them with `sts:GetCallerIdentity` and keeps them in `~/.kvista/aws/credentials` (readable only by you). Paste fresh ones when they expire.
2. **Choose accounts and roles**: untick accounts to skip, pick the role, and choose every enabled region or a list.
3. **Discover**: a progress bar shows accounts and regions scanned. Results are grouped by account, with endpoint type, access entry, recommended access and the best bastion candidates (with their SSM status).
4. **Configure**: pick Direct or SSM tunnel and a bastion per cluster (or type another instance ID), then **Configure**, and **Connect**. The topbar's cluster picker switches between contexts at any time.

### From the CLI

```powershell
node kvista.cjs aws login --start-url https://my-org.awsapps.com/start --region eu-west-1
node kvista.cjs aws sts --name sandbox --file keys.txt            # or pasted STS credentials (stdin without --file)
node kvista.cjs aws accounts --role 111122223333=ReadOnlyAccess    # optional: choose roles, --only / --skip accounts
node kvista.cjs aws discover                                       # or --regions eu-west-1,us-east-1
node kvista.cjs aws configure --all                                # or name clusters; --bastion <cluster>=i-0123...
node kvista.cjs contexts
node kvista.cjs health --context "acme-prod/eu-west-1/payments"   # opens the SSM tunnel if the cluster needs one
```

To use the same contexts with kubectl:

```powershell
$env:KUBECONFIG = "$HOME\.kvista\kubeconfig"
node kvista.cjs tunnel "acme-prod/eu-west-1/payments"              # private clusters: keep this running in another window
kubectl --context "acme-prod/eu-west-1/payments" get nodes
```

### How bastion hosts are found

For a cluster whose API endpoint is private (or public but limited to some networks), K-Vista lists the region's EC2 instances and their SSM agent status (read-only) and ranks candidates:

1. tagged `kvista:bastion=true` (set this tag to choose one explicitly),
2. a Name or tag containing `bastion` or `jump`,
3. otherwise any instance in the cluster's VPC with an online SSM agent that is not a worker node.

Instances in the cluster's VPC, with SSM `Online` and running, rank first. The tunnel is `aws ssm start-session --document-name AWS-StartPortForwardingSessionToRemoteHost` to the API server on port 443, on a fixed local port per cluster (from 16443). The kubeconfig points at `https://127.0.0.1:<port>` with `tls-server-name` set to the real endpoint, so the certificate is still verified. No SSH keys and no inbound ports.

### What K-Vista stores, and what it needs

| File | Contents |
|---|---|
| `~/.kvista/kubeconfig` | Contexts named `<account>/<region>/<cluster>`. Tokens come from `kvista aws token`, which runs `aws eks get-token` |
| `~/.kvista/cache/eks-tokens/` | EKS tokens reused until a minute before they expire (about 15 minutes), so each command skips the AWS CLI's 1–2 s start. Cleared on sign-out and new credentials |
| `~/.kvista/aws/credentials` | Pasted STS credentials only, readable only by you |
| `~/.kvista/aws/config` | An `[sso-session kvista]` and one profile per account and role. No secrets |
| `~/.kvista/aws/setup.json` | Start URL, chosen roles, discovered accounts, clusters and bastions. No secrets |
| `~/.aws/sso/cache/<sha1("kvista")>.json` | The SSO token, cached where the AWS CLI caches it, so one sign-in serves K-Vista and the AWS CLI |

Your own `~/.aws/config` and `~/.kube/config` are never read for AWS or changed, and access keys in your shell are ignored. Set `KVISTA_HOME` to keep K-Vista's files somewhere else. `CLUSTERSIGHT_HOME` and `KURIX_HOME` are still read when `KVISTA_HOME` is not set.

AWS permissions used by the chosen role (all covered by `ReadOnlyAccess` or `ViewOnlyAccess` + EKS read): `ec2:DescribeRegions`, `eks:ListClusters`, `eks:DescribeCluster`, `eks:ListAccessEntries`, `ec2:DescribeInstances`, `ssm:DescribeInstanceInformation`; to connect, `ssm:StartSession` on the bastion (and `ssm:TerminateSession` on your own sessions, so tunnels K-Vista closes do not stay Active), and a Kubernetes RBAC mapping (EKS access entry or `aws-auth`) for the role.

**FinOps live prices** (optional, both read-only and covered by `ReadOnlyAccess`): `pricing:GetProducts` (the AWS Price List, always called in us-east-1) for On-Demand prices and `ec2:DescribeSpotPriceHistory` for Spot nodes. K-Vista asks once per instance type and region and keeps the answer for 24 hours in `$KVISTA_HOME/finops-prices.json`, so it adds a handful of calls a day, not one per page view. If the role may not call them, or the cluster was not added with Connect AWS, K-Vista uses its built-in us-east-1 price table (with a regional factor) and says so on the Pricing page. Azure prices come from the public Azure Retail Prices API and need no sign-in.

Price order: live price (cached 24 h), then the last live price K-Vista saved (shown with its date), then the built-in table (`internal/finops/prices.json`, shown with its date), then an estimate from vCPU and memory. Before a release run `make refresh-prices` (`go run ./cmd/refreshprices`, needs AWS credentials with `pricing:GetProducts`; `-dry-run` shows changes without writing) to refresh that table.

---

## Use a folder of kubeconfig files

Instead of signing in through Connect AWS, you can point K-Vista at a folder of kubeconfig files, for example the one Wayfinder writes (`~/.wayfinder/kubeconfigs`, one file per client and cluster). While a folder is set, K-Vista lists and connects to **only the clusters in it**: the Clusters page, the cluster switcher and every CLI command. Your own kubeconfig (`~/.kube/config` or `KUBECONFIG`) and the clusters set up through Connect AWS (`~/.kvista/kubeconfig`) are left out until you stop using the folder; Connect AWS still saves them, and its page says they are hidden. There is no sign-in button: each file brings its own sign-in.

- **In the UI:** Manage, then **Kubeconfig folder**. Type or paste the folder's full path (in Windows Explorer, Shift + right-click the folder and choose "Copy as path"), or press **Use Wayfinder's folder** when K-Vista finds it. The choice is kept in `$KVISTA_HOME/kubeconfig-folder.json` for the next start, and **Stop using it** forgets it.
- **From the command line:** `node kvista.cjs ui --kubeconfig-dir <folder>`, `kvista <command> --kubeconfig-dir <folder>`, or set `KVISTA_KUBECONFIG_DIR`. A flag or variable wins over the saved choice for that run. `--kubeconfig <file>` uses that one file instead of the folder for that run (it can't be given together with `--kubeconfig-dir`).

How the files are read:

- A folder with no usable kubeconfig in it gives no clusters (K-Vista does not fall back to your own kubeconfig), and the Kubeconfig folder page and the "No cluster connected" page say why.
- Every file directly in the folder is read; subfolders, hidden, temporary (`.tmp`, `.bak`, `~`) and non-kubeconfig files are skipped, and the page says why.
- Each cluster is named after its file: `acme--prod-eks.yaml` gives `acme--prod-eks`, and a file with several contexts gives `file/context`. Two files that both call their cluster `default` stay apart.
- Relative certificate and command paths are relative to the file. The files are only read, never changed.
- Clusters that sign in by running `aws`, `az` or `gcloud` (as Wayfinder's do) still need that sign-in to be valid on this machine.
- A private cluster that Wayfinder reaches through an SSM tunnel points at `https://localhost:<port>` and answers only while its tunnel is open (`node wayfinder.cjs kube <account> <cluster>`). When nothing answers there, K-Vista says so and tells you to open the tunnel in Wayfinder.
- **Opening a closed tunnel from K-Vista.** On the Kubeconfig folder page, a cluster whose tunnel is closed shows **Open tunnel**. Choosing it asks Wayfinder to open that one cluster's tunnel: K-Vista runs Wayfinder's own `kube` command (`node wayfinder.cjs --home <home> kube <account> <cluster> --pause`) in a new console window, waits until Wayfinder has rewritten the cluster's kubeconfig and the tunnel's local port answers, then connects. Keep that window open while you use the cluster: closing it closes the tunnel. If the AWS sign-in has lapsed, Wayfinder signs in in that window. Only the cluster you pick is opened.
  - **Production accounts** (marked prod in Wayfinder) need a reason for every connection. K-Vista asks you for it and passes it to Wayfinder with `--reason`, which records it in Wayfinder's audit log and on the SSM session, as when you connect in Wayfinder. K-Vista never makes one up.
  - **Finding Wayfinder.** K-Vista finds `wayfinder.cjs` and Node from the running Wayfinder UI (`<home>/state/ui.json`), so start the Wayfinder UI first. If it cannot, enter the path of `wayfinder.cjs` on the page (kept in `$KVISTA_HOME/wayfinder.json`) or set `KVISTA_WAYFINDER`. K-Vista does not use Wayfinder's web UI or change Wayfinder's files; Wayfinder itself writes the kubeconfig.
  - **Open all tunnels** opens every closed tunnel in the folder, one cluster after another (each waits for its tunnel before the next starts, so Wayfinder gives each its own local port), each in its own Wayfinder window. Production clusters are gathered and asked for one reason, used for each of them. It does not connect; choose Open on the cluster you want.
  - **Shared port 16443.** Wayfinder writes port 16443 into every tunnel cluster's file (after each sign-in, and when a tunnel opens on a free 16443), so while one tunnel holds 16443 the other files point at it. Those clusters show **Port shared, tunnel closed**: the answer on 16443 comes with another cluster's certificate. Open tunnel fixes it: Wayfinder gives the new tunnel a free port, K-Vista waits until this cluster's own certificate answers there, and keeps using that port while its window is open, even after a later sign-in rewrites the file at 16443 (only K-Vista's copy in memory changes, never the file).
  - The new window works on Windows. On macOS and Linux K-Vista shows the command to run in a terminal instead.
- The page's **Sign-in** column shows, for each cluster, the result of a read-only background check: Signed in, Sign-in expired (the `aws`/`az` command failed), Tunnel closed (nothing answers on the local tunnel port), Unreachable, No access (the API server refused the role), Sign-in tool missing, or Checking. Failed checks are tried again after a minute while the page is open.
- The **Valid until** column shows, for clusters that sign in with an AWS SSO profile, when that sign-in ends. K-Vista finds the profile in the kubeconfig (`AWS_PROFILE` in the command's env, or `--profile`), looks it up in `~/.aws/config` (or `AWS_CONFIG_FILE`; on Windows `%USERPROFILE%\.aws`), and reads `expiresAt` from the matching file in `~/.aws/sso/cache`. Tokens are never read out or shown. With an `sso-session` the AWS CLI renews the token by itself until the SSO session ends, which IAM Identity Center sets and does not save on the machine, so the column says it renews. Access keys, Azure, Google Cloud and other sign-ins show a dash.

---

## Vision

K-Vista is positioned as an **intelligent Kubernetes operations platform**: Web UI, CLI, diagnostics, root cause analysis, cluster health, AI assistance and approval-based remediation. AI is a capability within the platform, not the whole product.

The centrepiece is **Root Cause Analysis (RCA)**. An engineer reports *"my application is unavailable in the dev cluster"*, selects the workload, and K-Vista investigates: container restarts, logs, configuration, recent rollouts and events. It then produces a report with the problem, the evidence, the probable root cause and a recommended action.

Two principles guide the design:

1. **Evidence first.** Diagnoses are built from real Kubernetes state: events, logs, resource specs and status. When AI is added, it explains that evidence; it never invents a root cause.
2. **Humans approve every change.** Every write operation (restart, scale, rollback, delete, apply) requires explicit approval, and is auditable.

### Capabilities (target)

| # | Capability | Examples |
|---|---|---|
| 1 | Cluster health assessment | Node readiness and pressure, pod status and restarts, namespace health, deployment availability, resource utilisation |
| 2 | Workload troubleshooting | CrashLoopBackOff, ImagePullBackOff, Pending, OOMKilled, failed rollouts, failing probes, scheduling failures |
| 3 | Networking diagnostics | Service endpoints, DNS, Ingress, NetworkPolicy analysis, service-to-service connectivity |
| 4 | Log and event analysis | Collect logs and events, find recurring errors, correlate with failures, summarise |
| 5 | Configuration and security | Requests/limits, privileged and root containers, RBAC, quotas, SecurityContext, NetworkPolicy coverage |
| 6 | Automated remediation | Restart, scale, delete stuck pods, roll back, generate corrected YAML, all approval-gated |

## Roadmap

| Phase | Focus | Deliverables | Status |
|---|---|---|---|
| **1 – MVP** | Visibility | Cluster health, nodes, pods, deployments, events with live updates (Web UI + CLI, read-only) | ✅ Done |
| 1 – Onboarding | Access | AWS SSO sign-in, EKS cluster discovery, private clusters through a bastion | ✅ Done |
| 2 – Diagnostics & RCA | Evidence and cause | Logs, events, status, rollout diff and related objects; deterministic rules with confidence and cited evidence; suggested fixes | ✅ Done |
| 2 – Reports | Sharing | Exportable PDF / Markdown cluster health and RCA report | ✅ Done |
| 2 – "Explain this" | Early AI | AI summary grounded only in the RCA evidence bundle; the interface is in place, hidden until an AI endpoint is configured | Interface ready |
| 3 – Assessments | Breadth | Networking, security/RBAC and configuration assessments (37 checks with cited evidence); multi-cluster view | ✅ Done |
| 4 – AI assistant | Assistance | Full natural-language troubleshooting assistant over the evidence | Planned |
| 5 – Automation | Remediation | Approval-based remediation with an audit log | Planned |

---

## Root-cause analysis

Open **Root cause** in the UI (or *Find root cause* on any failing workload), or run `kvista rca <namespace>/<workload>`. K-Vista works in four steps, and every conclusion points back to real cluster data:

1. **Detect.** The workload's pods and status show the symptom (CrashLoopBackOff, OOMKilled, ImagePullBackOff, Pending, ...).
2. **Collect evidence.** The current and previous container logs, with the error lines picked out; the Warning events; pod and container status (exit codes, OOM, probe failures); the rollout history with a diff of what the latest revision changed (image, env vars, ConfigMap and Secret references, resources, probes); and related objects (Services and their endpoints, referenced ConfigMaps, the *names* of a Secret's keys, volume claims, the node, and any host the logs mention, looked up against the cluster's Services).
3. **Match rules.** Deterministic rules test hypotheses against that evidence. For example: *the logs show `no such host` for `payments-db-v2`, no such Service exists, and the last rollout changed `DB_HOST` to it*, so the probable cause is a bad DB endpoint from the latest deploy (High confidence). Each cause cites the exact log lines, events or diff entries it rests on. If nothing matches, the verdict is **unknown**: K-Vista does not guess.
4. **Recommend.** Each cause carries suggested fixes, such as `kubectl rollout undo ... --to-revision=3`. They are text only; K-Vista never runs them (approval-based remediation is Phase 5).

Rules cover image pulls (bad tag, credentials, network, a tag changed by the rollout), missing ConfigMaps/Secrets/keys, OOMKilled (including a limit lowered by the rollout), scheduling (requests, selectors, taints, pod limits), volume claims, quota/admission, unreachable dependencies (DNS, missing Service, no ready endpoints, wrong port), application startup errors, exit codes 126/127/139, node problems and evictions, failing probes, and stuck rollouts.

No AI is involved. **Explain this** is an optional extension point (`internal/explain`): a provider receives only the RCA evidence bundle, so it can restate the findings but not invent causes. The button stays hidden until an AI endpoint is configured; none is bundled.

```bash
kvista rca application-dev/payment-service          # table output with causes, evidence and fixes
kvista rca analytics/job/ledger-reconcile-29071440   # <namespace>/<kind>/<name>
kvista rca application-dev/payment-service -o md     # or -o json
kvista report --format pdf --out kvista-report.pdf    # cluster health + RCA of every failing workload
kvista report application-dev/payment-service        # one workload's RCA as Markdown
```

In `--demo` mode the sample cluster has a story for each rule family: a bad `DB_HOST` shipped in the latest rollout (`payment-service`), a halved memory limit (`notification-worker`), an image tag typo (`report-generator`), a renamed Secret key (`checkout-service`), a request no node fits (`spark-driver`), and a Job whose failure no rule explains (`ledger-reconcile-*`), which shows the *unknown* verdict.

## What changed (timeline)

The root-cause page has a **What changed** card: a timeline of the workload's last 1, 7 or 30 days (up to 90 through the API), newest first, read from the cluster and the cloud **when you open it**. K-Vista keeps no history of its own: there are no snapshots or history files on your computer, so the answer is the same from any machine that can reach the cluster.

It brings together, each with its time:

- **Rollouts.** Every ReplicaSet or ControllerRevision revision, with what it changed (image, env vars, ConfigMap and Secret references, resources, probes), and who last edited the workload (from `managedFields`: `kubectl`, Helm, Argo CD, ...).
- **Pods.** Each container's last termination (OOMKilled, exit code, restart count) and when pods stopped or started being ready or could not be scheduled.
- **Conditions and autoscaling.** When the Deployment lost availability or stopped progressing, Job results, HorizontalPodAutoscaler scaling and limits.
- **Config.** When the ConfigMaps and Secrets the pods use were created or last changed, and by whom. Only times are read out, never values.
- **Events.** All events about the workload, its pods and related objects, plus Warning events on its nodes. Kubernetes keeps events for about an hour by default, so older ones are gone.
- **Nodes.** When each node the pods run on joined, went NotReady, was tainted or cordoned.
- **Prometheus** *(if the cluster runs it)*: container restarts and unavailable replicas over the window, which shows when restarts began even after events expired.
- **AWS CloudTrail** *(EKS)*: write calls on the EKS cluster and its node groups, the node instances and their Auto Scaling groups (`cloudtrail:LookupEvents`, the last 90 days).
- **Azure Activity Log** *(AKS)*: writes on the AKS cluster and its node resource group (needs K-Vista's own Azure sign-in).

K-Vista works out **when the problem began** (the oldest unhealthy pod's failure, the Deployment's lost availability or, with Prometheus, the start of the restarts) and marks the changes in the 6 hours before it as suspects, with a one-line summary such as *"The problem started about 3h ago. One change landed shortly before it: revision 4 changed image web:1 → web:2."* A source that cannot be read (no Prometheus, no permission, no cloud sign-in) is listed with the reason; the rest of the timeline still shows.

**Cloud sign-in for the timeline.** For EKS, K-Vista uses the AWS sign-in it already has for that cluster (Connect AWS), or, for a kubeconfig that runs `aws eks get-token`, asks the AWS CLI for that profile's credentials (`aws configure export-credentials`, AWS CLI 2.9 or later). The credentials stay in memory. For AKS it uses K-Vista's own Azure sign-in (Manage > Kubeconfig folder > Azure sign-in); clusters reached through `kubelogin` without it show the Activity Log as not used. Container Insights (CloudWatch) and Azure Log Analytics are not read yet.

**Read-only permissions the timeline uses**, beyond those of root-cause analysis:

| Where | Permission |
|---|---|
| Kubernetes | `get`/`list` on `replicasets`, `controllerrevisions`, `horizontalpodautoscalers`, `jobs`, `nodes`, `events`, `persistentvolumeclaims`, `configmaps`, and `get` on the `secrets` the pods reference (to read when they changed; values are never shown). Without a permission the matching part is skipped and named. |
| AWS | `cloudtrail:LookupEvents` (in `ReadOnlyAccess`; not in `ViewOnlyAccess`) |
| Azure | `Microsoft.Insights/eventtypes/values/read` on the subscription or resource groups (in `Reader`) |

**Issue age.** Every finding says how long it has been going on, from timestamps the cluster keeps: when the oldest affected pod stopped being ready or started failing, when a node went NotReady, when a claim was created, when a Job failed or a CronJob last succeeded, or when the first matching event was seen. When the cluster only shows that it is at least that old (for example a pod whose first failure was not recorded), the age reads like *for 3h+*. Grouped issues show the age of their oldest member.

```bash
curl 'http://localhost:8080/api/v1/timeline?namespace=application-dev&kind=Deployment&name=payment-service&days=7'
```

## What to fix first

A large cluster can produce hundreds of findings for a handful of real problems. K-Vista groups and ranks them so the few that matter come first:

- **Grouped by root cause.** Health findings that share a cause become one issue: Pending volume claims (and the pods waiting on them) on a StorageClass that does not exist, pods that cannot pull the same image, workloads missing the same Secret or ConfigMap, pods that no node has room for, failed runs of the same dated Job, NotReady nodes. Assessment findings are grouped by check and namespace, so *NET-15* on 40 namespaces or *SEC-07* on 1,000 workloads reads as a few issues, not a wall. *Every finding* still shows them one by one.
- **Ranked by impact (0 to 100).** Severity, whether the namespace is production, the kind of problem (lost or pending data and NotReady nodes first, then things broken now, then risks, then hygiene), and how many objects share it. A Pending claim in production ranks above a Service with no pods in dev.
- **Fix first.** The Overview lists the top 10 issues across health and the assessment, each linking to its detail. When scores tie, the more severe issue comes first, then what is failing now before what the assessment found.

**How production is told from non-production.** The namespace decides first: an `env`, `environment`, `app.kubernetes.io/environment` or `stage` label, then words in its name (`prod`, `production`, `prd`, `live` are production; `dev`, `test`, `qa`, `uat`, `stage`, `staging`, `sandbox`, `preprod`, `nonprod` and similar are not). When the namespace says nothing, the cluster's context name is read the same way (`helios-prod-001` is production). Anything still unclear ranks between the two. Label your namespaces with `env: prod` for the most accurate ranking.

## Cutting the noise

- **System namespaces are hidden by default.** Findings in `kube-*`, `*-system`, `tigera-operator`, `calico-system`, `amazon-cloudwatch` and `cert-manager` are left out of Fix first, the root-cause list, the assessment and Diagnose until you tick *System namespaces*. A note says how many are hidden. A system problem never makes the whole cluster Critical on its own; it counts as Warning.
- **Acknowledge or suppress.** Every issue has a menu to acknowledge it (it stays, dimmed, and leaves Fix first) or suppress it (it is hidden), for 7, 30 or 90 days or until undone. Marks expire by themselves and are listed under *Acknowledged and suppressed*, where each can be undone. They are kept in this browser's local storage, per cluster: nothing is written to the cluster, and another browser or computer starts clean.
- **Scaled-to-zero workloads.** A Service with no pods is not flagged (NET-01) when its selector matches a Deployment or StatefulSet scaled to 0, a CronJob, or a Job between runs. A note counts them.
- **Old failures fade.** A failed Job counts as Critical only in its first day, then Warning. After 7 days it is marked *stale*: it ranks low, stays out of Fix first and Diagnose (unless you show stale ones) and does not set the cluster's status. A failed Job whose CronJob has since succeeded is not reported.
- **CronJobs show their current state.** A failed CronJob run says what the CronJob is doing now, for example "Now: runs on schedule 0 * * * *, last scheduled 2h ago, last success 5 days ago", or that it is suspended (which also makes it stale).

## Assessments and the multi-cluster view

**Networking** and **Security** in the UI (or `kvista assess`) run 37 read-only checks, each finding citing the fields or events it is based on:

| Area | What K-Vista checks |
|---|---|
| Networking | Service selectors that match no pod, Services with no ready endpoints, target ports the pods do not expose, LoadBalancers with no address or open to every source, cluster DNS (kube-dns) down or single-replica, Ingress backends that are missing, use a wrong port or have no endpoints, unknown IngressClasses, missing TLS Secrets, conflicting host/path, namespaces without NetworkPolicy, policies that select nothing, Services cut off by deny-all policies |
| Security and RBAC | Privileged containers, host network/PID/IPC, hostPath (root and runtime sockets are High), dangerous capabilities, root UID, non-root not enforced, Restricted baseline gaps, workloads running with cluster-admin, cluster-admin and wildcard grants, cluster-wide Secret read, escalate/bind/impersonate, bindings to anonymous or all users |
| Configuration | Missing requests and memory limits (LimitRange defaults count), Service backends without a readiness probe, `latest`/untagged images, namespaces without a ResourceQuota, quotas at 90% or full, namespaces without a Pod Security `enforce` level |

System namespaces (`kube-*`, `*-system`) and the platform's own RBAC are left out unless you tick *System namespaces* (`--include-system`). TLS Secrets are checked for existence only.

**Clusters** (or `kvista clusters`) shows every context side by side: status, nodes, pods, health findings and assessment counts. *Scan all clusters* reads each one in the background, reusing open connections and opening (then closing) SSM tunnels for private EKS clusters; it never switches the cluster you are using. *Open* switches to a cluster.

```bash
kvista assess                                    # all areas
kvista assess --area security -o json            # one area, machine-readable
kvista clusters                                  # every context, side by side
kvista report --scope assessment --format pdf --out assessment.pdf
```

The health report (`kvista report`, *Export* in the UI) now includes the assessment. In `--demo` mode the sample cluster has a finding for almost every check, and the Clusters page shows two more synthetic clusters: a hardened staging cluster that passes everything and a production cluster with a NotReady node and a privileged log shipper.

---

## Resource explorer

The **Explorer** tab is a k9s-style browser, read-only. It lists every resource type the cluster serves, custom resources (CRDs) included, grouped by API group, with the same columns `kubectl get` shows (tick **Wide** for the extra ones). Filter by namespace, search any column, and open any object for a **Describe** view (status, conditions, containers, related pods, events), its **YAML** (Secret values are never shown, only their sizes; `managedFields` are hidden unless asked for), and, for pods, live **Logs**: follow, previous container, timestamps, tail size, search or filter, download.

Built for slow private clusters: types are discovered once and cached for two minutes, each list is one page of 500 read on demand ("Load more"; a search reads further pages server-side, up to 5,000 objects), no informers are started for these types, and log streams are capped at eight at a time. Exec, port-forward and edits are not part of K-Vista yet; they arrive with approval-based remediation.

| Endpoint | Returns |
| --- | --- |
| `/api/v1/explore/types` | Every resource type served |
| `/api/v1/explore/list?type=&namespace=&q=&limit=&continue=` | One page of objects as a table |
| `/api/v1/explore/describe?type=&namespace=&name=` | Describe view |
| `/api/v1/explore/yaml?type=&namespace=&name=&managed=1` | The object as YAML |
| `/api/v1/logs?namespace=&pod=&container=&follow=1&previous=1&timestamps=1&tail=` | Log stream (Server-Sent Events) |

## Architecture

```
┌──────────────────────────┐   ┌──────────────────────────┐
│   Web UI (React + TS)    │   │       CLI (Cobra)        │
└────────────┬─────────────┘   └────────────┬─────────────┘
             │ HTTP/JSON (read-only)        │ in-process
┌────────────▼──────────────────────────────▼─────────────┐
│                   K-Vista Engine (Go)                     │
│  API server · Inspector (Phase 1)                       │
│  Diagnostic orchestrator · Rule engine · RCA (Phase 2+) │
└────────────┬────────────────────────────────────────────┘
             │ client-go (kubeconfig or in-cluster SA, bounded by RBAC)
┌────────────▼────────────────────────────────────────────┐
│     Kubernetes clusters: EKS · AKS · GKE · on-prem      │
└─────────────────────────────────────────────────────────┘
```

| Component | Technology |
|---|---|
| Core engine | Go 1.27 |
| Kubernetes integration | client-go |
| CLI | Cobra |
| Frontend | React 19 + TypeScript, Vite |
| Metrics (Phase 2+) | Metrics Server / Prometheus |
| Logs (Phase 2+) | Kubernetes API / Loki |
| AI explanations (Phase 2+) | Pluggable LLM integration |
| Packaging | Single binary with embedded UI, Docker image, Kubernetes manifest (Helm planned) |
| Authentication | Kubernetes RBAC / cloud IAM via kubeconfig |

See [docs/architecture.md](docs/architecture.md) for the code layout and design decisions.

---

## Getting started

### Prerequisites

- Go 1.26+
- Node.js 22+ (only to build the UI)
- A kubeconfig with read access to a cluster, **or** use `--demo` to try K-Vista with a built-in synthetic cluster

### The launcher

`kvista.cjs` is a single file with no npm packages, in the same style as Wayfinder's `wayfinder.cjs`. It builds `bin/kvista` when it is missing or older than the source, then runs it.

```bash
node kvista.cjs ui [--background] [--port 9100] [--no-browser] [--demo] [--context <name>] [--kubeconfig <file>] [--kubeconfig-dir <folder>] [--verbose]
node kvista.cjs stop [--port 9100]     # stop a running K-Vista (background or not)
node kvista.cjs health                 # any engine command is passed through
node kvista.cjs pods -n payments --unhealthy
node kvista.cjs build [--force] [--out <file>]
node kvista.cjs help
```

The launcher stays running beside the engine: when you press **Update**, the engine builds the new version into `bin/kvista-next` while it keeps serving, then exits with code 75 and the launcher swaps the binary in and starts it again (this also works on Windows, where a running `.exe` can't be overwritten). **Quit** makes the engine exit with code 0 and the launcher ends too.

The default port is 9100, so K-Vista and Wayfinder (9000) can run side by side. The terminal stays quiet apart from the URL and real errors; add `--verbose` to log every API request and cluster error.

### Build with make

> A plain `go build` embeds whatever is already in `web/dist`. Use `make build` (or the launcher) so the UI is rebuilt too; otherwise new pages such as **Root cause** are missing.

```bash
make build          # builds the UI and a single binary at bin/kvista with the UI embedded
make build-go       # Go binary only (API works; UI shows a notice if not built)
```

### Try it without a cluster

```bash
make demo           # http://127.0.0.1:8080, synthetic data with common failure modes
./bin/kvista health --demo
```

### Use with a real cluster

K-Vista uses your current kubeconfig context by default (`$KUBECONFIG` or `~/.kube/config`).

```bash
./bin/kvista serve                                  # web UI at http://127.0.0.1:8080
./bin/kvista serve --context my-eks-dev --addr 127.0.0.1:9090
```

### CLI

```bash
kvista health                      # overall assessment with findings
kvista nodes                       # readiness, pressure conditions, capacity
kvista pods -n payments            # pods in one namespace (default: all)
kvista pods --unhealthy            # only pods that need attention
kvista deployments                 # availability per deployment
kvista events -w --limit 20        # most recent Warning events
kvista rca payments/checkout       # probable root cause, with evidence and fixes
kvista assess --area network       # networking, security or config checks with evidence
kvista clusters                    # every context: health and assessment side by side
kvista report --format pdf --out report.pdf   # exportable health, RCA and assessment report
kvista health -o json              # machine-readable output for any command
kvista version                     # or kvista --version
```

Global flags: `--kubeconfig`, `--kubeconfig-dir`, `--context`, `-o table|json` (`rca` also takes `md`), `--timeout`, `--demo`.

### Live updates

The UI updates as the cluster changes. The engine watches nodes, pods, deployments and events with client-go informers (one LIST, then WATCH) and tells the browser which kinds changed over a Server-Sent Events stream; the open view re-fetches within about a second, rows whose status changed flash briefly, and a **Live** indicator shows the stream is connected. If the stream is unavailable the UI falls back to refreshing every 30 seconds. Watching needs only the `watch` verb, so K-Vista stays read-only. In `--demo` mode the sample cluster changes every few seconds so you can see this in action.

### REST API

All endpoints are `GET`. Any other method returns `405`, except the local setup and app APIs below.

| Endpoint | Description |
|---|---|
| `/api/v1/info` | Version and mode |
| `/api/v1/health` | Cluster health summary, namespaces and findings |
| `/api/v1/nodes` | Nodes |
| `/api/v1/pods?namespace=` | Pods |
| `/api/v1/deployments?namespace=` | Deployments |
| `/api/v1/events?namespace=&type=Warning&limit=` | Events, newest first |
| `/api/v1/watch` | Live change stream (Server-Sent Events): which kinds changed, no cluster data |
| `/api/v1/rca?namespace=&kind=&name=` | Root-cause analysis of one workload (`kind` optional) |
| `/api/v1/timeline?namespace=&kind=&name=[&days=7]` | What changed for one workload, read from the cluster and cloud now (`days` 1 to 90) |
| `/api/v1/report?format=md\|pdf[&namespace=&kind=&name=]` | Download the health report with RCAs and the assessment, or one workload's RCA |
| `/api/v1/report?format=md\|pdf&scope=assessment[&area=&system=1]` | Download the assessment report |
| `/api/v1/assess?[area=network\|security\|config][&system=1]` | Networking, security and configuration findings with evidence |
| `/api/v1/clusters[?scan=1]` | Every context's health and assessment summary; `scan=1` starts a background scan |
| `/healthz` | Liveness |

The **setup API** (`/api/v1/setup/...`: AWS sign-in, discovery, writing kubeconfig, switching context) is mounted only when K-Vista listens on a loopback address. It accepts requests only with a loopback `Host`, and its `POST`s need an `X-KVista-Request: 1` header and a JSON body, which other websites cannot send. It writes K-Vista's own files on your machine, never to a cluster.

The **app API** (`GET /api/v1/app` for status; `POST /api/v1/app/quit`, `/api/v1/app/update/check` and `/api/v1/app/update/apply`) backs the Quit and Update buttons. Its `POST`s have the same loopback-only checks as the setup API, and Quit and Update are refused when K-Vista listens on a non-loopback address or runs in a container. Quit and Update also need `{"confirm": true}` as the body; the UI sends it only from the confirm button of its Quit and Update dialogs, and `node kvista.cjs stop` sends it for you.

**Protection from other websites.** Every `/api/` request, reads included, is refused with `403` when:

- its `Host` is not `localhost`, an IP address or a name given with `--allowed-host` (or `KVISTA_ALLOWED_HOSTS`, comma-separated; `*` turns this check off). A page that points its own DNS name at 127.0.0.1 (DNS rebinding) still sends its own name, so it can't read or call the API.
- the browser marks it as coming from another site or origin (`Sec-Fetch-Site`, `Origin`).
- it is not a `GET` or `HEAD` and lacks `X-KVista-Request: 1` and a JSON body.

The UI served by K-Vista and the Vite dev server (`npm run dev`, which proxies `/api` with the browser's own `Host`) pass these checks. If you put K-Vista in a cluster behind an Ingress name instead of `port-forward`, start it with `--allowed-host <that name>`.

### Run inside a cluster

```bash
make docker IMAGE=<registry>/kvista:0.5.0 && docker push <registry>/kvista:0.5.0
# edit the image in deploy/kubernetes/kvista.yaml, then:
kubectl apply -f deploy/kubernetes/kvista.yaml
kubectl -n kvista port-forward svc/kvista 8080:80
```

The bundled ClusterRole grants only `get`, `list` and `watch` (plus `get` on `pods/log` for root-cause analysis). It does not grant access to Secrets; see the comment in the manifest.

### Develop

```bash
./bin/kvista serve --demo          # terminal 1: API on :8080
cd web && npm install && npm run dev   # terminal 2: UI on :5173 with hot reload, proxied to :8080
make test                         # Go and UI tests
make lint
```

---

## Security model

- **Read-only by construction.** The engine issues only GET/LIST calls (and reads logs); the HTTP server rejects all non-GET methods; the in-cluster role has no write verbs. RCA fixes are suggestions only.
- **Secret values never leave the cluster.** Root-cause analysis lists only the *names* of a Secret's keys; env vars from Secrets appear as references, and values whose names look sensitive (passwords, tokens) or URLs with credentials are masked even when they come from a ConfigMap or plain env. Credentials written in log lines, events and container messages (`password=...`, URLs with a password, Authorization headers, common token formats) are masked in root-cause analysis, the timeline and exported reports; a password written as plain prose cannot be recognised. The live **Logs** view shows the log as it is.
- **Bounded by your RBAC.** K-Vista acts with the identity in your kubeconfig (or its service account), so it can never see more than you can.
- **Local by default.** `kvista serve` binds to `127.0.0.1`. Expose it deliberately, behind your own authentication, if you need to. The AWS setup API is only offered on loopback addresses.
- **No stored secrets.** AWS access uses short-lived SSO role credentials held in memory and EKS tokens from `aws eks get-token`; the only secret on disk is the SSO token in the AWS CLI's own cache. Nothing secret is ever written to the repository.
- **Future writes are approval-gated.** Remediation (Phase 5) will be a separate, opt-in module with its own RBAC role, explicit per-action approval and an audit log.

## Repository layout

```
kvista.cjs            Launcher: node kvista.cjs ui (builds on demand, opens the browser)
test/                Launcher tests (node:test)
cmd/kvista/           CLI entrypoint
internal/cli/        Cobra commands and table output
internal/api/        Read-only HTTP API and UI serving
internal/inspect/    Engine: reads cluster state and classifies health
internal/rca/        Root-cause analysis: evidence collection, rule engine, suggested fixes
internal/report/     Markdown and PDF health/RCA reports
internal/explain/    Optional "Explain this" provider interface (none bundled)
internal/kube/       client-go configuration (kubeconfig / in-cluster)
internal/onboard/    AWS SSO sign-in, account/role listing, EKS and bastion discovery, kubeconfig and SSM tunnels
internal/connect/    Current connection: context switching and tunnels
internal/setupapi/   Local setup API for the Connect AWS page
internal/demo/       Synthetic sample cluster for demos and development
internal/version/    Version (kept by hand) and build metadata
web/                 React + TypeScript UI (embedded into the binary)
deploy/kubernetes/   In-cluster manifest with read-only RBAC
docs/                Architecture notes
```
