import { expect, mock, test } from "bun:test";
import { branchPosition, messageKey } from "@legion/pi-shared/context-request";
import { mayHaveDropped } from "@legion/pi-shared/dropped-keys";
import { PHASE_STALL_ENTRY, restorePhaseStallEntry } from "@legion/pi-shared/phase-stall";
import type { HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";
import { foldReducer, readReducer } from "@legion/pi-shared/session-reducers";
import {
  hostAgentRegistryMock,
  TestSessionHistoryNotLoadedError,
} from "@legion/pi-shared/test/host-registry";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
  storedState,
} from "@legion/pi-shared/test/session-reducers";
import { hasPreparedTrialPolicy } from "./arm-prompt-exposure";
import { controllerRecordsReducer, REREAD_ENTRY, REREAD_MARKER } from "./controller-open-records";
import {
  PHASE_STALL,
  type TrialJournalQuery,
  trialJournalReducer,
  trialRecordKey,
  workspaceNoticesReducer,
} from "./session-reducers";
import {
  branchHoldsWorkspaceRecreatedNotice,
  WORKSPACE_RECREATED_MESSAGE,
} from "./workspace-recreated";

// `@legion/pi-shared/session-history` reads the fence's class from the Oh My Pi host, which only
// the binary resolves; its import below must come after the mock.
mock.module("@oh-my-pi/pi-coding-agent", () => ({
  copyToClipboard: async () => undefined,
  ...hostAgentRegistryMock,
}));
const { historyFence, readHistory } = await import("@legion/pi-shared/session-history");

const START = Date.parse("2026-12-01T00:00:00.000Z");

class NoticeFence extends Error {}
const workspaceNotices = workspaceNoticesReducer((operation) => new NoticeFence(operation));

test("generated phase-stall and workspace-notice answers survive repeated cuts and abandoned branches", () => {
  for (let seed = 1; seed <= 32; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      600,
      START,
      3_600_000,
      (index, random) => {
        switch (random(6)) {
          case 0:
          case 1:
            return {
              type: "custom",
              customType: PHASE_STALL_ENTRY,
              data: {
                state: [
                  "active",
                  "waiting",
                  "open",
                  "closed",
                  "quiet",
                  "text-call",
                  "waiting-update",
                  "unknown",
                ][random(8)],
                count: [0, 3, -1, 1.5, "bad"][random(5)],
                reported: random(2) === 1,
                reportKey: random(2) === 0 ? `report-${index}` : 42,
                lastMessage: `${index}:${"x".repeat(random(800))}`,
              },
            };
          case 2:
            return {
              type: "custom",
              customType: PHASE_STALL_ENTRY,
              data: [null, "bad", { state: false }][random(3)],
            };
          case 3:
            return {
              type: "custom_message",
              customType: WORKSPACE_RECREATED_MESSAGE,
              details: { id: `notice-${random(16)}` },
              content: `notice ${index}`,
            };
          case 4:
            return {
              type: "custom_message",
              customType: "other",
              details: { id: `notice-${random(16)}` },
            };
          default:
            return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
        }
      }
    );
    expect(branch.length).toBeLessThan(entries.length);
    expect(resumedAcross(PHASE_STALL, entries, branch, undefined, cuts, now)).toEqual(
      restorePhaseStallEntry(branch)
    );
    expect(fullAnswer(PHASE_STALL, entries, branch, now, undefined)).toEqual(
      restorePhaseStallEntry(branch)
    );
    for (const id of ["absent", ...Array.from({ length: 16 }, (_, index) => `notice-${index}`)]) {
      expect(resumedAcross(workspaceNotices, entries, branch, id, cuts, now)).toBe(
        branchHoldsWorkspaceRecreatedNotice(branch, id)
      );
    }
  }
});

/** A branch of `rows`, one a minute from START. */
function noticeBranch(rows: readonly Record<string, unknown>[]): HostEntry[] {
  return rows.map((row, index) => ({
    id: `w${index}`,
    parentId: index === 0 ? null : `w${index - 1}`,
    timestamp: new Date(START + index * 60_000).toISOString(),
    ...row,
  }));
}

const workspaceNotice = (id: string) => ({
  type: "custom_message",
  customType: WORKSPACE_RECREATED_MESSAGE,
  details: { id },
  content: `notice ${id}`,
});

/** A record's state of the workspace notices, and the entry its cut is at. */
interface NoticeRecord {
  readonly cut: string;
  readonly state: unknown;
}

/** The ids `entries` notice, each once. */
const noticeIds = (entries: readonly HostEntry[]) => [
  ...new Set(
    entries.flatMap(({ details }) =>
      typeof details === "object" &&
      details !== null &&
      "id" in details &&
      typeof details.id === "string"
        ? [details.id]
        : []
    )
  ),
];

