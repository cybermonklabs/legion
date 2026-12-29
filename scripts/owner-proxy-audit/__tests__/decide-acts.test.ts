import { expect, test } from "bun:test";
import { sha256Hex } from "../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import {
  ASK,
  ASK2,
  auditHarness,
  B0,
  DECIDE,
  DECIDE_ASK,
  DECIDE_CLOSE,
  E2,
  E3,
  entry,
  OWN_ASK,
  QUESTION,
  S2,
} from "./fixtures/graph-items-audit.ts";

const { run, decideArgs, recordArgs, allReads } = auditHarness();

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

test("check-decide fails on an ask made while another ask on the record was open", async () => {
  const earlier = {
    id: "019a0000-0000-7000-8000-00000000a5c1",
    question: `Renew the contract?\n\nOwner proxy graph item: questions/b.md`,
    waiting_on_person: "ada@example.org",
  };
  const r = await run(decideArgs(allReads()), { asks: [earlier, OWN_ASK], records: DECIDE });
  expect(r.output).toContain(
    `FAIL: ask entry ${E2} on questions/b.md: ask ${earlier.id} on the same record was open when it was made`
  );
  expect(r.calls).toContain(
    `GET /api/v1/asks/open?project=REC&as_of=${encodeURIComponent(DECIDE_ASK.at)}`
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

test("check-decide fails on a write act with no commit, and passes one that changed nothing", async () => {
  const lost = entry({
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    mode: "decide",
    session: S2,
    state: "final",
    verdict: "link",
    act: { type: "link", urls: ["https://dispatch.example/issues/ACME-7"] },
    sha_after: sha256Hex(`${B0}x`),
  });
  const same = entry({
    ...lost,
    id: "019a0000-0000-7000-8000-000000000e04",
    sha_after: sha256Hex(B0),
  });
  const r = await run(decideArgs(allReads()), { records: [...DECIDE, lost, same] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a link write and no commit names it`
  );
  expect(r.output.match(/^FAIL: /gm)).toHaveLength(1);
  expect(r.code).toBe(1);
});

test("check-record fails on a decide write of the day that no commit names", async () => {
  const lost = entry({
    ...DECIDE_CLOSE,
    id: E3,
    at: "2026-12-10T05:00:00.000Z",
    item: "questions/b.md",
    revision: sha256Hex(B0),
    sha_after: sha256Hex(`${B0}x`),
  });
  const r = await run(recordArgs(), { records: [...DECIDE, lost] });
  expect(r.output).toContain(
    `FAIL: entry ${E3} on questions/b.md (2026-12-10T05:00:00.000Z) records a close write and no commit names it`
  );
  expect(r.code).toBe(1);
});
