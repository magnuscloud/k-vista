#!/usr/bin/env node
/*
 * K-Vista launcher: Intelligent Kubernetes Operations.
 *
 * One file, no npm packages. Needs Node.js 18 or later.
 *
 *   node kvista.cjs ui [--background] [--port 9100] [--no-browser] [--demo] [--context <name>] [--kubeconfig <file>] [--kubeconfig-dir <folder>] [--verbose]
 *   node kvista.cjs stop [--port 9100]
 *   node kvista.cjs build [--force] [--out <file>]
 *   node kvista.cjs aws login|discover|configure  connect EKS clusters through AWS SSO
 *   node kvista.cjs <kvista command> [flags]      e.g. health, nodes, pods -n app, events -w
 *   node kvista.cjs version (or --version)
 *
 * The engine is a Go binary (bin/kvista, with the web UI embedded). This
 * launcher builds it when it is missing or older than the source, then runs
 * it. Building needs Go 1.26+ and npm the first time and after `git pull`.
 *
 * `ui --background` keeps K-Vista running after the terminal closes; `stop`
 * (or Quit in the UI) ends it. Update in the UI fast-forwards this git clone
 * to main, builds bin/kvista-next and asks this launcher to start it.
 *
 * K-Vista is read-only: it never changes your cluster.
 */
"use strict";

const fs = require("node:fs");
const path = require("node:path");
const net = require("node:net");
const http = require("node:http");
const os = require("node:os");
const childProcess = require("node:child_process");

const ROOT = __dirname;
const IS_WINDOWS = process.platform === "win32";
const EXE = IS_WINDOWS ? ".exe" : "";
const BINARY = path.join(ROOT, "bin", "kvista" + EXE);
// An update builds the new engine here; the launcher moves it over BINARY
// when the engine exits with RESTART_CODE (see internal/appctl).
const NEXT_BINARY = path.join(ROOT, "bin", "kvista-next" + EXE);
// Where the running engine goes while the new one takes its place: Windows
// can rename a running .exe but not overwrite or delete it.
const OLD_BINARY = path.join(ROOT, "bin", "kvista-old" + EXE);
const BUILD_BINARY = path.join(ROOT, "bin", "kvista-build" + EXE);
const RESTART_CODE = 75;
const DEFAULT_PORT = 9100; // Wayfinder uses 9000; both can run side by side.

const USAGE = `K-Vista: Intelligent Kubernetes Operations (read-only).

Usage:
  node kvista.cjs <command> [arguments]

Commands:
  ui [--background] [--port ${DEFAULT_PORT}] [--no-browser] [--demo] [--context <name>] [--kubeconfig <file>] [--kubeconfig-dir <folder>] [--verbose]
                         Start the web UI on 127.0.0.1 and open it in your browser
                         --background keeps it running after you close this window
                         --demo uses a built-in sample cluster (no cluster needed)
                         --verbose logs every request and cluster error to the terminal
  stop [--port ${DEFAULT_PORT}]     Stop the K-Vista UI (also: Quit in the UI)
  build [--force] [--out <file>]
                         Build bin/kvista (UI + engine); runs automatically when needed
  health                 Cluster health assessment with findings
  nodes                  Nodes: readiness, pressure, capacity
  pods [-n ns] [--unhealthy]
                         Pods with status, restarts and failure reasons
  deployments [-n ns]    Deployment availability
  events [-n ns] [-w] [--limit 50]
                         Recent events, newest first (-w: warnings only)
  rca <ns>/<workload>    Root cause of a failing workload, with evidence
  assess [--area network|security|config] [--include-system]
                         Networking, security and configuration checks
  clusters               Health and assessment of every context, side by side
  report [--format md|pdf --out <file>] [--scope health|assessment]
                         Export the health, root-cause and assessment report
  version, --version     Print the version (also shown at the top of the UI)

Connect Amazon EKS clusters through AWS SSO (or use Connect AWS in the UI):
  aws login --start-url <url> --region <region>
                         Sign in to AWS IAM Identity Center in your browser
  aws accounts           Your AWS accounts and roles; pick the role to use
  aws discover [--regions eu-west-1,us-east-1]
                         Find the accounts and regions with EKS clusters,
                         the clusters, and bastion hosts for private ones
  aws configure --all    Write kubeconfig contexts (to ~/.kvista/kubeconfig)
  aws status             Sign-in, tools and configured clusters
  contexts               Contexts K-Vista can use
  tunnel <context>       Keep a private cluster's SSM tunnel open (for kubectl)

Flags for cluster commands: --context <name>, --kubeconfig <file>, --kubeconfig-dir <folder>, -o table|json, --demo

K-Vista uses your current kubeconfig context unless you pass --context.
Contexts written by "aws configure" are found automatically.
`;