/** The answer for `id` of a session resumed from `stored`: its state folded over `branch` from its
 *  cut on. */
function resumedNotice(branch: readonly HostEntry[], stored: NoticeRecord, id: string): boolean {
  const state = JSON.parse(JSON.stringify(stored.state));
  if (!workspaceNotices.validate(state)) throw new Error("workspace notices refused a record");
  for (const entry of branch.slice(branch.findIndex((entry) => entry.id === stored.cut))) {
    workspaceNotices.step(state, entry, { onPath: true });
  }
  return workspaceNotices.read(state, START, id);
}

test("a workspace notice noticed again between each of 100 others is never displaced, and its query reads no history", () => {
  const entries = noticeBranch([
    workspaceNotice("in-use"),
    ...Array.from({ length: 100 }, (_, index) => [
      workspaceNotice(`other-${index}`),
      workspaceNotice("in-use"),
    ]).flat(),
  ]);
  const onPath = new Set(entries.map((entry) => entry.id));
  let stored: NoticeRecord | undefined;
  for (let place = 10; place < entries.length; place += 10) {
    stored = storedState(workspaceNotices, entries, onPath, `w${place}`, START, stored);
    const state = stored.state;
    if (!workspaceNotices.validate(state)) throw new Error("workspace notices refused a record");
    expect(state.ids).toContain("in-use");
    expect(mayHaveDropped(state.dropped, "in-use")).toBe(false);
    expect(resumedNotice(entries, stored, "in-use")).toBe(true);
  }
  const state = stored?.state;
  if (!workspaceNotices.validate(state)) throw new Error("workspace notices refused a record");
  expect(mayHaveDropped(state.dropped, "other-0")).toBe(true);
});

test("a workspace notice the window displaced fences its query past a record, and one noticed again returns to the window", () => {
  const entries = noticeBranch([
    ...Array.from({ length: 40 }, (_, index) => workspaceNotice(`notice-${index}`)),
    { type: "custom", customType: "cut" },
    workspaceNotice("notice-3"),
    workspaceNotice("notice-new"),
    { type: "custom", customType: "second-cut" },
  ]);
  for (const id of ["notice-30", "notice-3", "notice-new", "absent"]) {
    expect(resumedAcross(workspaceNotices, entries, entries, id, ["w40"], START)).toBe(
      branchHoldsWorkspaceRecreatedNotice(entries, id)
    );
  }
  expect(() =>
    resumedAcross(workspaceNotices, entries, entries, "notice-10", ["w40"], START)
  ).toThrow(NoticeFence);
  expect(fullAnswer(workspaceNotices, entries, entries, START, "notice-10")).toBe(true);

  const onPath = new Set(entries.map((entry) => entry.id));
  const first = storedState(workspaceNotices, entries, onPath, "w40", START);
  const second = storedState(workspaceNotices, entries, onPath, "w43", START, first);
  expect(JSON.stringify(second.state)).toBe(
    JSON.stringify(storedState(workspaceNotices, entries, onPath, "w43", START).state)
  );
  const state = second.state;
  if (!workspaceNotices.validate(state)) throw new Error("workspace notices refused a record");
  expect(state.ids.slice(-2)).toEqual(["notice-3", "notice-new"]);
  expect(mayHaveDropped(state.dropped, "notice-3")).toBe(true);
  expect(workspaceNotices.exact).toBeUndefined();
});

test("workspace-notice records built each on the one before equal those built from every entry, and each query answers as the full read or fences", () => {
  let answered = 0;
  let fenced = 0;
  for (let seed = 1; seed <= 8; seed++) {
    const { entries, branch, now } = generatedHistory(seed, 900, START, 60_000, (index, random) => {
      if (random(3) !== 0) {
        return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
      }
      // A third of the notices name an earlier entry's notice: one the window keeps, one it
      // displaced, or one an abandoned branch holds.
      return workspaceNotice(
        `notice-${random(3) === 0 ? Math.max(0, index - 1 - random(240)) : index}`
      );
    });
    const onPath = new Set(branch.map((entry) => entry.id));
    let stored: NoticeRecord | undefined;
    for (const cut of branch.filter((_, place) => place > 0 && place % 25 === 0)) {
      const builtAt = Date.parse(String(cut.timestamp));
      stored = storedState(workspaceNotices, entries, onPath, String(cut.id), builtAt, stored);
      const whole = storedState(workspaceNotices, entries, onPath, String(cut.id), builtAt);
      expect(JSON.stringify(stored.state)).toBe(JSON.stringify(whole.state));
    }
    if (stored === undefined) throw new Error("a record needs a cut");
    const full = foldReducer(workspaceNotices, entries, branch);
    for (const id of ["absent", ...noticeIds(entries)]) {
      const expected = branchHoldsWorkspaceRecreatedNotice(branch, id);
      expect(workspaceNotices.read(full, now, id)).toBe(expected);
      let answer: boolean;
      try {
        answer = resumedNotice(branch, stored, id);
      } catch (error) {
        if (!(error instanceof NoticeFence)) throw error;
        fenced += 1;
        continue;
      }
      answered += 1;
      expect(answer).toBe(expected);
    }
  }
  expect(workspaceNotices.exact).toBeUndefined();
  expect(answered).toBeGreaterThan(0);
  expect(fenced).toBeGreaterThan(0);
});

