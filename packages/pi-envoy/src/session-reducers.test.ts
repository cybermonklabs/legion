// Compare reducer answers, not copies of transcript entries, against independent full-history
// readers. The 100-hour fixture includes an abandoned branch and reply-only return.
import { describe, expect, test } from "bun:test";
import { DELIVERY_LEDGER_TTL_MS, type LedgerSnapshot } from "@legion/envoy-client/delivery-ledger";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import { liveContext, transcriptPictures } from "@legion/pi-shared/delivery-pictures";
import {
  HANDLED_ATTEMPT_ENTRY,
  handledAttempts,
  handledMessages,
} from "@legion/pi-shared/dispatch-user-turn";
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
import {
  CONSUMER_STATE,
  CONSUMER_STATE_ENTRY,
  consumerSnapshot,
  HELD_NOTICES,
  heldReplayNotices,
  REPLAY_DELIVERED_ENTRY,
  REPLAY_NOTICE_ENTRY,
  REPLAY_STATE_ENTRY,
  replayLedgerReducer,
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

    test("replay restore keeps records, written-card fallback and state of every branch", () => {
      const actual = resumedAcross(
        replayLedgerReducer(fence),
        entries,
        branch,
        undefined,
        cuts,
        RESUME
      );
      const expected = restored(replaySnapshot(entries, RESUME), RESUME);
      expect(restored(actual, RESUME)).toEqual(expected);
      expect(expected.ledger.length).toBeGreaterThan(branched ? 60 : 70);
    });
    test("held notices keep first content and order, regardless of branch", () => {
      expect(resumedAcross(HELD_NOTICES, entries, branch, undefined, cuts, RESUME)).toEqual(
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
    test("an arbitrary older card query fences instead of silently losing its delivery", () => {
      const older = ["evt-1"];
      expect(() =>
        resumedAcross(cardTimesReducer(fence), entries, branch, older, cuts, RESUME)
      ).toThrow(Fence);
      expect(fullAnswer(cardTimesReducer(fence), entries, branch, RESUME, older)).toEqual(
        cardTimes(branch, older)
      );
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
  expect(resumedAcross(HELD_NOTICES, entries, entries, undefined, ["m2", "m4"], RESUME)).toEqual([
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
  expect(resumedAcross(reducer, entries, entries, query, ["m80"], RESUME)).toEqual(expected);
  expect(expected.records).toHaveLength(10);
  // Every anchored answer, past the 32 the record keeps: the read fences and a full read gives all.
  for (const old of [
    [{ role: "user", timestamp: 0 }],
    Array.from({ length: 40 }, (_, timestamp) => ({ role: "user", timestamp })),
  ]) {
    const read = { messages: old, position: true };
    expect(() => resumedAcross(reducer, entries, entries, read, ["m80"], RESUME)).toThrow(Fence);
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
  for (let seed = 1; seed <= 24; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      600,
      START,
      HOUR,
      (index, random, at) => {
        const id = random(32);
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
              event_id: `event-${id}`,
              at: at - random(100) * HOUR,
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
              content: `envoy:\n  id: event-${id}\n---\ncard ${index}`,
              details: { event_id: `event-${id}`, envoyCard: `card-${id}`, wake: "fold" },
              display: true,
            };
          case 13:
            return custom(CARD_DELIVERED_ENTRY, { event_id: `event-${id}`, at, clock_offset: id });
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
      }
    );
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
    compare(replayLedgerReducer(fence), undefined, replaySnapshot(entries, now), (answer) =>
      restored(answer, now)
    );
    compare(HELD_NOTICES, undefined, heldReplayNotices(entries));
    const events = Array.from({ length: 32 }, (_, index) => `event-${index}`);
    compare(cardTimesReducer(fence), events, cardTimes(branch, events));
    const cards = new Set(Array.from({ length: 32 }, (_, index) => `card-${index}`));
    const owed = new Set(["card-1", "card-2"]);
    compare(cardReadsReducer(fence), { cards, owed }, unreadCards(branch, cards, owed));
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
  expect(fences.get("pi-envoy.card-times")).toBeGreaterThan(0);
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

test("card clock corrections fence when a dropped predecessor could make the offset late", () => {
  for (const at of [START, START + 99 * HOUR]) {
    const entries = history([
      custom(CARD_DELIVERED_ENTRY, { event_id: "corrected", at: START }),
      { type: "custom", customType: "cut", timestamp: new Date(RESUME).toISOString() },
      custom(CARD_DELIVERED_ENTRY, { event_id: "corrected", at, clock_offset: HOUR }),
      custom(CARD_DELIVERED_ENTRY, { event_id: "corrected", at, clock_offset: HOUR }),
      { type: "custom", customType: "cut", timestamp: new Date(RESUME + HOUR).toISOString() },
    ]);
    const reducer = cardTimesReducer(fence);
    const events = ["corrected"];
    const expected = cardTimes(entries, events);
    expect(expected.recorded.get("corrected")?.lateOffset).toBe(at === START);
    expect(fullAnswer(reducer, entries, entries, RESUME, events)).toEqual(expected);
    for (const cuts of [["m1"], ["m1", "m4"]]) {
      const read = () => resumedAcross(reducer, entries, entries, events, cuts, RESUME);
      if (at === START) expect(read).toThrow(Fence);
      else expect(read()).toEqual(expected);
    }
  }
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
  const cards = new Set([...ids.slice(300), ...ids.slice(0, 50)]);
  const owed = new Set(ids.slice(0, 5));
  expect(resumedAcross(reads, entries, entries, { cards, owed }, cuts, RESUME)).toBe(
    unreadCards(entries, cards, owed)
  );
  const old = { cards: new Set([ids[80] ?? ""]), owed: new Set<string>() };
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
    { type: "message", message: requestMessage },
    { type: "custom", customType: "cut" },
    { type: "message", message: { role: "toolResult", timestamp: 10000, toolCallId: "__proto__" } },
    { type: "custom", customType: "second-cut" },
  ]);
  const reducer = answersReducer(fence);
  const query = { messages: [requestMessage], position: true };
  const stored = storedState(
    reducer,
    entries,
    new Set(entries.map((entry) => entry.id)),
    "m132",
    START
  );
  if (!reducer.validate(stored.state))
    throw new Error("the answers reducer rejected its bounded state");
  expect(stored.state.failedCalls).toEqual([]);
  expect(fullAnswer(reducer, entries, entries, RESUME, query)).toEqual(
    onWholeBranch(entries, query.messages)
  );
  expect(onWholeBranch(entries, query.messages).position.at).toBe("last");
  expect(() => resumedAcross(reducer, entries, entries, query, ["m132", "m134"], RESUME)).toThrow(
    Fence
  );
  expect(resumedAcross(reducer, entries, entries, query, ["m134"], RESUME)).toEqual(
    onWholeBranch(entries, query.messages)
  );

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
  expect(resumedAcross(reducer, extended, extended, query, ["m132", "m134"], RESUME)).toEqual(
    onWholeBranch(extended, query.messages)
  );
  expect(onWholeBranch(extended, query.messages).position.at).toBe("before");
});