// ---------------------------------------------------------------------------
// Build
// ---------------------------------------------------------------------------

// Newest modification time under the given paths, skipping build output.
function newestMtime(paths) {
  let newest = 0;
  const skip = new Set(["node_modules", "dist", ".git", "bin"]);
  const walk = (p) => {
    let st;
    try { st = fs.statSync(p); } catch { return; }
    if (st.isDirectory()) {
      for (const name of fs.readdirSync(p)) if (!skip.has(name)) walk(path.join(p, name));
    } else if (st.mtimeMs > newest) {
      newest = st.mtimeMs;
    }
  };
  paths.forEach(walk);
  return newest;
}

const SOURCES = ["go.mod", "go.sum", "cmd", "internal", "web/embed.go", "web/src", "web/index.html", "web/public", "web/package.json", "web/package-lock.json"];

/** True when bin/kvista is missing or older than any source file. */
function needsBuild(root = ROOT, binary = BINARY) {
  let bin;
  try { bin = fs.statSync(binary).mtimeMs; } catch { return true; }
  return newestMtime(SOURCES.map((s) => path.join(root, s))) > bin;
}

// npm is a .cmd script on Windows, which Node can only start through a
// shell. Instead, run npm's own JavaScript entry point with this Node, so no
// shell is involved anywhere (and Node's DEP0190 warning never appears).
function npmCommand(execPath = process.execPath, env = process.env, exists = fs.existsSync) {
  const candidates = [
    env.npm_execpath,
    path.join(path.dirname(execPath), "node_modules", "npm", "bin", "npm-cli.js"), // Windows installer layout
    path.join(path.dirname(execPath), "..", "lib", "node_modules", "npm", "bin", "npm-cli.js"), // Unix layout
  ];
  for (const c of candidates) {
    if (c && /\.c?js$/.test(c) && exists(c)) return { file: execPath, pre: [c] };
  }
  if (!IS_WINDOWS) return { file: "npm", pre: [] };
  // Last resort on Windows: cmd.exe with fixed arguments only (never user input).
  return { file: env.ComSpec || "cmd.exe", pre: ["/d", "/s", "/c", "npm"], verbatim: true };
}

function resolve(cmd, args) {
  if (cmd !== "npm") return { file: cmd, args, verbatim: false };
  const n = npmCommand();
  return { file: n.file, args: [...n.pre, ...args], verbatim: !!n.verbatim };
}

function have(cmd) {
  const c = resolve(cmd, [cmd === "go" ? "version" : "--version"]);
  const r = childProcess.spawnSync(c.file, c.args, { stdio: "ignore", windowsVerbatimArguments: c.verbatim, windowsHide: true });
  return !r.error && r.status === 0;
}

function run(cmd, args, cwd, extraEnv = {}) {
  const c = resolve(cmd, args);
  const r = childProcess.spawnSync(c.file, c.args, {
    cwd, stdio: "inherit", windowsVerbatimArguments: c.verbatim, windowsHide: true, env: { ...process.env, ...extraEnv },
  });
  if (r.error) throw new Error(`${cmd}: ${r.error.message}`);
  if (r.status !== 0) throw new Error(`${cmd} ${args.join(" ")} failed (exit ${r.status})`);
}

/**
 * The commit this copy is on, for the build's version ("0.5.0+029325f"):
 * the short hash, with "-dirty" when tracked files have changed since.
 */
