import { expect, test } from "bun:test";
import {
  type HostHistoryCounts,
  hostHistoryCounts,
  type ResumeHostEvent,
  withHostHistoryCounts,
} from "./resume-host-contract";
import { assertPrefixBeforeFirstHook } from "./resume-host-coverage";
import { assertObservation, type ObserverRow } from "./resume-host-fixture";
import { storedCoverage } from "./resume-host-stored-coverage";

function read(
  offset: number | undefined,
  bytes: number | undefined,
  file = "owned"
): ResumeHostEvent {
  return {
    event: "read.end",
    sessionId: "proof-session",
    loaded: false,
    loads: { partial: 1, full: 0, history: 0, recovery: 0 },
    fences: 0,
    fenceOperations: {},
    fallbacks: {},
    operation: "suffix",
    file,
    offset,
    bytes,
  };
}

test("stored coverage counts observed overlapping ranges once and clamps them to the stored bytes", () => {
  const coverage = storedCoverage(
    [read(6, 10), read(0, 4), read(2, 5), read(0, 100, "another-file")],
    "owned",
    10
  );
  expect(coverage).toEqual({
    ranges: [
      { start: 0, end: 4 },
      { start: 2, end: 7 },
      { start: 6, end: 10 },
    ],
    covered: 10,
    gap: undefined,
    unplaced: 0,
    storedBytes: 10,
  });
});

test("a suffix with no observed offset cannot close an unread stored-byte gap", () => {
  const coverage = storedCoverage([read(0, 2), read(undefined, 10), read(5, 5)], "owned", 10);
  expect(coverage.covered).toBe(2);
  expect(coverage.gap).toEqual({ start: 2, end: 5 });
  expect(coverage.unplaced).toBe(1);
});

test("missing, negative, fractional and unsafe read sizes or offsets contribute no coverage", () => {
  const invalid = [
    undefined,
    -1,
    0.5,
    Number.MAX_SAFE_INTEGER + 1,
    Number.NaN,
    Number.POSITIVE_INFINITY,
  ];
  const events = invalid.flatMap((value) => [read(value, 10), read(0, value)]);
  const coverage = storedCoverage(events, "owned", 10);
  expect(coverage.ranges).toEqual([]);
  expect(coverage.covered).toBe(0);
  expect(coverage.unplaced).toBe(events.length);
});

test("history counters reject a missing, invalid or unknown counter instead of reading zero", () => {
  const counts = { partial: 1, full: 0, history: 1, recovery: 2 };
  const older = { phase: "status", loads: { partial: 1, full: 0, history: 0 } };
  expect(() => withHostHistoryCounts(older, "the observer's status row")).toThrow(Error);
  for (const recovery of [null, "0", -1, 0.5]) {
    expect(() => hostHistoryCounts({ ...counts, recovery }, "a load.end event")).toThrow(Error);
  }
  expect(() => hostHistoryCounts({ ...counts, rereads: 0 }, "a load.end event")).toThrow(Error);
  expect(() => hostHistoryCounts(null, "a load.end event")).toThrow(Error);
});

/** A status row as the observer's wire line carries it, read through the fixture's check. */
function observed(loaded: boolean, loads: HostHistoryCounts): ObserverRow {
  const line = JSON.stringify({
    phase: "status",
    sessionId: "proof-session",
    loaded,
    loads,
    fences: 0,
    fenceOperations: {},
    fallbacks: {},
    recordDigest: "a".repeat(64),
  });
  const row: ObserverRow = JSON.parse(line);
  return withHostHistoryCounts(row, "the observer's status row");
}

/** A trace event as the host's wire line carries it, read through the fixture's check. */
function traced(
  event: ResumeHostEvent["event"],
  loaded: boolean,
  loads: HostHistoryCounts
): ResumeHostEvent {
  const line = JSON.stringify({
    event,
    sessionId: "proof-session",
    loaded,
    loads,
    fences: 0,
    fenceOperations: {},
    fallbacks: {},
    ...(event === "hook.begin" ? { hook: "session_start" } : {}),
  });
  const parsed: ResumeHostEvent = JSON.parse(line);
  return withHostHistoryCounts(parsed, `the host's ${event} event`);
}

test("a nonzero recovery count reaches and fails the normal partial, full and prefix-before-hook proofs", () => {
  const partial = (recovery: number) =>
    assertObservation([observed(false, { partial: 1, full: 0, history: 0, recovery })], true);
  const full = (recovery: number) =>
    assertObservation([observed(true, { partial: 0, full: 1, history: 0, recovery })], false);
  const hook = (recovery: number) => {
    const completed = { partial: 1, full: 0, history: 1, recovery };
    assertPrefixBeforeFirstHook([
      traced("admission", false, { partial: 1, full: 0, history: 0, recovery: 0 }),
      traced("load.end", true, completed),
      traced("hook.begin", true, completed),
    ]);
  };
  // The same rows with no recovery read are the normal proofs, and they hold.
  for (const proof of [partial, full, hook]) proof(0);
  for (const proof of [partial, full, hook]) expect(() => proof(1)).toThrow();
});
