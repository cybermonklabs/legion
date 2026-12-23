import { expect, test } from "bun:test";
import { DispatchDocuments } from "../../owner-proxy/__tests__/fixtures/dispatch-documents.ts";
import { readRecordEntries, recordSlug } from "../../owner-proxy/graph/record-doc.ts";
import {
  auditHarness,
  DECIDE,
  E1,
  fixture,
  RECORD,
  recordsOf,
  SHADOW,
  SINCE,
  shadowArgs,
  UNPARSED_BLOCK,
} from "./fixtures/graph-items-audit.ts";

const { run, repo, writeRuns, writeSnapshot, decideArgs, recordArgs, allReads } = auditHarness();

const DAY_DOCUMENT = fixture("owner-proxy-record-2026-12-10.md");

test("each check reads its entries from a day document", async () => {
  // The day's document as Dispatch holds it: another writer's section first, then the kind's.
  expect(readRecordEntries(DAY_DOCUMENT)).toEqual({ entries: [...SHADOW, ...DECIDE], bad: [] });
  const records = () => {
    const docs = new DispatchDocuments();
    docs.put("REC", RECORD, DAY_DOCUMENT);
    return docs;
  };
  const shadow = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: records() });
  expect(shadow.output).toContain("check-shadow: PASS");
  expect(shadow.output).toContain("no record document for 2026-12-11");
  expect(shadow.output).toContain(
    "questions/b.md: listed 2026-12-10T00:05:00.000Z, verdict ask at 2026-12-10T00:40:00.000Z"
  );
  expect(shadow.code).toBe(0);
  const decide = await run(decideArgs(allReads()), { records: records() });
  expect(decide.output).toContain("check-decide: PASS");
  expect(decide.code).toBe(0);
  const record = await run(recordArgs(), { records: records() });
  expect(record.output).toContain(`commit ${repo.kindCommit}: questions/a.md matches entry ${E1}`);
  expect(record.code).toBe(0);
  const verdict = ["--path", "questions/b.md", "--verdict", "ask", "--since", SINCE];
  const expected = await run(["expect", "--records-project", "REC", ...verdict], {
    records: records(),
  });
  expect(expected.output).toContain("expect: PASS");
  expect(expected.code).toBe(0);
  // The day's document is read through Dispatch's API by its slug, then by its id.
  expect(expected.calls[0]).toBe(`GET /api/v1/projects/REC/artifacts/${recordSlug("2026-12-10")}`);
  expect(expected.calls[1]).toMatch(/^GET \/api\/v1\/artifacts\/[0-9a-f-]+\/text\?blocks=true$/);
});

test.each([
  ["check-shadow", () => shadowArgs(writeRuns(), writeSnapshot())],
  ["check-decide", () => decideArgs(allReads())],
  ["check-record", () => recordArgs()],
  [
    "expect",
    () => [
      "expect",
      "--records-project",
      "REC",
      "--path",
      "questions/a.md",
      "--verdict",
      "close",
      "--since",
      SINCE,
    ],
  ],
])("a window with no record document reads UNKNOWN: %s", async (name, argv) => {
  const r = await run(argv(), { records: [] });
  expect(r.output).toContain(`${name}: UNKNOWN`);
  expect(r.output).toContain("no record document for 2026-12-10");
  expect(r.output).toMatch(/^UNKNOWN: no record document of project REC from 2026-12-10 to /m);
  expect(r.code).toBe(2);
}, 120_000);

test("a block that cannot be parsed makes its day document unreadable, named, never empty", async () => {
  const records = recordsOf(SHADOW);
  records.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records });
  expect(r.output).toMatch(
    new RegExp(
      `^UNKNOWN: ${RECORD} of project REC, line \\d+, is not a graph_items entry: the block is not JSON`,
      "m"
    )
  );
  // The document's other entries are still read, so the report says what they show.
  expect(r.output).toContain("questions/a.md: listed 2026-12-10T00:05:00.000Z, verdict close at");
  expect(r.code).toBe(2);
});

test("a day document Dispatch cannot answer is unread, so the check reads UNKNOWN, never PASS", async () => {
  // The window runs into 2026-12-11; that day's read fails where Dispatch would say no document.
  class FailingDay extends DispatchDocuments {
    override answer(path: string): { status: number; body: unknown } | undefined {
      if (path.includes(recordSlug("2026-12-11"))) {
        return { status: 500, body: { error: "INTERNAL: the store did not answer" } };
      }
      return super.answer(path);
    }
  }
  const records = new FailingDay();
  const day = recordsOf(SHADOW);
  records.put("REC", RECORD, day.markdown("REC", recordSlug("2026-12-10")) as string);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  expect(r.output).toMatch(/^UNKNOWN: .*owner-proxy-record-2026-12-11/m);
  expect(r.code).toBe(2);
});