function gitCommit() {
  const git = (args) => childProcess.spawnSync("git", args, { cwd: ROOT, encoding: "utf8", windowsHide: true });
  const r = git(["rev-parse", "--short", "HEAD"]);
  if (r.status !== 0) return "none";
  const st = git(["status", "--porcelain", "--untracked-files=no"]);
  return r.stdout.trim() + (st.status === 0 && st.stdout.trim() ? "-dirty" : "");
}

/** True when web/node_modules is missing or older than package-lock.json (e.g. after an update). */
function needsNpmCi(web) {
  let installed;
  try { installed = fs.statSync(path.join(web, "node_modules", ".package-lock.json")).mtimeMs; } catch { return true; }
  try { return fs.statSync(path.join(web, "package-lock.json")).mtimeMs > installed; } catch { return false; }
}

/**
 * Puts the file src in place of binary. The running engine is renamed out of
 * the way first (old), which Windows allows for a running .exe, then removed
 * when it can be. If src can't be moved, the old binary goes back.
 */
function replaceBinary(src, binary = BINARY, old = OLD_BINARY) {
  try { fs.rmSync(old, { force: true }); } catch { /* still running: another name below */ }
  let aside = "";
  if (fs.existsSync(binary)) {
    // An old copy that could not be removed keeps its place; use another name.
    aside = fs.existsSync(old) ? `${old}.${Date.now()}` : old;
    fs.renameSync(binary, aside);
  }
  try {
    fs.renameSync(src, binary);
  } catch (e) {
    if (aside) { try { fs.renameSync(aside, binary); } catch { /* leave it aside */ } }
    throw e;
  }
  if (aside) { try { fs.rmSync(aside, { force: true }); } catch { /* still running: removed on the next start */ } }
}

/** Removes binaries left by an earlier update or build. */
function cleanBinaries(dir = path.join(ROOT, "bin")) {
  let names = [];
  try { names = fs.readdirSync(dir); } catch { return; }
  for (const n of names) {
    if (/^kvista-(old|next|build)(\.exe)?(\.\d+)?$/.test(n)) {
      try { fs.rmSync(path.join(dir, n), { force: true }); } catch { /* in use */ }
    }
  }
}

/**
 * Builds the UI and the engine. With out, the engine goes to that file (an
 * update builds bin/kvista-next while the old engine keeps running);
 * otherwise it replaces bin/kvista, even while that is running.
 */
function build(log, out) {
  const missing = ["go", "npm"].filter((t) => !have(t));
  if (missing.length) {
    throw new Error(`Building K-Vista needs ${missing.join(" and ")} on your PATH.\n` +
      "  Go:      https://go.dev/dl/ (1.26 or later)\n" +
      "  Node/npm: https://nodejs.org/ (18 or later)");
  }
  const web = path.join(ROOT, "web");
  if (needsNpmCi(web)) {
    log("Installing UI dependencies...\n");
    run("npm", ["ci", "--no-audit", "--no-fund", "--no-update-notifier"], web);
  }
  log("Building the web UI...\n");
  run("npm", ["run", "--silent", "--no-update-notifier", "build"], web);
  log("Building the engine...\n");
  const pkg = "github.com/magnuscloud/k-vista/internal/version";
  // The version itself is in internal/version/version.go; the build adds the commit.
  const ldflags = `-s -w -X ${pkg}.Commit=${gitCommit()} -X ${pkg}.Date=${new Date().toISOString()}`;
  const target = out ? path.resolve(out) : BUILD_BINARY;
  fs.mkdirSync(path.dirname(target), { recursive: true });
  run("go", ["build", "-trimpath", "-ldflags", ldflags, "-o", target, "./cmd/kvista"], ROOT, { CGO_ENABLED: "0" });
  if (!out) replaceBinary(BUILD_BINARY);
  log(`Built ${path.relative(ROOT, out ? target : BINARY)}\n`);
}

function ensureBuilt(log, force = false) {
  if (force || needsBuild()) build(log);
}

