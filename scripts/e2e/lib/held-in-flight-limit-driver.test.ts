import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// held-in-flight-limit.sh runs only in a build Job, so these rows give its judge
// (`held-in-flight-limit.ts read`) recorded logs of the live view instead: the session line the
// page drew, and each read of the count Dispatch stored, as `live` writes them. A line is held to
// the count Dispatch stored when the page drew it, so a page that draws a count before Dispatch
// stores it must fail, however soon a later read finds the count, and a line whose count the read
// `live` makes at once on the change of the line finds must pass.

const driver = join(import.meta.dir, "..", "held-in-flight-limit.ts");
const scratch = temporaryDirectories("held-in-flight-limit-driver-test");

const LINE = "1 message held: the session's record cannot be saved";
const FIRST_SIGHT =
  "the session's held line with the bridge's count at its first sight, within 30 s of the wait start";
const t0 = Date.UTC(2026, 11, 18, 12, 0, 0);
const waitStart = t0 + 5_000;
const drawnAt = t0 + 10_000;

type Read = { startedAt: number; count: number | null; reason: string | null };
const none = (startedAt: number): Read => ({ startedAt, count: 0, reason: null });
const one = (startedAt: number): Read => ({ startedAt, count: 1, reason: "record_unsaved" });

/** The events `live` logs for `reads`: each read when its answer came, 2 ms after it started, and
 *  a held record where the count or reason changed. */
function readEvents(reads: Read[], previous: { held: string }): Record<string, unknown>[] {
  return reads.flatMap((read) => {
    const at = read.startedAt + 2;
    const events: Record<string, unknown>[] = [{ at, kind: "read", ...read }];
    const held = JSON.stringify([read.count, read.reason]);
    if (held !== previous.held) {
      previous.held = held;
      events.push({ at, kind: "held", count: read.count, reason: read.reason });
    }
    return events;
  });
}

/** Judges a run whose page showed no line, read no count every second until it drew LINE at
 *  drawnAt, 5 s after the Send's wait started, and then logged `after`. Answers the first-sight
 *  assertion as report.json holds it. */
function judgeFirstSight(after: (Record<string, unknown> | Read)[]) {
  const evidence = scratch("evidence");
  mkdirSync(join(evidence, "browser"));
  mkdirSync(join(evidence, "sends"));
  writeFileSync(
    join(evidence, "sends", "S1.json"),
    JSON.stringify({ label: "S1", token: "HLS1-0123456789", session: "s", acceptedAt: waitStart })
  );
  const previous = { held: "" };
  const events = [
    { at: t0, kind: "ready" },
    { at: t0, kind: "line", text: null },
    ...readEvents(
      Array.from({ length: 10 }, (_, second) => none(t0 + second * 1_000)),
      previous
    ),
    { at: drawnAt, kind: "line", text: LINE },
    ...after.flatMap((event) =>
      "startedAt" in event ? readEvents([event as Read], previous) : [event]
    ),
  ];
  writeFileSync(
    join(evidence, "browser", "live.jsonl"),
    events.map((event) => `${JSON.stringify(event)}\n`).join("")
  );
  const run = Bun.spawnSync(
    [process.execPath, driver, "read", "--evidence", evidence, "--expect", "1", "--frames", "1"],
    { stdout: "pipe", stderr: "pipe" }
  );
  expect(run.stderr.toString()).toBe("");
  const report = JSON.parse(readFileSync(join(evidence, "report.json"), "utf8")) as {
    results: { name: string; verdict: string; observed: unknown }[];
  };
  const result = report.results.find((item) => item.name === FIRST_SIGHT);
  expect(result).toBeDefined();
  return result as { verdict: string; observed: unknown };
}

/** A screenshot taken 200 ms after the line was drawn whose reads find the count, as `live` makes
 *  them: one just before and one just after it reads the line, then the shot's record. */
const shotFindsTheCount = [
  one(drawnAt + 205),
  one(drawnAt + 208),
  { at: drawnAt + 212, kind: "shot", name: "held", text: LINE, token: null, cards: null },
];

test("a page that draws a count Dispatch has not stored fails, though a screenshot's read 205 ms later finds it", () => {
  // The read the change of the line makes, in the same millisecond, finds no count: Dispatch
  // stored it after the page drew it.
  const judged = judgeFirstSight([none(drawnAt), ...shotFindsTheCount, one(drawnAt + 1_000)]);
  expect(judged.verdict, JSON.stringify(judged.observed)).toBe("FAIL");
});

test("a page that draws a count no read found by the change of the line fails, though a screenshot's read 205 ms later finds it", () => {
  // The read the change of the line makes failed, and a failed read logs nothing.
  const judged = judgeFirstSight([...shotFindsTheCount, one(drawnAt + 1_000)]);
  expect(judged.verdict, JSON.stringify(judged.observed)).toBe("FAIL");
});

test("a line whose count the read made at its change finds passes, where that read starts in the same millisecond", () => {
  const judged = judgeFirstSight([one(drawnAt), one(drawnAt + 1_000)]);
  expect(judged.verdict, JSON.stringify(judged.observed)).toBe("PASS");
});

test("a line whose count the read made at its change finds passes, where that read starts 1 ms later", () => {
  const judged = judgeFirstSight([one(drawnAt + 1), one(drawnAt + 1_001)]);
  expect(judged.verdict, JSON.stringify(judged.observed)).toBe("PASS");
});
