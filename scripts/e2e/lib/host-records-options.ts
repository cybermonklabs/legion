import { resolve } from "node:path";
import { Refusal } from "./host-records-runtime";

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
export type Schedule = { case: string; name: string; placement: readonly Placement[]; base?: true };

export const schedules: readonly Schedule[] = [
  { case: "startup", name: "keeper-message", placement: ["local"] },
  { case: "conformance", name: "store-unavailable", placement: ["local", "pod"] },
  { case: "conformance", name: "read-failure", placement: ["local", "pod"] },
  { case: "conformance", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "conformance", name: "replacement-fence", placement: ["pod"] },
  { case: "conformance", name: "queue-operation-only", placement: ["local", "pod"] },
  { case: "handled", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "handled", name: "record-before-answer", placement: ["local", "pod"] },
  { case: "handled", name: "after-answer", placement: ["local", "pod"] },
  { case: "handled", name: "before-effect", placement: ["local", "pod"] },
  { case: "handled", name: "message-kinds", placement: ["local"] },
  { case: "handled", name: "side-question", placement: ["local"] },
  { case: "handled", name: "burst-admission", placement: ["local"] },
  { case: "handled", name: "over-20000-records", placement: ["local"] },
  { case: "handled", name: "source-collisions", placement: ["local"] },
  { case: "handled", name: "two-routes", placement: ["local"] },
  { case: "handled", name: "later-attempts", placement: ["local"] },
  { case: "handled", name: "nats-restore", placement: ["local"] },
  { case: "handled", name: "terminal-retained-handle", placement: ["local"] },
  { case: "handled", name: "bridge-repeat-echo", placement: ["local"] },
  { case: "handled", name: "outage-line", placement: ["local"] },
  { case: "handled", name: "tester-chaos", placement: ["local"] },
  { case: "handled", name: "tester-stop-unechoed", placement: ["local"] },
  { case: "handled", name: "tester-cannot-open", placement: ["local"] },
  { case: "handled", name: "tester-clear", placement: ["local"] },
  { case: "handled", name: "tester-two-processes", placement: ["local"] },
  { case: "handled", name: "tester-chaos-terminal", placement: ["local"] },
  { case: "handled", name: "tester-copies", placement: ["local"] },
  { case: "handled", name: "tester-damaged", placement: ["local"] },
  { case: "handled", name: "tester-forged", placement: ["local"] },
  { case: "handled", name: "tester-list-bridge", placement: ["local"] },
  { case: "handled", name: "tester-list-terminal", placement: ["local"] },
  { case: "outage", name: "before-admission", placement: ["local"] },
  { case: "outage", name: "after-exposure", placement: ["local"] },
  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },
  { case: "upgrade", name: "return-and-back", placement: ["local"], base: true },
  { case: "upgrade", name: "tester-scale", placement: ["local"], base: true },
  { case: "upgrade", name: "tester-old-file-damaged", placement: ["local"], base: true },
  { case: "upgrade", name: "tester-scale-keeper", placement: ["local"], base: true },
  { case: "upgrade", name: "keeper-blank-line", placement: ["local", "pod"] },
  { case: "lost-record", name: "marked-card-fork", placement: ["local"] },
  { case: "lost-record", name: "record-deleted", placement: ["local", "pod"] },
  { case: "lost-record", name: "quoted-native-line", placement: ["local", "pod"] },
  { case: "follows", name: "restart-backlog", placement: ["local", "pod"] },
  { case: "follows", name: "new-session", placement: ["local", "pod"] },
  { case: "follows", name: "role-message", placement: ["local"] },
  { case: "origin", name: "session-dispatch-collision", placement: ["local"] },
  { case: "stop", name: "stop-not-known-retry", placement: ["local"] },
  { case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { case: "expiry", name: "reconnect-losses", placement: ["local"] },
  { case: "expiry", name: "unread-losses", placement: ["local"] },
  { case: "receipt-time", name: "requested-save", placement: ["local", "pod"] },
  { case: "receipt-time", name: "terminal-save", placement: ["local"] },
  { case: "receipt-time", name: "database-save", placement: ["local"] },
  { case: "receipt-time", name: "periodic-save-control", placement: ["local", "pod"] },
  { case: "event-restore", name: "database-restore", placement: ["local"] },
  { case: "rollback", name: "new-old-new", placement: ["pod"] },
  { case: "rollback", name: "tester-born-old", placement: ["pod"] },
  { case: "conformance", name: "tester-replacement-saves", placement: ["pod"] },
];
const relayCases = [
  "startup",
  "conformance",
  "handled",
  "outage",
  "upgrade",
  "lost-record",
  "follows",
  "origin",
  "stop",
  "expiry",
  "receipt-time",
  "event-restore",
  "all",
];
const podCases = [
  "conformance",
  "handled",
  "upgrade",
  "lost-record",
  "follows",
  "rollback",
  "receipt-time",
  "all",
];

