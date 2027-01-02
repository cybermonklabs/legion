import { resolve } from "node:path";
import { claudeInstall, isClaudeAtLeast } from "./host-records-claude-version";
import { Refusal } from "./host-records-runtime";

export type Host = "pi" | "claude" | "codex";
export type Selection = {
  host?: Host;
  case: string;
  schedule?: string;
  base?: string;
  claude: string;
  evidence: string;
};
export type Schedule = {
  case: string;
  name: string;
  base?: true;
  claude?: string;
};

const schedules: readonly Schedule[] = [
  { case: "startup", name: "keeper-message" },
  { case: "conformance", name: "store-unavailable" },
  { case: "conformance", name: "read-failure" },
  { case: "conformance", name: "effect-before-record" },
  { case: "conformance", name: "queue-operation-only" },
  { case: "handled", name: "effect-before-record" },
  { case: "handled", name: "record-before-answer" },
  { case: "handled", name: "after-answer" },
  { case: "handled", name: "before-effect" },
  { case: "handled", name: "message-kinds" },
  { case: "handled", name: "side-question" },
  { case: "handled", name: "answer-not-taken" },
  { case: "handled", name: "answer-waits" },
  { case: "handled", name: "answer-not-taken-by-bridge" },
  { case: "handled", name: "answer-waits-by-bridge" },
  { case: "handled", name: "kill-at-the-row" },
  { case: "handled", name: "burst-admission" },
  { case: "handled", name: "over-20000-records" },
  { case: "handled", name: "source-collisions" },
  { case: "handled", name: "two-routes" },
  { case: "handled", name: "later-attempts" },
  { case: "handled", name: "retry-in-the-other-mode" },
  { case: "handled", name: "retry-in-the-other-mode-by-bridge" },
  { case: "handled", name: "nats-restore" },
  { case: "handled", name: "terminal-retained-handle" },
  { case: "handled", name: "bridge-repeat-echo" },
  { case: "handled", name: "cut-off-turn" },
  { case: "handled", name: "held-card", claude: "2.1.326" },
  { case: "handled", name: "saved-cards-kill" },
  { case: "handled", name: "saved-cards-clear" },
  { case: "handled", name: "saved-cards-resume" },
  { case: "handled", name: "outage-line" },
  { case: "outage", name: "before-admission" },
  { case: "outage", name: "after-exposure" },
  { case: "outage", name: "records-silent" },
  { case: "outage", name: "records-damaged" },
  { case: "outage", name: "line-stops-nothing" },
  { case: "outage", name: "line-stops-nothing-by-bridge" },
  { case: "upgrade", name: "legacy-takeover", base: true },
  { case: "upgrade", name: "return-and-back", base: true },
  { case: "upgrade", name: "return-on-the-database", base: true },
  { case: "upgrade", name: "cut-command", base: true },
  { case: "upgrade", name: "pasted-card", base: true },
  {
    case: "upgrade",
    name: "waiting-message",
    base: true,
    claude: "2.1.333",
  },
  { case: "upgrade", name: "card-in-a-turn", base: true, claude: "2.1.326" },
  { case: "upgrade", name: "keeper-blank-line" },
  { case: "lost-record", name: "marked-card-fork" },
  { case: "lost-record", name: "record-deleted" },
  { case: "lost-record", name: "quoted-native-line" },
  { case: "lost-record", name: "unseen-post", base: true },
  { case: "follows", name: "restart-backlog" },
  { case: "follows", name: "new-session" },
  { case: "follows", name: "role-message" },
  { case: "origin", name: "session-dispatch-collision" },
  { case: "upgrade", name: "older-bridge", base: true },
  { case: "stop", name: "stop-not-known-retry" },
  { case: "stop", name: "released-plugin-stop", base: true },
  { case: "stop", name: "stop-unechoed" },
  { case: "expiry", name: "two-losses-quiet-control" },
  { case: "expiry", name: "reconnect-losses" },
  { case: "expiry", name: "unread-losses" },
  { case: "receipt-time", name: "requested-save" },
  { case: "receipt-time", name: "terminal-save" },
  { case: "receipt-time", name: "database-save" },
  { case: "receipt-time", name: "periodic-save-control" },
  { case: "event-restore", name: "database-restore" },
];
const relayCases = [
  "startup",
  "conformance",
  "handled",
  "repeat",
  "outage",
  "upgrade",
  "lost-record",
  "follows",
  "origin",
  "stop",
  "gap",
  "expiry",
  "receipt-time",
  "event-restore",
  "all",
];

export async function select(args: string[]): Promise<Selection> {
  const fields = new Map<string, string>();
  const allowed = new Set([
    "--case",
    "--schedule",
    "--host",
    "--evidence-dir",
    "--base",
    "--claude-version",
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
  if (!relayCases.includes(chosen)) throw new Refusal(`Unknown case ${chosen}`);
  const host = fields.get("--host");
  if (host !== undefined && !["pi", "claude", "codex"].includes(host))
    throw new Refusal(`Unsupported host ${host}`);
  const base = fields.get("--base");
  if (base !== undefined && !/^[0-9a-f]{40}$/.test(base))
    throw new Refusal("--base requires an exact 40-character commit");
  const claudeVersion = fields.get("--claude-version");
  if (claudeVersion !== undefined && host !== "claude")
    throw new Refusal("--claude-version requires --host claude");
  const evidence = fields.get("--evidence-dir");
  if (!evidence)
    throw new Refusal("--evidence-dir is required; use a new directory outside the checkout");
  const selection: Selection = {
    host: host as Host | undefined,
    case: chosen,
    schedule: fields.get("--schedule"),
    base,
    claude: claudeInstall(claudeVersion).version,
    evidence: resolve(evidence),
  };
  const selected = await selectedSchedules(selection);
  if (selected.length === 0) {
    const least = schedules.find(
      (item) => item.case === chosen && item.name === selection.schedule
    )?.claude;
    throw new Refusal(
      least !== undefined && !isClaudeAtLeast(selection.claude, least)
        ? `${chosen}/${selection.schedule} needs --claude-version ${least} or newer`
        : `Case or schedule does not apply to ${host ?? "all"}/${chosen}/${selection.schedule ?? "all"}`
    );
  }
  const startsOnBase = selected.some((item) => item.base);
  if (startsOnBase && !base) throw new Refusal(`${chosen} requires --base <exact commit>`);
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
        (selection.case === "all" || item.case === selection.case) &&
        (selection.schedule === undefined || item.name === selection.schedule) &&
        (item.claude === undefined || isClaudeAtLeast(selection.claude, item.claude))
    )
    .sort(
      (left, right) => Number(left.case === "receipt-time") - Number(right.case === "receipt-time")
    );
}
