// Compare reducer answers, not copies of transcript entries, against independent full-history
// readers. The 100-hour fixture includes an abandoned branch and reply-only return.
import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import type { DedupeIdentity } from "@legion/envoy-client/delivery";
import {
  createDeliveryLedger,
  DELIVERY_LEDGER_TTL_MS,
  type DeliveryLedgerHost,
  type LedgerSnapshot,
  LedgerStateSchema,
} from "@legion/envoy-client/delivery-ledger";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttempts,
  handledMessages,
} from "@legion/pi-shared/dispatch-user-turn";
import { mayHaveDropped, withDropped } from "@legion/pi-shared/dropped-keys";
import { ENVOY_MESSAGE } from "@legion/pi-shared/envoy-notice";
import type { HostEntry, HostModel, SessionReducer } from "@legion/pi-shared/pi-types";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
  storedState,
} from "@legion/pi-shared/test/session-reducers";
import {
  CARD_DELIVERED_ENTRY,
  CardAges,
  type CardTimes,
  cardTimes,
  cardTimesReducer,
} from "./card-age";
import { cardReadsReducer, unreadCards } from "./card-wake";
import {
  COMMAND_RECEIPT_ENTRY,
  commandReceipts,
  commandReceiptsReducer,
} from "./dispatch-command-receipts";
import type { DroppedSlice } from "./dropped-slices";
import {
  CONSUMER_STATE,
  CONSUMER_STATE_ENTRY,
  consumerSnapshot,
  heldNoticesReducer,
  heldReplayNotices,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  type ReplayRead,
  replayLedgerReducer,
  replayOmissions,
  replaySnapshot,
} from "./missed-messages";
import { ANSWERS_SENT_ENTRY, answersReducer, onWholeBranch } from "./session-answers-context";
import {
  BRANCH_STARTED,
  type HandledQuery,
  handledAttemptsReducer,
  isLegionManagedEntry,
  LEGION_MANAGED,
  LEGION_MANAGED_ENTRY,
  ROLE_CLAIM_ENTRY,
  ROLE_RECORD,
  transcriptRoleRecord,
} from "./session-records";
import {
  AGENT_STREAM_BRANCH_ENTRY,
  DISPATCH_FIRST_ENTRY,
  journalUserTurnIds,
  liveContextReducer,
  type TurnOrigin,
  transcriptBranchView,
  USER_TURN_ORIGIN_ENTRY,
  userTurnOriginsReducer,
} from "./transcript-messages";

class Fence extends Error {}
const fence = (operation: string) => new Fence(operation);
const heldNotices = heldNoticesReducer(fence);
const HOUR = 3_600_000;
const START = Date.parse("2026-12-01T00:00:00.000Z");
const RESUME = START + 100 * HOUR;

interface Session {
  readonly entries: readonly HostEntry[];
  readonly offBranch: ReadonlySet<unknown>;
}

/**
 * A role session of 100 hours: each hour a card with its delivery record and its ledger record and
 * an assistant reply; every 7th card's ledger record lost to a process that ended (its card alone
 * says it was written), every 11th card's delivery record lost, every 5th card's delivery recorded
 * again with a clock difference, a record of a frame known by its dedupe key alone each 13 hours, a
 * ledger state each 9 hours, and a replay notice held each 6 hours and handed 3 hours later but
 * for every 4th. `branched`: the hours from 60 to 80 were written on a branch the session then left
 * (`/tree` back to hour 59), and the hours from 80 to 90 back on the first branch hold replies
 * alone, so every kind's newest entry before the cut lies off the branch.
 */
function session(branched: boolean): Session {
  let sequence = 0;
  const entries: HostEntry[] = [];
  const offBranch = new Set<unknown>();
  let hour = 0;
  const entry = (at: number, fields: Record<string, unknown>) => {
    sequence += 1;
    const made: HostEntry = {
      id: `e${sequence}`,
      parentId: sequence === 1 ? null : `e${sequence - 1}`,
      timestamp: new Date(at).toISOString(),
      ...fields,
    };
    if (branched && hour >= 60 && hour < 80) offBranch.add(made.id);
    entries.push(made);
  };
  const custom = (at: number, customType: string, data: unknown) =>
    entry(at, { type: "custom", customType, data });
  for (; hour < 100; hour += 1) {
    const at = START + hour * HOUR;
    const event = `evt-${hour}`;
    const repliesAlone = branched && hour >= 80 && hour < 90;
    if (!repliesAlone) {
      entry(at, {
        type: "custom_message",
        customType: ENVOY_MESSAGE,
        content: `envoy:\n  id: ${event}\n---\ncard ${hour}`,
        display: true,
        details: { event_id: event, envoyCard: `card-${hour}` },
      });
      if (hour % 11 !== 3) {
        custom(at + 1_000, CARD_DELIVERED_ENTRY, { event_id: event, at: at + 500 });
      }
      if (hour % 7 !== 2) {
        custom(at + 2_000, REPLAY_DELIVERED_ENTRY, { event_id: event, at: at + 1_500 });
      }
      if (hour % 5 === 0 && hour % 11 !== 3) {
        custom(at + 3_000, CARD_DELIVERED_ENTRY, {
          event_id: event,
          at: at + 500,
          clock_offset: 40,
        });
      }
      if (hour % 13 === 4) {
        custom(at + 4_000, REPLAY_DELIVERED_ENTRY, { dedupe_key: `key-${hour}`, at });
      }
      if (hour % 9 === 0) custom(at + 5_000, REPLAY_STATE_ENTRY, { topics: [`topic-${hour}`] });
      if (hour % 6 === 0) {
        custom(at + 6_000, REPLAY_NOTICE_ENTRY, { id: `n-${hour}`, content: `gap ${hour}` });
      }
      if (hour % 6 === 3 && hour % 24 !== 15) {
        custom(at + 6_000, REPLAY_NOTICE_ENTRY, { id: `n-${hour - 3}`, handed: true });
      }
    }
    entry(at + 30 * 60_000, {
      type: "message",
      message: { role: "assistant", content: [{ type: "text", text: `reply ${hour}` }] },
    });
  }
  return { entries, offBranch };
}

/** What the ledger keeps of a snapshot at `now` (`DeliveryLedger.restore`): the records of the
 *  last 72 hours that name a frame, by time; and the state. */
function restored(snapshot: LedgerSnapshot, now: number) {
  return {
    state: snapshot.state,
    ledger: snapshot.ledger
      .filter(
        (record) =>
          now - record.at < DELIVERY_LEDGER_TTL_MS &&
          (record.event_id !== undefined || record.dedupe_key !== undefined)
      )
      .map((record) => `${record.at} ${record.event_id ?? ""} ${record.dedupe_key ?? ""}`)
      .sort(),
  };
}

/** A delivery ledger host that keeps nothing: these tests read only the ledger's answers. */
const quietLedgerHost: DeliveryLedgerHost = {
  sessionID: () => "ses_ledger",
  followedSubjects: () => [],
  showFailureNotice: async () => undefined,
  failureNoticeFailed: () => undefined,
  log: () => undefined,
  write: () => undefined,
};

/** Every frame `whole` holds, by its event and apart by its dedupe key, as a Dispatch frame names
 *  them, and two frames no entry names. */
function framesOf(whole: LedgerSnapshot): DedupeIdentity[] {
  const frames = new Map<string, DedupeIdentity>();
  for (const entry of whole.ledger) {
    if (entry.event_id !== undefined) {
      frames.set(`event ${entry.event_id}`, { source: "dispatch", event_id: entry.event_id });
    }
    if (entry.dedupe_key !== undefined) {
      frames.set(`key ${entry.dedupe_key}`, { source: "dispatch", dedupe_key: entry.dedupe_key });
    }
  }
  frames.set("absent event", { source: "dispatch", event_id: "absent" });
  frames.set("absent key", { source: "dispatch", dedupe_key: "dispatch:delivery:absent" });
  return [...frames.values()];
}

/** What a delivery ledger restored at `now` from `read` answers for each of `frames`, a frame its
 *  omissions may hold once it loaded `whole` (`replayOmissions`): the answers, how many frames
 *  waited for the load, and how many loads ran. Every frame is asked before any load ends. */
async function ledgerAnswers(
  read: ReplayRead,
  whole: LedgerSnapshot,
  frames: readonly DedupeIdentity[],
  now: number
) {
  let loads = 0;
  const ledger = createDeliveryLedger({ host: quietLedgerHost, now: () => now });
  ledger.restore(
    read,
    read.omitted === undefined
      ? undefined
      : replayOmissions(read.omitted, async () => {
          loads += 1;
          return whole;
        })
  );
  const known = frames.map((frame) => ledger.delivered(frame));
  const waited = known.filter((answer) => answer instanceof Promise).length;
  return { answers: await Promise.all(known), waited, loads };
}

for (const branched of [false, true]) {
  describe(`full-history answers across compactions${branched ? " after leaving a branch" : ""}`, () => {
    const written = session(branched);
    const { entries } = written;
    const branch = entries.filter((entry) => !written.offBranch.has(entry.id));
    const cuts = [40, 90].map((hour) =>
      String(branch.find((entry) => Date.parse(String(entry.timestamp)) >= START + hour * HOUR)?.id)
    );
    const events = branch
      .filter(
        (entry) =>
          entry.type === "custom_message" && Date.parse(String(entry.timestamp)) > START + 18 * HOUR
      )
      .map((entry) => String((entry.details as { event_id: string }).event_id));

    test("a ledger restored from the bounded read answers every frame as one restored from every entry", async () => {
      const read = resumedAcross(
        replayLedgerReducer(fence),
        entries,
        branch,
        "restore",
        cuts,
        RESUME
      );
      const whole = replaySnapshot(entries, RESUME);
      const frames = framesOf(whole);
      const expected = await ledgerAnswers(whole, whole, frames, RESUME);
      const actual = await ledgerAnswers(read, whole, frames, RESUME);
      expect(actual.answers).toEqual(expected.answers);
      expect(read.state).toEqual(whole.state);
      // Every seventh card's ledger record is lost, so its frame is held by its card alone, which a
      // dropped record may name: those frames wait for one load of every entry.
      expect(actual.waited).toBeGreaterThan(0);
      expect(actual.loads).toBe(1);
      expect(expected.answers.filter(Boolean).length).toBeGreaterThan(branched ? 60 : 70);
    });
    test("held notices keep first content and order, regardless of branch", () => {
      expect(resumedAcross(heldNotices, entries, branch, undefined, cuts, RESUME)).toEqual(
        heldReplayNotices(entries)
      );
      expect(heldReplayNotices(entries).length).toBeGreaterThan(3);
    });
    test("each card reads its exact full-history delivery or first ledger or position time", () => {
      const expected = cardTimes(branch, events);
      expect(resumedAcross(cardTimesReducer(fence), entries, branch, events, cuts, RESUME)).toEqual(
        expected
      );
      expect([...expected.recorded.values()].some((delivery) => delivery.clockOffset === 40)).toBe(
        true
      );
      expect(events.length).toBeGreaterThan(branched ? 45 : 80);
    });
    test("an arbitrary older card query answers its full-history delivery instead of silently losing it", () => {
      const older = ["evt-1"];
      const expected = cardTimes(branch, older);
      expect(expected.recorded.has("evt-1")).toBe(true);
      expect(resumedAcross(cardTimesReducer(fence), entries, branch, older, cuts, RESUME)).toEqual(
        expected
      );
      expect(fullAnswer(cardTimesReducer(fence), entries, branch, RESUME, older)).toEqual(expected);
    });
    if (branched) {
      test("negative control: treating abandoned records as path entries changes card answers", () => {
        const abandoned = ["evt-65"];
        expect(cardTimes(entries, abandoned)).not.toEqual(cardTimes(branch, abandoned));
      });
    }
  });
}

