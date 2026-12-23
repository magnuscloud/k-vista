import { findingTarget, rcaPath } from "./api";
import type { AssessGroup, AssessReport, AssessSeverity, ClusterHealth, Env, FindingGroup } from "./types";

/** One issue in the "Fix first" list, from either health or the assessment. */
export interface FixItem {
  key: string;
  source: "health" | "assess";
  title: string;
  /** What it covers: "5 objects in payments, orders-dev". */
  detail: string;
  /** Badge tone: critical, warning or unknown. */
  tone: string;
  severity: string;
  impact: number;
  env?: Env;
  /** Where to look at it. */
  link: string;
  system?: boolean;
  stale?: boolean;
  /** When the problem began (health findings only; from the server). */
  since?: string;
  sinceAtLeast?: boolean;
  sinceFrom?: string;
}

const ASSESS_TONE: Record<AssessSeverity, string> = { High: "critical", Medium: "warning", Low: "unknown" };

const ASSESS_PAGE: Record<string, string> = { network: "/network", security: "/security", config: "/security" };

export const ENV_LABEL: Record<string, string> = { prod: "Production", nonprod: "Non-production", "": "Environment unclear" };

/** Plural of a Kubernetes kind: Ingress → Ingresses, NetworkPolicy → NetworkPolicies. */
export function kindPlural(kind: string, n: number): string {
  if (n === 1) return kind;
  if (kind.endsWith("s")) return kind + "es";
  if (kind.endsWith("y")) return kind.slice(0, -1) + "ies";
  return kind + "s";
}

function where(namespaces: string[] | undefined): string {
  if (!namespaces || namespaces.length === 0) return "";
  if (namespaces.length <= 2) return ` in ${namespaces.join(", ")}`;
  return ` in ${namespaces.length} namespaces`;
}

export function healthDetail(g: FindingGroup, h: ClusterHealth): string {
  const kinds = new Map<string, number>();
  for (const m of g.members) {
    const k = h.findings[m]?.kind ?? "object";
    kinds.set(k, (kinds.get(k) ?? 0) + 1);
  }
  const what = Array.from(kinds, ([k, n]) => `${n} ${kindPlural(k, n)}`).join(", ");
  return what + where(g.namespaces);
}

export function assessDetail(g: AssessGroup): string {
  const what = Object.entries(g.kinds)
    .map(([k, n]) => `${n} ${kindPlural(k, n)}`)
    .join(", ");
  return what + (g.namespace ? ` in ${g.namespace}` : "");
}

export function healthItem(g: FindingGroup, h: ClusterHealth): FixItem {
  const first = h.findings[g.members[0]];
  let link = "/";
  if (g.count === 1 && first) {
    const t = findingTarget(first);
    link = t ? rcaPath(t) : `/?group=${encodeURIComponent(g.key)}`;
  } else {
    link = `/?group=${encodeURIComponent(g.key)}`;
  }
  return {
    key: g.key,
    source: "health",
    title: g.count === 1 && first ? `${first.kind} ${first.name}: ${first.reason ?? first.message}` : g.title,
    detail: g.count === 1 && first ? first.message : healthDetail(g, h),
    tone: g.severity.toLowerCase(),
    severity: g.severity,
    impact: g.impact,
    env: g.env,
    link,
    system: g.system,
    stale: g.stale,
    since: g.since ?? first?.since,
    sinceAtLeast: g.since ? g.sinceAtLeast : first?.sinceAtLeast,
    sinceFrom: g.count === 1 ? first?.sinceFrom : undefined,
  };
}

export function assessItem(g: AssessGroup): FixItem {
  const q = new URLSearchParams({ check: g.check });
  if (g.namespace) q.set("ns", g.namespace);
  return {
    key: g.key,
    source: "assess",
    title: `${g.check} ${g.title}`,
    detail: assessDetail(g),
    tone: ASSESS_TONE[g.severity],
    severity: g.severity,
    impact: g.impact,
    env: g.env,
    link: `${ASSESS_PAGE[g.area] ?? "/network"}?${q}`,
  };
}

export interface FixOptions {
  /** Include groups in system namespaces. */
  system?: boolean;
  /** Keys to leave out (acknowledged or suppressed). */
  hidden?: (key: string) => boolean;
  limit?: number;
}

const SEVERITY_RANK: Record<string, number> = { Critical: 3, High: 3, Warning: 2, Medium: 2 };

/**
 * Highest impact first. Many issues share a score, so on a tie the more
 * severe one leads, then what is failing now (health) before what the
 * assessment found.
 */
function byImpact(x: FixItem, y: FixItem): number {
  return (
    y.impact - x.impact ||
    (SEVERITY_RANK[y.severity] ?? 1) - (SEVERITY_RANK[x.severity] ?? 1) ||
    Number(y.source === "health") - Number(x.source === "health") ||
    x.key.localeCompare(y.key)
  );
}

/** The issues to fix first across health and the assessment, by impact. */
export function fixFirst(h: ClusterHealth | undefined, a: AssessReport | undefined, o: FixOptions = {}): FixItem[] {
  const items: FixItem[] = [];
  for (const g of h?.groups ?? []) {
    if (g.stale || (g.system && !o.system)) continue;
    items.push(healthItem(g, h!));
  }
  for (const g of a?.groups ?? []) items.push(assessItem(g));
  return items
    .filter((i) => !o.hidden?.(i.key))
    .sort(byImpact)
    .slice(0, o.limit ?? 10);
}

/** The health groups, or one group per finding from an older engine. */
export function healthGroups(h: ClusterHealth): FindingGroup[] {
  if (h.groups) return h.groups;
  return h.findings.map((f, i) => ({
    key: `health|one|${f.kind}|${f.name}`,
    title: `${f.kind} ${f.name}`,
    severity: f.severity,
    impact: f.impact ?? 0,
    count: 1,
    members: [i],
  }));
}