export async function select(args: string[], placement: Placement): Promise<Selection> {
  const fields = new Map<string, string>();
  const allowed = new Set([
    "--case",
    "--schedule",
    "--host",
    "--evidence-dir",
    placement === "pod" ? "--base-image" : "--base",
  ]);
  for (let index = 0; index < args.length; index += 2) {
    const key = args[index]!;
    const value = args[index + 1];
    if (!allowed.has(key)) throw new Refusal(`Unknown option ${key}`);
    if (!value || value.startsWith("--")) throw new Refusal(`${key} requires a value`);
    if (fields.has(key)) throw new Refusal(`${key} was supplied twice`);
    fields.set(key, value);
  }
  const chosen = fields.get("--case") ?? "all";
  if (!(placement === "pod" ? podCases : relayCases).includes(chosen))
    throw new Refusal(`Unknown ${placement} case ${chosen}`);
  const host = fields.get("--host");
  if (
    host !== undefined &&
    !["pi", "claude", ...(placement === "local" ? ["codex"] : [])].includes(host)
  )
    throw new Refusal(`Unsupported ${placement} host ${host}`);
  const base = fields.get("--base");
  if (base !== undefined && !/^[0-9a-f]{40}$/.test(base))
    throw new Refusal("--base requires an exact 40-character commit");
  const baseImage = fields.get("--base-image");
  if (baseImage !== undefined && !/^\S+@sha256:[0-9a-f]{64}$/.test(baseImage))
    throw new Refusal("--base-image requires an immutable image digest");
  const evidence = fields.get("--evidence-dir");
  if (!evidence)
    throw new Refusal("--evidence-dir is required; use a new directory outside the checkout");
  const selection: Selection = {
    placement,
    host: host as Host | undefined,
    case: chosen,
    schedule: fields.get("--schedule"),
    base,
    baseImage,
    evidence: resolve(evidence),
  };
  const selected = await selectedSchedules(selection);
  if (selected.length === 0)
    throw new Refusal(
      `Case or schedule does not apply to ${placement}/${host ?? "all"}/${chosen}/${selection.schedule ?? "all"}`
    );
  if (selected.some((item) => item.base) && !base)
    throw new Refusal(`${chosen} requires --base <exact commit>`);
  if (selected.some((item) => item.case === "rollback") && !baseImage)
    throw new Refusal(`${chosen} requires --base-image <image@sha256:digest>`);
  return selection;
}

export async function selectedSchedules(
  selection: Selection
): Promise<(Schedule & { host: Host })[]> {
  const [{ piSchedules }, { codexSchedules }] = await Promise.all([
    import("./host-records-pi-schedules"),
    import("./host-records-codex-schedules"),
  ]);
  return [
    ...schedules.map((item) => ({ ...item, host: "claude" as const })),
    ...piSchedules,
    ...codexSchedules,
  ]
    .filter(
      (item) =>
        (selection.host === undefined || item.host === selection.host) &&
        item.placement.includes(selection.placement) &&
        (selection.case === "all" || item.case === selection.case) &&
        (selection.schedule === undefined || item.name === selection.schedule)
    )
    .sort(
      (left, right) => Number(left.case === "receipt-time") - Number(right.case === "receipt-time")
    );
}
