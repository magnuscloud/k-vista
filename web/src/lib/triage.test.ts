import { describe, expect, it } from "vitest";
import { fixFirst, kindPlural } from "./triage";
import type { AssessReport, ClusterHealth } from "./types";

const health = {
  findings: [
    { severity: "Warning", kind: "PersistentVolumeClaim", name: "payments/data-0", message: "claim is Pending", env: "prod", impact: 77 },
    { severity: "Warning", kind: "PersistentVolumeClaim", name: "payments/data-1", message: "claim is Pending", env: "prod", impact: 77 },
    { severity: "Critical", kind: "Pod", name: "kube-system/aws-node-x", message: "CrashLoopBackOff", system: true, impact: 78 },
    { severity: "Critical", kind: "Job", name: "batch/backup-20250911", message: "Job failed", stale: true, impact: 23 },
  ],
  groups: [
    { key: "health|one|Pod|kube-system/aws-node-x", title: "Pod kube-system/aws-node-x", severity: "Critical", impact: 78, count: 1, members: [2], system: true },
    { key: "health|storageclass|gp3", title: "StorageClass gp3 does not exist", severity: "Warning", impact: 80, env: "prod", count: 2, shared: true, namespaces: ["payments"], members: [0, 1] },
    { key: "health|jobs|batch|backup", title: "Runs of Job backup-… in batch failed", severity: "Critical", impact: 23, count: 1, members: [3], stale: true },
  ],
} as unknown as ClusterHealth;

const assess = {
  findings: [],
  groups: [
    { key: "assess|NET-01|orders-dev", check: "NET-01", area: "network", title: "Service selector matches no pods", severity: "High", namespace: "orders-dev", env: "nonprod", impact: 68, count: 3, kinds: { Service: 3 }, members: [] },
  ],
} as unknown as AssessReport;

describe("fix first", () => {
  it("ranks across health and the assessment by impact, without system or stale issues", () => {
    const items = fixFirst(health, assess);
    expect(items.map((i) => i.key)).toEqual(["health|storageclass|gp3", "assess|NET-01|orders-dev"]);
    expect(items[0].detail).toBe("2 PersistentVolumeClaims in payments");
    expect(items[1].link).toBe("/network?check=NET-01&ns=orders-dev");
    expect(items[1].detail).toBe("3 Services in orders-dev");
  });
  it("includes system issues on request and leaves out hidden ones", () => {
    const items = fixFirst(health, assess, { system: true, hidden: (k) => k.startsWith("assess|") });
    expect(items.map((i) => i.key)).toEqual(["health|storageclass|gp3", "health|one|Pod|kube-system/aws-node-x"]);
  });
  it("puts what is down now before assessment findings with the same score", () => {
    const down = ["a", "b", "c"].map((n) => ({ severity: "Critical", kind: "Deployment", name: `shop/${n}`, message: "0/1 replicas available" }));
    const h = {
      findings: down,
      groups: down.map((f, i) => ({ key: `health|one|Deployment|${f.name}`, title: f.name, severity: "Critical", impact: 68, count: 1, members: [i] })),
    } as unknown as ClusterHealth;
    const group = (check: string, severity: string) => ({ key: `assess|${check}|shop`, check, area: "network", title: check, severity, namespace: "shop", impact: 68, count: 1, kinds: { Service: 1 }, members: [] });
    const a = { findings: [], groups: [group("NET-04", "Medium"), group("NET-01", "High")] } as unknown as AssessReport;
    expect(fixFirst(h, a, { limit: 4 }).map((i) => i.key)).toEqual([
      "health|one|Deployment|shop/a",
      "health|one|Deployment|shop/b",
      "health|one|Deployment|shop/c",
      "assess|NET-01|shop",
    ]);
  });
  it("pluralises kinds", () => {
    expect(kindPlural("Ingress", 2)).toBe("Ingresses");
    expect(kindPlural("NetworkPolicy", 3)).toBe("NetworkPolicies");
    expect(kindPlural("Service", 1)).toBe("Service");
  });
});