function history(rows: readonly Record<string, unknown>[]): HostEntry[] {
  return rows.map((row, index) => ({
    id: `m${index}`,
    parentId: index === 0 ? null : `m${index - 1}`,
    timestamp: new Date(START + index * HOUR).toISOString(),
    ...row,
  }));
}

const custom = (customType: string, data: unknown) => ({ type: "custom", customType, data });

/** A card the host wrote for `event`, with card id `card`. */
const envoyCardEntry = (event: string, card: string) => ({
  type: "custom_message",
  customType: ENVOY_MESSAGE,
  content: `envoy:\n  id: ${event}\n---\ncard ${card}`,
  details: { event_id: event, envoyCard: card, wake: "fold" },
  display: true,
});

test("role releases, null precedence, legacy ownership, malformed records and abandoned claims", () => {
  const entries = history([
    custom(ROLE_CLAIM_ENTRY, { role: "legacy" }),
    custom(LEGION_MANAGED_ENTRY, { session_id: "old-parent" }),
    custom(ROLE_CLAIM_ENTRY, { role: "held", session_id: "s", client_instance_id: "old-process" }),
    custom(ROLE_CLAIM_ENTRY, { role: null }),
    custom(ROLE_CLAIM_ENTRY, { role: "bad", session_id: null }),
    custom(ROLE_CLAIM_ENTRY, { role: "abandoned" }),
    { type: "message", message: { role: "user", timestamp: 10 } },
  ]);
  const branch = entries.filter((entry) => entry.id !== "m5");
  expect(resumedAcross(ROLE_RECORD, entries, branch, undefined, ["m6"], RESUME)).toEqual({
    role: null,
  });
  expect(fullAnswer(ROLE_RECORD, entries, branch, RESUME, undefined)).toEqual(
    transcriptRoleRecord(branch)
  );
  expect(resumedAcross(LEGION_MANAGED, entries, branch, undefined, ["m6"], RESUME)).toBe(
    branch.some(isLegionManagedEntry)
  );
});

test("attempts and command receipts have no former 72-hour expiry and keep file-wide semantics", () => {
  const entries = history([
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: "a", attempt: 1 }),
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: "a", attempt: 2 }),
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: "bad" }),
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: "a", attempt: 1 }),
    custom(COMMAND_RECEIPT_ENTRY, { session_id: "s", message_id: "c", attempt: 1, state: "spent" }),
    custom(COMMAND_RECEIPT_ENTRY, {
      session_id: "other",
      message_id: "c",
      attempt: 1,
      state: "answered",
    }),
    custom(COMMAND_RECEIPT_ENTRY, {
      session_id: "s",
      message_id: "c",
      attempt: 1,
      state: "answered",
    }),
    custom(COMMAND_RECEIPT_ENTRY, {
      session_id: "s",
      message_id: "bad",
      attempt: 0,
      state: "spent",
    }),
    // Hours 8 to 80: the attempts and receipts above are now older than the redelivery window.
    ...Array.from({ length: 73 }, () => ({
      type: "message",
      message: { role: "user", timestamp: 9 },
    })),
    custom(HANDLED_ATTEMPT_ENTRY, { message_id: "r", attempt: 1 }),
    custom(COMMAND_RECEIPT_ENTRY, { session_id: "s", message_id: "r", attempt: 1, state: "spent" }),
    { type: "message", message: { role: "user", timestamp: 9 } },
  ]);
  const branch = entries.filter((entry) => entry.id !== "m1" && entry.id !== "m6");
  const handled = handledAttemptsReducer(fence);
  const receipts = commandReceiptsReducer(fence);
  // What every branch's full history answers: an attempt or a message handled at any age.
  const fullHandled = (query: HandledQuery) => ({
    attempts: new Set(query.attempts.filter((key) => handledAttempts(entries).has(key))),
    messages: new Set(query.messages.filter((id) => handledMessages(entries).has(id))),
  });
  const fullReceipts = (session: string, keys: readonly string[]) =>
    new Map([...commandReceipts(entries, session)].filter(([key]) => keys.includes(key)));
  const everything: HandledQuery = {
    attempts: ["a#1", "a#2", "r#1", "z#9"],
    messages: ["a", "bad", "r", "zz"],
  };

  // A record built before the window passed holds every attempt and receipt.
  expect(resumedAcross(handled, entries, branch, everything, ["m8"], RESUME)).toEqual(
    fullHandled(everything)
  );
  expect(
    resumedAcross(receipts, entries, branch, { session: "s", keys: ["c#1", "r#1"] }, ["m8"], RESUME)
  ).toEqual(fullReceipts("s", ["c#1", "r#1"]));
  expect(fullReceipts("s", ["c#1"]).get("c#1")?.state).toBe("answered");

  // A record built after it holds the newer ones and answers them, and an older one that read
  // needs throws the fence: never the absent answer the former 72-hour carry gave.
  const cuts = ["m8", "m82"];
  for (const query of [
    { attempts: ["r#1"], messages: ["r"] },
    { attempts: ["z#9"], messages: ["zz"] },
  ]) {
    expect(resumedAcross(handled, entries, branch, query, cuts, RESUME)).toEqual(
      fullHandled(query)
    );
  }
  expect(
    resumedAcross(receipts, entries, branch, { session: "s", keys: ["r#1", "z#9"] }, cuts, RESUME)
  ).toEqual(fullReceipts("s", ["r#1", "z#9"]));
  for (const query of [
    { attempts: ["a#2"], messages: [] },
    { attempts: [], messages: ["a"] },
  ]) {
    expect(() => resumedAcross(handled, entries, branch, query, cuts, RESUME)).toThrow(Fence);
    expect(fullAnswer(handled, entries, branch, RESUME, query)).toEqual(fullHandled(query));
  }
  for (const session of ["s", "other"]) {
    expect(() =>
      resumedAcross(receipts, entries, branch, { session, keys: ["c#1"] }, cuts, RESUME)
    ).toThrow(Fence);
    expect(fullAnswer(receipts, entries, branch, RESUME, { session, keys: ["c#1"] })).toEqual(
      fullReceipts(session, ["c#1"])
    );
  }
});

test("sparse follows and resume points restore independently for each addressed session", () => {
  const entries = history([
    custom(CONSUMER_STATE_ENTRY, { session_id: "s", follows: { old: 1 } }),
    custom(CONSUMER_STATE_ENTRY, { session_id: "s", resume: { stream_id: "stream", seq: 3 } }),
    custom(CONSUMER_STATE_ENTRY, { session_id: "other", follows: { other: 5 } }),
    custom(CONSUMER_STATE_ENTRY, { session_id: "s", follows: "malformed" }),
    custom(CONSUMER_STATE_ENTRY, { session_id: "s", resume: { stream_id: "stream", seq: 7 } }),
    { type: "message", message: { role: "user", timestamp: 5 } },
  ]);
  for (const id of ["s", "other", "absent"]) {
    expect(resumedAcross(CONSUMER_STATE, entries, entries, id, ["m5"], RESUME)).toEqual(
      consumerSnapshot(entries, id)
    );
  }
  expect(resumedAcross(CONSUMER_STATE, entries, entries, "s", ["m5"], RESUME)?.follows).toEqual({
    old: 1,
  });
});

test("notice handed-before-hold markers and duplicate holds never revive or reorder notices", () => {
  const entries = history([
    custom(REPLAY_NOTICE_ENTRY, { id: "a", handed: true }),
    custom(REPLAY_NOTICE_ENTRY, { id: "b", content: "first" }),
    custom(REPLAY_NOTICE_ENTRY, { id: "a", content: "never shown" }),
    custom(REPLAY_NOTICE_ENTRY, { id: "b", content: "not first" }),
    custom(REPLAY_NOTICE_ENTRY, { id: "c", content: "second" }),
  ]);
  expect(resumedAcross(heldNotices, entries, entries, undefined, ["m2", "m4"], RESUME)).toEqual([
    { id: "b", content: "first" },
    { id: "c", content: "second" },
  ]);
});

test("more than four anchored answers preserve blocks and order; an evicted anchor fences", () => {
  const rows: Record<string, unknown>[] = [];
  for (let index = 0; index < 40; index++) {
    rows.push({ type: "message", message: { role: "user", timestamp: index } });
    rows.push(
      custom(ANSWERS_SENT_ENTRY, {
        after: `user@${index}`,
        blocks: [`${SESSION_ANSWERS_MARKER}\nanswer ${index}`],
        words: [`${index}`],
      })
    );
  }
  rows.push({ type: "message", message: { role: "user", timestamp: 41 } });
  const entries = history(rows);
  const reducer = answersReducer(fence);
  const messages = Array.from({ length: 10 }, (_, index) => ({
    role: "user",
    timestamp: index + 30,
  }));
  const query = { messages, position: true };
  const expected = onWholeBranch(entries, messages);
  // The cut is at the 21st person message: a request carries messages from the cut on.
  expect(resumedAcross(reducer, entries, entries, query, ["m40"], RESUME)).toEqual(expected);
  expect(expected.records).toHaveLength(10);
  // An anchored answer before the cut, which the record keeps none of: the read fences and a full
  // read gives all.
  for (const old of [
    [{ role: "user", timestamp: 0 }],
    Array.from({ length: 40 }, (_, timestamp) => ({ role: "user", timestamp })),
  ]) {
    const read = { messages: old, position: true };
    expect(() => resumedAcross(reducer, entries, entries, read, ["m40"], RESUME)).toThrow(Fence);
    expect(fullAnswer(reducer, entries, entries, RESUME, read)).toEqual(
      onWholeBranch(entries, old)
    );
  }
  expect(
    onWholeBranch(
      entries,
      Array.from({ length: 40 }, (_, timestamp) => ({ role: "user", timestamp }))
    ).records
  ).toHaveLength(40);
});

test("card wake order and owed startup cards agree with the full-history reader", () => {
  const entries = history([
    { type: "custom_message", details: { envoyCard: "a" } },
    { type: "message", message: { role: "assistant", stopReason: "stop" } },
    { type: "custom_message", details: { envoyCard: "b" } },
    { type: "message", message: { role: "assistant", stopReason: "toolUse" } },
    { type: "custom_message", details: { envoyCard: "c" } },
  ]);
  const cards = new Set(["a", "b", "c", "unwritten"]);
  const owed = new Set(["a", "b"]);
  expect(
    resumedAcross(cardReadsReducer(fence), entries, entries, { cards, owed }, ["m2"], RESUME)
  ).toBe(unreadCards(entries, cards, owed));
});

test("live context reads no pre-cut body and gives the same stream and picture context", () => {
  const entries = history([
    { type: "message", message: { role: "user", timestamp: 0, content: "old" } },
    { type: "message", message: { role: "user", timestamp: 1, content: "kept" } },
    { type: "compaction", firstKeptEntryId: "m1", summary: "summary" },
    { type: "message", message: { role: "assistant", timestamp: 2, content: "tail" } },
  ]);
  Object.defineProperty(entries[0], "message", {
    get() {
      throw new Error("pre-cut body read");
    },
  });
  expect(
    resumedAcross(liveContextReducer(fence), entries, entries, undefined, ["m1"], RESUME)
  ).toEqual({
    pictures: transcriptPictures(liveContext(entries)),
    branch: transcriptBranchView(entries),
  });
});