test("the encoded workspace-notice state stays under a fixed bound as a session grows tenfold", () => {
  for (const count of [100, 1_000]) {
    const entries = noticeBranch(
      Array.from({ length: count }, (_, index) =>
        workspaceNotice(`notice-${String(index).padStart(36, "0")}`)
      )
    );
    const onPath = new Set(entries.map((entry) => entry.id));
    const last = String(entries.at(-1)?.id);
    const state = storedState(workspaceNotices, entries, onPath, last, START).state;
    const encoded = Buffer.from(Bun.zstdCompressSync(Buffer.from(JSON.stringify(state)))).toString(
      "base64"
    );
    expect(encoded.length).toBeLessThan(2 * 1024);
  }
});

test("phase restore keeps legacy normalization, report fields, the wait's unsent news and the full-reader message limit", () => {
  for (const state of ["active", "waiting", "open", "closed", "quiet", "text-call"]) {
    const entries = [
      {
        type: "custom",
        customType: PHASE_STALL_ENTRY,
        data: {
          state,
          count: 8,
          reported: true,
          reportKey: "kept",
          lastMessage: "a".repeat(800),
          waitId: "wait-1",
          unsentNews: [{ waitId: "wait-1", deliveryKey: "card-1" }, { waitId: "" }],
        },
        id: "valid",
        timestamp: new Date(START).toISOString(),
      },
      {
        type: "custom",
        customType: PHASE_STALL_ENTRY,
        data: { state: "future-state", count: 99 },
        id: "malformed",
        timestamp: new Date(START + 1).toISOString(),
      },
    ];
    const expected = restorePhaseStallEntry(entries);
    expect(
      resumedAcross(PHASE_STALL, entries, entries, undefined, ["malformed"], START + 2)
    ).toEqual(expected);
    expect(expected?.lastMessage).toHaveLength(500);
    expect(expected?.reportKey).toBe("kept");
    expect(expected?.reported).toBe(true);
    expect(expected?.count).toBe(state === "quiet" || state === "text-call" ? 0 : 8);
    expect(expected?.waitId).toBe("wait-1");
    expect(expected?.unsentNews).toEqual([{ waitId: "wait-1", deliveryKey: "card-1" }]);
  }
});

test("a decoded stall state is read through the same normalization as a transcript record", () => {
  for (const record of [
    { state: "open", count: 3, reported: true, reportKey: "kept", lastMessage: "x".repeat(800) },
    { state: "quiet", count: 99, reported: false },
    { state: "waiting", count: "malformed", reported: "malformed" },
  ]) {
    const state: unknown = { record };
    expect(PHASE_STALL.validate(state)).toBe(true);
    if (!PHASE_STALL.validate(state))
      throw new Error("the existing parser rejected the stall state");
    expect(PHASE_STALL.read(state, START, undefined)).toEqual(
      restorePhaseStallEntry([{ type: "custom", customType: PHASE_STALL_ENTRY, data: record }])
    );
  }
});

class ControllerHistoryFence extends Error {}
const controllerRecords = controllerRecordsReducer(
  (operation) => new ControllerHistoryFence(operation)
);
const controllerMessage = (at: number) => ({ role: "user", timestamp: at, content: [] });
const controllerEntry = (at: number): HostEntry => ({
  id: `controller-${at}`,
  type: "message",
  timestamp: new Date(START + at).toISOString(),
  message: controllerMessage(at),
});
const controllerRecord = (at: number, readAt?: string) => ({
  id: `record-${at}`,
  type: "custom",
  customType: REREAD_ENTRY,
  timestamp: new Date(START + at).toISOString(),
  data: {
    after: `user@${at}`,
    text: `${REREAD_MARKER}: ${at}`,
    ...(readAt === undefined ? {} : { readAt }),
  },
});

