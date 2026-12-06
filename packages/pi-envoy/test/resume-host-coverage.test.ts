import { expect, test } from "bun:test";
import type { ResumeHostEvent } from "./resume-host-contract";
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
    loads: { partial: 1, full: 0, history: 0 },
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
