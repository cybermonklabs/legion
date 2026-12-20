import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { DispatchDocuments } from "../../owner-proxy/__tests__/fixtures/dispatch-documents.ts";
import { sha256Hex } from "../../owner-proxy/graph/frontmatter.ts";
import { recordSlug } from "../../owner-proxy/graph/record-doc.ts";
import {
  A0,
  A1,
  auditHarness,
  B0,
  DECIDE,
  DECIDE_ASK,
  DECIDE_CLOSE,
  E1,
  entry,
  RECORD,
  RUNNER_SESSION,
  recordsOf,
  SHADOW,
  SHADOW_B,
  SINCE,
  shadowArgs,
  UNPARSED_BLOCK,
  UNTIL,
} from "./fixtures/graph-items-audit.ts";

const { run, repo, scratch, writeRuns, writeSnapshot, decideArgs, recordArgs, allReads } =
  auditHarness();

test("check-shadow passes when every snapshot path has a shadow verdict and nothing was written", async () => {
  // The log holds a comment of the runner's actor before the window, one after it, and its edit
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
  expect(r.output).toContain(`the runner's Dispatch actors: session ${RUNNER_SESSION}`);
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

test.each([
  ["commits", { commits: [] }, "no commit of acme/graph from"],
  ["Dispatch events", { events: [] }, "/api/v1/events/log holds no event from"],
])("check-shadow that read no %s is unknown, never pass", async (_, over, words) => {
  const r = await run(shadowArgs(writeRuns(), writeSnapshot()), { ...over, records: SHADOW });
  expect(r.output).toContain(`UNKNOWN: ${words}`);
  expect(r.code).toBe(2);
});

test("check-decide fails on an act outside the four", async () => {
  const records = recordsOf(DECIDE);
  const outside = { ...DECIDE_CLOSE, verdict: "delete", act: { type: "delete" } };
  records.insert(
    "REC",
    recordSlug("2026-12-10"),
    "end",
    `**graph_items** \`questions/a.md\` · delete (decide) · x\n\n\`\`\`json\n${JSON.stringify(outside, null, 2)}\n\`\`\``
  );
  const r = await run(decideArgs(allReads()), { records });
  expect(r.output).toMatch(
    new RegExp(
      `^FAIL: ${RECORD} of project REC, line \\d+: the act "delete" is not one of close, link, hand_on, ask$`,
      "m"
    )
  );
  expect(r.code).toBe(1);
});

test("check-record passes when each commit of the kind matches its entry", async () => {
  const r = await run(recordArgs(), { records: DECIDE });
  expect(r.output).toContain("check-record: PASS");
  expect(r.output).toContain(`commit ${repo.kindCommit}: questions/a.md matches entry ${E1}`);
  expect(r.output).toContain("commits read on 2026-12-10: 3");
  expect(r.code).toBe(0);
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

test("expect passes on the expected verdict, fails on another, and is unknown with none", async () => {
  const expectArgs = (verdict: string, since: string) => [
    "expect",
    "--records-project",
    "REC",
    "--path",
    "questions/a.md",
    "--verdict",
    verdict,
    "--since",
    since,
  ];
  expect((await run(expectArgs("close", SINCE), { records: DECIDE })).code).toBe(0);
  const other = await run(expectArgs("ask", SINCE), { records: DECIDE });
  expect(other.output).toContain(`has verdict close, not ask`);
  expect(other.code).toBe(1);
  expect((await run(expectArgs("close", DECIDE_CLOSE.at), { records: DECIDE })).code).toBe(2);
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

function openItem(path: string, text: string): Record<string, unknown> {
  return {
    path,
    kind: "question",
    status: "open",
    sha256: sha256Hex(text),
    title: path,
    opened: "2026-12-01",
    tracked_by: [],
  };
}

test("snapshot writes each open record once with its hash, read from the server it names", async () => {
  const out = join(scratch(), "snapshot.json");
  const server = "http://ctx.example-tailnet.ts.net";
  const r = await run(["snapshot", "--person", "Ada Lovelace", "--server", server, "--out", out], {
    open: {
      owner: [openItem("questions/a.md", A0)],
      waiting: [openItem("questions/a.md", A0), openItem("questions/b.md", B0)],
    },
  });
  expect(r.code).toBe(0);
  expect(JSON.parse(readFileSync(out, "utf8"))).toEqual({
    at: "2026-12-10T00:00:00.000Z",
    items: { "questions/a.md": sha256Hex(A0), "questions/b.md": sha256Hex(B0) },
  });
  expect(r.calls).toEqual([
    `CTX_SERVER=${server} ctx --json open --owner Ada Lovelace`,
    `CTX_SERVER=${server} ctx --json open --waiting-on Ada Lovelace`,
  ]);
});

test("snapshot with no open record is unknown and writes nothing", async () => {
  const out = join(scratch(), "snapshot.json");
  const r = await run(
    [
      "snapshot",
      "--person",
      "Ada Lovelace",
      "--server",
      "http://ctx.example-tailnet.ts.net",
      "--out",
      out,
    ],
    { open: { owner: [], waiting: [] } }
  );
  expect(r.output).toContain("snapshot: UNKNOWN");
  expect(r.code).toBe(2);
  expect(existsSync(out)).toBe(false);
});

test("with no arguments the tool prints its usage and exits 2, as a module and as a program", async () => {
  const r = await run([]);
  expect(r.output).toContain("usage: bun scripts/owner-proxy-audit/graph-items.ts <subcommand>");
  expect(r.code).toBe(2);
  const cli = Bun.spawnSync([process.execPath, join(import.meta.dir, "..", "graph-items.ts")]);
  expect(cli.stdout.toString()).toContain("usage: bun scripts/owner-proxy-audit/graph-items.ts");
  expect(cli.exitCode).toBe(2);
});

test("a subcommand given neither --repository nor --git-dir prints its usage and exits 2", async () => {
  const r = await run(["check-record", "--day", "2026-12-10", "--records-project", "REC"]);
  expect(r.output).toContain("check-record: give one of --repository and --git-dir");
  expect(r.code).toBe(2);
});

test("--state is no flag of a check that reads its entries from the day documents", async () => {
  const argv = ["--state", scratch(), "--records-project", "REC", "--git-dir", repo.dir];
  const r = await run(["check-record", "--day", "2026-12-10", ...argv]);
  expect(r.output).toContain("check-record: --state is not a flag of this subcommand");
  expect(r.code).toBe(2);
});