test("controller records preserve anchors and the newest cursor independently across repeated cuts", () => {
  const readAt = new Date(START).toISOString();
  const entries = [
    controllerEntry(1),
    controllerRecord(1, readAt),
    controllerEntry(2),
    controllerRecord(2),
    {
      type: "custom",
      customType: REREAD_ENTRY,
      data: { after: "user@2", text: "invalid" },
      id: "invalid",
      timestamp: new Date(START + 3).toISOString(),
    },
    controllerEntry(4),
    controllerRecord(4),
    controllerEntry(5),
  ];
  const cuts = ["controller-2", "controller-4"];
  expect(
    resumedAcross(controllerRecords, entries, entries, [controllerMessage(4)], cuts, START + 6)
  ).toEqual({
    before: true,
    records: [],
  });
  // The cursor of a record before both cuts outlives the record itself.
  expect(
    resumedAcross(
      controllerRecords,
      entries,
      entries,
      [controllerMessage(4), controllerMessage(5)],
      cuts,
      START + 6
    )
  ).toEqual({
    before: false,
    records: [{ after: "user@4", text: `${REREAD_MARKER}: 4` }],
    readAt,
  });
  const old = [controllerMessage(1), controllerMessage(2), controllerMessage(5)];
  expect(() => resumedAcross(controllerRecords, entries, entries, old, cuts, START + 6)).toThrow(
    ControllerHistoryFence
  );
  expect(fullAnswer(controllerRecords, entries, entries, START + 6, old)).toEqual({
    before: false,
    records: [
      { after: "user@1", text: `${REREAD_MARKER}: 1`, readAt },
      { after: "user@2", text: `${REREAD_MARKER}: 2` },
    ],
    readAt,
  });
});

test("controller positions match the full branch for failed replies, tool results and duplicate timestamps", () => {
  for (const ending of ["stop", "error", "aborted"]) {
    const messages = [
      controllerMessage(1),
      {
        role: "assistant",
        timestamp: 2,
        stopReason: ending,
        content: [{ type: "toolCall", id: "failed-call" }],
      },
      { role: "toolResult", timestamp: 3, toolCallId: "failed-call" },
      { role: "toolResult", timestamp: 3, toolCallId: "another-call" },
    ];
    for (let length = 1; length <= messages.length; length++) {
      const branch = messages.slice(0, length).map((message, index) => ({
        type: "message",
        id: String(index),
        message,
      }));
      for (const message of [...messages, { role: "user", timestamp: 99 }, { role: "user" }]) {
        const result = fullAnswer(controllerRecords, branch, branch, START, [message]);
        expect(result.before).toBe(branchPosition([message], branch).at === "before");
      }
    }
  }
});

test("bounded controller state keeps the cursor after large old records and refuses dropped anchors", () => {
  const readAt = new Date(START).toISOString();
  const old = controllerRecord(1, readAt);
  const entries = [
    controllerEntry(1),
    { ...old, data: { ...old.data, text: `${REREAD_MARKER}${"λ".repeat(100_000)}` } },
    ...Array.from({ length: 512 }, (_, index) => controllerEntry(index + 2)),
  ];
  const stored = storedState(
    controllerRecords,
    entries,
    new Set(entries.map((entry) => entry.id)),
    "controller-513",
    START
  );
  expect(Buffer.byteLength(JSON.stringify(stored.state))).toBeLessThan(48 * 1024);
  const state = stored.state;
  if (!controllerRecords.validate(state)) throw new Error("stored controller state was invalid");
  controllerRecords.step(state, entries.at(-1) as HostEntry, { onPath: true });
  expect(controllerRecords.read(state, START, [controllerMessage(513)])).toEqual({
    before: false,
    records: [],
    readAt,
  });
  expect(() =>
    controllerRecords.read(state, START, [controllerMessage(1), controllerMessage(513)])
  ).toThrow(ControllerHistoryFence);
  expect(() => controllerRecords.read(state, START, [controllerMessage(1)])).toThrow(
    ControllerHistoryFence
  );
});

test("generated controller positions and anchored records equal full reads across cuts and abandoned branches", () => {
  for (let seed = 1; seed <= 16; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(seed, 120, START, 1_000, (index) =>
      index % 6 === 0
        ? {
            type: "custom",
            customType: REREAD_ENTRY,
            data: {
              after: messageKey(controllerMessage(index - 1)),
              text: `${REREAD_MARKER}: ${index}`,
              readAt: new Date(START + index).toISOString(),
            },
          }
        : { type: "message", message: controllerMessage(index) }
    );
    // A request carries the messages from the newest cut on.
    const messages = branch
      .slice(branch.findIndex((entry) => entry.id === cuts.at(-1)))
      .filter((entry) => entry.type === "message")
      .map((entry) => entry.message);
    const records = branch.flatMap((entry) => {
      const data = entry.data;
      return entry.customType === REREAD_ENTRY &&
        typeof data === "object" &&
        data !== null &&
        "after" in data &&
        typeof data.after === "string" &&
        "text" in data &&
        typeof data.text === "string" &&
        "readAt" in data &&
        typeof data.readAt === "string"
        ? [{ after: data.after, text: data.text, readAt: data.readAt }]
        : [];
    });
    const expected = {
      before: false,
      records: records.filter((record) =>
        messages.some((message) => messageKey(message) === record.after)
      ),
      readAt: records.at(-1)?.readAt,
    };
    expect(fullAnswer(controllerRecords, entries, branch, now, messages)).toEqual(expected);
    expect(resumedAcross(controllerRecords, entries, branch, messages, cuts, now)).toEqual(
      expected
    );
  }
});