/** The version bin/kvista reports, or "" when it doesn't run. */
function binaryVersion(binary = BINARY) {
  const r = childProcess.spawnSync(binary, ["version"], { encoding: "utf8", windowsHide: true, timeout: 30000 });
  const m = /^kvista (\S+)/m.exec(String(r.stdout || ""));
  return m ? m[1] : "";
}

/** Parses `build` arguments. */
function parseBuildArgs(args) {
  const out = { force: false, out: "" };
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--force") out.force = true;
    else if (a === "--out") {
      if (i + 1 >= args.length) return { error: "--out needs a file" };
      out.out = args[++i];
    } else if (a.startsWith("--out=")) out.out = a.slice(6);
    else return { error: `unknown option ${a}` };
  }
  return out;
}

// ---------------------------------------------------------------------------
// UI
// ---------------------------------------------------------------------------

/** Parses `ui` arguments. Returns { port, browser, background, passthrough } or { error }. */
function parseUiArgs(args) {
  const out = { port: DEFAULT_PORT, portSet: false, browser: true, verbose: false, background: false, detached: false, passthrough: [] };
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--help" || a === "-h") return { help: true };
    else if (a === "--no-browser" || a === "--no-open") out.browser = false;
    else if (a === "--port") { out.port = Number(args[++i]); out.portSet = true; }
    else if (a.startsWith("--port=")) { out.port = Number(a.slice(7)); out.portSet = true; }
    else if (a === "--background" || a === "-b") out.background = true;
    else if (a === "--detached") out.detached = true; // the background process itself
    else if (a === "--demo") out.passthrough.push(a);
    else if (a === "--verbose" || a === "-v") out.verbose = true;
    else if (a === "--context" || a === "--kubeconfig" || a === "--kubeconfig-dir") {
      if (i + 1 >= args.length) return { error: `${a} needs a value` };
      out.passthrough.push(a, args[++i]);
    } else if (a.startsWith("--context=") || a.startsWith("--kubeconfig=") || a.startsWith("--kubeconfig-dir=")) out.passthrough.push(a);
    else return { error: `unknown option ${a}` };
  }
  if (!Number.isInteger(out.port) || out.port < 1 || out.port > 65535) return { error: "--port must be between 1 and 65535" };
  return out;
}

/** Parses `stop` arguments. */
function parseStopArgs(args) {
  const out = { port: 0 };
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--help" || a === "-h") return { help: true };
    if (a === "--port") out.port = Number(args[++i]);
    else if (a.startsWith("--port=")) out.port = Number(a.slice(7));
    else return { error: `unknown option ${a}` };
    if (!Number.isInteger(out.port) || out.port < 1 || out.port > 65535) return { error: "--port must be between 1 and 65535" };
  }
  return out;
}

function portFree(port) {
  return new Promise((resolve) => {
    const s = net.createServer();
    s.once("error", () => resolve(false));
    s.once("listening", () => s.close(() => resolve(true)));
    s.listen(port, "127.0.0.1");
  });
}

function waitForHealthy(url, timeoutMs) {
  const deadline = Date.now() + timeoutMs;
  return new Promise((resolve) => {
    const attempt = () => {
      const req = http.get(url + "healthz", (res) => {
        res.resume();
        if (res.statusCode === 200) resolve(true);
        else retry();
      });
      req.on("error", retry);
      req.setTimeout(1000, () => req.destroy());
    };
    const retry = () => (Date.now() > deadline ? resolve(false) : setTimeout(attempt, 250));
    attempt();
  });
}

function inWsl() {
  if (process.platform !== "linux") return false;
  if (process.env.WSL_DISTRO_NAME) return true;
  try { return /microsoft/i.test(fs.readFileSync("/proc/version", "utf8")); } catch { return false; }
}

