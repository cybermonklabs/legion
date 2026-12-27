import type { Schedule } from "./host-records-options";

export type CodexSchedule = Schedule & { readonly host: "codex" };

/** Every Codex local relay schedule; no Stop surface, no receipt-time bound, and no pod placement. */
export const codexSchedules: readonly CodexSchedule[] = [
  { host: "codex", case: "conformance", name: "store-unavailable", placement: ["local"] },
  { host: "codex", case: "conformance", name: "read-failure", placement: ["local"] },
  { host: "codex", case: "conformance", name: "effect-before-record", placement: ["local"] },
  { host: "codex", case: "handled", name: "effect-before-record", placement: ["local"] },
  { host: "codex", case: "handled", name: "record-before-answer", placement: ["local"] },
  { host: "codex", case: "handled", name: "after-answer", placement: ["local"] },
  { host: "codex", case: "handled", name: "before-effect", placement: ["local"] },
  { host: "codex", case: "handled", name: "hook-context", placement: ["local"] },
  { host: "codex", case: "handled", name: "spilled-message", placement: ["local"] },
  { host: "codex", case: "handled", name: "shared-server", placement: ["local"] },
  { host: "codex", case: "handled", name: "custom-endpoint", placement: ["local"] },
  { host: "codex", case: "handled", name: "burst-admission", placement: ["local"] },
  { host: "codex", case: "handled", name: "nats-restore", placement: ["local"] },
  { host: "codex", case: "handled", name: "later-attempts", placement: ["local"] },
  { host: "codex", case: "handled", name: "over-20000-records", placement: ["local"] },
  { host: "codex", case: "handled", name: "source-collisions", placement: ["local"] },
  { host: "codex", case: "handled", name: "side-question", placement: ["local"] },
  { host: "codex", case: "handled", name: "codex-delayed-person", placement: ["local"] },
  { host: "codex", case: "handled", name: "codex-first-row-only", placement: ["local"] },
  { host: "codex", case: "handled", name: "codex-queue-refused", placement: ["local"] },
  { host: "codex", case: "handled", name: "codex-go-back", placement: ["local"] },
  { host: "codex", case: "outage", name: "before-admission", placement: ["local"] },
  { host: "codex", case: "outage", name: "after-exposure", placement: ["local"] },
  { host: "codex", case: "upgrade", name: "legacy-takeover", placement: ["local"] },
  { host: "codex", case: "lost-record", name: "marked-card-fork", placement: ["local"] },
  { host: "codex", case: "lost-record", name: "record-deleted", placement: ["local"] },
  { host: "codex", case: "lost-record", name: "quoted-native-line", placement: ["local"] },
  { host: "codex", case: "follows", name: "restart-backlog", placement: ["local"] },
  { host: "codex", case: "follows", name: "new-session", placement: ["local"] },
  { host: "codex", case: "origin", name: "session-dispatch-collision", placement: ["local"] },
  { host: "codex", case: "expiry", name: "two-losses-quiet-control", placement: ["local"] },
  { host: "codex", case: "expiry", name: "reconnect-losses", placement: ["local"] },
  { host: "codex", case: "expiry", name: "unread-losses", placement: ["local"] },
  { host: "codex", case: "event-restore", name: "database-restore", placement: ["local"] },
];

export const codexCases = [
  "conformance",
  "handled",
  "outage",
  "upgrade",
  "lost-record",
  "follows",
  "origin",
  "expiry",
  "event-restore",
  "all",
] as const;
