import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  appApi,
  AppError,
  rememberUpdate,
  showControls,
  showVersion,
  takeUpdateOutcome,
  updateButton,
  updateTitle,
  type AppStatus,
  type UpdateState,
} from "../lib/app";

// How long to wait for K-Vista to come back after an update.
const RESTART_WAIT_MS = 90_000;

/**
 * Update and Quit, at the right of the top bar. Update checks
 * main, lists the new commits, then updates this copy, rebuilds and restarts; the page reloads by itself. Quit stops
 * K-Vista on this computer and shows how to start it again.
 */
export function AppControls() {
  const [status, setStatus] = useState<AppStatus | null>(null);
  const [dialog, setDialog] = useState<null | "update" | "quit">(null);
  const [update, setUpdate] = useState<UpdateState | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [stopped, setStopped] = useState(false);
  const [notice, setNotice] = useState("");
  // Set while an update runs: the instance and version that were running.
  const updating = useRef<{ instance: string; version: string; since: number } | null>(null);
  const [restartLate, setRestartLate] = useState(false);

  const refresh = useCallback(async () => {
    let s: AppStatus;
    try {
      s = await appApi.status();
    } catch {
      return null; // not running (restarting) or an older engine
    }
    if (s.app !== "kvista") return null;
    const u = updating.current;
    if (u && s.instance !== u.instance) {
      rememberUpdate(u.version);
      window.location.reload();
      return s;
    }
    setStatus(s);
    if (u) setUpdate(s.update);
    return s;
  }, []);

  // First look, plus what happened to an update that reloaded this page.
  useEffect(() => {
    void refresh().then((s) => {
      if (!s) return;
      const msg = takeUpdateOutcome(s.version);
      if (msg) setNotice(msg);
    });
  }, [refresh]);

  // Every minute normally (the engine checks main every few hours); every
  // second while an update runs.
  const [fast, setFast] = useState(false);
  useEffect(() => {
    if (stopped) return;
    const id = window.setInterval(() => {
      if (!fast && document.hidden) return;
      void refresh();
      const u = updating.current;
      if (u && Date.now() - u.since > RESTART_WAIT_MS) setRestartLate(true);
    }, fast ? 1000 : 60_000);
    return () => window.clearInterval(id);
  }, [fast, stopped, refresh]);

  useEffect(() => {
    if (!notice) return;
    const id = window.setTimeout(() => setNotice(""), 12_000);
    return () => window.clearTimeout(id);
  }, [notice]);

  // An update that failed leaves K-Vista running the old version.
  const kind = (update ?? status?.update)?.kind;
  useEffect(() => {
    if (kind === "error" && updating.current) {
      updating.current = null;
      setFast(false);
    }
  }, [kind]);

  const show = showControls(status);
  if (stopped) return <Stopped background={!!status?.background} />;
  if (!show.update && !show.quit) return notice ? <Notice text={notice} onClose={() => setNotice("")} /> : null;

  const u = update ?? status?.update;
  const btn = updateButton(u);

  async function openUpdate() {
    setDialog("update");
    setError("");
    if (updating.current) return;
    setBusy(true);
    try {
      setUpdate(await appApi.check());
    } catch (e) {
      setError(`Could not check for updates: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  async function applyUpdate() {
    if (!status) return;
    setBusy(true);
    setError("");
    try {
      const s = await appApi.apply();
      setUpdate(s);
      updating.current = { instance: status.instance, version: status.version, since: Date.now() };
      setRestartLate(false);
      setFast(true);
    } catch (e) {
      if (e instanceof AppError && e.update) setUpdate(e.update);
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function quit() {
    setBusy(true);
    setError("");
    try {
      await appApi.quit();
      setStopped(true);
      setDialog(null);
    } catch (e) {
      setError(`Could not quit: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  const inProgress = !!u && (u.kind === "updating" || u.kind === "restarting");

  return (
    <div className="app-controls">
      {show.update && (
        <button
          type="button"
          className={`btn btn-small${btn.highlight ? " btn-update" : ""}`}
          title={btn.title}
          onClick={() => void openUpdate()}
        >
          {btn.label}
        </button>
      )}
      {show.quit && (
        <button
          type="button"
          className="btn btn-small"
          title="Stop K-Vista on this computer"
          onClick={() => {
            setError("");
            setDialog("quit");
          }}
        >
          Quit
        </button>
      )}
      {notice && <Notice text={notice} onClose={() => setNotice("")} />}

      {dialog === "update" && (
        <Dialog
          title={busy && !u ? "Checking for updates…" : u ? updateTitle(u) : "Update K-Vista"}
          onClose={inProgress ? undefined : () => setDialog(null)}
        >
          {busy && !inProgress && (
            <p className="muted">
              <span className="spinner inline" aria-hidden /> {u ? "Working…" : "Checking main on GitHub…"}
            </p>
          )}
          {u && !busy && <p>{u.message}</p>}
          {u && inProgress && (
            <p className="muted" role="status">
              <span className="spinner inline" aria-hidden /> {u.kind === "restarting" ? "Restarting K-Vista. This page reloads by itself." : u.step}
            </p>
          )}
          {restartLate && (
            <p className="error-text">
              K-Vista hasn't come back yet. If it stays down, start it again with <code>node kvista.cjs ui --background</code> and look in{" "}
              <code>state/ui.log</code> in the K-Vista folder.
            </p>
          )}
          {u && u.commits.length > 0 && !inProgress && (
            <>
              <p className="muted small">
                New on main{u.current ? ` (you have ${showVersion(u.current)})` : ""}:
              </p>
              <ul className="update-list">
                {u.commits.map((c) => (
                  <li key={c.hash}>
                    <code>{c.hash}</code> {c.subject}
                  </li>
                ))}
              </ul>
              {u.behind > u.commits.length && <p className="muted small">And {u.behind - u.commits.length} more.</p>}
            </>
          )}
          {error && <p className="error-text">{error}</p>}
          {!inProgress && (
            <div className="dialog-actions">
              {u?.can && (
                <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void applyUpdate()}>
                  Update and restart
                </button>
              )}
              <button type="button" className="btn" onClick={() => setDialog(null)}>
                {u?.can ? "Not now" : "Close"}
              </button>
            </div>
          )}
          {u?.can && !inProgress && (
            <p className="muted small">
              K-Vista gets the new code with git, rebuilds itself and restarts. If the new version doesn't build, it stays on{" "}
              {showVersion(u.current)}.
            </p>
          )}
        </Dialog>
      )}

      {dialog === "quit" && (
        <Dialog title="Quit K-Vista?" onClose={() => setDialog(null)}>
          <p>
            K-Vista stops on this computer and closes any SSM tunnels it opened. Your settings and sign-ins stay. Open K-Vista tabs
            stop working until you start it again.
          </p>
          {error && <p className="error-text">{error}</p>}
          <div className="dialog-actions">
            <button type="button" className="btn btn-primary" disabled={busy} onClick={() => void quit()}>
              Quit K-Vista
            </button>
            <button type="button" className="btn" onClick={() => setDialog(null)}>
              Cancel
            </button>
          </div>
        </Dialog>
      )}
    </div>
  );
}

function Dialog({ title, onClose, children }: { title: string; onClose?: () => void; children: ReactNode }) {
  useEffect(() => {
    if (!onClose) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  return (
    <div className="dialog-backdrop" onClick={onClose}>
      <div className="dialog" role="dialog" aria-modal="true" aria-label={title} onClick={(e) => e.stopPropagation()}>
        <h2>{title}</h2>
        {children}
      </div>
    </div>
  );
}

function Notice({ text, onClose }: { text: string; onClose: () => void }) {
  return (
    <div className="app-notice" role="status">
      {text}
      <button type="button" className="btn btn-small" onClick={onClose}>
        OK
      </button>
    </div>
  );
}

/** Replaces the whole page once K-Vista has quit. */
function Stopped({ background }: { background: boolean }) {
  useEffect(() => {
    document.title = "K-Vista stopped";
  }, []);
  return (
    <div className="stopped-page">
      <div className="stopped">
        <h1>K-Vista has stopped</h1>
        <p>It no longer runs on this computer. Start it again from the K-Vista folder{background ? " (or your desktop shortcut)" : ""}:</p>
        <code>node kvista.cjs ui --background</code>
        <p className="muted small">Then reload this page.</p>
        <button type="button" className="btn" onClick={() => window.location.reload()}>
          Reload
        </button>
      </div>
    </div>
  );
}
