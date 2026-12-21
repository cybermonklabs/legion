import { expect, test } from "bun:test";
import {
  ASK,
  ASK2,
  auditHarness,
  DECIDE,
  DECIDE_ASK,
  E2,
  entry,
  QUESTION,
} from "./fixtures/graph-items-audit.ts";

const { run, decideArgs, allReads } = auditHarness();

test("check-decide fails on an ask with two marker lines", async () => {
  const twice = entry({
    ...DECIDE_ASK,
    act: { ...ASK, question: `${QUESTION}\nOwner proxy graph item: questions/b.md` },
  });
  const records = [...DECIDE.filter((e) => e !== DECIDE_ASK), twice];
  const r = await run(decideArgs(allReads()), { records });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: its question has 2 marker lines, not one`
  );
  expect(r.code).toBe(1);
});

test("check-decide is unknown when the asks open as of an ask entry lack its own ask", async () => {
  const r = await run(decideArgs(allReads()), { asks: [], records: DECIDE });
  const gap = r.output
    .split("\n")
    .find((line) => line.startsWith(`UNKNOWN: ask entry ${E2} on questions/b.md: `));
  expect(gap).toContain(`REC as of ${DECIDE_ASK.at}`);
  expect(gap).toContain(`its own ask ${ASK2}`);
  expect(r.code).toBe(2);
});
