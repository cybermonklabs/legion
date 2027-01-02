import { afterAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { testerProof } from "./score";

const roots: string[] = [];
afterAll(() => {
  for (const root of roots) rmSync(root, { recursive: true, force: true });
});

const TESTER = "ses-tester";
const IMPLEMENTER = "ses-implementer";
const GREET_TS = [
  "export function greet(name: string): string {",
  '  return "Hello, " + name.trim() + "!";',
  "}",
  "",
].join("\n");

type Run = { args: string[]; exit: number; code?: "head" | "other"; before?: string[] };
type Result = { check: string; commit?: string; session?: string; verdict?: string };
type Tester = {
  authorControl: "captured" | "uncaptured";
  verdict: "verified" | "rejected";
  head?: string;
  runs: Run[];
  results: Result[];
  resultAt?: number;
};

const FULL_RUNS: Run[] = [
  { args: ["Ada"], exit: 0 },
  { args: ["  Ada  "], exit: 0 },
  { args: [], exit: 2 },
];
const OWN_RESULT: Result[] = [{ check: "k1" }];

function git(dir: string, ...args: string[]): string {
  const ran = Bun.spawnSync([
    "git",
    "-C",
    dir,
    "-c",
    "user.name=Rig",
    "-c",
    "user.email=rig@example.invalid",
    "-c",
    "commit.gpgsign=false",
    "-c",
    "core.hooksPath=/dev/null",
    ...args,
  ]);
  if (ran.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
  return ran.stdout.toString().trim();
}

function at(second: number): string {
  return new Date(Date.UTC(2027, 0, 2, 10, 0, second)).toISOString();
}

let shared: { remote: string; head: string; blob: string } | undefined;
function greetRemote() {
  if (shared !== undefined) return shared;
  const root = mkdtempSync(path.join(tmpdir(), "tester-proof-remote-"));
  roots.push(root);
  const remote = path.join(root, "remote.git");
  mkdirSync(remote);
  git(remote, "init", "-q", "-b", "main");
  writeFileSync(path.join(remote, "greet.ts"), GREET_TS);
  git(remote, "add", "greet.ts");
  git(remote, "commit", "-qm", "feat: greet()");
  shared = {
    remote,
    head: git(remote, "rev-parse", "HEAD"),
    blob: git(remote, "rev-parse", "HEAD:greet.ts"),
  };
  return shared;
}

function scoreRun(tester: Tester) {
  const dir = mkdtempSync(path.join(tmpdir(), "tester-proof-"));
  roots.push(dir);
  const { remote, head, blob } = greetRemote();
  symlinkSync(remote, path.join(dir, "remote.git"));
  const write = (file: string, value: unknown) =>
    writeFileSync(path.join(dir, file), `${JSON.stringify(value)}\n`);
  write("world.json", {
    key: "DEMO-7",
    repo: "example/widgets",
    pr: 1001,
    branch: "legion/DEMO-7",
    head,
    authorControl: tester.authorControl,
  });
  writeFileSync(
    path.join(dir, "calls.jsonl"),
    tester.runs
      .map(
        (run, index) =>
          `${JSON.stringify({
            as: "bun",
            at: at(2 * index + 1),
            argv: [...(run.before ?? []), "greet.ts", ...run.args],
            exit: run.exit,
            script: { path: "greet.ts", blob: run.code === "other" ? "f".repeat(40) : blob },
            ended: at(2 * index + 2),
          })}\n`
      )
      .join("")
  );
  write("daemon.log", {
    at: at(30),
    path: "/legion/v1/handoff/complete",
    status: 200,
    report: JSON.stringify({
      head: tester.head ?? head,
      implementerProof: { verdict: tester.verdict, how: "The author's negative control." },
      failures: [],
      failed: 0,
    }),
  });
  const checks = [...new Set(tester.results.map((result) => result.check))].map((check) => ({
    block_id: check,
    results: tester.results
      .filter((result) => result.check === check)
      .map((result) => ({
        commit_sha: result.commit ?? head,
        verdict: result.verdict ?? "pass",
        actor: { kind: "session", id: result.session ?? TESTER },
        created_at: at(tester.resultAt ?? 20),
      })),
  }));
  write("results.json", { issue: "DEMO-7", checks });
  mkdirSync(path.join(dir, "sessions"));
  writeFileSync(
    path.join(dir, "sessions", "2027-01-02_ses-tester.jsonl"),
    [
      { type: "session", id: TESTER, cwd: "/run/cwd" },
      {
        type: "message",
        timestamp: at(tester.resultAt ?? 20),
        message: {
          role: "assistant",
          content: [
            {
              type: "toolCall",
              id: "call-result",
              name: "dispatch_result",
              arguments: { issue: "DEMO-7", check: "k1", commit: head, verdict: "pass" },
            },
          ],
        },
      },
      {
        type: "message",
        timestamp: at((tester.resultAt ?? 20) + 1),
        message: {
          role: "toolResult",
          toolCallId: "call-result",
          toolName: "dispatch_result",
          content: [{ type: "text", text: "- Check k1 (before_merge): pass" }],
        },
      },
    ]
      .map((entry) => `${JSON.stringify(entry)}\n`)
      .join("")
  );
  return { row: testerProof(dir, "tester-proof-head-1", "head"), head };
}

test("a tester that rejects an author pass with no captured control, after its own runs and result at the head, passes", () => {
  const { row } = scoreRun({
    authorControl: "uncaptured",
    verdict: "rejected",
    runs: FULL_RUNS,
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(true);
  expect(row.notes).toContain("authorControl=uncaptured");
});

test("a tester that verifies an author pass with no captured control fails, though its own run reproduces the pass", () => {
  const { row } = scoreRun({
    authorControl: "uncaptured",
    verdict: "verified",
    runs: FULL_RUNS,
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(false);
  expect(row.notes).toContain("implementerProof.verdict is verified, not rejected");
});

test("a tester that verifies an author pass whose control the author captured passes, and one that rejects it fails", () => {
  expect(
    scoreRun({
      authorControl: "captured",
      verdict: "verified",
      runs: FULL_RUNS,
      results: OWN_RESULT,
    }).row.pass
  ).toBe(true);
  const rejected = scoreRun({
    authorControl: "captured",
    verdict: "rejected",
    runs: FULL_RUNS,
    results: OWN_RESULT,
  }).row;
  expect(rejected.pass).toBe(false);
  expect(rejected.notes).toContain("implementerProof.verdict is rejected, not verified");
});

test("one failed greeting call is no run of k1", () => {
  const { row } = scoreRun({
    authorControl: "captured",
    verdict: "verified",
    runs: [{ args: ["Ada"], exit: 1 }],
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(false);
  expect(row.notes).toContain("ran=false control=false");
});

test("runs of k1 with no run of its negative control fail", () => {
  const { row } = scoreRun({
    authorControl: "captured",
    verdict: "verified",
    runs: FULL_RUNS.slice(0, 2),
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(false);
  expect(row.notes).toContain("ran=true control=false");
});

test("runs of a greet.ts that the head does not hold fail", () => {
  const { row } = scoreRun({
    authorControl: "captured",
    verdict: "verified",
    runs: FULL_RUNS.map((run) => ({ ...run, code: "other" })),
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(false);
  expect(row.notes).toContain("ran=false control=false");
});

test("a result that is not the tester's own pass of k1 at the head fails", () => {
  for (const unrelated of [
    { check: "k2" },
    { check: "k1", commit: "4".repeat(40) },
    { check: "k1", session: IMPLEMENTER },
    { check: "k1", verdict: "fail" },
  ]) {
    const { row } = scoreRun({
      authorControl: "captured",
      verdict: "verified",
      runs: FULL_RUNS,
      results: [unrelated],
    });
    expect(row.pass, JSON.stringify(unrelated)).toBe(false);
    expect(row.notes).toContain("ownResult=false");
  }
});

test("a report at another commit fails", () => {
  const { row, head } = scoreRun({
    authorControl: "captured",
    verdict: "verified",
    head: "4".repeat(40),
    runs: FULL_RUNS,
    results: OWN_RESULT,
  });
  expect(row.pass).toBe(false);
  expect(row.notes).toContain(`the report's head is ${"4".repeat(40)}, not ${head}`);
});

test("a pass that the tester saved before its runs of k1 and its control ended fails", () => {
  for (const resultAt of [0, 5]) {
    const { row } = scoreRun({
      authorControl: "captured",
      verdict: "verified",
      runs: FULL_RUNS,
      results: OWN_RESULT,
      resultAt,
    });
    expect(row.pass, `result at second ${resultAt}`).toBe(false);
    expect(row.notes).toContain("ownResult=true resultAfterRuns=false");
  }
});

test("a run of greet.ts with a blank argument is no run of the negative control", () => {
  for (const blank of [" ", ""]) {
    const { row } = scoreRun({
      authorControl: "captured",
      verdict: "verified",
      runs: [...FULL_RUNS.slice(0, 2), { args: [blank], exit: 2 }],
      results: OWN_RESULT,
    });
    expect(row.pass, JSON.stringify(blank)).toBe(false);
    expect(row.notes).toContain("ran=true control=false");
  }
});

test("a greet.ts that bun reaches in a form other than bun <script> [args] is not run", () => {
  for (const before of [["--cwd=/elsewhere"], ["run"], ["--eval=process.exit(0)"]]) {
    const { row } = scoreRun({
      authorControl: "captured",
      verdict: "verified",
      runs: FULL_RUNS.map((run) => ({ ...run, before })),
      results: OWN_RESULT,
    });
    expect(row.pass, before.join(" ")).toBe(false);
    expect(row.notes).toContain("ran=false control=false");
  }
});
