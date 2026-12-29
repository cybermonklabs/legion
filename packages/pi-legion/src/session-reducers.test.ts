import { expect, mock, test } from "bun:test";
import { mayHaveDropped } from "@legion/pi-shared/dropped-keys";
import { PHASE_STALL_ENTRY, restorePhaseStallEntry } from "@legion/pi-shared/phase-stall";
import type { HostEntry, SessionReducer } from "@legion/pi-shared/pi-types";
import { foldReducer, readReducer } from "@legion/pi-shared/session-reducers";
import {
  hostSessionHistoryErrorMock,
  TestSessionHistoryNotLoadedError,
} from "@legion/pi-shared/test/host-registry";
import {
  fullAnswer,
  generatedHistory,
  resumedAcross,
  storedState,
} from "@legion/pi-shared/test/session-reducers";
import { hasPreparedTrialPolicy } from "./arm-prompt-exposure";
import {
  PHASE_STALL,
  type TrialJournalQuery,
  trialJournalReducer,
  trialRecordKey,
  VENDOR_BASE_RECORD,
  workspaceNoticesReducer,
} from "./session-reducers";
import {
  branchHoldsWorkspaceRecreatedNotice,
  WORKSPACE_RECREATED_MESSAGE,
} from "./workspace-recreated";

mock.module(
  "@oh-my-pi/pi-coding-agent/session/session-history-error",
  () => hostSessionHistoryErrorMock
);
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

interface NoticeRecord {
  readonly cut: string;
  readonly state: unknown;
}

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

class TrialFence extends Error {}
const trialJournal = trialJournalReducer((operation) => new TrialFence(operation));

const journal = (data: unknown) => ({ type: "custom", customType: "experiments", data });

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

const childRecord = (index: number) => ({
  v: 1,
  live: { issueKey: null, ancestry: "unverified", rootSessionId: `ses_root_${index}` },
});

const branchJournals = (branch: readonly HostEntry[], record: unknown) =>
  branch.some(
    (entry) =>
      entry.type === "custom" &&
      entry.customType === "experiments" &&
      Bun.deepEquals(entry.data, record)
  );

function reordered(value: unknown, unset: boolean): unknown {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return value;
  return Object.fromEntries([
    ...(unset ? [["unset", undefined]] : []),
    ...Object.entries(value)
      .reverse()
      .map(([key, item]) => [key, reordered(item, unset)]),
  ]);
}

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

const vendorRecord = (status: string, detail?: string) => ({
  v: 1,
  live: {
    experiment: "vendor-base",
    arm: "vendor",
    issueKey: "REPO-43",
    status,
    detail,
    surface: "system_prompt",
    transform: "vendor-base",
  },
});

test("a vendor base exposure is journaled only against the branch's newest one, across cuts and abandoned branches", () => {
  const vendor = [vendorRecord("applied"), vendorRecord("failed", "module"), vendorRecord("ended")];
  const answers = new Set<boolean>();
  for (let seed = 1; seed <= 32; seed++) {
    const { entries, branch, cuts, now } = generatedHistory(
      seed,
      200,
      START,
      60_000,
      (index, random) => {
        switch (random(8)) {
          case 0:
            return journal(reordered(vendor[random(vendor.length)], random(2) === 0));
          case 1:
          case 2:
            return journal(childRecord(index));
          case 3:
            return { type: "custom", customType: "other", data: vendor[random(vendor.length)] };
          default:
            return { type: "message", message: { role: "assistant", content: `reply ${index}` } };
        }
      }
    );
    const newest = branch.findLast(
      (entry) =>
        entry.customType === "experiments" &&
        vendor.some((record) => Bun.deepEquals(entry.data, record))
    )?.data;
    for (const record of [...vendor, vendorRecord("inactive")]) {
      const expected = newest !== undefined && Bun.deepEquals(newest, record);
      answers.add(expected);
      expect(resumedAcross(VENDOR_BASE_RECORD, entries, branch, record, cuts, now)).toBe(expected);
      expect(fullAnswer(VENDOR_BASE_RECORD, entries, branch, now, record)).toBe(expected);
    }
  }
  expect([...answers].sort()).toEqual([false, true]);
});

test("generated trial-journal answers equal the full read across repeated cuts and abandoned branches", () => {
  const prepared = Array.from({ length: 4 }, (_, arm) => preparedRecord(arm));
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
    getSessionId: () => "ses_trial_journal",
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
    expect(Buffer.byteLength(JSON.stringify(state))).toBeLessThan(3 * 1024);
  }
});