// Opens the default browser without a shell so the URL is never interpreted.
// Inside WSL it opens the Windows default browser.
function openBrowser(url) {
  let cmd;
  let args;
  if (IS_WINDOWS) [cmd, args] = ["rundll32", ["url.dll,FileProtocolHandler", url]];
  else if (process.platform === "darwin") [cmd, args] = ["open", [url]];
  else if (inWsl()) [cmd, args] = ["powershell.exe", ["-NoProfile", "-NonInteractive", "-Command", "Start-Process $env:KVISTA_URL"]];
  else [cmd, args] = ["xdg-open", [url]];
  const child = childProcess.spawn(cmd, args, {
    detached: true, stdio: "ignore", windowsHide: true,
    cwd: inWsl() ? "/mnt/c" : undefined,
    env: { ...process.env, KVISTA_URL: url, WSLENV: `KVISTA_URL:${process.env.WSLENV || ""}` },
  });
  child.on("error", () => {});
  child.unref();
}

// ---------------------------------------------------------------------------
// Running K-Vista: foreground, background, stop, and restarts after Update
//
// The launcher starts the engine and watches it. The engine exits with code 0
// when Quit is pressed (the launcher then ends too), or with RESTART_CODE
// once Update has built bin/kvista-next (the launcher moves it into place
// and starts it). `ui --background` runs this launcher as its own hidden
// process, with its output in <K-Vista home>/state/ui.log, so it keeps
// running after the terminal closes. `stop` asks the engine to quit.
// ---------------------------------------------------------------------------

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** K-Vista's home folder, found the same way as internal/apphome. */
function appHome(env = process.env, home = os.homedir(), exists = fs.existsSync) {
  for (const v of ["KVISTA_HOME", "CLUSTERSIGHT_HOME", "KURIX_HOME"]) if (env[v]) return env[v];
  const cur = path.join(home, ".kvista");
  if (exists(cur)) return cur;
  for (const name of [".clustersight", ".kurix"]) {
    const legacy = path.join(home, name);
    if (exists(legacy)) return legacy;
  }
  return cur;
}

const stateDir = (home = appHome()) => path.join(home, "state");
const lockFile = (home) => path.join(stateDir(home), "ui.json");
const logFile = (home) => path.join(stateDir(home), "ui.log");

function readLock(home = appHome()) {
  try {
    const l = JSON.parse(fs.readFileSync(lockFile(home), "utf8"));
    return l && Number.isInteger(l.port) && Number.isInteger(l.supervisor) ? l : null;
  } catch { return null; }
}

function writeLock(home, lock) {
  try {
    fs.mkdirSync(stateDir(home), { recursive: true, mode: 0o700 });
    fs.writeFileSync(lockFile(home), JSON.stringify(lock));
  } catch { /* the lock only helps `stop` find the port */ }
}

function dropLock(home, supervisor = process.pid) {
  const l = readLock(home);
  if (l && l.supervisor === supervisor) { try { fs.unlinkSync(lockFile(home)); } catch { /* gone */ } }
}

/** One JSON request to a K-Vista on 127.0.0.1. Resolves { status, body } or null. */
function request(port, method, p, timeoutMs = 5000, body = {}) {
  return new Promise((resolve) => {
    const payload = method === "POST" ? JSON.stringify(body) : "";
    const headers = { Host: `127.0.0.1:${port}`, Accept: "application/json" };
    // The engine accepts writes to /api/v1/app only with these (see setupapi.LocalOnly).
    if (method === "POST") Object.assign(headers, { "Content-Type": "application/json", "X-KVista-Request": "1", "Content-Length": Buffer.byteLength(payload) });
    const req = http.request({ host: "127.0.0.1", port, method, path: p, headers, timeout: timeoutMs }, (res) => {
      let b = "";
      res.setEncoding("utf8");
      res.on("data", (c) => { b += c; if (b.length > 1 << 20) req.destroy(); });
      res.on("end", () => { let body = null; try { body = JSON.parse(b); } catch { /* not JSON */ } resolve({ status: res.statusCode, body }); });
    });
    req.on("error", () => resolve(null));
    req.on("timeout", () => { req.destroy(); resolve(null); });
    req.end(payload);
  });
}

/**
 * What answers on the port: the engine's status ({ app: "kvista", pid,
 * supervisor, instance, version, ... }), { old: true } for a K-Vista from
 * before Quit and Update, { other: true } for something else, or null.
 */
