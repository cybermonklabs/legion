/**
 * The plugins' share of a resume record. Oh My Pi leaves a compaction's record out once it passes 256 KiB, and every
 * start then reads the whole session, so the record of the busiest session may take `RECORD_MARK` bytes. The fork
 * measures that whole record with packed plugins (`test/session/record-size-busy.test.ts`). This test holds what the
 * plugins' reducers add to one, over a session with half as much mail, whose states are 5 % smaller.
 *
 * A new reducer needs its entries in `busySession`, and room in `SHARE`: about its own size.
 */
import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import type { AnySessionReducer, HostEntry } from "@legion/pi-shared/pi-types";
import { legionSessionReducers } from "../../pi-legion/src/session-reducers";
import { envoySessionReducers } from "./session-reducers";

const RECORD_MARK = 232_000;
const SHARE = 125_000;
/** The states of 1,000 bytes or more when `SHARE` was set: 121,260 bytes with the others. */
const NOTED: Record<string, number> = {
  "pi-envoy.card-times": 47_156,
  "pi-envoy.replay-ledger": 29_508,
  "pi-envoy.card-reads": 25_660,
  "pi-envoy.todo-plan": 4_552,
  "pi-envoy.handled-attempts": 3_392,
  "pi-envoy.command-receipts": 3_124,
  "pi-envoy.stale-asks": 2_092,
  "pi-legion.trial-journal": 1_660,
  "pi-envoy.held-notices": 1_480,
  "pi-legion.workspace-notices": 1_248,
};

const HOUR = 3_600_000;
const START = Date.parse("2026-12-20T00:00:00Z");
/** Past 72 hours no state that forgets by time grows further. */
const HOURS = 82;
const MESSAGES_AN_HOUR = 80;

/** 32 digits that do not compress, as in a real id. */
const hex = (name: string) => createHash("sha256").update(name).digest("hex").slice(0, 32);

/** Mail that fills the states of the mail, and people who write to the session once an hour. */
function busySession(): HostEntry[] {
  const entries: HostEntry[] = [];
  const session_id = hex("session");
  for (let n = 0; n < HOURS * MESSAGES_AN_HOUR; n++) {
    const event_id = hex(`event ${n}`);
    const spread = Number.parseInt(event_id.slice(0, 4), 16);
    const at = START + (n * HOUR) / MESSAGES_AN_HOUR + (spread % 20_000);
    const add = (row: Record<string, unknown>) =>
      entries.push({
        id: `m${entries.length}`,
        parentId: entries.length === 0 ? null : `m${entries.length - 1}`,
        timestamp: new Date(at).toISOString(),
        ...row,
      });
    const custom = (customType: string, data: unknown) => add({ type: "custom", customType, data });
    const card = (customType: string, details: unknown) =>
      add({ type: "custom_message", customType, content: `envoy:\n  id: ${event_id}`, details });
    const dedupe_key = `agent.${session_id}.${hex(`key ${n}`)}`;
    custom("envoy-replay-delivered", { event_id, dedupe_key, at });
    custom("envoy-card-delivered", {
      event_id,
      at: at - (spread % 4_000),
      clock_offset: spread % 400,
    });
    card("envoy-message", { event_id, dedupe_key, envoyCard: hex(`card ${n}`) });
    if (n % MESSAGES_AN_HOUR !== 0) continue;
    const hour = n / MESSAGES_AN_HOUR;
    const message_id = hex(`person ${hour}`);
    custom("envoy-dispatch-handled-attempt", { attempt: 1, message_id });
    const command = { session_id, message_id: hex(`command ${hour}`), attempt: 1 };
    custom("envoy-dispatch-command-receipt", { ...command, state: "spent" });
    const asks = Array.from({ length: Math.min(hour + 1, 72) }, (_, ago) => hour - ago);
    custom("envoy-stale-asks-prompted", {
      session_id,
      prompted: Object.fromEntries(
        asks.map((ask) => [hex(`ask ${ask}`), new Date(START + ask * HOUR).toISOString()])
      ),
    });
    custom("envoy-consumer-state", { session_id, resume: { stream_id: "stream", seq: n } });
    custom("envoy-replay-notice", {
      id: hex(`notice ${hour}`),
      content: "envoy: the stream was recreated",
    });
    custom("envoy-replay-notice", { id: hex(`notice ${hour - 6}`), handed: true });
    card("legion-workspace-recreated", { id: hex(`workspace ${hour}`) });
    custom("experiments", {
      v: 1,
      live: {
        experiment: "vendor-base",
        arm: "vendor",
        issueKey: `PROOF-${hour}`,
        status: "applied",
        surface: "system_prompt",
        transform: "vendor-base",
      },
    });
    custom("legion-phase-stall", {
      state: "waiting",
      count: hour,
      reported: false,
      lastMessage: message_id,
    });
    custom("envoy-user-turn-origin", { message_entry_id: `m${entries.length}`, origin: "person" });
    add({
      type: "message",
      message: { role: "user", content: [{ type: "text", text: message_id }] },
    });
    if (hour !== 0) continue;
    custom("legion-managed-session", { session_id });
    custom("envoy-role-claim", {
      role: "implementer",
      session_id,
      client_instance_id: hex("instance"),
    });
    card("legion-first-reflection", { status: "ok" });
    const tasks = Array.from({ length: 100 }, (_, task) => ({
      content: [1, 2, 3, 4].map((word) => hex(`task ${task} ${word}`)).join(" "),
      status: "pending",
    }));
    add({
      type: "message",
      message: {
        role: "toolResult",
        toolName: "todo",
        details: { phases: [{ name: "Work", tasks }] },
      },
    });
  }
  return entries;
}