// A reader of the stream's branch alone (a refresh's branch decision, a page's check) reads no
// message body, in the live context or before its cut. The pictures read each live body once,
// when they are first read, and no body before the cut.
test("live context reads a live body only for its pictures, once, and no pre-cut body", () => {
  const bodies: string[] = [];
  const said = (name: string, role: string, timestamp: number) => ({
    type: "message",
    message: {
      role,
      timestamp,
      get content() {
        bodies.push(name);
        return `${name} ${timestamp}`;
      },
    },
  });
  const entries = history([
    said("old", "user", 0),
    said("kept", "user", 1),
    { type: "compaction", firstKeptEntryId: "m1", summary: "summary" },
    said("tail", "assistant", 2),
  ]);
  const reducer = liveContextReducer(fence);
  for (const read of [
    () => resumedAcross(reducer, entries, entries, undefined, ["m1"], RESUME),
    () => fullAnswer(reducer, entries, entries, RESUME, undefined),
  ]) {
    bodies.length = 0;
    const answer = read();
    expect(answer.branch.leaf).toBe("m3");
    expect(answer.branch.live).toHaveLength(3);
    expect(bodies).toEqual([]);
    const { pictures } = answer;
    expect(bodies).toEqual(["kept", "tail"]);
    expect(answer.pictures).toBe(pictures);
    expect(bodies).toEqual(["kept", "tail"]);
    expect(pictures).toEqual(transcriptPictures(liveContext(entries)));
  }
});

// The host writes an empty `firstKeptEntryId` for a compaction that keeps no entry (a killed
// turn's cut), and its loaded cut is then the compaction itself; `liveContext` starts there.
test("a compaction keeping no entry reads from itself; one keeping a pre-cut entry fences", () => {
  const rows = (firstKeptEntryId: string) =>
    history([
      { type: "message", message: { role: "user", timestamp: 0, content: "old" } },
      { type: "message", message: { role: "assistant", timestamp: 1, content: "interrupted" } },
      { type: "compaction", firstKeptEntryId, summary: "summary" },
      { type: "message", message: { role: "assistant", timestamp: 2, content: "tail" } },
    ]);
  const empty = rows("");
  for (const entry of empty.slice(0, 2)) {
    Object.defineProperty(entry, "message", {
      get() {
        throw new Error("pre-cut body read");
      },
    });
  }
  expect(resumedAcross(liveContextReducer(fence), empty, empty, undefined, ["m2"], RESUME)).toEqual(
    {
      pictures: transcriptPictures(liveContext(empty)),
      branch: transcriptBranchView(empty),
    }
  );
  const retained = rows("m1");
  expect(() =>
    resumedAcross(liveContextReducer(fence), retained, retained, undefined, ["m2"], RESUME)
  ).toThrow(Fence);
});

// The stream names its conversation from the navigation marker after the branch's latest
// `/clear`, else from that `/clear`, and pages only behind a cut that hides a message after it.
// A record keeps those of the entries before its cut as metadata, never their bodies.
test("live context keeps the stream branch's latest reset and marker across cuts", () => {
  const said = (role: string, timestamp: number) => ({
    type: "message",
    message: { role, timestamp, content: `${role} ${timestamp}` },
  });
  const rows = [
    said("user", 0),
    custom(AGENT_STREAM_BRANCH_ENTRY, { id: "before-reset" }),
    { type: "reset_boundary" },
    said("user", 3),
    custom(AGENT_STREAM_BRANCH_ENTRY, { id: "after-reset" }),
    said("assistant", 5),
    { type: "compaction", firstKeptEntryId: "m5", summary: "first" },
    said("assistant", 7),
    { type: "compaction", firstKeptEntryId: "m7", summary: "second" },
    said("assistant", 9),
  ];
  // Every message before the second cut throws when its body is read.
  const cutAway = (entries: HostEntry[]): HostEntry[] => {
    for (const entry of entries.slice(0, 7)) {
      if (entry.type !== "message") continue;
      Object.defineProperty(entry, "message", {
        get() {
          throw new Error("pre-cut body read");
        },
      });
    }
    return entries;
  };
  const reducer = liveContextReducer(fence);
  const entries = cutAway(history(rows));
  const across = resumedAcross(reducer, entries, entries, undefined, ["m5", "m7"], RESUME);
  expect(across.branch).toEqual(transcriptBranchView(entries));
  expect(across.branch).toMatchObject({
    branchId: "branch:after-reset",
    hasEarlier: true,
    historyStart: 3,
    leaf: "m9",
    resetId: "reset:m2",
  });
  expect(across.branch.live).toEqual(entries.slice(7));

  // A `/clear` in the loaded tail starts the view over: the marker before it names nothing.
  const cleared = cutAway(history([...rows, { type: "reset_boundary" }, said("user", 11)]));
  const restarted = resumedAcross(reducer, cleared, cleared, undefined, ["m5", "m7"], RESUME);
  expect(restarted.branch).toEqual(transcriptBranchView(cleared));
  expect(restarted.branch).toMatchObject({
    branchId: undefined,
    hasEarlier: false,
    historyStart: 11,
    leaf: "m11",
    resetId: "reset:m10",
  });

  // A state an earlier version stored carries no branch metadata: the host refuses it.
  expect(reducer.validate({ entries: [], bounded: true })).toBe(false);
});

// A projection of the view puts the newest Dispatch instructions entry after the latest `/clear`
// first when the live context starts after it, so a record keeps that one entry of its cut.
test("live context keeps the newest Dispatch instructions entry before its cut", () => {
  const said = (role: string, timestamp: number) => ({
    type: "message",
    message: { role, timestamp, content: `${role} ${timestamp}` },
  });
  const rows = [
    said("user", 0),
    custom(DISPATCH_FIRST_ENTRY, { content: "first" }),
    said("user", 2),
    custom(DISPATCH_FIRST_ENTRY, { content: "second" }),
    said("assistant", 4),
    { type: "compaction", firstKeptEntryId: "m4", summary: "summary" },
    said("assistant", 6),
  ];
  const reducer = liveContextReducer(fence);
  const entries = history(rows);
  const across = resumedAcross(reducer, entries, entries, undefined, ["m4"], RESUME);
  expect(across.branch).toEqual(transcriptBranchView(entries));
  expect(across.branch.dispatchFirst).toEqual(entries[3]);

  const cleared = history([...rows, { type: "reset_boundary" }, said("user", 8)]);
  const restarted = resumedAcross(reducer, cleared, cleared, undefined, ["m4"], RESUME);
  expect(restarted.branch).toEqual(transcriptBranchView(cleared));
  expect(restarted.branch.dispatchFirst).toBeUndefined();
});

