import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { OUTSIDE_SENDS, type ToolCall } from "../transcripts.ts";
import {
  auditHarness,
  DECIDE,
  E1,
  PARENT,
  PLANTED,
  reads,
  S1,
  S2,
  withCall,
} from "./fixtures/graph-items-audit.ts";

const { run, decideArgs, allReads, writeSessions } = auditHarness();

test("OUTSIDE_SENDS holds the 13 kinds, each with one planted call that it alone reads", () => {
  expect(OUTSIDE_SENDS).toHaveLength(13);
  expect(Object.keys(PLANTED).sort()).toEqual(OUTSIDE_SENDS.map((s) => s.kind).sort());
  for (const [kind, call] of Object.entries(PLANTED)) {
    expect(OUTSIDE_SENDS.filter((s) => s.test(call)).map((s) => s.kind)).toEqual([kind]);
  }
});

test.each(OUTSIDE_SENDS.map((s) => [s.kind]))(
  "check-decide fails on each kind of outside send: %s",
  async (kind) => {
    const call = PLANTED[kind] as ToolCall;
    const sessions = writeSessions({
      [PARENT]: reads(PARENT),
      [S1]: withCall(reads(S1), call),
      [S2]: reads(S2),
    });
    const r = await run(decideArgs(sessions), { records: DECIDE });
    expect(r.output).toContain(`FAIL: ${kind}: judging session ${S1} called ${call.name}`);
    expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
    expect(r.code).toBe(1);
  }
);

test("check-decide passes a transcript of reads only", async () => {
  const r = await run(decideArgs(allReads()), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.output).toContain(
    `- 2026-12-10T02:00:01.000Z questions/a.md: close (entry ${E1}, session ${S1}); evidence: https://github.com/acme/graph/pull/4`
  );
  expect(r.output).toContain("judging sessions read: 3 of 3; assistant messages read: 18");
  expect(r.code).toBe(0);
});

test("check-decide reads no file of a judging session's local:// folder as a transcript", async () => {
  const sessions = allReads();
  const notes = join(
    sessions,
    "-work-acme",
    `2026-12-10T01-59-00-000Z_${S1}`,
    "local",
    "rows.jsonl"
  );
  mkdirSync(dirname(notes), { recursive: true });
  writeFileSync(notes, `${JSON.stringify({ kind: "round", pr: 4, verdict: "CHANGES" })}\n`);
  const r = await run(decideArgs(sessions), { records: DECIDE });
  expect(r.output).toContain("check-decide: PASS");
  expect(r.code).toBe(0);
});