const reducers: AnySessionReducer[] = [envoySessionReducers, legionSessionReducers].flatMap(
  (declare) => Object.values(declare((operation) => new Error(operation)))
) as AnySessionReducer[];

const END = START + HOURS * HOUR;
/** A state as a record holds it: bounded, compressed and in base64. */
const encoded = (reducer: AnySessionReducer, state: unknown): string => {
  const bounded = reducer.bound?.(state as never, END) ?? state;
  return Buffer.from(Bun.zstdCompressSync(JSON.stringify(bounded))).toString("base64");
};

/** What is wrong with the encoded `states`, by reducer id: one that no entry changed, or a sum past the share. */
function shareFault(states: ReadonlyMap<string, string>): string | undefined {
  const unfed = reducers.filter(
    (reducer) => states.get(reducer.id) === encoded(reducer, reducer.init())
  );
  if (unfed.length > 0) {
    return `No entry of busySession reaches ${unfed.map(({ id }) => id).join(", ")}: add one, or an empty state hides its size.`;
  }
  const sum = [...states.values()].reduce((bytes, state) => bytes + state.length, 0);
  if (sum <= SHARE) return undefined;
  const grown = [...states]
    .map(([id, { length }]) => ({ id, length, noted: NOTED[id] ?? 1_000 }))
    .filter(({ length, noted }) => length > noted)
    .sort((a, b) => b.length - b.noted - (a.length - a.noted))
    .map(({ id, length, noted }) => `${id} takes ${length} bytes, noted ${noted}`);
  return `The plugins' reducers take ${sum} bytes of a busy session's resume record, over their share of ${SHARE}: ${grown.join("; ")}. The whole record may take ${RECORD_MARK}.`;
}

test("the reducers stay within their share of a busy session's resume record, and one that grows or gets no entry is named", () => {
  const states = new Map(reducers.map((reducer) => [reducer.id, reducer.init()]));
  for (const entry of busySession()) {
    for (const reducer of reducers)
      reducer.step(states.get(reducer.id) as never, entry, { onPath: true });
  }
  const stored = new Map(
    reducers.map((reducer) => [reducer.id, encoded(reducer, states.get(reducer.id))])
  );
  expect(shareFault(stored)).toBeUndefined();

  const larger = new Map(stored).set("pi-envoy.card-reads", "x".repeat(SHARE));
  expect(shareFault(larger)).toContain(
    `${SHARE}: pi-envoy.card-reads takes ${SHARE} bytes, noted 25660`
  );
  const asks = reducers.find(({ id }) => id === "pi-envoy.stale-asks") as AnySessionReducer;
  const unfed = new Map(stored).set(asks.id, encoded(asks, asks.init()));
  expect(shareFault(unfed)).toContain("reaches pi-envoy.stale-asks:");
});