test("controller bounds fence omitted failed calls rather than treating their tool results as later", () => {
  const failed = {
    type: "message",
    id: "failed",
    message: {
      role: "assistant",
      timestamp: 2,
      stopReason: "error",
      content: Array.from({ length: 200 }, (_, index) => ({
        type: "toolCall",
        id: `call-${index}`,
      })),
    },
  };
  const state = controllerRecords.bound?.(foldReducer(controllerRecords, [], [failed]), START);
  if (state === undefined) throw new Error("the controller reducer declared no bound");
  controllerRecords.step(state, controllerEntry(3), { onPath: true });
  controllerRecords.step(
    state,
    { type: "message", message: { role: "toolResult", timestamp: 4, toolCallId: "call-0" } },
    { onPath: true }
  );
  expect(() => controllerRecords.read(state, START, [controllerMessage(3)])).toThrow(
    ControllerHistoryFence
  );
});

test("controller decoded state refuses malformed fields and fences an oversized cursor", () => {
  for (const replacement of [
    { messages: [{}] },
    { records: [{}] },
    { failedCalls: [1] },
    { readAt: 1 },
    { cursorDropped: 1 },
    { uncertainPositions: 1 },
    { droppedPositions: "bad" },
    { droppedAnchors: "bad" },
    { droppedCalls: "bad" },
  ]) {
    expect(controllerRecords.validate({ ...controllerRecords.init(), ...replacement })).toBe(false);
  }
  const state = foldReducer(controllerRecords, [], [controllerRecord(1, "x".repeat(100_000))]);
  const bounded = controllerRecords.bound?.(state, START);
  if (bounded === undefined) throw new Error("the controller reducer declared no bound");
  expect(Buffer.byteLength(JSON.stringify(bounded))).toBeLessThan(48 * 1024);
  expect(() => controllerRecords.read(bounded, START, [controllerMessage(2)])).toThrow(
    ControllerHistoryFence
  );
});

/** A Gemini tool call's thought signature, which makes its id kilobytes long. */
const GEMINI_SIGNATURE = "CiQBcsjafE".repeat(640);

/**
 * A long controller branch: each turn a person's message, a reply calling one tool under a Gemini
 * call id, every 40th reply failed, and the call's result; every 6th turn a re-read anchored at the
 * turn's result, with the cursor of its read.
 */
function longControllerBranch(turns: number) {
  let call = "";
  return generatedHistory(11, turns * 4, START, 1_000, (index, _random, at) => {
    const turn = Math.floor(index / 4);
    if (index % 4 === 0) {
      call = `call_${turn}__thought__${GEMINI_SIGNATURE}`;
      return { type: "message", message: controllerMessage(at) };
    }
    if (index % 4 === 1) {
      return {
        type: "message",
        message: {
          role: "assistant",
          timestamp: at,
          stopReason: turn % 40 === 39 ? "error" : "toolUse",
          content: [{ type: "toolCall", id: call }],
        },
      };
    }
    if (index % 4 === 2) {
      return {
        type: "message",
        message: { role: "toolResult", timestamp: at, toolCallId: call, content: [] },
      };
    }
    if (turn % 6 !== 5) return { type: "custom", customType: "unrelated", data: {} };
    return {
      type: "custom",
      customType: REREAD_ENTRY,
      data: {
        after: messageKey({ role: "toolResult", timestamp: at - 1_000, toolCallId: call }),
        text: `${REREAD_MARKER}: ${turn}`,
        readAt: new Date(at).toISOString(),
      },
    };
  });
}

/** The controller record at each of `cuts` in turn, each built on the one before. */
function chainedControllerRecord(
  entries: readonly HostEntry[],
  branch: readonly HostEntry[],
  cuts: readonly string[]
) {
  const onPath = new Set(branch.map(({ id }) => id));
  let stored: { readonly cut: string; readonly state: unknown } | undefined;
  for (const cut of cuts)
    stored = storedState(controllerRecords, entries, onPath, cut, START, stored);
  if (stored === undefined) throw new Error("a record needs a cut");
  return stored;
}

