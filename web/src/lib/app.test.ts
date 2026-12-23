import { afterEach, describe, expect, it, vi } from "vitest";
import {
  appApi,
  showControls,
  showVersion,
  updateButton,
  updateOutcome,
  updateTitle,
  versionLabel,
  type AppStatus,
  type UpdateState,
} from "./app";

const update = (p: Partial<UpdateState>): UpdateState => ({
  kind: "current",
  message: "",
  checking: false,
  available: false,
  can: false,
  ahead: 0,
  behind: 0,
  current: "abc1234",
  commits: [],
  ...p,
});

const status = (p: Partial<AppStatus>): AppStatus => ({
  app: "kvista",
  pid: 1,
  instance: "i1",
  version: "abc1234",
  background: false,
  quit: true,
  update: update({}),
  ...p,
});

describe("app controls", () => {
  it("shows Update and Quit once K-Vista answers", () => {
    expect(showControls(status({}))).toEqual({ update: true, quit: true });
    expect(showControls(status({ quit: false }))).toEqual({ update: true, quit: false });
    expect(showControls(null)).toEqual({ update: false, quit: false });
  });

  it("labels the Update button", () => {
    expect(updateButton(undefined)).toEqual({ label: "Update", title: "Check for a newer K-Vista on main", highlight: false });
    const b = updateButton(update({ kind: "available", available: true, can: true, behind: 3, latest: "def5678" }));
    expect(b.label).toBe("Update (3 new)");
    expect(b.highlight).toBe(true);
    expect(b.title).toContain("def5678");
    expect(updateButton(update({ kind: "updating", step: "Building" })).label).toBe("Updating…");
    // Changed files block the update but it is still news.
    expect(updateButton(update({ kind: "dirty", available: true, behind: 1 })).highlight).toBe(true);
  });

  it("titles the dialog", () => {
    expect(updateTitle(update({ kind: "available", latest: "def5678" }))).toBe("Update K-Vista to def5678?");
    expect(updateTitle(update({ kind: "current" }))).toBe("K-Vista is up to date");
    expect(updateTitle(update({ kind: "dirty" }))).toBe("Update can't run on this copy");
  });

  it("says how the update went after the reload", () => {
    expect(updateOutcome("v2", null)).toBe("");
    expect(updateOutcome("v2", "v1")).toBe("K-Vista was updated from v1 to v2.");
    expect(updateOutcome("v1", "v1")).toContain("still runs v1");
  });
});

describe("versions", () => {
  it("shows a build as version and commit", () => {
    expect(showVersion("0.5.0+029325f")).toBe("0.5.0 (029325f)");
    expect(showVersion("0.5.0")).toBe("0.5.0");
    expect(showVersion("")).toBe("");
  });
  it("labels the version at the top", () => {
    expect(versionLabel("0.5.0")).toBe("v0.5.0");
    expect(versionLabel("0.5.0+029325f")).toBe("v0.5.0");
    expect(versionLabel(undefined)).toBe("");
  });
  it("names versions in the update texts", () => {
    expect(updateTitle(update({ kind: "available", latest: "0.6.0+abc1234" }))).toBe("Update K-Vista to 0.6.0 (abc1234)?");
    expect(updateOutcome("0.6.0+abc1234", "0.5.0+029325f")).toBe("K-Vista was updated from 0.5.0 (029325f) to 0.6.0 (abc1234).");
  });
});

describe("appApi", () => {
  afterEach(() => vi.unstubAllGlobals());

  function record() {
    const calls: { url: string; init: RequestInit }[] = [];
    vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    return calls;
  }

  it("confirms Quit and Update, with the page's header", async () => {
    const calls = record();
    await appApi.quit();
    await appApi.apply();
    await appApi.check();
    expect(calls.map((c) => c.url)).toEqual(["/api/v1/app/quit", "/api/v1/app/update/apply", "/api/v1/app/update/check"]);
    for (const c of calls) {
      expect((c.init.headers as Record<string, string>)["X-KVista-Request"]).toBe("1");
      expect((c.init.headers as Record<string, string>)["Content-Type"]).toBe("application/json");
    }
    expect(JSON.parse(calls[0].init.body as string)).toEqual({ confirm: true });
    expect(JSON.parse(calls[1].init.body as string)).toEqual({ confirm: true });
    expect(JSON.parse(calls[2].init.body as string)).toEqual({});
  });
});