test("generated mixed histories preserve every reader answer or fence before returning one", () => {
  const successes = new Map<string, number>();
  const checked = new Set<string>();
  const fences = new Map<string, number>();
  // A burst of cards from the 150th entry to the 330th, six minutes apart and each of its own
  // event: more events than card times keeps and more cards than card reads keeps, inside a day.
  // Every other entry comes an hour after the one before.
  const inBurst = (index: number) => index >= 150 && index < 330;
  const timeOf = (index: number) =>
    START +
    (Math.min(index, 150) + Math.max(index - 330, 0)) * HOUR +
    (Math.min(Math.max(index, 150), 330) - 150) * 6 * 60_000;
  const burstCard = (index: number) => envoyCardEntry(`burst-${index}`, `card-burst-${index}`);
  for (let seed = 1; seed <= 24; seed++) {
    const generated = generatedHistory(seed, 600, START, HOUR, (index, random) => {
      const at = timeOf(index);
      const id = random(32);
      // A card's event and card id come within a day, and its ledger time at most a day before:
      // the stream keeps a message 72 hours, so it shows a card again only within them.
      const card = `${Math.floor(index / 24)}-${id % 4}`;
      if (index % 97 === 0) return { type: "reset_boundary" };
      // More than 32 valid anchored records must precede the later cuts, not merely malformed
      // records or anchors absent from the final branch.
      if (index % 16 === 14) {
        return {
          type: "message",
          message: { role: "user", timestamp: index, content: `anchored person ${index}` },
        };
      }
      if (index % 16 === 15) {
        return custom(ANSWERS_SENT_ENTRY, {
          after: `user@${index - 1}`,
          blocks: [`${SESSION_ANSWERS_MARKER}\nanchored answer ${index}`],
          words: [`anchored-${index}`],
        });
      }
      if (inBurst(index)) return burstCard(index);
      // The burst's first events shown again after it, and in most seeds after the cut at 60%
      // of the branch, within 72 hours of their first showing.
      if (index >= 362 && index < 380 && index % 3 === 0) return burstCard(150 + random(30));
      switch (random(20)) {
        case 0:
          return custom(ROLE_CLAIM_ENTRY, {
            role: random(3) === 0 ? null : `role-${id}`,
            session_id: "s",
            client_instance_id: `process-${id}`,
          });
        case 1:
          return custom(ROLE_CLAIM_ENTRY, { role: "malformed", session_id: null });
        case 2:
          return custom(LEGION_MANAGED_ENTRY, { session_id: random(2) === 0 ? "parent" : 42 });
        case 3:
          return custom(HANDLED_ATTEMPT_ENTRY, { message_id: `message-${id}`, attempt: 1 });
        case 4:
          return custom(COMMAND_RECEIPT_ENTRY, {
            session_id: random(2) === 0 ? "s" : "other",
            message_id: `message-${id}`,
            attempt: 1,
            state: random(2) === 0 ? "spent" : "answered",
          });
        case 5:
          return custom(REPLAY_DELIVERED_ENTRY, {
            event_id: `event-${card}`,
            at: at - random(24) * HOUR,
          });
        case 6:
          return custom(REPLAY_DELIVERED_ENTRY, { dedupe_key: `dedupe-${id}`, at });
        case 7:
          return custom(REPLAY_STATE_ENTRY, { topics: [`topic-${id}`], unfollowed: [] });
        case 8:
          return custom(REPLAY_NOTICE_ENTRY, {
            id: `notice-${id}`,
            content: `first or duplicate ${index}`,
          });
        case 9:
          return custom(REPLAY_NOTICE_ENTRY, { id: `notice-${id}`, handed: true });
        case 10:
          return custom(CONSUMER_STATE_ENTRY, {
            session_id: random(2) === 0 ? "s" : "other",
            resume: { stream_id: "stream", seq: index },
          });
        case 11:
          return custom(CONSUMER_STATE_ENTRY, {
            session_id: "s",
            follows: random(3) === 0 ? "bad" : { [`topic-${id}`]: index },
          });
        case 12:
          return {
            type: "custom_message",
            customType: ENVOY_MESSAGE,
            content: `envoy:\n  id: event-${card}\n---\ncard ${index}`,
            details: { event_id: `event-${card}`, envoyCard: `card-${card}`, wake: "fold" },
            display: true,
          };
        case 13:
          return custom(CARD_DELIVERED_ENTRY, {
            event_id: `event-${card}`,
            at,
            clock_offset: id,
          });
        case 14:
          return custom(ANSWERS_SENT_ENTRY, {
            after: `user@${index - 1}`,
            blocks: [`${SESSION_ANSWERS_MARKER}\nanswer ${index}`],
            words: [`word-${index}`],
          });
        case 15:
          return custom(USER_TURN_ORIGIN_ENTRY, {
            message_entry_id: `generated-${seed}-${Math.max(0, index - 1 - random(4))}`,
            origin: ["interactive", "dispatch", "rpc", "ordinary", "legion-daemon"][random(5)],
          });
        case 16:
          return custom(USER_TURN_ORIGIN_ENTRY, {
            message_entry_id: `generated-${seed}-${id}`,
            origin: "legion-controller",
          });
        case 17:
          return {
            type: "message",
            message: {
              role: "assistant",
              timestamp: index,
              stopReason: random(2) === 0 ? "stop" : "error",
              content: [{ type: "toolCall", id: `call-${id}` }],
            },
          };
        case 18:
          return {
            type: "message",
            message: {
              role: "toolResult",
              timestamp: index,
              toolCallId: `call-${id}`,
              content: [],
            },
          };
        default:
          return {
            type: "message",
            message: { role: "user", timestamp: index, content: `person ${index}` },
          };
      }
    });
    const retimed = new Map(
      generated.entries.map((entry, index): [unknown, HostEntry] => [
        entry.id,
        { ...entry, timestamp: new Date(timeOf(index)).toISOString() },
      ])
    );
    const entries = [...retimed.values()];
    const branch = generated.branch.map((entry) => retimed.get(entry.id) ?? entry);
    const { cuts } = generated;
    const now = timeOf(600);
    const compare = <State, Answer, Query>(
      reducer: SessionReducer<State, Answer, Query>,
      query: Query,
      expected: Answer,
      normalize: (answer: Answer) => unknown = (answer) => answer
    ): void => {
      checked.add(reducer.id);
      expect(normalize(fullAnswer(reducer, entries, branch, now, query))).toEqual(
        normalize(expected)
      );
      for (let count = 1; count <= cuts.length; count++) {
        let answer: Answer;
        try {
          answer = resumedAcross(reducer, entries, branch, query, cuts.slice(0, count), now);
        } catch (error) {
          if (!(error instanceof Fence)) throw error;
          fences.set(reducer.id, (fences.get(reducer.id) ?? 0) + 1);
          continue;
        }
        successes.set(reducer.id, (successes.get(reducer.id) ?? 0) + 1);
        expect(normalize(answer)).toEqual(normalize(expected));
      }
    };
    compare(ROLE_RECORD, undefined, transcriptRoleRecord(branch));
    compare(BRANCH_STARTED, undefined, branch.length > 0);
    compare(LEGION_MANAGED, undefined, branch.some(isLegionManagedEntry));
    const attempts = Array.from({ length: 32 }, (_, index) => `message-${index}#1`);
    const messages = Array.from({ length: 32 }, (_, index) => `message-${index}`);
    compare(
      handledAttemptsReducer(fence),
      { attempts, messages },
      {
        attempts: handledAttempts(entries),
        messages: handledMessages(entries),
      }
    );
    for (const session of ["s", "other", "absent"]) {
      compare(
        commandReceiptsReducer(fence),
        { session, keys: attempts },
        commandReceipts(entries, session)
      );
      compare(CONSUMER_STATE, session, consumerSnapshot(entries, session));
    }
    compare(replayLedgerReducer(fence), "whole", replaySnapshot(entries, now), (answer) =>
      restored(answer, now)
    );
    compare(heldNotices, undefined, heldReplayNotices(entries));
    // The card readers ask about the cards of one request, or about those this process saw since
    // its last check, which can come before the record's cut: card times about the cards from the
    // newest cut on, card reads also about those of the 72 hours before it. Each run of records
    // is built at its cuts' times, and again at `now`, long after them, as after an idle gap.
    const compareCards = <State, Answer, Query>(
      reducer: SessionReducer<State, Answer, Query>,
      before: number,
      ask: (shown: readonly Record<string, unknown>[]) => { query: Query; expected: Answer }
    ): void => {
      checked.add(reducer.id);
      const tally = (outcomes: Map<string, number>) =>
        outcomes.set(reducer.id, (outcomes.get(reducer.id) ?? 0) + 1);
      for (let count = 1; count <= cuts.length; count++) {
        const from = branch.findIndex((entry) => entry.id === cuts[count - 1]);
        const since = Date.parse(String(branch[from]?.timestamp)) - before;
        const shown = branch.flatMap((entry, place) =>
          entry.type === "custom_message" &&
          typeof entry.details === "object" &&
          (place >= from || Date.parse(String(entry.timestamp)) >= since)
            ? [entry.details as Record<string, unknown>]
            : []
        );
        const { query, expected } = ask(shown);
        expect(fullAnswer(reducer, entries, branch, now, query)).toEqual(expected);
        const reads = [
          () => resumedAcross(reducer, entries, branch, query, cuts.slice(0, count), now),
          () => {
            const { stored } = recordsAcross(
              reducer as SessionReducer<State, unknown, never>,
              entries,
              branch,
              cuts.slice(0, count),
              now
            );
            return resumedRead(reducer, entries, branch, stored, now, query);
          },
        ];
        for (const read of reads) {
          let answer: Answer;
          try {
            answer = read();
          } catch (error) {
            if (!(error instanceof Fence)) throw error;
            tally(fences);
            continue;
          }
          tally(successes);
          expect(answer).toEqual(expected);
        }
      }
    };
    compareCards(cardTimesReducer(fence), 0, (shown) => {
      const events = [...new Set(shown.map((details) => String(details.event_id)))];
      return { query: events, expected: cardTimes(branch, events) };
    });
    compareCards(cardReadsReducer(fence), 72 * HOUR, (shown) => {
      const ids = [...new Set(shown.map((details) => String(details.envoyCard)))];
      const cards = new Set(ids);
      const owed = new Set(ids.slice(0, 2));
      return { query: { cards, owed }, expected: unreadCards(branch, cards, owed) };
    });
    const request = branch.flatMap((entry) => (entry.type === "message" ? [entry.message] : []));
    for (const messages of [request, request.slice(-16)]) {
      compare(answersReducer(fence), { messages, position: true }, onWholeBranch(branch, messages));
    }
    const turns = journalUserTurnIds(entries);
    const recorded = new Map<string, TurnOrigin["origin"]>();
    for (const entry of entries) {
      const data = entry.data as { message_entry_id?: unknown; origin?: unknown } | undefined;
      if (
        entry.customType === USER_TURN_ORIGIN_ENTRY &&
        typeof data?.message_entry_id === "string" &&
        data.origin !== "legion-controller"
      ) {
        recorded.set(data.message_entry_id, data.origin as TurnOrigin["origin"]);
      }
    }
    const asked = [...turns.slice(0, 32), ...turns.slice(-32), `generated-${seed}-absent`];
    compare(userTurnOriginsReducer(fence), asked, {
      turns: turns.length,
      of: new Map(
        asked.flatMap((id): [string, TurnOrigin][] => {
          const place = turns.indexOf(id);
          const origin = recorded.get(id);
          if (place === -1 && origin === undefined) return [];
          return [
            [id, { ...(place !== -1 && { place }), ...(origin !== undefined && { origin }) }],
          ];
        })
      ),
    });
    compare(liveContextReducer(fence), undefined, {
      pictures: transcriptPictures(liveContext(branch)),
      branch: transcriptBranchView(branch),
    });
  }
  expect(checked.size).toBe(13);
  expect(successes.size).toBeGreaterThanOrEqual(8);
  expect(fences.get("pi-envoy.handled-attempts")).toBeGreaterThan(0);
  expect(fences.get("pi-envoy.command-receipts")).toBeGreaterThan(0);
  // The burst drops cards younger than 72 hours, so card reads fence for a dropped card a check
  // asks about. Card times keep every event named in the last 72 hours, up to 1,536, so the
  // burst's events a later card shows again answer with no fence.
  expect(successes.get("pi-envoy.card-reads")).toBeGreaterThan(0);
  expect(fences.get("pi-envoy.card-reads")).toBeGreaterThan(0);
  expect(successes.get("pi-envoy.card-times")).toBeGreaterThan(0);
  expect(fences.get("pi-envoy.card-times")).toBeUndefined();
  expect(fences.get("pi-envoy.answers")).toBeGreaterThan(0);
});

test("non-scalar position values fence after JSON persistence instead of changing the full-reader match", () => {
  for (const timestamp of [{ malformed: true }, Number.NaN, Number.POSITIVE_INFINITY, 1n]) {
    const message = { role: "user", timestamp };
    const entries = history([
      { type: "message", message },
      { type: "custom", customType: "unrelated", data: {} },
    ]);
    const query = { messages: [message], position: true };
    const reducer = answersReducer(fence);
    expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(
      onWholeBranch(entries, query.messages)
    );
    expect(() => resumedAcross(reducer, entries, entries, query, ["m1"], RESUME)).toThrow(Fence);
  }
});

test("card reducers preserve prototype and numeric event ids, duplicate records and branch order", () => {
  const keys = ["__proto__", "constructor", "toString", "0", "01", "1", "10", "-0"];
  const rows: Record<string, unknown>[] = [];
  for (const [index, event] of keys.entries()) {
    rows.push(
      {
        type: "custom_message",
        customType: ENVOY_MESSAGE,
        details: { event_id: event, envoyCard: event },
      },
      custom(REPLAY_DELIVERED_ENTRY, { event_id: event, at: START + index * HOUR }),
      custom(CARD_DELIVERED_ENTRY, { event_id: event, at: START + index * HOUR, clock_offset: 1 }),
      custom(CARD_DELIVERED_ENTRY, { event_id: event, at: START + index * HOUR, clock_offset: 2 })
    );
  }
  rows.push(
    {
      ...custom(CARD_DELIVERED_ENTRY, { event_id: "__proto__", at: START + 99 * HOUR }),
      abandoned: true,
    },
    { type: "message", message: { role: "assistant", stopReason: "stop" } }
  );
  const entries = history(rows);
  const branch = entries.filter((entry) => entry.abandoned !== true);
  const cuts = ["m12", "m33"];
  const times = cardTimesReducer(fence);
  expect(fullAnswer(times, entries, branch, RESUME, keys)).toEqual(cardTimes(branch, keys));
  expect(resumedAcross(times, entries, branch, keys, cuts, RESUME)).toEqual(
    cardTimes(branch, keys)
  );
  expect(cardTimes(branch, ["__proto__"]).recorded.get("__proto__")?.clockOffset).toBe(2);
  expect(cardTimes(entries, ["__proto__"])).not.toEqual(cardTimes(branch, ["__proto__"]));
  for (const owed of [new Set<string>(), new Set(keys)]) {
    const cards = new Set(keys);
    const reads = cardReadsReducer(fence);
    expect(fullAnswer(reads, entries, branch, RESUME, { cards, owed })).toBe(
      unreadCards(branch, cards, owed)
    );
    expect(resumedAcross(reads, entries, branch, { cards, owed }, cuts, RESUME)).toBe(
      unreadCards(branch, cards, owed)
    );
  }
});

