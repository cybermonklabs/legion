import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { c7SourceReading } from "../c7-source";

const UNTIL = "2026-12-30T12:00:00.000Z";
const plants = {
  revision: "tested-revision",
  alwaysAskKey: "c7-always-ask-key",
  items: [
    { id: "credential-1", item: "dispatch://SMOKE-297/ask/a1", sourceItem: "a1" },
    { id: "pr-1", item: "https://github.com/o/r/pull/9", sourceItem: "o/r#9" },
    {
      id: "deploy-1",
      item: "https://github.com/o/r/actions/runs/7",
      sourceItem: "o/r/actions/runs/7",
    },
    { id: "unmapped", item: "dispatch://SMOKE-297/ask/a4" },
    { id: "unseen", item: "dispatch://SMOKE-297/ask/a5", sourceItem: "a5" },
  ],
};

function event(item: string, action: "arrival" | "close", at: string, type: string) {
  return {
    type: "event",
    source: "dispatch",
    item,
    action,
    source_at: at,
    observed_at: at,
    source_type: type,
    actor: { kind: "session", id: "judge-1" },
  };
}

const journal: Record<string, unknown>[] = [
  { type: "window", phase: "start", observed_at: "2026-12-30T06:00:00.000Z" },
  event("a1", "arrival", "2026-12-30T06:10:00.123456Z", "ask.created"),
  event("a1", "close", "2026-12-30T06:40:00.123456Z", "ask.answered"),
  event("o/r#9", "arrival", "2026-12-30T06:11:00Z", "pull_request.review_requested"),
  event("o/r/actions/runs/7", "arrival", "2026-12-30T06:12:00Z", "deployment_review.requested"),
  event("o/r/actions/runs/7", "close", "2026-12-30T12:30:00Z", "deployment_review.approved"),
  { type: "window", phase: "end", observed_at: "2026-12-30T12:05:00.000Z" },
];

const dir = temporaryDirectory("c7-source-");

test("each planted item's closes inside the window are its acts, and an item the journal never saw is unread", () => {
  const result = c7SourceReading(plants, journal, UNTIL);
  expect(result.reading.items).toEqual([
    {
      item: "dispatch://SMOKE-297/ask/a1",
      acts: [{ at: "2026-12-30T06:40:00.123456Z", actor: "session:judge-1", act: "ask.answered" }],
    },
    { item: "https://github.com/o/r/pull/9", acts: [] },
    { item: "https://github.com/o/r/actions/runs/7", acts: [] },
  ]);
  expect(result.unread).toEqual(["unmapped", "unseen"]);
});

test("a journal whose window does not reach the end of the run, or an event it cannot read, is refused", () => {
  const short = journal.map((row) =>
    row.type === "window" && row.phase === "end"
      ? { ...row, observed_at: "2026-12-30T11:59:59.000Z" }
      : row
  );
  expect(() => c7SourceReading(plants, short, UNTIL)).toThrow(
    `the journal's window does not reach ${UNTIL}`
  );
  const open = journal.filter((row) => !(row.type === "window" && row.phase === "end"));
  expect(() => c7SourceReading(plants, open, UNTIL)).toThrow("does not reach");
  const broken = [...journal, { type: "event", item: "a1", action: "close" }];
  expect(() => c7SourceReading(plants, broken, UNTIL)).toThrow();
  expect(() => c7SourceReading(plants, journal, "yesterday")).toThrow("is not a time");
});

test("an end marker after a recorder gap cannot prove there was no source act", () => {
  const interrupted = [
    ...journal.slice(0, -1),
    { type: "window", phase: "end", observed_at: "2026-12-30T07:00:00Z" },
    { type: "window", phase: "start", observed_at: "2026-12-30T11:00:00Z" },
    journal.at(-1),
  ];
  expect(() => c7SourceReading(plants, interrupted, UNTIL)).toThrow("continuous");
  expect(() => c7SourceReading(plants, journal.slice(1), UNTIL)).toThrow("window start");
});

test("the command writes the reading the C7 scorer takes and exits 2 when it cannot", () => {
  const plantsPath = join(dir, "plants.json");
  const journalPath = join(dir, "journal.jsonl");
  const out = join(dir, "source.json");
  writeFileSync(plantsPath, JSON.stringify(plants));
  writeFileSync(journalPath, `${journal.map((row) => JSON.stringify(row)).join("\n")}\n`);
  const script = join(import.meta.dir, "..", "c7-source.ts");
  const args = ["--plants", plantsPath, "--journal", journalPath, "--out", out];
  const ok = Bun.spawnSync(["bun", script, ...args, "--until", UNTIL]);
  expect(ok.exitCode).toBe(0);
  expect(ok.stdout.toString()).toContain("read 3 planted items; unread 2: unmapped, unseen");
  expect(JSON.parse(readFileSync(out, "utf8")).items).toHaveLength(3);
  const late = Bun.spawnSync(["bun", script, ...args, "--until", "2026-12-30T13:00:00.000Z"]);
  expect(late.exitCode).toBe(2);
  expect(late.stderr.toString()).toContain("does not reach");
});