test("controller answers on a long branch of Gemini calls equal the full read, from a record built on each previous one", () => {
  const { entries, branch, cuts, now } = longControllerBranch(750);
  const tail = branch.slice(branch.findIndex(({ id }) => id === cuts.at(-1)));
  const messages = tail.flatMap((entry) => (entry.type === "message" ? [entry.message] : []));
  for (const request of [messages, [...messages, { role: "user", timestamp: 0, content: [] }]]) {
    const expected = fullAnswer(controllerRecords, entries, branch, now, request);
    expect(resumedAcross(controllerRecords, entries, branch, request, cuts, now)).toEqual(expected);
    expect(expected.before).toBe(false);
    expect(expected.records.length).toBeGreaterThan(5);
    expect(expected.readAt).toBeDefined();
  }
  const chained = chainedControllerRecord(entries, branch, cuts);
  const state = chained.state;
  if (!controllerRecords.validate(state)) throw new Error("the controller refuses its record");
  expect(branch.findIndex(({ id }) => id === cuts.at(-1))).toBeGreaterThan(2_000);
  expect(state.droppedAnchors.filter).not.toBe("");
  expect(state.droppedCalls).not.toBe("");
  const onPath = new Set(branch.map(({ id }) => id));
  expect(chained).toEqual(
    storedState(controllerRecords, entries, onPath, String(cuts.at(-1)), START)
  );
});

test("a controller record stays under one fixed size while its branch grows tenfold", () => {
  for (const turns of [300, 3_000]) {
    const { entries, branch, cuts } = longControllerBranch(turns);
    const { state } = chainedControllerRecord(entries, branch, cuts);
    // Two 10,924-character filters, three roles' spans, a cursor and fixed fields.
    expect(Buffer.byteLength(JSON.stringify(state))).toBeLessThan(24 * 1024);
  }
});

test("a controller request message inside the dropped anchors' span fences where their filter may hold it", () => {
  const entries = [
    ...Array.from({ length: 10 }, (_, index) => [
      controllerEntry(1_000 + index),
      controllerRecord(1_000 + index),
    ]).flat(),
    controllerEntry(2_000),
  ];
  const cut = ["controller-2000"];
  const inside = [controllerMessage(1_005), controllerMessage(2_000)];
  expect(() => resumedAcross(controllerRecords, entries, entries, inside, cut, START)).toThrow(
    ControllerHistoryFence
  );
  expect(fullAnswer(controllerRecords, entries, entries, START, inside).records).toHaveLength(1);
  const other = [{ role: "custom", timestamp: 1_005 }, controllerMessage(2_000)];
  expect(resumedAcross(controllerRecords, entries, entries, other, cut, START)).toEqual(
    fullAnswer(controllerRecords, entries, entries, START, other)
  );
});

test("a copied message keeps its timestamp, so a controller request holding the copy reaches the anchors' filter", () => {
  const asked = controllerMessage(5_000);
  const reply = { role: "assistant", timestamp: 6_000, stopReason: "stop", content: [] };
  const entries = [
    controllerEntry(5_000),
    controllerRecord(5_000),
    { id: "cut", type: "custom", customType: "cut", timestamp: new Date(START).toISOString() },
    { ...controllerEntry(5_000), id: "copy", message: { ...asked } },
    { id: "reply", type: "message", timestamp: new Date(START).toISOString(), message: reply },
  ];
  const request = [{ ...asked }, reply];
  expect(() => resumedAcross(controllerRecords, entries, entries, request, ["cut"], START)).toThrow(
    ControllerHistoryFence
  );
  expect(fullAnswer(controllerRecords, entries, entries, START, request)).toEqual({
    before: false,
    records: [{ after: "user@5000", text: `${REREAD_MARKER}: 5000` }],
  });
});

class TrialFence extends Error {}
const trialJournal = trialJournalReducer((operation) => new TrialFence(operation));

/** An `experiments` entry journaling `data`. */
const journal = (data: unknown) => ({ type: "custom", customType: "experiments", data });

/** Arm `arm` of a root's launch trial, the record `hasPreparedTrialPolicy` counts. */
const preparedRecord = (arm: number, text = `Read arm ${arm}.`) => ({
  v: 1,
  live: {
    experiment: "trial",
    issueKey: "REPO-43",
    arm: `arm-${arm}`,
    intendedText: text,
    surface: "system_prompt",
  },
});

/** A Task child's record whose ancestry was not verified: no prepared policy. */
const childRecord = (index: number) => ({
  v: 1,
  live: { issueKey: null, ancestry: "unverified", rootSessionId: `ses_root_${index}` },
});

/** Whether `branch` journals `record`, as the trial hooks decided before the reducer did. */
const branchJournals = (branch: readonly HostEntry[], record: unknown) =>
  branch.some(
    (entry) =>
      entry.type === "custom" &&
      entry.customType === "experiments" &&
      Bun.deepEquals(entry.data, record)
  );

/** `value` with each object's keys in reverse order and, where `unset`, a field held undefined:
 *  data `Bun.deepEquals` matches with `value`. */
function reordered(value: unknown, unset: boolean): unknown {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return value;
  return Object.fromEntries([
    ...(unset ? [["unset", undefined]] : []),
    ...Object.entries(value)
      .reverse()
      .map(([key, item]) => [key, reordered(item, unset)]),
  ]);
}