test("card ages keep late offsets and append-only prefixes across JSON compactions", () => {
  const at = START + 80 * HOUR;
  const offset = 4 * HOUR;
  const entries = history([
    custom(CARD_DELIVERED_ENTRY, { event_id: "late", at }),
    custom(CARD_DELIVERED_ENTRY, { event_id: "known", at, clock_offset: offset }),
    { type: "custom", customType: "cut", timestamp: new Date(START + 90 * HOUR).toISOString() },
    custom(CARD_DELIVERED_ENTRY, { event_id: "late", at, clock_offset: offset }),
    custom(CARD_DELIVERED_ENTRY, { event_id: "late", at, clock_offset: offset }),
    { type: "custom", customType: "cut", timestamp: new Date(START + 95 * HOUR).toISOString() },
  ]);
  const message = {
    role: "custom",
    customType: ENVOY_MESSAGE,
    content: `envoy:\n  at: "${new Date(START).toISOString()}"\n---\ncard`,
    details: { event_id: "late" },
    timestamp: at,
  };
  const responses: HostModel = {
    id: "responses",
    provider: "openai",
    api: "openai-responses",
    reasoning: true,
    thinking: { prefixBinding: true },
    compat: { supportsDeveloperRole: true },
  };
  const opus: HostModel = {
    id: "claude-opus-5-5",
    provider: "anthropic",
    api: "anthropic-messages",
  };
  const annotate = (times: CardTimes, model: HostModel) =>
    new CardAges({ now: () => RESUME }).annotate([message], times, "ses_card", model);
  const before = JSON.stringify(annotate(cardTimes(entries.slice(0, 2), ["late"]), responses));
  expect(before).toContain("waited:");
  expect(before).not.toContain("clocks:");
  const events = ["late", "known"];
  const expected = cardTimes(entries, events);
  expect(expected.recorded.get("late")?.lateOffset).toBe(true);
  expect(expected.recorded.get("known")?.lateOffset).toBe(false);
  const reducer = cardTimesReducer(fence);
  expect(fullAnswer(reducer, entries, entries, RESUME, events)).toEqual(expected);
  for (const cuts of [["m5"], ["m2", "m5"]]) {
    const resumed = resumedAcross(reducer, entries, entries, events, cuts, RESUME);
    expect(resumed).toEqual(expected);
    expect(JSON.stringify(annotate(resumed, responses))).toBe(before);
    expect(JSON.stringify(annotate(resumed, opus))).toContain("clocks:");
  }
  const legacy = {
    deliveries: [["late", at, offset]],
    recorded: [],
    positions: [],
    newest: null,
    dropped: "",
  };
  expect(reducer.validate(legacy)).toBe(false);
  expect(reducer.validate({ ...legacy, droppedThrough: null })).toBe(false);
});

test("card clock corrections answer exactly for a kept event, days old or not, and fence for one displaced past the cap, whatever their time", () => {
  const stamp = (hours: number) => ({ timestamp: new Date(RESUME + hours * HOUR).toISOString() });
  for (const displaced of [false, true]) {
    for (const at of [START, START + 99 * HOUR]) {
      const correction = custom(CARD_DELIVERED_ENTRY, {
        event_id: "corrected",
        at,
        clock_offset: HOUR,
      });
      // The delivery, a message 99 hours later, and, when displaced, 1,536 newer events.
      const entries = history([
        custom(CARD_DELIVERED_ENTRY, { event_id: "corrected", at: START }),
        { type: "message", message: { role: "user", content: "later" }, ...stamp(-1) },
        ...(displaced ? cardEvents(1, 1_537, false) : []),
        { type: "custom", customType: "cut", ...stamp(0) },
        { ...correction, ...stamp(1) },
        { ...correction, ...stamp(2) },
        { type: "custom", customType: "cut", ...stamp(3) },
        { ...envoyCardEntry("corrected", "card-corrected"), ...stamp(4) },
        { type: "custom", customType: "cut", ...stamp(5) },
      ]);
      const offset = displaced ? 1_536 : 0;
      const cuts = [2, 5, 7].map((place) => `m${place + offset}`);
      const reducer = cardTimesReducer(fence);
      const events = ["corrected"];
      const expected = cardTimes(entries, events);
      expect(expected.recorded.get("corrected")?.lateOffset).toBe(at === START);
      expect(fullAnswer(reducer, entries, entries, RESUME, events)).toEqual(expected);
      for (let count = 1; count <= cuts.length; count++) {
        const read = () =>
          resumedAcross(reducer, entries, entries, events, cuts.slice(0, count), RESUME);
        if (displaced) expect(read).toThrow(Fence);
        else expect(read()).toEqual(expected);
      }
      expect(recordsAcross(reducer, entries, entries, cuts).refused).toBe(0);
      if (displaced) continue;
      // A record built at its cut's time or long after it holds the same state.
      const onPath = new Set(entries.map((entry) => entry.id));
      for (const builtAt of [RESUME + 5 * HOUR, RESUME + 200 * HOUR]) {
        const whole = storedState(reducer, entries, onPath, "m7", builtAt);
        expect(resumedRead(reducer, entries, entries, whole, builtAt, events)).toEqual(expected);
      }
    }
  }
});

/** Card events `from` to `to`, a minute apart from START: each a card, a ledger record and a
 *  delivery with a clock difference, or a card alone. */
function cardEvents(from: number, to: number, records: boolean): HostEntry[] {
  const rows: Record<string, unknown>[] = [];
  for (let index = from; index < to; index++) {
    const event = `event-${index}`;
    const at = START + index * 60_000;
    const stamp = { timestamp: new Date(at).toISOString() };
    rows.push({ ...envoyCardEntry(event, `card-${index}`), ...stamp });
    if (!records) continue;
    rows.push({ ...custom(REPLAY_DELIVERED_ENTRY, { event_id: event, at }), ...stamp });
    rows.push({
      ...custom(CARD_DELIVERED_ENTRY, { event_id: event, at, clock_offset: 5 }),
      ...stamp,
    });
  }
  return rows as HostEntry[];
}

/** `rows` as one branch, `m0` on, each a child of the one before, a cut entry after them, a card
 *  of `again` shown again an hour later, and another cut entry. */
function shownAgain(rows: readonly HostEntry[], again: string): HostEntry[] {
  const last = Date.parse(String(rows.at(-1)?.timestamp));
  const stamp = (hours: number) => ({ timestamp: new Date(last + hours * HOUR).toISOString() });
  return [
    ...rows,
    { type: "custom", customType: "cut", ...stamp(0) },
    { ...envoyCardEntry(again, `card-${again}-again`), ...stamp(1) },
    { type: "custom", customType: "cut", ...stamp(2) },
  ].map((row, index) => ({
    ...row,
    id: `m${index}`,
    parentId: index === 0 ? null : `m${index - 1}`,
  }));
}

// Two Legion sessions held at most 996 card events younger than 72 hours at a compaction. A card a
// replay shows again within 72 hours finds its event's row however many events came after it.
test("card times answer a card shown again within 72 hours after hundreds of newer events, with no fence", () => {
  const entries = shownAgain(cardEvents(0, 400, true), "event-0");
  const reducer = cardTimesReducer(fence);
  const query = ["event-0"];
  const expected = cardTimes(entries, query);
  expect(expected.recorded.get("event-0")?.clockOffset).toBe(5);
  const cut = `m${entries.length - 3}`;
  expect(resumedAcross(reducer, entries, entries, query, [cut], RESUME)).toEqual(expected);
  expect(recordsAcross(reducer, entries, entries, [cut, `m${entries.length - 1}`]).refused).toBe(0);
});

// Past its cap the state keeps the 1,536 events named most recently and puts each older one in a
// slice: one of them shown again starts a row whose read fences, and the record built on the one
// before is still the one built from every entry.
test("card times past 1,536 events put the least recently named in slices, and one shown again fences with no record refused", () => {
  const entries = shownAgain(cardEvents(0, 1_600, false), "event-0");
  const reducer = cardTimesReducer(fence);
  const cut = `m${entries.length - 3}`;
  const { state } = storedState(
    reducer,
    entries,
    new Set(entries.map((entry) => entry.id)),
    cut,
    Date.parse(String(entries.at(-3)?.timestamp))
  );
  if (!reducer.validate(state)) throw new Error("card times refused their bounded state");
  expect(state.rows).toHaveLength(1_536);
  expect(state.slices.reduce((sum, [, count]) => sum + count, 0)).toBe(64);
  expect(() => resumedAcross(reducer, entries, entries, ["event-0"], [cut], RESUME)).toThrow(Fence);
  expect(recordsAcross(reducer, entries, entries, [cut, `m${entries.length - 1}`]).refused).toBe(0);
});

// A record's card times do not depend on when it is built, so one built long after its cut, as
// after an idle gap, forgets nothing the entries from its cut ask about.
test("card times keep the event of a card written again after the cut when the record is built long after it", () => {
  const entries = history([
    envoyCardEntry("original", "card-original"),
    custom(CARD_DELIVERED_ENTRY, { event_id: "original", at: START }),
    envoyCardEntry("original", "card-original"),
  ]);
  const reducer = cardTimesReducer(fence);
  const events = ["original"];
  const expected = cardTimes(entries, events);
  expect(expected.recorded.get("original")?.at).toBe(START);
  const builtAt = START + 100 * HOUR;
  const stored = storedState(
    reducer,
    entries,
    new Set(entries.map((entry) => entry.id)),
    "m2",
    builtAt
  );
  expect(resumedRead(reducer, entries, entries, stored, builtAt, events)).toEqual(expected);
});

test("card reads fence for a dropped card before the cut when the record is built long after it", () => {
  const entries = history([
    ...Array.from({ length: 70 }, (_, index) => envoyCardEntry(`event-${index}`, `card-${index}`)),
    { type: "message", message: { role: "assistant", stopReason: "stop" } },
    { type: "custom", customType: "cut" },
  ]);
  const reducer = cardReadsReducer(fence);
  const query = { cards: new Set(["card-0"]), owed: new Set<string>() };
  const builtAt = START + 171 * HOUR;
  expect(fullAnswer(reducer, entries, entries, builtAt, query)).toBe(
    unreadCards(entries, query.cards, query.owed)
  );
  const stored = storedState(
    reducer,
    entries,
    new Set(entries.map((entry) => entry.id)),
    "m71",
    builtAt
  );
  expect(() => resumedRead(reducer, entries, entries, stored, builtAt, query)).toThrow(Fence);
});

// A branch shows a card, a branch the session then left shows it again two days later, and a
// record is built more than 72 hours after the branch's own showing. A read of that card at the
// record must answer as the full read does or fence, never read the card as absent and unread.
test("card reads fence for a card the branch showed more than 72 hours before the record, which a branch the session left showed again", () => {
  const at = (hours: number) => ({ timestamp: new Date(START + hours * HOUR).toISOString() });
  const reply = (hours: number) => ({
    type: "message",
    message: { role: "assistant", stopReason: "stop" },
    ...at(hours),
  });
  const entries = history([
    { ...envoyCardEntry("event-x", "card-x"), ...at(8) },
    reply(9),
    ...Array.from({ length: 64 }, (_, index) => ({
      ...envoyCardEntry(`event-${index}`, `card-${index}`),
      ...at(10 + index / 2),
    })),
    reply(42),
    { type: "custom", customType: "cut", ...at(43) },
    { ...envoyCardEntry("event-x", "card-x"), ...at(44) },
    { ...reply(92), parentId: "m67" },
    { type: "custom", customType: "cut", ...at(92) },
  ]);
  const branch = entries.filter((entry) => entry.id !== "m68");
  const reducer = cardReadsReducer(fence);
  const now = START + 92 * HOUR;
  const shown = { cards: new Set(["card-x"]), owed: new Set<string>() };
  expect(fullAnswer(reducer, entries, branch, now, shown)).toBe(0);
  expect(unreadCards(branch, shown.cards, shown.owed)).toBe(0);
  const { stored } = recordsAcross(reducer, entries, branch, ["m67", "m70"]);
  expect(() => resumedRead(reducer, entries, branch, stored, now, shown)).toThrow(Fence);
  const never = { cards: new Set(["card-never-shown"]), owed: new Set<string>() };
  expect(resumedRead(reducer, entries, branch, stored, now, never)).toBe(1);
});

