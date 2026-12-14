import { expect, test } from "bun:test";
import {
  type HostHistoryCounts,
  hostHistoryCounts,
  type ResumeHostEvent,
  withHostHistoryCounts,
} from "./resume-host-contract";
import { assertPrefixBeforeFirstHook } from "./resume-host-coverage";
import { assertObservation, type ObserverRow, records, withoutResume } from "./resume-host-fixture";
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

const AT = "2026-12-01T00:00:00.000Z";
// Characters of two, three and four UTF-8 bytes, which a width counted in UTF-16 units undercounts.
const WIDE = "Prüfung · 検証 · 🔁";

function message(id: string, parentId: string | null, role: string, text: string) {
  return { type: "message", id, parentId, timestamp: AT, message: { role, content: text } };
}

function compaction(id: string, parentId: string, resume?: object) {
  return {
    type: "compaction",
    id,
    parentId,
    timestamp: AT,
    summary: `Summary before ${id}. ${WIDE}`,
    firstKeptEntryId: parentId,
    tokensBefore: 1_200,
    ...(resume === undefined ? {} : { resume }),
  };
}

/** A transcript in the host's layout: the fixed-width title slot, then an older and a newer
 *  compaction that carry resume records, and one between them that the host wrote without one. */
const TRANSCRIPT: Record<string, unknown>[] = [
  {
    type: "title",
    v: 1,
    title: "Legion implementer · PROOF-2",
    source: "user",
    updatedAt: AT,
    pad: " ".repeat(96),
  },
  { type: "session", version: 3, id: "proof-session", timestamp: AT, cwd: "/work" },
  message("00100001", null, "user", `Reviewed write at hour 2. ${WIDE}`),
  compaction("00100002", "00100001", { version: 1, states: { memory: WIDE.repeat(8) } }),
  message("00100003", "00100002", "assistant", WIDE),
  compaction("00100004", "00100003"),
  message("00100005", "00100004", "user", `Hourly turn 4:15. ${WIDE}`),
  compaction("00100006", "00100005", { version: 1, states: { memory: WIDE.repeat(16) } }),
  message("00100007", "00100006", "assistant", WIDE),
];

/** Each line's stored byte range, its line ending included, as the host's loader records it. */
function lineRanges(bytes: Buffer) {
  const ranges: { start: number; bytes: number }[] = [];
  let start = 0;
  while (start < bytes.length) {
    const end = bytes.indexOf(0x0a, start);
    if (end === -1) throw new Error("the transcript ends inside a line");
    ranges.push({ start, bytes: end + 1 - start });
    start = end + 1;
  }
  return ranges;
}

for (const [name, ending] of [
  ["LF", "\n"],
  ["CRLF", "\r\n"],
] as const)
  test(`the complete-history input keeps no resume record and every ${name} line's stored byte range`, () => {
    const text = TRANSCRIPT.map((entry) => `${JSON.stringify(entry)}${ending}`).join("");
    const stripped = withoutResume(text);
    const expected = TRANSCRIPT.map((entry) => {
      const kept = { ...entry };
      delete kept.resume;
      return kept;
    });
    // Bun's JSONL parser, which the host's session loader reads with, and the fixture's own reader
    // both read each padded line as one whole entry.
    const read = Bun.JSONL.parseChunk(stripped);
    expect(read.error).toBeNull();
    expect(read.values).toEqual(expected);
    expect(records(stripped)).toEqual(expected);
    const before = Buffer.from(text);
    const after = Buffer.from(stripped);
    const ranges = lineRanges(before);
    expect(lineRanges(after)).toEqual(ranges);
    for (const [index, { start, bytes }] of ranges.entries()) {
      const line = after.subarray(start, start + bytes);
      const entry = TRANSCRIPT[index];
      expect(entry).toBeDefined();
      const resume = entry?.resume;
      if (resume === undefined) {
        expect(line).toEqual(before.subarray(start, start + bytes));
        continue;
      }
      const removed = JSON.stringify(resume);
      expect(Buffer.byteLength(removed)).toBeGreaterThan(removed.length);
      const written = line.toString();
      expect(written.endsWith(ending)).toBe(true);
      const body = written.slice(0, -ending.length);
      const kept = JSON.stringify(expected[index]);
      expect(body.startsWith(kept)).toBe(true);
      expect(body.slice(kept.length)).toMatch(/^ +$/);
    }
  });

test("a compaction whose other fields need more bytes than its line held is refused, not cut", () => {
  // JSON.stringify writes `1e20` back as 21 digits, so the line cannot keep its 65 bytes.
  const wide = '{"type":"compaction","id":"wide","tokensBefore":1e20,"resume":{}}';
  expect(() => withoutResume(`${JSON.stringify(TRANSCRIPT[0])}\n${wide}\n`)).toThrow(
    "compaction wide on line 2 needs 70 UTF-8 bytes without its resume record, more than its 65-byte line"
  );
});