/** The answer for `query` of a session resumed from `stored`: its state folded over `branch` from
 *  its cut on. */
function resumedTrial(
  branch: readonly HostEntry[],
  stored: { readonly cut: string; readonly state: unknown },
  query: TrialJournalQuery
): boolean {
  const state = JSON.parse(JSON.stringify(stored.state));
  if (!trialJournal.validate(state)) throw new Error("the trial journal refused a record");
  for (const entry of branch.slice(branch.findIndex((entry) => entry.id === stored.cut))) {
    trialJournal.step(state, entry, { onPath: true });
  }
  return trialJournal.read(state, START, query);
}

test("generated trial-journal answers equal the full read across repeated cuts and abandoned branches", () => {
  const prepared = Array.from({ length: 4 }, (_, arm) => preparedRecord(arm));
  // Fewer than 16 distinct records, so the window displaces none.
  const unprepared = [
    ...Array.from({ length: 6 }, (_, index) => childRecord(index)),
    { v: 1, live: { ...preparedRecord(0).live, intendedArm: "arm-1" } },
    { v: 2, live: preparedRecord(1).live },
    null,
    "malformed",
  ];
  const answers = { record: new Set<boolean>(), prepared: new Set<boolean>() };
  for (let seed = 1; seed <= 32; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      600,
      START,
      60_000,
      (index, random) => {
        switch (random(8)) {
          case 0:
          case 1:
          case 2:
            return journal(reordered(unprepared[random(unprepared.length)], random(2) === 0));
          case 3:
            // Half the sessions prepare no policy, and the rest prepare few.
            return seed % 2 === 0 && random(20) === 0
              ? journal(reordered(prepared[random(prepared.length)], random(2) === 0))
              : { type: "custom", customType: "experiments" };
          case 4:
            return { type: "custom", customType: "other", data: prepared[random(prepared.length)] };
          case 5:
            return {
              type: "custom_message",
              customType: "experiments",
              content: `trial ${index}`,
              details: prepared[random(prepared.length)],
            };
          default:
            return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
        }
      }
    );
    expect(branch.length).toBeLessThan(entries.length);
    const expected = hasPreparedTrialPolicy(branch);
    answers.prepared.add(expected);
    expect(resumedAcross(trialJournal, entries, branch, { prepared: true }, cuts, now)).toBe(
      expected
    );
    expect(fullAnswer(trialJournal, entries, branch, now, { prepared: true })).toBe(expected);
    for (const record of [...prepared, ...unprepared, preparedRecord(99), childRecord(99)]) {
      const journaled = branchJournals(branch, record);
      answers.record.add(journaled);
      expect(resumedAcross(trialJournal, entries, branch, { record }, cuts, now)).toBe(journaled);
      expect(fullAnswer(trialJournal, entries, branch, now, { record })).toBe(journaled);
    }
  }
  expect([...answers.prepared].sort()).toEqual([false, true]);
  expect([...answers.record].sort()).toEqual([false, true]);
});

test("a trial record the window displaced fences its query past a record, and one journaled again returns to the window", () => {
  const entries = noticeBranch([
    ...Array.from({ length: 40 }, (_, index) => journal(childRecord(index))),
    { type: "custom", customType: "cut" },
    journal(reordered(childRecord(3), true)),
    journal(childRecord(100)),
    { type: "custom", customType: "second-cut" },
  ]);
  for (const record of [childRecord(30), childRecord(3), childRecord(100), childRecord(999)]) {
    expect(resumedAcross(trialJournal, entries, entries, { record }, ["w40"], START)).toBe(
      branchJournals(entries, record)
    );
  }
  expect(() =>
    resumedAcross(trialJournal, entries, entries, { record: childRecord(10) }, ["w40"], START)
  ).toThrow(TrialFence);
  expect(fullAnswer(trialJournal, entries, entries, START, { record: childRecord(10) })).toBe(true);

  const onPath = new Set(entries.map((entry) => entry.id));
  const first = storedState(trialJournal, entries, onPath, "w40", START);
  const second = storedState(trialJournal, entries, onPath, "w43", START, first);
  expect(JSON.stringify(second.state)).toBe(
    JSON.stringify(storedState(trialJournal, entries, onPath, "w43", START).state)
  );
  const state = second.state;
  if (!trialJournal.validate(state)) throw new Error("the trial journal refused a record");
  expect(state.keys.slice(-2)).toEqual([
    trialRecordKey(childRecord(3)),
    trialRecordKey(childRecord(100)),
  ]);
  expect(mayHaveDropped(state.dropped, trialRecordKey(childRecord(3)))).toBe(true);
  expect(trialJournal.exact).toBeUndefined();
});