async function identify(port) {
  const r = await request(port, "GET", "/api/v1/app", 3000);
  if (!r) return null;
  if (r.status === 200 && r.body && r.body.app === "kvista") return r.body;
  const info = await request(port, "GET", "/api/v1/info", 3000);
  if (info && info.body && info.body.name === "K-Vista") return { old: true };
  return { other: true };
}

async function waitGone(port, ms) {
  for (const end = Date.now() + ms; Date.now() < end;) {
    if (!(await request(port, "GET", "/healthz", 1000))) return true;
    await sleep(200);
  }
  return false;
}

/** Asks a running K-Vista to quit; ends its processes if it doesn't. */
async function stopRunning(port, id, kill = process.kill) {
  // Quit needs { confirm: true }; `stop` is the person's own confirmation.
  await request(port, "POST", "/api/v1/app/quit", 5000, { confirm: true });
  if (await waitGone(port, 15000)) return true;
  for (const pid of [id.supervisor, id.pid]) {
    if (Number.isInteger(pid) && pid > 0) { try { kill(pid, "SIGTERM"); } catch { /* gone */ } }
  }
  return waitGone(port, 5000);
}

const STOP_HINT = "Stop it with Quit in the UI, or: node kvista.cjs stop\n";

/**
 * Before starting: if K-Vista already runs on the port, open it (same
 * version) or stop it to start the new one. Returns an exit code when
 * nothing more is to be done, or undefined to go on and start.
 */
async function takeOverPort(opts, version, log, err, open) {
  const url = `http://127.0.0.1:${opts.port}/`;
  const id = await identify(opts.port);
  if (!id) {
    if (!(await portFree(opts.port))) { err(`Port ${opts.port} is in use. Pick another with --port, e.g. node kvista.cjs ui --port ${opts.port + 1}\n`); return 1; }
    return undefined;
  }
  if (id.other) { err(`Port ${opts.port} is in use by another program. Pick another with --port, e.g. node kvista.cjs ui --port ${opts.port + 1}\n`); return 1; }
  if (id.old) { err(`An older K-Vista is already running on port ${opts.port}. Close its terminal window (or press Ctrl+C there), then run this again.\n`); return 1; }
  if (version && id.version === version) {
    log(`K-Vista ${version} is already running${id.background ? " in the background" : ""}:\n\n  ${url}\n\n`);
    if (opts.browser) { open(url); log("Opened it in your browser.\n"); }
    log(STOP_HINT);
    return 0;
  }
  log(`K-Vista ${id.version || ""} is running on port ${opts.port}; starting ${version || "this build"} in its place.\n`);
  if (!(await stopRunning(opts.port, id))) { err(`Could not stop the K-Vista on port ${opts.port}. Stop it with node kvista.cjs stop, then try again.\n`); return 1; }
  return undefined;
}

function tailFile(file, lines = 15) {
  try { return fs.readFileSync(file, "utf8").trim().split(/\r?\n/).slice(-lines).join("\n"); } catch { return ""; }
}

/** Arguments that start this launcher again as the background process. */
function detachedArgs(opts) {
  return [__filename, "ui", "--detached", "--no-browser", "--port", String(opts.port), ...opts.passthrough, ...(opts.verbose ? ["--verbose"] : [])];
}

/** Starts this launcher as its own process with no window, its output in logFile. */
function spawnDetached(args, log) {
  fs.mkdirSync(path.dirname(log), { recursive: true, mode: 0o700 });
  const fd = fs.openSync(log, "w", 0o600);
  try {
    return childProcess.spawn(process.execPath, args, { cwd: ROOT, detached: true, stdio: ["ignore", fd, fd], windowsHide: true });
  } finally {
    fs.closeSync(fd);
  }
}

