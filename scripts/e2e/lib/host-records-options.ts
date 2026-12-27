import { resolve } from "node:path";

export type Placement = "local" | "pod";
export type Host = "pi" | "claude" | "codex";
export type Selection = {
  placement: Placement;
  host?: Host;
  case: string;
  schedule?: string;
  base?: string;
  baseImage?: string;
  evidence: string;
};
export type Schedule = { case: string; name: string; placement: readonly Placement[] };

export const schedules: readonly Schedule[] = [
  { case: "conformance", name: "store-unavailable", placement: ["local", "pod"] },
  { case: "conformance", name: "read-failure", placement: ["local", "pod"] },
  { case: "conformance", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "conformance", name: "replacement-fence", placement: ["pod"] },
  { case: "conformance", name: "queue-operation-only", placement: ["local", "pod"] },
  { case: "handled", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "handled", name: "record-before-answer", placement: ["local", "pod"] },
  { case: "handled", name: "after-answer", placement: ["local", "pod"] },
  { case: "handled", name: "before-effect", placement: ["local"] },
  { case: "handled", name: "burst-admission", placement: ["local"] },
  { case: "handled", name: "source-collisions", placement: ["local"] },
  { case: "handled", name: "terminal-retained-handle", placement: ["local"] },
  { case: "handled", name: "bridge-repeat-echo", placement: ["local"] },
  { case: "outage", name: "before-admission", placement: ["local"] },
  { case: "outage", name: "after-exposure", placement: ["local"] },
  { case: "upgrade", name: "legacy-takeover", placement: ["local"] },
  { case: "upgrade", name: "keeper-blank-line", placement: ["local", "pod"] },
  { case: "lost-record", name: "marked-card-fork", placement: ["local"] },
  { case: "lost-record", name: "record-deleted", placement: ["local", "pod"] },
  { case: "lost-record", name: "quoted-native-line", placement: ["local", "pod"] },
  { case: "follows", name: "restart-backlog", placement: ["local", "pod"] },
  { case: "follows", name: "new-session", placement: ["local", "pod"] },
  { case: "origin", name: "session-dispatch-collision", placement: ["local"] },
  { case: "stop", name: "stop-not-known-retry", placement: ["local"] },
  { case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { case: "receipt-time", name: "requested-save-1x", placement: ["local", "pod"] },
  { case: "receipt-time", name: "requested-save-10x", placement: ["local", "pod"] },
  { case: "receipt-time", name: "periodic-save-control", placement: ["pod"] },
  { case: "event-restore", name: "database-restore", placement: ["local"] },
  { case: "rollback", name: "new-old-new", placement: ["pod"] },
];
const relayCases = ["conformance", "handled", "outage", "upgrade", "lost-record", "follows", "origin", "stop", "expiry", "receipt-time", "event-restore", "all"];
const podCases = ["conformance", "handled", "lost-record", "follows", "rollback", "receipt-time", "all"];
const otherHostSchedules = ["codex-delayed-person", "codex-first-row-only", "codex-go-back"];

export class Refusal extends Error {}

export function select(args: string[], placement: Placement): Selection {
  const fields = new Map<string, string>();
  const allowed = new Set(["--case", "--schedule", "--host", "--evidence-dir", placement === "pod" ? "--base-image" : "--base"]);
  for (let index = 0; index < args.length; index += 2) {
    const key = args[index]!;
    const value = args[index + 1];
    if (!allowed.has(key)) throw new Refusal(`Unknown option ${key}`);
    if (!value || value.startsWith("--")) throw new Refusal(`${key} requires a value`);
    if (fields.has(key)) throw new Refusal(`${key} was supplied twice`);
    fields.set(key, value);
  }
  const chosen = fields.get("--case") ?? "all";
  if (!(placement === "pod" ? podCases : relayCases).includes(chosen)) throw new Refusal(`Unknown ${placement} case ${chosen}`);
  const host = fields.get("--host");
  if (host !== undefined && !["pi", "claude", ...(placement === "local" ? ["codex"] : [])].includes(host)) throw new Refusal(`Unsupported ${placement} host ${host}`);
  if (host !== undefined && host !== "claude") throw new Refusal(`${host} has no packed-host implementation in this driver`);
  if (host === undefined) throw new Refusal("--host claude is required until the Pi and Codex drivers are implemented; an omitted host cannot pass the all-host acceptance command");
  const schedule = fields.get("--schedule");
  if (schedule !== undefined && (otherHostSchedules.includes(schedule) || !schedules.some((item) => item.name === schedule && item.placement.includes(placement) && (chosen === "all" || item.case === chosen)))) {
    throw new Refusal(`Schedule ${schedule} does not apply to ${placement}/${host}/${chosen}`);
  }
  const base = fields.get("--base");
  if (base !== undefined && !/^[0-9a-f]{40}$/.test(base)) throw new Refusal("--base requires an exact 40-character commit");
  const baseImage = fields.get("--base-image");
  if (baseImage !== undefined && !/^\S+@sha256:[0-9a-f]{64}$/.test(baseImage)) throw new Refusal("--base-image requires an immutable image digest");
  if (placement === "local" && ["all", "upgrade"].includes(chosen) && !base) throw new Refusal(`${chosen} requires --base <exact commit>`);
  if (placement === "pod" && ["all", "rollback"].includes(chosen) && !baseImage) throw new Refusal(`${chosen} requires --base-image <image@sha256:digest>`);
  const evidence = fields.get("--evidence-dir");
  if (!evidence) throw new Refusal("--evidence-dir is required; use a new directory outside the checkout");
  return { placement, host: host as Host, case: chosen, schedule, base, baseImage, evidence: resolve(evidence) };
}

export function selectedSchedules(selection: Selection): Schedule[] {
  return schedules.filter((item) => item.placement.includes(selection.placement) && (selection.case === "all" || item.case === selection.case) && (selection.schedule === undefined || item.name === selection.schedule));
}
