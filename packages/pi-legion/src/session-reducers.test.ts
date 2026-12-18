import { expect, test } from "bun:test";
import { branchPosition, messageKey } from "@legion/pi-shared/context-request";
import { PHASE_STALL_ENTRY, restorePhaseStallEntry } from "@legion/pi-shared/phase-stall";
import type { HostEntry } from "@legion/pi-shared/pi-types";
import { foldReducer } from "@legion/pi-shared/session-reducers";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
  storedState,
} from "@legion/pi-shared/test/session-reducers";
import { controllerRecordsReducer, REREAD_ENTRY, REREAD_MARKER } from "./controller-open-records";
import { PHASE_STALL, WORKSPACE_NOTICES } from "./session-reducers";
import {
  branchHoldsWorkspaceRecreatedNotice,
  WORKSPACE_RECREATED_MESSAGE,
} from "./workspace-recreated";

const START = Date.parse("2026-12-01T00:00:00.000Z");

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
      expect(resumedAcross(WORKSPACE_NOTICES, entries, branch, id, cuts, now)).toBe(
        branchHoldsWorkspaceRecreatedNotice(branch, id)
      );
    }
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
  ];
  expect(
    resumedAcross(
      controllerRecords,
      entries,
      entries,
      [controllerMessage(2)],
      ["controller-2", "controller-4"],
      START + 5
    )
  ).toEqual({
    before: true,
    records: [],
  });
  expect(
    resumedAcross(
      controllerRecords,
      entries,
      entries,
      [controllerMessage(1), controllerMessage(2), controllerMessage(4)],
      ["controller-2", "controller-4"],
      START + 5
    )
  ).toEqual({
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
    const messages = branch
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
    { droppedRecords: "bad" },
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