async function startBackground(opts, log, err, deps = {}) {
  const home = deps.home || appHome();
  const open = deps.openBrowser || openBrowser;
  ensureBuilt(log);
  const taken = await takeOverPort(opts, binaryVersion(), log, err, open);
  if (taken !== undefined) return taken;
  const logPath = logFile(home);
  let child;
  try { child = (deps.spawn || spawnDetached)(detachedArgs(opts), logPath); } catch (e) {
    err(`Could not start K-Vista in the background: ${e.message}\n`);
    return 1;
  }
  let ended = null;
  child.on("exit", (code) => { ended = `it exited with code ${code}`; });
  child.on("error", (e) => { ended = e.message; });
  const url = `http://127.0.0.1:${opts.port}/`;
  for (let i = 0; i < 300 && ended === null; i++) {
    await sleep(100);
    const id = await identify(opts.port);
    if (id && id.app === "kvista" && id.supervisor === child.pid) {
      child.unref();
      log(`K-Vista is running in the background on port ${opts.port}${opts.passthrough.includes("--demo") ? " with the sample cluster" : ""}. It keeps running after you close this window.\n\n  ${url}\n\n`);
      if (opts.browser) { open(url); log("It opens in your browser.\n"); }
      log(STOP_HINT + `Its log: ${logPath}\n`);
      return 0;
    }
  }
  const tail = tailFile(logPath);
  err(`K-Vista did not start in the background (${ended || "it did not answer within 30 seconds"}).${tail ? "\n\n" + tail : ""}\n\nIts log: ${logPath}\n`);
  return 1;
}

/**
 * Runs the engine and watches it: restarts it with the new binary after
 * Update, and ends when it ends. Resolves the exit code.
 * deps (tests): engine { file, pre }, next, home, openBrowser.
 */
async function serveLoop(opts, log, err, deps = {}) {
  const home = deps.home || appHome();
  const engine = deps.engine || { file: BINARY, pre: [] };
  const next = deps.next || NEXT_BINARY;
  const binary = deps.binary || BINARY;
  const open = deps.openBrowser || openBrowser;
  const url = `http://127.0.0.1:${opts.port}/`;
  const background = !!opts.detached;
  writeLock(home, { supervisor: process.pid, port: opts.port, background, started: new Date().toISOString() });

  let child = null;
  let stopping = false;
  const stop = () => { stopping = true; if (child && child.exitCode === null) child.kill("SIGTERM"); };
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  if (!IS_WINDOWS) process.on("SIGHUP", stop);

  try {
    for (let first = true; ; first = false) {
      child = childProcess.spawn(engine.file, [...engine.pre, ...opts.passthrough, "serve", "--addr", `127.0.0.1:${opts.port}`, ...(opts.verbose ? ["--verbose"] : [])], {
        stdio: "inherit", windowsHide: true,
        env: { ...process.env, KVISTA_LAUNCHER_ROOT: ROOT, KVISTA_NODE: process.execPath, KVISTA_SUPERVISOR_PID: String(process.pid), KVISTA_BACKGROUND: background ? "1" : "" },
      });
      const exited = new Promise((resolve) => {
        child.on("exit", (code, signal) => resolve(code ?? (signal ? 1 : 0)));
        child.on("error", (e) => { err(`Could not start the engine: ${e.message}\n`); resolve(1); });
      });
      const ready = await Promise.race([waitForHealthy(url, 20000), exited.then(() => false)]);
      if (ready && first) {
        const demo = opts.passthrough.includes("--demo") ? " with the sample cluster" : "";
        if (background) log(`K-Vista is running in the background${demo}: ${url} (launcher process ${process.pid})\n`);
        else log(`\nK-Vista UI is running${demo}:\n\n  ${url}\n\nPress Ctrl+C to stop, or use Quit in the UI.\n\n`);
        if (opts.browser) open(url);
      } else if (ready) {
        log(`K-Vista restarted with the update: ${url}\n`);
      }
      const code = await exited;
      if (code === RESTART_CODE && !stopping) {
        try {
          if (fs.existsSync(next)) replaceBinary(next, binary, path.join(path.dirname(binary), path.basename(OLD_BINARY)));
          else err("Update asked for a restart, but no new build was found; starting the current one again.\n");
        } catch (e) {
          err(`Could not put the new build in place (${e.message}); starting the current one again.\n`);
        }
        log("Restarting K-Vista with the update...\n");
        continue;
      }
      if (code === 0 && !stopping) log("K-Vista stopped.\n");
      return code;
    }
  } finally {
    process.removeListener("SIGINT", stop);
    process.removeListener("SIGTERM", stop);
    if (!IS_WINDOWS) process.removeListener("SIGHUP", stop);
    dropLock(home);
  }
}

