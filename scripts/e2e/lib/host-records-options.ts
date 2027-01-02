import { resolve } from "node:path";
import { claudeInstall, isClaudeAtLeast } from "./host-records-claude-version";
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
  /** The version of Claude Code that runs. */
  claude: string;
  evidence: string;
};
/**
 * `base` marks a schedule that starts on the base release: `--base` locally, `--base-image` in a pod.
 * `claude` is the least version of Claude Code that the schedule needs.
 */
export type Schedule = {
  case: string;
  name: string;
  placement: readonly Placement[];
  base?: true;
  claude?: string;
};

const schedules: readonly Schedule[] = [
  { case: "startup", name: "keeper-message", placement: ["local"] },
  { case: "startup", name: "new-workspace", placement: ["local"] },
  { case: "conformance", name: "store-unavailable", placement: ["local", "pod"] },
  { case: "conformance", name: "read-failure", placement: ["local", "pod"] },
  { case: "conformance", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "conformance", name: "replacement-fence", placement: ["pod"] },
  { case: "conformance", name: "queue-operation-only", placement: ["local", "pod"] },
  { case: "handled", name: "effect-before-record", placement: ["local", "pod"] },
  { case: "handled", name: "record-before-answer", placement: ["local", "pod"] },
  { case: "handled", name: "after-answer", placement: ["local", "pod"] },
  { case: "handled", name: "before-effect", placement: ["local", "pod"] },
  { case: "handled", name: "message-kinds", placement: ["local", "pod"] },
  { case: "handled", name: "side-question", placement: ["local", "pod"] },
  { case: "handled", name: "answer-not-taken", placement: ["local"] },
  { case: "handled", name: "answer-waits", placement: ["local"] },
  { case: "handled", name: "answer-not-taken-by-bridge", placement: ["local"] },
  { case: "handled", name: "answer-waits-by-bridge", placement: ["local"] },
  { case: "handled", name: "answer-behind-a-proxy", placement: ["pod"] },
  { case: "handled", name: "kill-at-the-row", placement: ["local"] },
  { case: "handled", name: "burst-admission", placement: ["local"] },
  { case: "handled", name: "over-20000-records", placement: ["local"] },
  { case: "handled", name: "source-collisions", placement: ["local"] },
  { case: "handled", name: "two-routes", placement: ["local"] },
  { case: "handled", name: "later-attempts", placement: ["local"] },
  { case: "handled", name: "retry-in-the-other-mode", placement: ["local"] },
  { case: "handled", name: "retry-in-the-other-mode-by-bridge", placement: ["local"] },
  { case: "handled", name: "nats-restore", placement: ["local", "pod"] },
  { case: "handled", name: "terminal-retained-handle", placement: ["local"] },
  { case: "handled", name: "bridge-repeat-echo", placement: ["local"] },
  { case: "handled", name: "cut-off-turn", placement: ["local"] },
  { case: "handled", name: "held-card", placement: ["local"], claude: "2.1.326" },
  { case: "handled", name: "saved-cards-kill", placement: ["local"] },
  { case: "handled", name: "saved-cards-clear", placement: ["local"] },
  { case: "handled", name: "saved-cards-resume", placement: ["local"] },
  { case: "handled", name: "ended-before-its-request", placement: ["local"] },
  { case: "handled", name: "ended-in-a-compaction", placement: ["local"] },
  { case: "handled", name: "cleared-in-a-compaction", placement: ["local"] },
  { case: "handled", name: "long-compaction", placement: ["local"] },
  { case: "handled", name: "server-comes-back", placement: ["local"] },
  { case: "handled", name: "ended-in-a-later-compaction", placement: ["local"] },
  { case: "handled", name: "model-thinks-first", placement: ["local"] },
  { case: "handled", name: "stopped-before-its-request", placement: ["local"] },
  { case: "handled", name: "ended-before-any-answer", placement: ["local"] },
  { case: "handled", name: "taken-back-with-a-prompt", placement: ["local"] },
  { case: "handled", name: "taken-back-after-a-compaction", placement: ["local"] },
  { case: "handled", name: "taken-back-after-an-overflow", placement: ["local"] },
  { case: "handled", name: "request-fails", placement: ["local"] },
  { case: "handled", name: "stopped-in-a-pane-by-bridge", placement: ["local"] },
  { case: "handled", name: "two-cards-in-the-hook", placement: ["local"] },
  { case: "handled", name: "left-by-the-conversation", placement: ["local"] },
  { case: "handled", name: "cards-beside-a-side-question", placement: ["local"] },
  { case: "handled", name: "outage-line", placement: ["local"] },
  { case: "outage", name: "before-admission", placement: ["local"] },
  { case: "outage", name: "after-exposure", placement: ["local"] },
  { case: "outage", name: "records-silent", placement: ["local"] },
  { case: "outage", name: "records-damaged", placement: ["local"] },
  { case: "outage", name: "records-removed", placement: ["local"] },
  { case: "outage", name: "line-stops-nothing", placement: ["local"] },
  { case: "outage", name: "line-stops-nothing-by-bridge", placement: ["local"] },
  { case: "handled", name: "retry-with-its-own-key", placement: ["local"] },
  { case: "handled", name: "retry-with-its-own-key-by-bridge", placement: ["local"] },
  { case: "handled", name: "corrected-words", placement: ["local"] },
  { case: "handled", name: "corrected-words-by-bridge", placement: ["local"] },
  { case: "handled", name: "late-while-dispatch-is-away", placement: ["local"] },
  { case: "handled", name: "late-while-dispatch-is-away-by-bridge", placement: ["local"] },
  { case: "upgrade", name: "other-mode-after-the-upgrade", placement: ["local"], base: true },
  { case: "upgrade", name: "other-mode-after-the-upgrade-by-bridge", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-at-the-take", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-at-the-take-by-bridge", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-the-note", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-the-note-by-bridge", placement: ["local"], base: true },
  { case: "handled", name: "command-delay-restart", placement: ["local"] },
  { case: "handled", name: "command-delay-restart-by-bridge", placement: ["local"] },
  { case: "handled", name: "command-delay-store", placement: ["local"] },
  { case: "handled", name: "command-delay-store-by-bridge", placement: ["local"] },
  { case: "handled", name: "command-delay-turn", placement: ["local"] },
  { case: "handled", name: "command-delay-turn-by-bridge", placement: ["local"] },
  { case: "upgrade", name: "early-return", placement: ["local"], base: true },
  { case: "upgrade", name: "early-return-synthetic-resume-only", placement: ["local"], base: true },
  { case: "upgrade", name: "early-return-missing-records", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-accept-before-note", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-accept-before-note-by-bridge", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-accept-before-note-command", placement: ["local"], base: true },
  { case: "upgrade", name: "killed-after-accept-before-note-command-by-bridge", placement: ["local"], base: true },
  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },
  { case: "upgrade", name: "return-and-back", placement: ["local"], base: true },
  { case: "upgrade", name: "return-on-the-database", placement: ["local"], base: true },
  { case: "upgrade", name: "cut-command", placement: ["local", "pod"], base: true },
  { case: "upgrade", name: "pasted-card", placement: ["local"], base: true },
  {
    case: "upgrade",
    name: "waiting-message",
    placement: ["local"],
    base: true,
    claude: "2.1.333",
  },
  { case: "upgrade", name: "card-in-a-turn", placement: ["local"], base: true, claude: "2.1.326" },
  { case: "upgrade", name: "keeper-blank-line", placement: ["local", "pod"] },
  { case: "lost-record", name: "marked-card-fork", placement: ["local"] },
  { case: "lost-record", name: "record-deleted", placement: ["local", "pod"] },
  { case: "lost-record", name: "quoted-native-line", placement: ["local", "pod"] },
  { case: "lost-record", name: "unseen-post", placement: ["local", "pod"], base: true },
  { case: "lost-record", name: "old-launcher-saves", placement: ["pod"] },
  { case: "lost-record", name: "old-pod-saves", placement: ["pod"] },
  { case: "follows", name: "restart-backlog", placement: ["local", "pod"] },
  { case: "follows", name: "new-session", placement: ["local", "pod"] },
  { case: "follows", name: "fork-keeps-topics", placement: ["local"] },
  { case: "follows", name: "fork-killed-before-registration", placement: ["local"] },
  { case: "follows", name: "clear-after-fork", placement: ["local"] },
  { case: "follows", name: "fork-in-a-new-process", placement: ["local"] },
  { case: "follows", name: "role-message", placement: ["local"] },
  { case: "follows", name: "role-moves", placement: ["local"] },
  { case: "follows", name: "legion-role-stays", placement: ["local"] },
  { case: "follows", name: "role-taken", placement: ["local"] },
  { case: "follows", name: "role-taken-by-bridge", placement: ["local"] },
  { case: "follows", name: "role-after-a-clear", placement: ["local"] },
  { case: "follows", name: "role-stays-beside", placement: ["local"] },
  { case: "follows", name: "topics-asked-by-name", placement: ["local"] },
  { case: "follows", name: "asked-while-a-person-ends", placement: ["local"] },
  { case: "follows", name: "unsubscribed-by-a-person", placement: ["local"] },
  { case: "follows", name: "unsubscribed-in-the-other-spelling", placement: ["local"] },
  { case: "follows", name: "unsubscribed-while-it-follows", placement: ["local"] },
  { case: "follows", name: "unsubscribe-refused-at-the-kill", placement: ["local"] },
  { case: "origin", name: "session-dispatch-collision", placement: ["local"] },
  { case: "upgrade", name: "older-bridge", placement: ["local"], base: true },
  { case: "stop", name: "still-in-envoy", placement: ["local"] },
  { case: "stop", name: "still-in-envoy-by-bridge", placement: ["local", "pod"] },
  { case: "stop", name: "stop-not-known-retry", placement: ["local"] },
  { case: "stop", name: "released-plugin-stop", placement: ["local"], base: true },
  { case: "stop", name: "stop-unechoed", placement: ["local"] },
  { case: "stop", name: "retried-then-stopped", placement: ["local"] },
  { case: "stop", name: "retried-then-stopped-by-bridge", placement: ["local"] },
  { case: "stop", name: "stopped-on-its-line", placement: ["local"] },
  { case: "stop", name: "dropped-after-a-stop", placement: ["local"] },
  { case: "stop", name: "refused-before-a-stop", placement: ["local"] },
  { case: "stop", name: "stopped-in-the-hand-over", placement: ["local"] },
  { case: "stop", name: "stopped-in-its-save", placement: ["local"] },
  { case: "stop", name: "waits-behind-a-line", placement: ["local"] },
  { case: "handled", name: "escaped-before-a-switch", placement: ["local"] },
  { case: "handled", name: "steps-fail", placement: ["local"] },
  { case: "handled", name: "late-cards", placement: ["local"] },
  { case: "handled", name: "late-quote", placement: ["local"] },
  { case: "handled", name: "unsaved-line", placement: ["local"] },
  { case: "handled", name: "card-at-a-lost-link", placement: ["local"] },
  { case: "handled", name: "server-away-after-a-clear", placement: ["local"] },
  { case: "handled", name: "while-the-link-moves", placement: ["local"] },
  { case: "handled", name: "two-terminals-after-a-lost-server", placement: ["local"] },
  { case: "handled", name: "asked-in-the-other-terminal", placement: ["local"] },
  { case: "handled", name: "slow-start-hook", placement: ["local"] },
  { case: "handled", name: "plugin-updated", placement: ["local"] },
  { case: "handled", name: "plugins-reloaded", placement: ["local"] },
  { case: "handled", name: "terminals-that-exchange-sessions", placement: ["local"] },
  { case: "handled", name: "killed-server-on-an-older-bun", placement: ["local"] },
  { case: "handled", name: "asleep-after-a-clear", placement: ["local"] },
  { case: "handled", name: "beside-a-background-agent", placement: ["local"] },
  { case: "handled", name: "carried-then-compacted", placement: ["local"] },
  { case: "handled", name: "card-before-the-step", placement: ["local"] },
  { case: "handled", name: "quoted-then-compacted", placement: ["local"] },
  { case: "handled", name: "refused-until-the-turn-ends", placement: ["local"] },
  { case: "handled", name: "two-terminals-one-command", placement: ["local"] },
  { case: "handled", name: "two-terminals-open", placement: ["local"] },
  { case: "handled", name: "side-question-unanswered", placement: ["local"] },
  { case: "stop", name: "main-early", placement: ["local"], claude: "2.1.311" },
  { case: "stop", name: "main-late", placement: ["local"], claude: "2.1.311" },
  { case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { case: "expiry", name: "reconnect-losses", placement: ["local"] },
  { case: "expiry", name: "unread-losses", placement: ["local"] },
  { case: "follows", name: "native-paced", placement: ["local"] },
  { case: "follows", name: "native-gaps", placement: ["local"] },
  { case: "follows", name: "native-ends-unread", placement: ["local"] },
  { case: "follows", name: "native-wakes-once", placement: ["local"] },
  { case: "follows", name: "native-prints-with-unread-mail", placement: ["local"] },
  { case: "follows", name: "native-clears-in-place", placement: ["local"] },
  { case: "follows", name: "native-clears-twice", placement: ["local"] },
  { case: "follows", name: "native-order-when-the-mail-server-stops", placement: ["local"] },
  { case: "follows", name: "native-order-when-the-log-server-stops", placement: ["local"] },
  { case: "follows", name: "relay-order-when-the-log-server-stops", placement: ["local"] },
  { case: "follows", name: "native-order-at-a-compaction", placement: ["local"] },
  { case: "follows", name: "relay-order-at-a-compaction", placement: ["local"] },
  { case: "follows", name: "native-order-at-a-silent-dispatch", placement: ["local"] },
  { case: "follows", name: "relay-order-at-a-silent-dispatch", placement: ["local"] },
  { case: "follows", name: "native-order-at-a-refusal", placement: ["local"] },
  { case: "follows", name: "relay-order-at-a-refusal", placement: ["local"] },
  { case: "follows", name: "native-server-dies-in-the-clear", placement: ["local"] },
  { case: "follows", name: "native-dies-in-the-clear", placement: ["local"] },
  { case: "follows", name: "native-goes-back-to-the-left", placement: ["local"] },
  { case: "follows", name: "native-goes-back-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-goes-back-in-new-programs", placement: ["local"] },
  { case: "follows", name: "native-goes-back-in-a-new-program", placement: ["local"] },
  { case: "follows", name: "native-clears-after-a-second-program", placement: ["local"] },
  { case: "follows", name: "native-kept-card-at-a-stop", placement: ["local"] },
  { case: "follows", name: "native-kept-card-at-a-kill", placement: ["local"] },
  { case: "follows", name: "native-follows-while-stopped", placement: ["local"] },
  { case: "follows", name: "native-goes-back-once-answered", placement: ["local"] },
  { case: "follows", name: "native-goes-back-once-answered-in-a-new-program", placement: ["local"] },
  { case: "follows", name: "native-goes-back-once-answered-in-new-programs", placement: ["local"] },
  { case: "follows", name: "native-tries-appends", placement: ["local"] },
  { case: "follows", name: "native-keeps-notes", placement: ["local"] },
  { case: "follows", name: "native-how-many-wait", placement: ["local"] },
  { case: "follows", name: "native-store-loss-at-work", placement: ["local"] },
  { case: "follows", name: "native-store-loss-while-stopped", placement: ["local"] },
  { case: "follows", name: "native-never-sees-a-project", placement: ["local"] },
  { case: "follows", name: "native-saved-stop-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-saved-goes-on-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-deletes", placement: ["local"] },
  { case: "follows", name: "native-commands-around-a-clear", placement: ["local"] },
  { case: "follows", name: "native-commands-under-another-id", placement: ["local"] },
  { case: "follows", name: "native-lost-record", placement: ["local"] },
  { case: "follows", name: "native-wakes-once-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-origin", placement: ["local"] },
  { case: "follows", name: "native-there-and-back", placement: ["local"] },
  { case: "follows", name: "native-over-back-over", placement: ["local"] },
  { case: "follows", name: "native-writes-to-a-role", placement: ["local"] },
  { case: "follows", name: "native-loses-a-project", placement: ["local"] },
  { case: "follows", name: "native-stop-after-the-way-back", placement: ["local"] },
  { case: "follows", name: "native-stop-after-a-second-send", placement: ["local"] },
  { case: "follows", name: "native-stop-after-a-second-send-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-stop-after-both", placement: ["local"] },
  { case: "follows", name: "native-stop-beside-a-question", placement: ["local"] },
  { case: "follows", name: "native-stop-beside-a-question-after-a-card", placement: ["local"] },
  { case: "follows", name: "native-stop-beside-a-question-first", placement: ["local"] },
  { case: "follows", name: "native-stop-after-a-second-send-aside-first", placement: ["local"] },
  { case: "follows", name: "native-stop-after-a-second-send-on-the-relay-aside-first", placement: ["local"] },
  { case: "follows", name: "native-commands-on-the-relay", placement: ["local"] },
  { case: "follows", name: "native-quiet-cards", placement: ["local"] },
  { case: "follows", name: "native-quiet-cards-after-a-kill", placement: ["local"] },
  { case: "follows", name: "native-quiet-cards-at-a-clear", placement: ["local"] },
  { case: "receipt-time", name: "requested-save", placement: ["local", "pod"] },
  { case: "receipt-time", name: "terminal-save", placement: ["local"] },
  { case: "receipt-time", name: "database-save", placement: ["local"] },
  { case: "receipt-time", name: "periodic-save-control", placement: ["local", "pod"] },
  { case: "event-restore", name: "database-restore", placement: ["local"] },
  { case: "rollback", name: "new-old-new", placement: ["pod"] },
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
const podCases = [
  "conformance",
  "handled",
  "upgrade",
  "lost-record",
  "follows",
  "stop",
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
    ...(placement === "pod" ? ["--base-image"] : ["--base", "--claude-version"]),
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
  const claudeVersion = fields.get("--claude-version");
  if (claudeVersion !== undefined && host !== "claude")
    throw new Refusal("--claude-version requires --host claude");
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
        : `Case or schedule does not apply to ${placement}/${host ?? "all"}/${chosen}/${selection.schedule ?? "all"}`
    );
  }
  const startsOnBase = selected.some((item) => item.base);
  if (placement === "local" && startsOnBase && !base)
    throw new Refusal(`${chosen} requires --base <exact commit>`);
  if (
    placement === "pod" &&
    (startsOnBase || selected.some((item) => item.case === "rollback")) &&
    !baseImage
  )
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
        (selection.schedule === undefined || item.name === selection.schedule) &&
        (!["main-early", "main-late"].includes(item.name) ||
          (item.host === "claude" && selection.claude === "2.1.311")) &&
        (item.claude === undefined || isClaudeAtLeast(selection.claude, item.claude))
    )
    .sort(
      (left, right) => Number(left.case === "receipt-time") - Number(right.case === "receipt-time")
    );
}