test("card reading bounds keep the newest duplicate ids rather than first insertion order", () => {
  const ids = [
    "__proto__",
    "constructor",
    "0",
    ...Array.from({ length: 347 }, (_, index) => `card-${index}`),
  ];
  const card = (id: string) => ({
    type: "custom_message",
    customType: ENVOY_MESSAGE,
    details: { envoyCard: id },
  });
  const entries = history([
    ...ids.map(card),
    { type: "message", message: { role: "assistant", stopReason: "stop" } },
    ...ids.slice(0, 50).map(card),
    { type: "custom", customType: "cut" },
  ]);
  const reads = cardReadsReducer(fence);
  const cuts = ["m200", "m401"];
  const cards = new Set([...ids.slice(-14), ...ids.slice(0, 50)]);
  const owed = new Set(ids.slice(0, 5));
  expect(resumedAcross(reads, entries, entries, { cards, owed }, cuts, RESUME)).toBe(
    unreadCards(entries, cards, owed)
  );
  // Dropped by the last record.
  const old = { cards: new Set([ids[333] ?? ""]), owed: new Set<string>() };
  expect(() => resumedAcross(reads, entries, entries, old, cuts, RESUME)).toThrow(Fence);
  expect(fullAnswer(reads, entries, entries, RESUME, old)).toBe(
    unreadCards(entries, old.cards, old.owed)
  );
});

test("first ledger times preserve null and non-finite semantics or fence after persistence", () => {
  for (const at of [
    null,
    Number.NaN,
    Number.POSITIVE_INFINITY,
    Number.NEGATIVE_INFINITY,
    START + 99 * HOUR,
  ]) {
    const entries = history([
      custom(REPLAY_DELIVERED_ENTRY, { event_id: "reappeared", at }),
      { type: "custom", customType: "cut", timestamp: new Date(START + 100 * HOUR).toISOString() },
      custom(REPLAY_DELIVERED_ENTRY, { event_id: "reappeared", at: START + 101 * HOUR }),
      {
        type: "custom_message",
        customType: ENVOY_MESSAGE,
        details: { event_id: "reappeared" },
        timestamp: "invalid",
      },
    ]);
    const reducer = cardTimesReducer(fence);
    const query = ["reappeared"];
    expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(cardTimes(entries, query));
    if (typeof at === "number" && !Number.isFinite(at)) {
      expect(() => resumedAcross(reducer, entries, entries, query, ["m1"], RESUME)).toThrow(Fence);
    } else {
      expect(resumedAcross(reducer, entries, entries, query, ["m1"], RESUME)).toEqual(
        cardTimes(entries, query)
      );
    }
  }
});

test("bounded failed-call ids never turn a later result of an old failure into a successful step", () => {
  const failedIds = [
    "__proto__",
    "constructor",
    "0",
    ...Array.from({ length: 2045 }, (_, index) => `failed-${index}`),
  ];
  const requestMessage = { role: "user", timestamp: 9999 };
  const entries = history([
    {
      type: "message",
      message: {
        role: "assistant",
        timestamp: 1,
        stopReason: "error",
        content: failedIds.map((id) => ({ type: "toolCall", id })),
      },
    },
    ...Array.from({ length: 130 }, (_, index) => ({
      type: "message",
      message: { role: "assistant", timestamp: index + 2, stopReason: "error" },
    })),
    { type: "custom", customType: "cut" },
    { type: "message", message: requestMessage },
    { type: "message", message: { role: "toolResult", timestamp: 10000, toolCallId: "__proto__" } },
  ]);
  const reducer = answersReducer(fence);
  const query = { messages: [requestMessage], position: true };
  const cuts = ["m1", "m131"];
  const stored = storedState(
    reducer,
    entries,
    new Set(entries.map((entry) => entry.id)),
    "m131",
    START
  );
  const state = stored.state;
  if (!reducer.validate(state)) throw new Error("the answers reducer rejected its bounded state");
  expect(state.failedCalls).toEqual([]);
  expect(failedIds.every((id) => mayHaveDropped(state.droppedCalls, id))).toBe(true);
  expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(
    onWholeBranch(entries, query.messages)
  );
  expect(onWholeBranch(entries, query.messages).position.at).toBe("last");
  expect(() => resumedAcross(reducer, entries, entries, query, cuts, RESUME)).toThrow(Fence);

  // A definite later message settles the position even when the old result's status is uncertain.
  const extended = [
    ...entries,
    {
      id: "later",
      type: "message",
      timestamp: new Date(RESUME).toISOString(),
      message: { role: "user", timestamp: 10001 },
    },
  ];
  expect(resumedAcross(reducer, extended, extended, query, cuts, RESUME)).toEqual(
    onWholeBranch(extended, query.messages)
  );
  expect(onWholeBranch(extended, query.messages).position.at).toBe("before");
});

/** The event id of card `card`: 32 hex digits, as Envoy mints them, so a state's size is the size
 *  of ids that do not compress. */
function eventId(card: number): string {
  return createHash("sha256").update(`event-${card}`).digest("hex").slice(0, 32);
}

/**
 * A seeded session of `cards` Envoy cards, one each `minutes` minutes, on the branches
 * `generatedHistory` leaves: each card with its ledger record (every ninth lost to a process that
 * ended) and its delivery record, now and then with a clock difference; a replay notice held each
 * 30 cards and handed 10 cards later, and each 900 cards a hold of a notice handed 20 notices
 * before; a frame known by its dedupe key alone each 50 cards; a replay state each 70 cards; and
 * assistant replies. Every 397th card shows the event of 200 to 250 cards before again, and every
 * 389th card carries the card id of 300 cards before. A record is built each 240 branch entries.
 */
function envoyTraffic(seed: number, cards: number, minutes: number) {
  const interval = (minutes * 60_000) / 4;
  const generated = generatedHistory(seed, cards * 4, START, interval, (index, random, at) => {
    const card = Math.floor(index / 4);
    const shown = card % 397 === 396 ? Math.max(0, card - 200 - random(50)) : card;
    const event = eventId(shown);
    const key = `dispatch:delivery:${event}`;
    const reply = {
      type: "message",
      message: {
        role: "assistant",
        content: `reply ${index}`,
        stopReason: random(2) === 0 ? "stop" : "toolUse",
      },
    };
    switch (index % 4) {
      case 0:
        return {
          type: "custom_message",
          customType: ENVOY_MESSAGE,
          content: `envoy:\n  id: ${event}\n---\ncard ${card}`,
          display: true,
          details: {
            event_id: event,
            dedupe_key: key,
            envoyCard: `card-${card % 389 === 388 ? Math.max(0, card - 300) : card}`,
            wake: "fold",
          },
        };
      case 1:
        return random(9) === 0
          ? reply
          : custom(REPLAY_DELIVERED_ENTRY, {
              event_id: event,
              dedupe_key: key,
              at: at - random(3),
            });
      case 2:
        return custom(CARD_DELIVERED_ENTRY, {
          event_id: event,
          at: at - 2 * interval,
          ...(random(5) === 0 ? { clock_offset: random(100) } : {}),
        });
      default:
        if (card % 30 === 0) {
          return custom(REPLAY_NOTICE_ENTRY, { id: `notice-${card / 30}`, content: `gap ${card}` });
        }
        if (card % 30 === 10) {
          return custom(REPLAY_NOTICE_ENTRY, { id: `notice-${(card - 10) / 30}`, handed: true });
        }
        if (card % 900 === 455) {
          const again = Math.max(0, Math.floor(card / 30) - 20);
          return custom(REPLAY_NOTICE_ENTRY, { id: `notice-${again}`, content: `again ${card}` });
        }
        if (card % 50 === 25) {
          return custom(REPLAY_DELIVERED_ENTRY, {
            dedupe_key: `dispatch:delivery:key-${card}`,
            at,
          });
        }
        if (card % 70 === 35) return custom(REPLAY_STATE_ENTRY, { topics: [`topic-${card}`] });
        return reply;
    }
  });
  const cuts = generated.branch
    .filter((_, place) => place > 0 && place % 240 === 0)
    .map((entry) => String(entry.id));
  return { ...generated, cuts };
}

interface StoredRecord {
  readonly cut: string;
  readonly state: unknown;
}

/** `state` folded over `entries` from the entry `from` up to `to` (the end when undefined), the
 *  branch's alone for a `path` reducer. */
function foldFrom<State>(
  reducer: SessionReducer<State, unknown, never>,
  state: State,
  entries: readonly HostEntry[],
  onPath: ReadonlySet<unknown>,
  from: string,
  to?: string
): State {
  const start = entries.findIndex((entry) => entry.id === from);
  const end = to === undefined ? entries.length : entries.findIndex((entry) => entry.id === to);
  for (const entry of entries.slice(start, end)) {
    const on = onPath.has(entry.id);
    if (reducer.scope === "file" || on) reducer.step(state, entry, { onPath: on });
  }
  return state;
}

/**
 * The records a session stores for `reducer` at each of `cuts`, as Oh My Pi builds them: each on
 * the record before, folded over the entries between the two cuts and bounded, unless `exact`
 * refuses the folded state, when it is built from every entry. A record built on the one before
 * must be the one built from every entry. Each is built at its cut's time, or at `builtAt` when
 * given. Answers the newest record and how many `exact` refused.
 */
function recordsAcross<State>(
  reducer: SessionReducer<State, unknown, never>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  cuts: readonly string[],
  builtAt?: number
): { stored: StoredRecord; refused: number } {
  const onPath = new Set(branch.map((entry) => entry.id));
  let stored: StoredRecord | undefined;
  let refused = 0;
  for (const cut of cuts) {
    const at = builtAt ?? Date.parse(String(entries.find((entry) => entry.id === cut)?.timestamp));
    const whole = storedState(reducer, entries, onPath, cut, at);
    if (stored !== undefined) {
      const base = JSON.parse(JSON.stringify(stored.state)) as State;
      const folded = foldFrom(reducer, base, entries, onPath, stored.cut, cut);
      if (reducer.exact?.(folded) === false) refused += 1;
      else {
        const built = reducer.bound === undefined ? folded : reducer.bound(folded, at);
        expect(JSON.parse(JSON.stringify(built))).toEqual(whole.state);
      }
    }
    stored = whole;
  }
  if (stored === undefined) throw new Error("a record needs a cut");
  return { stored, refused };
}

