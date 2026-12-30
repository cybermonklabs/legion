import { expect } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const checkout = new URL("../../../../", import.meta.url).pathname;

const earlierProbes = [
  ["native Dispatch input and predecessor attribution", "dispatch-source", 8],
  [
    "wake replays token, browser, empty day, agreeing sample, confirmation, and repair",
    "learn-dispatch",
    12,
  ],
  ["direct, same-source, reopening, and report-only corrections", "learning", 9],
  ["replacement, receipt readers, retry, and verifier outages", "learn-cli", 8],
  [
    "a cold judge opens mixed learning and decision rows and rejects corrupted receipts",
    "cold-process-ledger",
    1,
  ],
  ["repository-scoped instructions and legacy retirement", "judge-instructions", 2],
  ["issue and project document reverts, retry, and ambiguous asks", "document-learning", 8],
  [
    "outside-checkout routing, refusal, late publication, and stale re-add",
    "learning-file-review",
    8,
  ],
  [
    "review ownership, edit history, per-intent isolation, and source off",
    "learning-review-wake",
    8,
  ],
  ["an unreadable publication leaves unrelated learning available", "learning-read-isolation", 1],
  ["the reviewed line is the only physical file edit", "file-learning", 2],
  [
    "GitHub routing, architecture creation, branch reuse, review, and closure",
    "github-learning",
    15,
  ],
  [
    "cover receipts, a captured same-head review correction, and cross-project isolation",
    "cover-learning",
    7,
  ],
  [
    "deployment attribution, timing bounds, and actual verdict vocabulary",
    "deployment-learning",
    3,
  ],
  ["evidence retains the first answer and reports an empty window", "learning-evidence", 1],
  [
    "learned file and document guidance change saved verdicts through retirement",
    "learning-verdict",
    2,
  ],
] as const;

export const t7PriorRegressions = earlierProbes.map(([name, fixture, minimum]) => ({
  name: `Earlier learning regression: ${name}`,
  timeout: 190_000,
  async run() {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-regression-"));
    try {
      const report = join(directory, "result.xml");
      const env: NodeJS.ProcessEnv = {
        ...process.env,
        DISPATCH_URL: "http://127.0.0.1:1",
        TMPDIR: directory,
      };
      delete env.BUN_FEATURE_FLAG_NO_ORPHANS;
      const child = Bun.spawn(
        [
          process.execPath,
          "test",
          "--timeout=90000",
          "--reporter=junit",
          `--reporter-outfile=${report}`,
          `./scripts/owner-proxy/__tests__/${fixture}.test.ts`,
        ],
        {
          cwd: checkout,
          env,
          stdout: "pipe",
          stderr: "pipe",
          signal: AbortSignal.timeout(165_000),
        }
      );
      const [status, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(status, `${fixture}\n${stdout}${stderr}`).toBe(0);
      const xml = await readFile(report, "utf8");
      const rows = xml.match(/<testcase\b[^>]*(?:\/>|>[\s\S]*?<\/testcase>)/g) ?? [];
      expect(
        rows.filter((row) => !row.includes("<skipped")).length,
        fixture
      ).toBeGreaterThanOrEqual(minimum);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
}));
