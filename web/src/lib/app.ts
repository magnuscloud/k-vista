// Quit and Update: K-Vista itself on this computer (see internal/appctl).
// These calls are never cached: they say what is running right now.

export interface Commit {
  hash: string;
  subject: string;
}

export type UpdateKind =
  | "unavailable"
  | "unknown"
  | "no-git"
  | "not-git"
  | "branch"
  | "no-remote"
  | "offline"
  | "current"
  | "available"
  | "dirty"
  | "diverged"
  | "updating"
  | "restarting"
  | "error";

export interface UpdateState {
  kind: UpdateKind;
  message: string;
  checked?: string;
  checking: boolean;
  /** main has commits this copy doesn't. */
  available: boolean;
  /** Update would move this copy forward. */
  can: boolean;
  branch?: string;
  remote?: string;
  ahead: number;
  behind: number;
  current: string;
  latest?: string;
  commits: Commit[];
  /** What an update in progress is doing. */
  step?: string;
}

export interface AppStatus {
  app: "kvista";
  pid: number;
  supervisor?: number;
  /** Changes every time K-Vista starts: a new one means it restarted. */
  instance: string;
  version: string;
  background: boolean;
  /** Quit is offered (K-Vista runs on this computer, not as a service). */
  quit: boolean;
  update: UpdateState;
}

const BASE = "/api/v1/app";

async function call<T>(path: string, post: boolean, payload: object = {}): Promise<T> {
  const res = await fetch(BASE + path, {
    method: post ? "POST" : "GET",
    cache: "no-store",
    headers: post
      ? { Accept: "application/json", "Content-Type": "application/json", "X-KVista-Request": "1" }
      : { Accept: "application/json" },
    body: post ? JSON.stringify(payload) : undefined,
  });
  let body: unknown = null;
  try {
    body = await res.json();
  } catch {
    /* not JSON */
  }
  if (!res.ok) {
    const b = body as { error?: string; update?: UpdateState } | null;
    throw new AppError(b?.error || res.statusText || `HTTP ${res.status}`, res.status, b?.update);
  }
  return body as T;
}

export class AppError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly update?: UpdateState,
  ) {
    super(message);
  }
}

export const appApi = {
  status: () => call<AppStatus>("", false),
  // The engine refuses Quit and Update without { confirm: true }. Call these
  // only from the confirm button of their dialogs.
  quit: () => call<{ ok: boolean }>("/quit", true, { confirm: true }),
  check: () => call<UpdateState>("/update/check", true),
  apply: () => call<UpdateState>("/update/apply", true, { confirm: true }),
};

/**
 * A build as people read it: "0.5.0+029325f" (version + commit, as the
 * engine reports it) becomes "0.5.0 (029325f)".
 */
export function showVersion(build: string | undefined): string {
  if (!build) return "";
  const i = build.indexOf("+");
  return i < 0 ? build : `${build.slice(0, i)} (${build.slice(i + 1)})`;
}

/** The version shown beside the name at the top: "v0.5.0", or "" before it is known. */
export function versionLabel(version: string | undefined): string {
  if (!version) return "";
  const v = version.split("+")[0];
  return /^\d/.test(v) ? `v${v}` : v;
}

/** Whether the top bar shows Update and Quit at all. */
export function showControls(s: AppStatus | null | undefined): { update: boolean; quit: boolean } {
  if (!s || s.app !== "kvista") return { update: false, quit: false };
  return { update: true, quit: s.quit };
}

/** The Update button's text and hint. */
export function updateButton(u: UpdateState | undefined): { label: string; title: string; highlight: boolean } {
  if (u && (u.kind === "updating" || u.kind === "restarting")) {
    return { label: "Updating…", title: u.step || u.message, highlight: true };
  }
  if (u && u.available) {
    return {
      label: u.behind ? `Update (${u.behind} new)` : "Update",
      title: "A newer K-Vista is on main" + (u.latest ? `: ${showVersion(u.latest)}` : ""),
      highlight: true,
    };
  }
  return { label: "Update", title: "Check for a newer K-Vista on main", highlight: false };
}

/** The Update dialog's heading. */
export function updateTitle(u: UpdateState): string {
  switch (u.kind) {
    case "available":
      return u.latest ? `Update K-Vista to ${showVersion(u.latest)}?` : "Update K-Vista?";
    case "current":
      return "K-Vista is up to date";
    case "updating":
      return "Updating K-Vista";
    case "restarting":
      return "Restarting K-Vista";
    case "error":
      return "The update didn't finish";
    case "offline":
      return "Couldn't check for updates";
    case "dirty":
    case "diverged":
    case "branch":
      return "Update can't run on this copy";
    default:
      return "Update K-Vista";
  }
}

const UPDATED_KEY = "kvista.updatedFrom";

/** Called just before the page reloads into an updated K-Vista. */
export function rememberUpdate(from: string): void {
  try {
    sessionStorage.setItem(UPDATED_KEY, from);
  } catch {
    /* storage unavailable */
  }
}

/**
 * After a reload: what to tell the person about the update that just ran,
 * or "" when none ran. Forgets it once read.
 */
export function updateOutcome(now: string, from: string | null): string {
  if (from === null) return "";
  if (from && from === now) {
    return `K-Vista restarted, but it still runs ${showVersion(now)}. The new build may not have been put in place: see state/ui.log in the K-Vista folder.`;
  }
  return `K-Vista was updated${from ? ` from ${showVersion(from)}` : ""} to ${showVersion(now)}.`;
}

export function takeUpdateOutcome(now: string): string {
  let from: string | null = null;
  try {
    from = sessionStorage.getItem(UPDATED_KEY);
    sessionStorage.removeItem(UPDATED_KEY);
  } catch {
    /* storage unavailable */
  }
  return updateOutcome(now, from);
}