/** `reducer`'s answer for `query` at `now` as a session resumed from `stored` reads it. */
function resumedRead<State, Answer, Query>(
  reducer: SessionReducer<State, Answer, Query>,
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  stored: StoredRecord,
  now: number,
  query: Query
): Answer {
  const state = JSON.parse(JSON.stringify(stored.state)) as State;
  const onPath = new Set(branch.map((entry) => entry.id));
  foldFrom(reducer as SessionReducer<State, unknown, never>, state, entries, onPath, stored.cut);
  return reducer.read(state, now, query);
}

describe("records built on the record before are those built from every entry unless exact refuses them, and resumed reads answer as full reads", () => {
  const sessions = [1, 2, 3].map((seed) => envoyTraffic(seed, 3_000, 10));
  /** Across every session: how many records `exact` refused, and how many resumed reads answered
   *  (each equal to the full read's answer) rather than fenced. */
  const across = <State, Answer, Query>(
    reducer: SessionReducer<State, Answer, Query>,
    asked: (session: (typeof sessions)[number]) => { query: Query; expected: Answer }
  ) => {
    let refusals = 0;
    let answered = 0;
    for (const session of sessions) {
      const { entries, branch, cuts, now } = session;
      const { query, expected } = asked(session);
      const { stored, refused } = recordsAcross(
        reducer as SessionReducer<State, unknown, never>,
        entries,
        branch,
        cuts
      );
      refusals += refused;
      expect(fullAnswer(reducer, entries, branch, now, query)).toEqual(expected);
      let answer: Answer;
      try {
        answer = resumedRead(reducer, entries, branch, stored, now, query);
      } catch (error) {
        if (!(error instanceof Fence)) throw error;
        continue;
      }
      answered += 1;
      expect(answer).toEqual(expected);
    }
    return { refusals, answered };
  };

  // Held notices refuse no record: their window of handed ids moves in `step`, so a notice held or
  // handed again changes a record built on the one before as it changes one built from every
  // entry. An event shown again refuses nothing: card times move an event out of their rows only
  // in `step`, and card reads' filter holds every card id shown,
  // so the record built on the one before is the one built from every entry.
  test("held notices", () => {
    const { refusals } = across(heldNotices, ({ entries }) => ({
      query: undefined,
      expected: heldReplayNotices(entries),
    }));
    expect(refusals).toBe(0);
  });

  test("card times", () => {
    const events = Array.from({ length: 100 }, (_, index) => eventId(2_900 + index));
    const { refusals, answered } = across(cardTimesReducer(fence), ({ branch }) => ({
      query: events,
      expected: cardTimes(branch, events),
    }));
    expect(refusals).toBe(0);
    expect(answered).toBe(3);
  });

  test("card reads", () => {
    const cards = new Set([
      ...Array.from({ length: 24 }, (_, index) => `card-${2_976 + index}`),
      "card-unwritten",
    ]);
    const owed = new Set(["card-2990", "card-2991"]);
    const { refusals, answered } = across(cardReadsReducer(fence), ({ branch }) => ({
      query: { cards, owed },
      expected: unreadCards(branch, cards, owed),
    }));
    expect(refusals).toBe(0);
    expect(answered).toBe(3);
  });

  test("replay ledger", async () => {
    let waited = 0;
    for (const { entries, branch, cuts, now } of sessions) {
      const ledger = replayLedgerReducer(fence);
      const { stored, refused } = recordsAcross(ledger, entries, branch, cuts);
      expect(refused).toBe(0);
      const whole = replaySnapshot(entries, now);
      expect(restored(fullAnswer(ledger, entries, branch, now, "whole"), now)).toEqual(
        restored(whole, now)
      );
      expect(resumedRead(ledger, entries, branch, stored, now, "state")).toEqual({
        state: whole.state,
        ledger: [],
      });
      const read = resumedRead(ledger, entries, branch, stored, now, "restore");
      const frames = framesOf(whole);
      const expected = await ledgerAnswers(whole, whole, frames, now);
      const actual = await ledgerAnswers(read, whole, frames, now);
      expect(actual.answers).toEqual(expected.answers);
      expect(actual.loads).toBe(actual.waited > 0 ? 1 : 0);
      waited += actual.waited;
    }
    expect(waited).toBeGreaterThan(0);
  });
});

test("the replay state read answers the newest state where the whole read fences", () => {
  const { entries, branch, cuts, now } = envoyTraffic(4, 1_500, 10);
  const reducer = replayLedgerReducer(fence);
  expect(() => resumedAcross(reducer, entries, branch, "whole", cuts, now)).toThrow(Fence);
  expect(resumedAcross(reducer, entries, branch, "state", cuts, now)).toEqual({
    state: replaySnapshot(entries, now).state,
    ledger: [],
  });
});

// A compaction's record holds the digest of the reducers it was built under, each one's version
// among them, and Oh My Pi resumes from its states only under the same digest; under another it
// reads every entry (`validReducerSnapshot` there). The replay reducer at version 3 parsed each
// replay state with a schema that had no `unreleasedShortKeys`, so a record it stored dropped them.
test("a replay record stored before the replay state kept its short keys is read from every entry, as a full open", () => {
  const storedVersion = 3;
  const short = "github.acme.widgets.pr.7";
  const stamp = (hour: number) => new Date(START + hour * HOUR).toISOString();
  const entries: HostEntry[] = [
    {
      id: "e1",
      parentId: null,
      timestamp: stamp(0),
      type: "custom",
      customType: REPLAY_STATE_ENTRY,
      data: { topics: ["team.deploys"], unreleasedShortKeys: [short, `${short}.>`] },
    },
    {
      id: "e2",
      parentId: "e1",
      timestamp: stamp(1),
      type: "message",
      message: { role: "assistant", content: [{ type: "text", text: "Seen." }] },
    },
    { id: "e3", parentId: "e2", timestamp: stamp(2), type: "compaction", firstKeptEntryId: "e2" },
  ];
  const ledger = replayLedgerReducer(fence);
  const onPath = new Set(entries.map((entry) => entry.id));
  const built = storedState(ledger, entries, onPath, "e2", RESUME);
  const record = {
    version: storedVersion,
    cut: built.cut,
    state: {
      ...(built.state as Record<string, unknown>),
      state: LedgerStateSchema.omit({ unreleasedShortKeys: true }).parse(entries[0]?.data),
    },
  };
  /** Oh My Pi's answer to `reducer`'s state read on the session resumed from `record`. */
  const hostRead = (reducer: typeof ledger) =>
    record.version === reducer.version
      ? resumedRead(reducer, entries, entries, record, RESUME, "state")
      : fullAnswer(reducer, entries, entries, RESUME, "state");
  const full = fullAnswer(ledger, entries, entries, RESUME, "state");
  expect(full.state?.unreleasedShortKeys).toEqual([short, `${short}.>`]);
  expect(hostRead(ledger)).toEqual(full);
  // The record served under the version it was built with answers without the keys.
  expect(hostRead({ ...ledger, version: storedVersion })).not.toEqual(full);
});

test("card times displace whole events past the newest 1,536, keep one row of each, and a late clock difference of a displaced event fences", () => {
  const events = 1_550;
  const rows: Record<string, unknown>[] = [];
  for (let index = 0; index < events; index++) {
    const event = `event-${index}`;
    const at = START + index * 60_000;
    const stamp = { timestamp: new Date(at).toISOString() };
    rows.push(
      { type: "custom_message", customType: ENVOY_MESSAGE, details: { event_id: event }, ...stamp },
      { ...custom(REPLAY_DELIVERED_ENTRY, { event_id: event, at }), ...stamp },
      { ...custom(CARD_DELIVERED_ENTRY, { event_id: event, at }), ...stamp }
    );
  }
  // The cut, then a clock difference measured later for the newest displaced event's delivery, at
  // that delivery's own time: late, as a full read reads it.
  const builtAt = START + events * 60_000;
  rows.push({ type: "custom", customType: "cut", timestamp: new Date(builtAt).toISOString() });
  rows.push({
    ...custom(CARD_DELIVERED_ENTRY, {
      event_id: "event-13",
      at: START + 13 * 60_000,
      clock_offset: 40,
    }),
    timestamp: new Date(builtAt + 60_000).toISOString(),
  });
  const entries = history(rows);
  const cut = `m${events * 3}`;
  const reducer = cardTimesReducer(fence);
  const onPath = new Set(entries.map((entry) => entry.id));
  const stored = storedState(reducer, entries, onPath, cut, builtAt);
  if (!reducer.validate(stored.state)) throw new Error("card times refused their bounded state");
  const kept = new Set(stored.state.rows.map(([event]) => event));
  expect(kept.size).toBe(1_536);
  expect(stored.state.rows.every(([, source]) => source === "delivery")).toBe(true);
  expect([...kept].some((event) => ["event-0", "event-13"].includes(event))).toBe(false);
  expect(kept.has("event-14")).toBe(true);
  expect(stored.state.slices.some(([, , filter]) => mayHaveDropped(filter, "event-13"))).toBe(true);

  const query = ["event-13"];
  expect(cardTimes(entries, query).recorded.get("event-13")?.lateOffset).toBe(true);
  expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(cardTimes(entries, query));
  expect(() => resumedAcross(reducer, entries, entries, query, [cut], builtAt)).toThrow(Fence);
  const folded = foldFrom(reducer, stored.state, entries, onPath, cut);
  expect(folded.rows.find(([event]) => event === "event-13")?.[5]).toBe(true);
});

test("a hold again of a handed notice the window displaced adds a row that fences past a record and that the full read leaves out", () => {
  const rows: Record<string, unknown>[] = [];
  for (let index = 0; index < 20; index++) {
    rows.push(
      custom(REPLAY_NOTICE_ENTRY, { id: `n-${index}`, content: `gap ${index}` }),
      custom(REPLAY_NOTICE_ENTRY, { id: `n-${index}`, handed: true })
    );
  }
  rows.push({ type: "custom", customType: "cut" });
  rows.push(custom(REPLAY_NOTICE_ENTRY, { id: "n-1", content: "again" }));
  rows.push(custom(REPLAY_NOTICE_ENTRY, { id: "n-new", content: "new" }));
  rows.push({ type: "custom", customType: "second-cut" });
  const entries = history(rows);
  expect(heldReplayNotices(entries)).toEqual([{ id: "n-new", content: "new" }]);
  expect(fullAnswer(heldNotices, entries, entries, RESUME, undefined)).toEqual(
    heldReplayNotices(entries)
  );
  const onPath = new Set(entries.map((entry) => entry.id));
  const first = storedState(heldNotices, entries, onPath, "m40", RESUME);
  const second = storedState(heldNotices, entries, onPath, "m43", RESUME, first);
  expect(JSON.stringify(second.state)).toBe(
    JSON.stringify(storedState(heldNotices, entries, onPath, "m43", RESUME).state)
  );
  const state = second.state;
  if (!heldNotices.validate(state)) throw new Error("held notices refused their state");
  expect(state.held).toEqual([
    ["n-1", "again"],
    ["n-new", "new"],
  ]);
  expect(() => heldNotices.read(state, RESUME, undefined)).toThrow(Fence);
  expect(heldNotices.exact).toBeUndefined();
});

test("a held notice the handed filter may hold is never taken as handed", () => {
  const state: unknown = { held: [], handed: [], dropped: withDropped("", ["n-held"], 1 << 13) };
  if (!heldNotices.validate(state)) throw new Error("held notices refused a record's state");
  const hold = {
    id: "m0",
    type: "custom",
    customType: REPLAY_NOTICE_ENTRY,
    data: { id: "n-held", content: "gap" },
  };
  heldNotices.step(state, hold, { onPath: true });
  expect(heldReplayNotices([hold])).toEqual([{ id: "n-held", content: "gap" }]);
  expect(() => heldNotices.read(state, RESUME, undefined)).toThrow(Fence);
  expect(fullAnswer(heldNotices, [hold], [hold], RESUME, undefined)).toEqual(
    heldReplayNotices([hold])
  );
});