test("trial-journal records built each on the one before equal those built from every entry, and each record query answers as the full read or fences", () => {
  let answered = 0;
  let fenced = 0;
  for (let seed = 1; seed <= 8; seed++) {
    const { entries, branch, now } = generatedHistory(seed, 900, START, 60_000, (index, random) => {
      if (random(3) !== 0) {
        return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
      }
      // A third of the records repeat an earlier entry's record: one the window keeps, one it
      // displaced, or one an abandoned branch holds.
      return journal(childRecord(random(3) === 0 ? Math.max(0, index - 1 - random(240)) : index));
    });
    const onPath = new Set(branch.map((entry) => entry.id));
    let stored: { readonly cut: string; readonly state: unknown } | undefined;
    for (const cut of branch.filter((_, place) => place > 0 && place % 25 === 0)) {
      const builtAt = Date.parse(String(cut.timestamp));
      stored = storedState(trialJournal, entries, onPath, String(cut.id), builtAt, stored);
      const whole = storedState(trialJournal, entries, onPath, String(cut.id), builtAt);
      expect(JSON.stringify(stored.state)).toBe(JSON.stringify(whole.state));
    }
    if (stored === undefined) throw new Error("a record needs a cut");
    const full = foldReducer(trialJournal, entries, branch);
    const records = [childRecord(-1), ...entries.flatMap(({ data }) => (data ? [data] : []))];
    for (const record of records) {
      const expected = branchJournals(branch, record);
      expect(trialJournal.read(full, now, { record })).toBe(expected);
      let answer: boolean;
      try {
        answer = resumedTrial(branch, stored, { record });
      } catch (error) {
        if (!(error instanceof TrialFence)) throw error;
        fenced += 1;
        continue;
      }
      answered += 1;
      expect(answer).toBe(expected);
    }
  }
  expect(answered).toBeGreaterThan(0);
  expect(fenced).toBeGreaterThan(0);
});

test("a record the saturated filter holds but the journal never did fences past the record, and reads absent once readHistory loads the older entries", async () => {
  const entries = noticeBranch([
    ...Array.from({ length: 1_000 }, (_, index) => journal(childRecord(index))),
    { type: "custom", customType: "cut" },
  ]);
  const cut = String(entries.at(-1)?.id);
  const reducer = trialJournalReducer(historyFence);
  const { state } = storedState(reducer, entries, new Set(entries.map(({ id }) => id)), cut, START);
  if (!reducer.validate(state)) throw new Error("the trial journal refused a record");
  expect(state.keys).toHaveLength(16);
  // The filter holds the 984 keys the window displaced, and about one key in fifty it was never
  // given.
  let probe: unknown;
  for (let index = 0; probe === undefined && index < 10_000; index++) {
    const candidate = childRecord(1_000_000 + index);
    if (mayHaveDropped(state.dropped, trialRecordKey(candidate))) probe = candidate;
  }
  if (probe === undefined) throw new Error("the filter holds no key it was never given");
  expect(branchJournals(entries, probe)).toBe(false);
  expect(fullAnswer(reducer, entries, entries, START, { record: probe })).toBe(false);

  let loaded = false;
  let loads = 0;
  const behindCut = () => {
    if (!loaded) throw new TestSessionHistoryNotLoadedError("read the entries before the cut");
    return entries;
  };
  const manager = {
    getBranch: behindCut,
    getEntries: behindCut,
    isHistoryLoaded: () => loaded,
    loadHistory: async () => {
      loads += 1;
      loaded = true;
    },
    readReducer: <State, Answer, Query>(
      read: SessionReducer<State, Answer, Query>,
      query: Query
    ): Answer =>
      loaded
        ? fullAnswer(read, entries, entries, START, query)
        : resumedAcross(read, entries, entries, query, [cut], START),
  };
  expect(() => readReducer(manager, reducer, { record: probe })).toThrow(
    TestSessionHistoryNotLoadedError
  );
  expect(readReducer(manager, reducer, { prepared: true })).toBe(false);
  const reading = readHistory(
    manager,
    () => readReducer(manager, reducer, { record: probe }),
    "pi-legion trial journal"
  );
  expect(reading).toBeInstanceOf(Promise);
  expect(await reading).toBe(false);
  expect(loads).toBe(1);
});

test("the encoded trial-journal state stays under a fixed bound as a session grows tenfold", () => {
  for (const count of [100, 1_000]) {
    const entries = noticeBranch(
      Array.from({ length: count }, (_, index) =>
        journal(preparedRecord(index, `${index}:${"x".repeat(2_000)}`))
      )
    );
    const onPath = new Set(entries.map((entry) => entry.id));
    const last = String(entries.at(-1)?.id);
    const { state } = storedState(trialJournal, entries, onPath, last, START);
    // Sixteen 64-character keys, the 1 KiB filter in base64, and the flag.
    expect(Buffer.byteLength(JSON.stringify(state))).toBeLessThan(3 * 1024);
  }
});
