import { expect, test } from "bun:test";
import { DispatchDocuments } from "../../owner-proxy/__tests__/fixtures/dispatch-documents.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import { recordSlug } from "../../owner-proxy/graph/record-doc.ts";
import {
  A1,
  auditHarness,
  DECIDE,
  DECIDE_ASK,
  DECIDE_CLOSE,
  E1,
  entry,
  RECORD,
  recordsOf,
  SHADOW,
  SHADOW_B,
  SINCE,
  shadowArgs,
  UNPARSED_BLOCK,
  UNTIL,
  WAKE_SESSION,
} from "./fixtures/graph-items-audit.ts";

const { run, repo, writeRuns, writeSnapshot, recordArgs } = auditHarness();

test("check-shadow passes when every snapshot path has a shadow verdict and nothing was written", async () => {
  // The log holds a comment of a wake's actor before the window, one after it, and its edit
  // of the kind's own record document inside it: none of them is the window's write.
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: SHADOW });
  expect(r.output).toContain("check-shadow: PASS");
  expect(r.output).toContain(
    "questions/a.md: listed 2026-12-10T00:05:00.000Z, verdict close at 2026-12-10T00:20:00.000Z"
  );
  expect(r.output).toContain("judge runs read: 3; failed before any model call: 0");
  // The log is read from the window's first event on, found by bisection, not from its start.
  const pages = r.calls.filter(
    (call) => call.startsWith("GET /api/v1/events/log?") && call.endsWith("limit=1000")
  );
  expect(pages).toEqual(["GET /api/v1/events/log?after=20&limit=1000"]);
  expect(r.output).toContain(`the wakes' Dispatch actors: session ${WAKE_SESSION}`);
  expect(r.code).toBe(0);
});

test("check-shadow fails naming a path with no verdict", async () => {
  const records = SHADOW.filter((e) => e !== SHADOW_B);
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { records });
  expect(r.output).toContain(
    `FAIL: questions/b.md has no shadow verdict by ${UNTIL} (listed 2026-12-10T00:05:00.000Z)`
  );
  expect(r.output).not.toContain("FAIL: questions/a.md");
  expect(r.code).toBe(1);
});

test("check-shadow with no entries is unknown, never pass", async () => {
  const records = new DispatchDocuments();
  records.put("REC", RECORD, "# Owner proxy record 2026-12-10\n\n## graph_items\n");
  const r = await run(shadowArgs(writeRuns({}), writeSnapshot()), { records });
  expect(r.output).toContain("check-shadow: UNKNOWN");
  expect(r.output).toContain(
    "UNKNOWN: no graph_items entry was read from the record documents of project REC from 2026-12-10 to 2026-12-11"
  );
  expect(r.output).toContain(`UNKNOWN: questions/a.md has no shadow verdict by ${UNTIL}`);
  expect(r.output).toContain(`UNKNOWN: questions/b.md has no shadow verdict by ${UNTIL}`);
  expect(r.code).toBe(2);
});

test("check-record fails naming a commit with no entry", async () => {
  const r = await run(recordArgs(), { records: [DECIDE_ASK] });
  expect(r.output).toContain(`FAIL: commit ${repo.kindCommit} (`);
  expect(r.output).toContain(`names entry ${E1}, which no entry holds`);
  expect(r.code).toBe(1);
});

test("check-record fails on a sha_after that is not the committed file's hash", async () => {
  const wrong = entry({ ...DECIDE_CLOSE, sha_after: "f".repeat(64) });
  const records = [...DECIDE.filter((e) => e !== DECIDE_CLOSE), wrong];
  const r = await run(recordArgs(), { records });
  expect(r.output).toContain(
    `wrote questions/a.md with sha256 ${sha256Hex(A1)}; entry ${E1} records sha_after ${"f".repeat(64)}`
  );
  expect(r.code).toBe(1);
});

test("a missing or other verdict is unknown, never a failure, while a block of the window cannot be read", async () => {
  const shadow = recordsOf(SHADOW.filter((e) => e !== SHADOW_B));
  shadow.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const s = await run(shadowArgs(writeRuns(), writeSnapshot()), { records: shadow });
  expect(s.output).toContain(`UNKNOWN: questions/b.md has no shadow verdict by ${UNTIL}`);
  expect(s.output).not.toContain("FAIL");
  expect(s.code).toBe(2);

  const decide = recordsOf(DECIDE);
  decide.insert("REC", recordSlug("2026-12-10"), "end", UNPARSED_BLOCK);
  const verdict = ["--path", "questions/a.md", "--verdict", "ask", "--since", SINCE];
  const e = await run(["expect", "--records-project", "REC", ...verdict], { records: decide });
  expect(e.output).toContain(`(entry ${E1}, ${DECIDE_CLOSE.at}) has verdict close, not ask`);
  expect(e.output).not.toContain("FAIL");
  expect(e.code).toBe(2);
});