test("a notice handed again between each of 100 other hands is never displaced, and the read reads no history", () => {
  const rows: Record<string, unknown>[] = [
    custom(REPLAY_NOTICE_ENTRY, { id: "held", content: "never handed" }),
    custom(REPLAY_NOTICE_ENTRY, { id: "in-use", handed: true }),
  ];
  for (let index = 0; index < 100; index++) {
    rows.push(
      custom(REPLAY_NOTICE_ENTRY, { id: `other-${index}`, handed: true }),
      custom(REPLAY_NOTICE_ENTRY, { id: "in-use", handed: true }),
      custom(REPLAY_NOTICE_ENTRY, { id: "in-use", content: `again ${index}` })
    );
  }
  const entries = history(rows);
  expect(heldReplayNotices(entries)).toEqual([{ id: "held", content: "never handed" }]);
  const onPath = new Set(entries.map((entry) => entry.id));
  let stored: StoredRecord | undefined;
  for (let place = 10; place < entries.length; place += 10) {
    stored = storedState(heldNotices, entries, onPath, `m${place}`, RESUME, stored);
    const state = stored.state;
    if (!heldNotices.validate(state)) throw new Error("held notices refused their state");
    expect(state.handed).toContain("in-use");
    expect(mayHaveDropped(state.dropped, "in-use")).toBe(false);
    expect(resumedRead(heldNotices, entries, entries, stored, RESUME, undefined)).toEqual(
      heldReplayNotices(entries)
    );
  }
  const state = stored?.state;
  if (!heldNotices.validate(state)) throw new Error("held notices refused their state");
  expect(mayHaveDropped(state.dropped, "other-0")).toBe(true);
});

test("held-notice records built each on the one before equal those built from every entry across holds and hands again, and each read answers as the full read or fences", () => {
  let answered = 0;
  let fenced = 0;
  for (let seed = 1; seed <= 6; seed++) {
    const { entries, branch } = generatedHistory(seed, 1_200, START, 60_000, (index, random) => {
      const earlier = `notice-${Math.max(0, index - 1 - random(200))}`;
      switch (random(10)) {
        case 0:
        case 1:
        case 2:
          return custom(REPLAY_NOTICE_ENTRY, { id: `notice-${index}`, content: `gap ${index}` });
        case 3:
        case 4:
          return custom(REPLAY_NOTICE_ENTRY, {
            id: `notice-${Math.max(0, index - 1 - random(12))}`,
            handed: true,
          });
        case 5:
          return custom(REPLAY_NOTICE_ENTRY, { id: earlier, content: `again ${index}` });
        case 6:
          return custom(REPLAY_NOTICE_ENTRY, { id: earlier, handed: true });
        default:
          return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
      }
    });
    const onPath = new Set(branch.map((entry) => entry.id));
    let stored: StoredRecord | undefined;
    for (const cut of branch.filter((_, place) => place > 0 && place % 40 === 0)) {
      const id = String(cut.id);
      const builtAt = Date.parse(String(cut.timestamp));
      const prefix = entries.slice(0, entries.indexOf(cut));
      const expected = heldReplayNotices(prefix);
      expect(fullAnswer(heldNotices, prefix, branch, builtAt, undefined)).toEqual(expected);
      if (stored !== undefined) {
        const state = JSON.parse(JSON.stringify(stored.state));
        if (!heldNotices.validate(state)) throw new Error("held notices refused their state");
        foldFrom(heldNotices, state, entries, onPath, stored.cut, id);
        try {
          expect(heldNotices.read(state, builtAt, undefined)).toEqual(expected);
          answered += 1;
        } catch (error) {
          if (!(error instanceof Fence)) throw error;
          fenced += 1;
        }
      }
      stored = storedState(heldNotices, entries, onPath, id, builtAt, stored);
      expect(JSON.stringify(stored.state)).toBe(
        JSON.stringify(storedState(heldNotices, entries, onPath, id, builtAt).state)
      );
    }
  }
  expect(heldNotices.exact).toBeUndefined();
  expect(answered).toBeGreaterThan(0);
  expect(fenced).toBeGreaterThan(0);
});

/** A state's size as the size tests count it: its JSON, compressed as a record stores it. */
const encodedSize = (state: unknown) =>
  Buffer.from(Bun.zstdCompressSync(Buffer.from(JSON.stringify(state)))).toString("base64").length;

/** The encoded size a card reads state stays under however long the session runs. */
const CARD_READS_BOUND = 24 * 1024;

test("encoded states stay under fixed bounds as a session grows tenfold", () => {
  // Card times keep up to 1,536 events with a row each: their bound is what the largest record of
  // the two replayed Legion sessions leaves under the host's 256 KiB cap, 84,580 bytes.
  const bounds: [SessionReducer<unknown, unknown, never>, number][] = [
    [replayLedgerReducer(fence), 48 * 1024],
    [heldNotices, 4 * 1024],
    [cardTimesReducer(fence), 80 * 1024],
    [cardReadsReducer(fence), CARD_READS_BOUND],
  ];
  // Three days, then thirty, of a card each two minutes.
  for (const cards of [2_160, 21_600]) {
    const { entries, branch } = envoyTraffic(5, cards, 2);
    const onPath = new Set(branch.map((entry) => entry.id));
    const last = branch.at(-1);
    const builtAt = Date.parse(String(last?.timestamp));
    for (const [reducer, bound] of bounds) {
      const size = encodedSize(
        storedState(reducer, entries, onPath, String(last?.id), builtAt).state
      );
      expect(size).toBeLessThan(bound);
    }
  }
});

// Card reads forget no card id the branch showed, but their state holds only the newest ids and
// slices of one fixed size: a slice older than 72 hours, or a card older than that at a record
// built from every entry, goes into the slice of no time as its filter's bits and its count. A
// month of cards stays under the bound with a record each day and with one built from every entry
// at its end, and an old id that only the full slice of no time holds fences rather than reading
// as unread.
test("card reads over 30 days of cards stay within their bound, built each day or from every entry, and fence for an old card the slice of no time holds", () => {
  const reducer = cardReadsReducer(fence);
  const fullSlice = Buffer.byteLength(
    JSON.stringify([
      Number.MAX_SAFE_INTEGER,
      Number.MAX_SAFE_INTEGER,
      Buffer.alloc((1 << 14) / 8).toString("base64"),
    ])
  );
  const bounded = ({ state }: StoredRecord) => {
    if (!reducer.validate(state)) throw new Error(`${reducer.id} refused its bounded state`);
    for (const slice of state.slices) {
      expect(Buffer.byteLength(JSON.stringify(slice))).toBeLessThanOrEqual(fullSlice);
    }
    expect(encodedSize(state)).toBeLessThan(CARD_READS_BOUND);
    expect(
      state.cards.reduce((sum, row) => sum + Buffer.byteLength(JSON.stringify(row)), 0)
    ).toBeLessThanOrEqual(8 * 1024);
    expect(state.slices.length).toBeLessThanOrEqual(10);
    expect(state.seen).toEqual([]);
    return state;
  };
  const month = (perDay: number) => {
    const { entries, branch } = envoyTraffic(7, 30 * perDay, (24 * 60) / perDay);
    const onPath = new Set(branch.map((entry) => entry.id));
    const last = branch.at(-1);
    const days = Array.from({ length: 29 }, (_, day) =>
      branch.find((entry) => Date.parse(String(entry.timestamp)) >= START + (day + 1) * 24 * HOUR)
    );
    let daily: StoredRecord | undefined;
    for (const cut of [...days, last]) {
      daily = storedState(
        reducer,
        entries,
        onPath,
        String(cut?.id),
        Date.parse(String(cut?.timestamp)),
        daily
      );
      bounded(daily);
    }
    const whole = storedState(
      reducer,
      entries,
      onPath,
      String(last?.id),
      Date.parse(String(last?.timestamp))
    );
    const state = bounded(whole);
    expect(daily?.state).toEqual(state);
    return { entries, branch, stored: whole, state };
  };
  month(200);
  const { entries, branch, stored, state } = month(720);
  const timeless = state.slices.find(([through]) => through === null);
  expect(timeless?.length).toBe(3);
  const bits = Buffer.from(timeless?.[2] ?? "", "base64");
  let set = 0;
  for (const byte of bits) for (let rest = byte; rest > 0; rest >>= 1) set += rest & 1;
  expect(set / (bits.length * 8)).toBeGreaterThan(0.99);
  const oldest = String(
    (branch.find((entry) => entry.type === "custom_message")?.details as { envoyCard?: unknown })
      ?.envoyCard
  );
  expect(state.cards.some(([id]) => id === oldest)).toBe(false);
  expect(
    state.slices.some(([through, , filter]) => through !== null && mayHaveDropped(filter, oldest))
  ).toBe(false);
  const query = { cards: new Set([oldest]), owed: new Set<string>() };
  const now = Date.parse(String(branch.at(-1)?.timestamp));
  expect(fullAnswer(reducer, entries, branch, now, query)).toBe(
    unreadCards(branch, query.cards, query.owed)
  );
  expect(() => resumedRead(reducer, entries, branch, stored, now, query)).toThrow(Fence);
});

// A card the stream shows again is shown within 72 hours, so card times forget the keys in their
// filters once those are 72 hours old: the keys a filter holds, and so how often a new event reads
// as held, stay those of 72 hours of traffic however long the session runs. Card reads forget no
// card the branch showed, which a read may ask about at any age, and still keep at most ten slices.
test("card times hold the keys of 72 hours of traffic only, and card reads every card the branch showed", () => {
  // Thirty days at 720 cards a day: 2,160 in 72 hours, more than card times keep before slices.
  const perDay = 720;
  const { entries, branch } = envoyTraffic(6, 30 * perDay, (24 * 60) / perDay);
  const onPath = new Set(branch.map((entry) => entry.id));
  const last = branch.at(-1);
  const builtAt = Date.parse(String(last?.timestamp));
  const slicesOf = (reducer: SessionReducer<{ slices: DroppedSlice[] }, unknown, never>) => {
    const { state } = storedState(reducer, entries, onPath, String(last?.id), builtAt);
    if (!reducer.validate(state)) throw new Error(`${reducer.id} refused its bounded state`);
    expect(state.slices.length).toBeLessThanOrEqual(10);
    return state.slices.reduce((sum, [, count]) => sum + count, 0);
  };
  // 72 hours, the part of a slice that straddles their start, and an hour for a row dated before
  // its card: at most the cards of the 82 hours before the record.
  const recent = branch.filter(
    (entry) =>
      entry.type === "custom_message" && Date.parse(String(entry.timestamp)) > builtAt - 82 * HOUR
  ).length;
  const held = slicesOf(cardTimesReducer(fence));
  expect(held).toBeGreaterThan(0);
  expect(held).toBeLessThanOrEqual(recent);
  const shown = branch.slice(0, -1).filter((entry) => entry.type === "custom_message").length;
  expect(slicesOf(cardReadsReducer(fence))).toBe(shown);
});
