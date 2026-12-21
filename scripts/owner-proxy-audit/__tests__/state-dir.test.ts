import { expect, test } from "bun:test";
import {
  auditHarness,
  E_A,
  E_B,
  judgeRun,
  RUNS,
  S_B,
  SHADOW,
  shadowArgs,
} from "./fixtures/graph-items-audit.ts";

const { run, writeRuns, writeSnapshot } = auditHarness({ repository: false });

test("check-shadow is unknown for each final entry of the window with no judge run read", async () => {
  const noRun = (id: string, item: string) => `UNKNOWN: no judge run of entry ${id} on ${item} `;
  const runA = RUNS[`${E_A}-round-1.json`];
  // A run whose name places it with no entry is counted apart: it is no entry's judge.
  const orphan = await run(
    shadowArgs(
      writeRuns({ "orphan-round-1.json": judgeRun("questions/c.md", 1, "x") }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphan.output).toContain(noRun(E_A, "questions/a.md"));
  expect(orphan.output).toContain(noRun(E_B, "questions/b.md"));
  expect(orphan.output).toContain("judge runs read: 0; failed before any model call: 0");
  expect(orphan.output).toContain("judge runs that name no entry: 1");
  expect(orphan.code).toBe(2);
  // A run that names no entry is still checked: a tool in it is a FAIL.
  const orphanTool = await run(
    shadowArgs(
      writeRuns({
        ...RUNS,
        "orphan-round-1.json": judgeRun("questions/c.md", 1, "x", { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(orphanTool.output).toContain("orphan-round-1.json: the judge called read");
  expect(orphanTool.code).toBe(1);

  const onlyA = await run(
    shadowArgs(writeRuns({ [`${E_A}-round-1.json`]: runA }), writeSnapshot()),
    { records: SHADOW }
  );
  expect(onlyA.output).toContain(noRun(E_B, "questions/b.md"));
  expect(onlyA.output).not.toContain(noRun(E_A, "questions/a.md"));
  expect(onlyA.code).toBe(2);

  // A run that failed before any model call gave no verdict, so it is not the judge of a final entry.
  const failed = { declared: null, failure: "the judge ran past 1200000 ms", models: [] };
  const early = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, failed),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(early.output).toContain(noRun(E_B, "questions/b.md"));
  expect(early.code).toBe(2);

  // Control: with a run for each entry, the judge that called a tool still fails.
  const tool = await run(
    shadowArgs(
      writeRuns({
        [`${E_A}-round-1.json`]: runA,
        [`${E_B}-round-1.json`]: judgeRun("questions/b.md", 1, S_B, { tools: ["read"] }),
      }),
      writeSnapshot()
    ),
    { records: SHADOW }
  );
  expect(tool.output).toContain("the judge called read");
  expect(tool.output).not.toContain("UNKNOWN: no judge run");
  expect(tool.code).toBe(1);
});