async function ui(args, log, err) {
  const opts = parseUiArgs(args);
  if (opts.help) { log(USAGE); return 0; }
  if (opts.error) { err(`${opts.error}\nusage: node kvista.cjs ui [--background] [--port ${DEFAULT_PORT}] [--no-browser] [--demo] [--context <name>] [--kubeconfig <file>] [--kubeconfig-dir <folder>] [--verbose]\n`); return 2; }
  if (opts.background && !opts.detached) return startBackground(opts, log, err);
  ensureBuilt(log);
  cleanBinaries();
  if (!opts.detached) {
    const taken = await takeOverPort(opts, binaryVersion(), log, err, openBrowser);
    if (taken !== undefined) return taken;
  }
  return serveLoop(opts, log, err);
}

async function stopCommand(args, log, err, deps = {}) {
  const o = parseStopArgs(args);
  if (o.help) { log("usage: node kvista.cjs stop [--port N]\n"); return 0; }
  if (o.error) { err(`${o.error}\nusage: node kvista.cjs stop [--port N]\n`); return 2; }
  const home = deps.home || appHome();
  const lock = readLock(home);
  const port = o.port || (lock && lock.port) || DEFAULT_PORT;
  const id = await identify(port);
  if (!id || id.other) {
    if (lock && lock.port === port) { try { fs.unlinkSync(lockFile(home)); } catch { /* gone */ } }
    log(`K-Vista is not running on port ${port}.\n`);
    return 0;
  }
  if (id.old) { err(`An older K-Vista runs on port ${port} and has no stop command. Close its terminal window, or press Ctrl+C there.\n`); return 1; }
  if (await stopRunning(port, id, deps.kill)) {
    log(`Stopped K-Vista on port ${port}.\n`);
    return 0;
  }
  err(`K-Vista on port ${port} did not stop. Its processes: ${[id.supervisor, id.pid].filter(Boolean).join(", ")}\n`);
  return 1;
}

// ---------------------------------------------------------------------------
// Command line
// ---------------------------------------------------------------------------

function runEngine(argv) {
  const r = childProcess.spawnSync(BINARY, argv, { stdio: "inherit", windowsHide: true });
  if (r.error) throw r.error;
  return r.status ?? 1;
}

async function main(argv) {
  const log = (s) => process.stdout.write(s);
  const err = (s) => process.stderr.write(s);
  const [cmd, ...args] = argv;

  try {
    switch (cmd) {
      case undefined:
      case "help":
      case "-h":
      case "--help":
        log(USAGE);
        return 0;
      case "-v":
      case "--version":
        // Same as `version`: the engine prints the version it was built at.
        ensureBuilt(log);
        return runEngine(["version"]);
      case "ui":
        return await ui(args, log, err);
      case "stop":
        return await stopCommand(args, log, err);
      case "build": {
        const b = parseBuildArgs(args);
        if (b.error) { err(`${b.error}\nusage: node kvista.cjs build [--force] [--out <file>]\n`); return 2; }
        if (b.out || b.force || needsBuild()) build(log, b.out);
        else log("bin/kvista is up to date.\n");
        return 0;
      }
      default: {
        // Everything else goes to the engine CLI: health, nodes, pods, ...
        ensureBuilt(log);
        return runEngine(argv);
      }
    }
  } catch (e) {
    err(`${e.message}\n`);
    return 1;
  }
}

module.exports = {
  parseUiArgs, parseStopArgs, parseBuildArgs, needsBuild, needsNpmCi, newestMtime, npmCommand, appHome, replaceBinary, cleanBinaries,
  readLock, identify, serveLoop, stopCommand, DEFAULT_PORT, RESTART_CODE,
};

if (require.main === module) {
  main(process.argv.slice(2)).then((code) => process.exit(code));
}
