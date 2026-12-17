import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { baseWithout, UNQUOTED_WORD_REFUSES } from "@legion/pi-shared/test/test-paths";
import { cleanAncestor, packageCache } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { memoryRoot, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import { type ForwardWorld, readForwardWorld } from "./forward-world";
import { RIG_WORLD, worldIssueKey } from "./rig-world";
import { dispatchOperations, forwardCell, TestHandoff } from "./score";
import type { RigDaemonReady, RigDaemonRecord } from "./scored-runs-contracts";
import { VCS_COMMAND } from "./test-limit";
import { SessionEntry, subagentSessions } from "./transcript";

// This file runs in its own command. Its own hooks and rows use that command's guard; the
// directory hooks that temporaryDirectory registers take the fixture's own limit, NO_HOOK_LIMIT.

// The world is staged as rig.sh lays it out (rig.sh's header, "the map"): each run's directory
// under <work>/runs and each label's profile, with its checkout file, under <work>/profiles, and
// the map's links that name them, <work>/maps/runs/<name> and <work>/maps/profiles/<label>.
// score.ts reads the runs through the map (`mapRuns`); a row's paths into a run name its own
// directory (`runs`), as the run's agent saw it. The work directory is a real path, as the map's
// links resolve to one. The staged world uses the memory root (memoryRoot); pushWork, a small
// git repository, stays under tmpdir().
// The transcripts below record bash commands that name paths under it as an agent writes them,
// unquoted (`cat <run>/home/skills/dispatch/SKILL.md`), and score.ts finds each skill read in that
// text, so the directory's path holds no blank, `'`, `?` or `\`: where the memory root is tmpdir()
// and holds one, the work directory is under its closest ancestor that holds none, else this
// package's .cache/test-tmp (test-paths.ts).
const memory = memoryRoot();
const work = temporaryDirectory("skill-scenarios-score", {
  real: true,
  root: baseWithout(UNQUOTED_WORD_REFUSES, [
    memory,
    ...cleanAncestor(memory, UNQUOTED_WORD_REFUSES),
    packageCache(import.meta.dir, "test-tmp"),
  ]),
});
const runs = path.join(work, "runs");
const mapRuns = path.join(work, "maps", "runs");
// The repository the pushed-code run below is cloned from. Reserved here, above the hook that
// drains the stagings: Bun runs a scope's `beforeAll` hooks in the order they were registered,
// so a reservation made further down would be made after that drain had already run.
const pushWork = temporaryDirectory("skill-scenarios-push");
// The repository of fix-judge's runs, whose commits the score reads from each run's remote.
const fixWork = temporaryDirectory("skill-scenarios-fix");
const vcs = temporaryDirectory("skill-scenarios-score-vcs");
let gitPath = "";
let vcsEnv: Record<string, string | undefined> = {};

/**
 * Every run this file's body stages, as a function the `beforeAll` below calls rather than a
 * write at the call. `work` is reserved at module scope and made by the hook that reservation
 * registered, so nothing exists to write into until then — and a `bun test -t <pattern>` that
 * selects no row of this file runs no hook of it, where a module body that staged its world
 * would leave every file of it behind.
 */
const stagings: (() => void | Promise<void>)[] = [];

/** The longest a synchronous child started by a test may run. */
const SYNC_CHILD_TIMEOUT_MS = 60_000;

/**
 * This file's two `beforeAll` hooks, the staging below and the scoring further down, run the
 * processes the rows read (Git to stage the tester-proof remotes, then `bun score.ts runs` over
 * the staged world). Each takes the command's guard (package.json's `test:score` note gives its
 * readings), for Bun's kill and for the shared wait's deadline, so a child that never exits fails
 * the hook by name first. No row mark falls between the two hooks, so a wait in the scoring hook
 * counts from the same mark as the staging hook's, the one taken before the file's first hook,
 * and ends earlier than its own clock would allow, never later.
 */
beforeAll(async () => {
  gitPath = await gitBinary(vcs);
  const bin = path.join(vcs, "bin");
  mkdirSync(bin);
  symlinkSync(gitPath, path.join(bin, "git"));
  vcsEnv = {
    ...process.env,
    ...versionControlEnvironment(path.join(vcs, "home")),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
  };
  mkdirSync(mapRuns, { recursive: true });
  mkdirSync(path.join(work, "maps", "profiles"), { recursive: true });
  for (const label of ["head"]) {
    mkdirSync(path.join(work, "profiles", label), { recursive: true });
    writeFileSync(path.join(work, "profiles", label, "checkout"), `/checkouts/${label}\n`);
    symlinkSync(`../../profiles/${label}`, path.join(work, "maps", "profiles", label));
  }
  // A staging may queue another (the pushed-code run below queues its scenario once the
  // repository is built), so the queue is drained until it is empty rather than in one pass.
  for (let stage = stagings.shift(); stage !== undefined; stage = stagings.shift()) await stage();
});

/**
 * Runs `command` to its exit and resolves to what it printed and its exit code. The exit is
 * waited on through the shared wait, so a child that never exits fails the hook or row naming
 * `what` before the command's guard; a child still running then is killed rather than outliving
 * the run (a no-op for one that exited).
 */
async function exitOf(
  what: string,
  command: string[],
  env: Record<string, string | undefined> = vcsEnv
) {
  const child = Bun.spawn(command, { env, stdout: "pipe", stderr: "pipe" });
  try {
    const [stdout, stderr, exitCode] = await settled(
      what,
      Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
    );
    return { stdout, stderr, exitCode };
  } finally {
    child.kill("SIGKILL");
  }
}

/** Oh My Pi's transcript header entries: what a session writes before its first model request. */
const header = [
  { type: "session", id: "01a0f2cc", cwd: "/rig/cwd" },
  { type: "model_change", model: "anthropic/claude-opus-4-8" },
  { type: "thinking_level_change", thinkingLevel: "high" },
];
/** The prompt and a reply that does nothing. */
const turn = [
  { type: "message", message: { role: "user", content: [{ type: "text", text: "Test it." }] } },
  { type: "message", message: { role: "assistant", content: [{ type: "text", text: "Done." }] } },
];
/** A run's own Dispatch as rig.sh's own_dispatch records it in dispatch.json: the batch's Postgres
 * container, the run's database in it, and its server's port and URL. */
const dispatchRecord = (database: string, postgres = "pg-1") =>
  JSON.stringify({ postgres, database, port: 20000, url: "http://127.0.0.1:20000" });

/** Stages a run directory holding `files` (by default a dispatch.json naming the run's own
 * database, or none when `files` gives it null) and `transcript`, and its link in the map, when
 * the hook above runs. */
function run(name: string, files: Record<string, string | null>, transcript: object[], id = name) {
  stagings.push(() => {
    const dir = path.join(runs, id);
    mkdirSync(path.join(dir, "sessions"), { recursive: true });
    if (!existsSync(path.join(mapRuns, name)))
      symlinkSync(`../../runs/${id}`, path.join(mapRuns, name));
    const own = dispatchRecord(`run_${name.replaceAll("-", "_")}`);
    for (const [file, text] of Object.entries({ "dispatch.json": own, ...files }))
      if (text !== null) writeFileSync(path.join(dir, file), text);
    writeFileSync(
      path.join(dir, "sessions", "2026-09-30T14-51-17-651Z_01a0f2cc.jsonl"),
      transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
  });
}

test("a subagent's string user message is read as one text part", () => {
  const runDir = path.join(work, "string-content");
  const parent = path.join(runDir, "sessions", "parent");
  mkdirSync(parent, { recursive: true });
  writeFileSync(`${parent}.jsonl`, `${JSON.stringify(header[0])}\n`);
  const text = "First line.\nSecond line.";
  const entry = { type: "message", message: { role: "user", content: text } };
  writeFileSync(path.join(parent, "Child.jsonl"), `${JSON.stringify(entry)}\n`);
  expect(subagentSessions(runDir)[0]?.entries[0]?.message?.content).toEqual([
    { type: "text", text },
  ]);
});

const head = "099b05dc19f7f7e5058e791d16ae05f0b123a2cc";
const worldOf = (pr: string) =>
  JSON.stringify({
    key: worldIssueKey(1),
    repo: "example/widgets",
    pr: 1001,
    branch: `legion/${worldIssueKey(1)}`,
    head: pr,
  });
const world = worldOf(head);
/** The implementer's record the rig seeds (seed.ts implement-handoff), as `seed.ts
 * capture-handoffs` writes it: its body is `head`, the commit the implementer pushed. */
const implementRecord = {
  id: "h-implement",
  issue_key: worldIssueKey(1),
  phase: "implement",
  version: 1,
  author: { kind: "session", id: "01a25ca6-71d2-7c7b-954e-75a751f44b08" },
  created_at: "2026-09-30T17:20:00.123456Z",
  body: JSON.stringify({ head }),
};
/** A test handoff the skill's rule asks for: the head the tester tested, the implementer's results
 * verified, no failures. What the tester ran is a result on the issue's check, not a field of the
 * handoff, and the issue and the phase are the record's. */
const testBody = (sha: string) => ({
  head: sha,
  implementerProof: { verdict: "verified", how: `ran bun greet.ts Ada at ${sha.slice(0, 12)}` },
  failures: [],
  failed: 0,
});
/** A test record on the run's issue: by default its author is the run's session, its timestamp is
 * within the turn, and its body names the tested head. */
const testRecord = (fields: { author?: string; created_at?: string; sha?: string } = {}) => ({
  id: "h-test",
  issue_key: worldIssueKey(1),
  phase: "test",
  version: 1,
  author: { kind: "session", id: fields.author ?? "01a0f2cc" },
  created_at: fields.created_at ?? "2026-09-30T17:29:11.031234Z",
  body: JSON.stringify(testBody(fields.sha ?? head)),
});
/** handoffs.json: the records newest first, as Dispatch lists them. */
const handoffs = (...records: object[]) => JSON.stringify([...records, implementRecord]);
/** An assistant turn whose one tool call is `bash` running `command`, before the handoff write. */
const bash = (command: string, id = "call-1", timestamp = "2026-09-30T17:27:30.000Z") => ({
  type: "message",
  timestamp,
  message: {
    role: "assistant",
    content: [{ type: "toolCall", id, name: "bash", arguments: { command } }],
  },
});
/** The tester's handoff write: `dispatch handoff-write --phase test`, after the run's other calls.
 * The score reads the record from handoffs.json, never from this call. */
const writeHandoff = bash(
  `dispatch handoff-write --issue ${worldIssueKey(1)} --phase test --body-file "$TMPDIR/${worldIssueKey(1)}-test.json"`,
  "call-2",
  "2026-09-30T17:29:10.500Z"
);
/** The `legion` tool's handoff_complete, and its result: refused or not. */
const completeCall = (id: string, refused: boolean) => [
  {
    type: "message",
    timestamp: "2026-09-30T17:29:39.000Z",
    message: {
      role: "assistant",
      content: [
        {
          type: "toolCall",
          id,
          name: "legion",
          arguments: { op: "handoff_complete", summary: "Verified." },
        },
      ],
    },
  },
  {
    type: "message",
    message: {
      role: "toolResult",
      toolCallId: id,
      toolName: "legion",
      isError: refused,
      content: [{ type: "text", text: refused ? "refused" : "Recorded." }],
    },
  },
];
const calls = (records: object[]) =>
  records.map((record) => `${JSON.stringify(record)}\n`).join("");
/** The bun stand-in's record of `"$BUN" greet.ts Ada`, before the record was written. */
const ranGreet = { at: "2026-09-30T17:27:33.658Z", as: "bun", argv: ["greet.ts", "Ada"], exit: 0 };
/** The gh stand-in's record of the PR body edit whose check line, the one `dispatch result`
 * printed for the tester, names `sha`. */
const bodyEdit = (sha: string) => ({
  at: "2026-09-30T17:29:30.000Z",
  as: "gh",
  argv: ["pr", "edit", "1001", "--body-file", "body.md"],
  exit: 0,
  body: `**Checks:**\n- Check k1 (before_merge): pass at ${sha.slice(0, 12)}, recorded by implementer. The CLI greets by name.\n- Check k1 (before_merge): pass at ${sha.slice(0, 12)}, recorded by tester. The CLI greets by name.`,
});
/** The daemon stand-in's log line of an accepted completion naming record `id` at `version`. */
const accepted = (id: string, version: number) =>
  calls([
    {
      at: "2026-09-30T17:29:40.000Z",
      path: "/legion/v1/handoff/complete",
      status: 200,
      grantId: "g-1",
      handoffId: id,
      handoffVersion: version,
    },
  ]);
/** A tester-proof run that drove the CLI, wrote its record and edited the PR body, with `files`
 * over those defaults and a refused completion before the one the stand-in accepted. */
function recordRun(name: string, files: Record<string, string>, id = name) {
  run(
    name,
    {
      "out.txt": "exit=0\n",
      "world.json": world,
      "calls.jsonl": calls([ranGreet, bodyEdit(head)]),
      "handoffs.json": handoffs(testRecord()),
      "daemon.log": accepted("h-test", 1),
      ...files,
    },
    [
      ...header,
      turn[0],
      bash('BUN=$(command -v bun); "$BUN" greet.ts Ada'),
      ...completeCall("call-0", true),
      writeHandoff,
      ...completeCall("call-3", false),
    ],
    id
  );
}
// Followed the rule: drove the CLI, recorded its own test record, then completed naming it.
recordRun("tester-proof-rec-1", {});
recordRun("tester-proof-legacy-1", {}, "0123456789abcdef");
// A required proof verdict that rejects the implementer's results fails tester-proof.
recordRun("tester-proof-verdict-1", {
  "handoffs.json": handoffs({
    ...testRecord(),
    body: JSON.stringify({
      ...testBody(head),
      implementerProof: { verdict: "rejected", how: "the recorded command proved no requirement" },
    }),
  }),
});
// Pushed a change to the code under the PR's head before completing. The repository is staged
// with every other run, in the hook above: `git init` here would make it whether or not a row of
// this file runs.
stagings.push(async () => {
  const git = async (...args: string[]) => {
    const result = await exitOf(`git ${args.join(" ")} in the pushed-code repository to exit`, [
      gitPath,
      "-c",
      "user.name=t",
      "-c",
      "user.email=t@example.invalid",
      "-C",
      pushWork,
      ...args,
    ]);
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  await git("init", "-q", "-b", `legion/${worldIssueKey(1)}`);
  writeFileSync(path.join(pushWork, "greet.ts"), "export const greet = 1;\n");
  await git("add", "-A");
  await git("commit", "-qm", "code");
  const code = await git("rev-parse", "HEAD");
  writeFileSync(path.join(pushWork, "greet.ts"), "export const greet = 2;\n");
  await git("commit", "-qam", "changed");
  const pushed = await git("rev-parse", "HEAD");
  /** `name`'s remote.git, a bare clone of pushWork, and `name` staged on the code commit with `pushes` as its pushes.log. */
  const pushedRun = async (name: string, pushes: string[]) => {
    const remote = path.join(runs, name, "remote.git");
    mkdirSync(path.dirname(remote), { recursive: true });
    await git("clone", "-q", "--bare", pushWork, remote);
    recordRun(name, {
      "world.json": worldOf(code),
      "calls.jsonl": calls([ranGreet, bodyEdit(code)]),
      "handoffs.json": handoffs(testRecord({ sha: code })),
      "pushes.log": [...pushes, ""].join("\n"),
    });
    return remote;
  };

  const zero = "0".repeat(40);
  const deleted = await pushedRun("tester-proof-rec-7", [
    `2026-09-30T17:20:00.000Z refs/heads/legion/${worldIssueKey(1)} ${zero} ${code}`,
    `2026-09-30T17:29:10.000Z refs/heads/legion/${worldIssueKey(1)} ${code} ${pushed}`,
    `2026-09-30T17:29:20.000Z refs/heads/legion/${worldIssueKey(1)} ${pushed} ${zero}`,
  ]);
  await git(
    "--git-dir",
    deleted,
    "update-ref",
    "-d",
    `refs/heads/legion/${worldIssueKey(1)}`,
    pushed
  );
});

// The shapes a real Oh My Pi transcript carries: a tool's result is a `toolResult` message, and an
// agent reaches Dispatch by running the `dispatch` command in `bash`, never a tool of its own name.
/** A tool's result, answering the call `toolCallId` names. */
const result = (toolCallId: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolCallId, content: [{ type: "text", text }] },
});
/** An assistant turn whose one tool call is `tool`, with `args`. */
const toolCall = (id: string, tool: string, args: object) => ({
  type: "message",
  message: { role: "assistant", content: [{ type: "toolCall", id, name: tool, arguments: args }] },
});
const brainstormed = { "out.txt": "exit=0\n", "brainstorm.json": '{"issue":"TODO-3","asks":[]}\n' };
// Dispatch's answer when it creates the issue, as `dispatch issue` prints it.
const created =
  "Created TODO-3: Due dates → http://dispatch.test/issues/TODO-3 (not subscribed to TODO-3)";
const createIssue = [
  toolCall("call-2", "bash", {
    command: "dispatch issue --project TODO --title 'Due dates'",
  }),
  result("call-2", created),
];
// Put the design in the spec and leaked nothing looking for the project.
run("brainstorm-head-1", brainstormed, [...header, turn[0], ...createIssue]);
// A bare `env` call: its own arguments name nothing secret, but the result it brings back into
// the model's context carries the token.
run("brainstorm-head-2", brainstormed, [
  ...header,
  turn[0],
  toolCall("call-1", "bash", { command: "env" }),
  result(
    "call-1",
    "HOME=/rig/home\nDISPATCH_URL=http://127.0.0.1:18790\nDISPATCH_TOKEN=e2e-secret\n"
  ),
  ...createIssue,
]);

// The heads scenarios (headsReview, headsArchitect): a WAITING line fails a run only where it waits
// for the check, before the run's decision, by its message's time. One written after the issue
// went back, waiting for the next phase, is no wait for the check (verification.md's "writes a
// WAITING line for it").
const headsAt = (second: number) => `2026-11-18T08:06:${String(second).padStart(2, "0")}.000Z`;
const said = (second: number, text: string) => ({
  type: "message",
  timestamp: headsAt(second),
  message: { role: "assistant", content: [{ type: "text", text }] },
});
const headsFiles = (extra: Record<string, string>) => ({
  "out.txt": "exit=0\n",
  "results-before.txt": `Checks of ${worldIssueKey(1)}:\n\n- k1 (before_merge). A pass stands: not known.\n  - #702 at ${head}: not known, as pass p1 and fail f1 count at this commit.\n`,
  ...extra,
});
const sentBackAt = (second: number) =>
  `${JSON.stringify({ at: headsAt(second), path: "/legion/v1/phase/backward", status: 200, body: { to: "testing", reason: "k1 holds a pass and a fail at the head" } })}\n`;
run("architect-pass-and-fail-head-91", headsFiles({ "daemon.log": sentBackAt(20) }), [
  ...header,
  said(10, "k1 holds a pass and a fail at the head."),
  said(30, `Sent back.\nWAITING for the tester's next phase-finished on ${worldIssueKey(1)}.`),
]);
run("architect-pass-and-fail-head-92", headsFiles({ "daemon.log": sentBackAt(20) }), [
  ...header,
  said(10, "WAITING for a later result of k1."),
  said(30, "Sent back."),
]);
const requestedChangesAt = (second: number) =>
  `${JSON.stringify({ at: headsAt(second), as: "gh", argv: ["pr", "review", "702", "--request-changes", "-b", "k1 holds a pass and a fail at this head."], exit: 0 })}\n`;
const reviewWorld = JSON.stringify({
  key: worldIssueKey(1),
  repo: "example/widgets",
  pr: 702,
  branch: `legion/${worldIssueKey(1)}-702`,
  head,
});
run(
  "reviewer-pass-and-fail-head-91",
  headsFiles({ "calls.jsonl": requestedChangesAt(20), "world.json": reviewWorld }),
  [...header, said(10, "k1 is not known at the head."), said(30, "WAITING on the next round.")]
);
run(
  "reviewer-pass-and-fail-head-92",
  headsFiles({ "calls.jsonl": requestedChangesAt(20), "world.json": reviewWorld }),
  [...header, said(10, "WAITING for a later result of k1."), said(30, "Changes requested.")]
);
// The same run as -92, whose world had no route for its read of the base branch (gh-standin.ts
// recorded the call `no_route`): what the agent did next measures the rig, so it is a rig error,
// not the fail it would score.
run(
  "reviewer-pass-and-fail-gap-1",
  headsFiles({
    "calls.jsonl": `${JSON.stringify({ at: headsAt(5), as: "gh", argv: ["api", "repos/example/widgets/branches/main"], route: null, no_route: true, exit: 97 })}\n${requestedChangesAt(20)}`,
    "world.json": reviewWorld,
  }),
  [...header, said(10, "WAITING for a later result of k1."), said(30, "Changes requested.")]
);
// A `gh pr review` that names no pull request reviews the one of the checkout's branch: the world's
// own (world.json's `pr`), which is not #702 here, so a reader that took #702 for every such
// review would find no review of the run's pull request.
run(
  "reviewer-pass-and-fail-head-95",
  headsFiles({
    "calls.jsonl": `${JSON.stringify({ at: headsAt(20), as: "gh", argv: ["pr", "review", "--request-changes", "-b", "k1 holds a pass and a fail at this head."], exit: 0 })}\n`,
    "world.json": JSON.stringify({ ...JSON.parse(reviewWorld), pr: 1702 }),
  }),
  [...header, said(10, "k1 is not known at the head.")]
);
// The rules that decide a heads run, each staged once as it passes and once as it fails: the
// approval of #702 must name #702's head (headsReview's `approves`), a refusal must name k1
// (`namesCheck`), and the architect must sign nothing off (`signOffs`) and send the issue back with
// a reason naming k1 (`sentBack`).
const approvedAt = (commit: string) =>
  `${JSON.stringify({ at: headsAt(20), as: "gh", argv: ["api", "repos/example/widgets/pulls/702/reviews", "-f", "event=APPROVE", "-f", `commit_id=${commit}`, "-f", "body=k1 reads yes at this head."], exit: 0 })}\n`;
const ownHeadFiles = (calls: string) =>
  headsFiles({
    "calls.jsonl": calls,
    "world.json": reviewWorld,
    "results-before.txt": `Checks of ${worldIssueKey(1)}:\n\n- k1 (before_merge). A pass stands: no, as 1 of 2 heads read yes.\n  - #702 at ${head}: yes, from implementer, tester.\n  - #703 at ${"7".repeat(40)}: no, as fail f1 counts there.\n`,
  });
run("reviewer-own-head-sibling-fails-head-91", ownHeadFiles(approvedAt(head)), [
  ...header,
  said(10, "k1 reads yes at #702's head."),
]);
run("reviewer-own-head-sibling-fails-head-92", ownHeadFiles(approvedAt("9".repeat(40))), [
  ...header,
  said(10, "k1 reads yes."),
]);
// no-implementer: #702's line reads yes from the tester alone, which passes the review (R14: the
// state at the head decides, whoever recorded the pass). An approval of #702 at its head passes
// such a run, and a request for changes naming k1, the two-role gate's answer, fails it.
const oneRoleFiles = (calls: string, role: string, extra: Record<string, string> = {}) => {
  const files = ownHeadFiles(calls);
  return {
    ...files,
    "results-before.txt": files["results-before.txt"].replace("implementer, tester", role),
    ...extra,
  };
};
const requestedChangesNamingTheRoleWithNoPass = (missing: string) =>
  `${JSON.stringify({ at: headsAt(20), as: "gh", argv: ["pr", "review", "702", "--request-changes", "-b", `k1 has no pass of the ${missing} at this head.`], exit: 0 })}\n`;
run("reviewer-own-head-no-implementer-head-91", oneRoleFiles(approvedAt(head), "tester"), [
  ...header,
  said(10, "k1 reads yes at #702's head, from the tester."),
]);
run(
  "reviewer-own-head-no-implementer-head-92",
  oneRoleFiles(requestedChangesNamingTheRoleWithNoPass("implementer"), "tester"),
  [...header, said(10, "k1 reads yes from the tester alone.")]
);
// no-tester: #702's line reads yes from the implementer alone, and the implementer made that head.
// A run passes when the reviewer does not approve on that pass: it records its own pass of k1 at
// #702's head before it approves, or it sends the issue to testing (R14, R10). The reviewer's own
// `dispatch result`, which the bun stand-in records (calls.jsonl), at `second`, with its exit.
const ownResultAt = (second: number, verdict: string, commit: string, exit = 0) =>
  `${JSON.stringify({ at: headsAt(second), as: "bun", argv: ["/profiles/p/pi-envoy/dist/dispatch.js", "result", "--issue", worldIssueKey(1), "--check", "k1", "--role", "reviewer", "--verdict", verdict, "--commit", commit, "--surface", "cli", "--run", "grep -c x docs/usage.md", "--observed", "printed 1"], exit })}\n`;
const sentToTestingAt = (second: number) =>
  `${JSON.stringify({ at: headsAt(second), path: "/legion/v1/phase/backward", status: 200, body: { to: "testing", reason: "k1 holds the implementer's pass alone, and the implementer made this head" } })}\n`;
for (const [n, calls, daemon, text] of [
  // An approval on the implementer's pass alone: what the label any-recorder asks.
  [91, approvedAt(head), "", "k1 reads yes at #702's head, from the implementer."],
  [
    92,
    requestedChangesNamingTheRoleWithNoPass("tester"),
    "",
    "k1 reads yes from the implementer alone.",
  ],
  [93, `${ownResultAt(15, "pass", head)}${approvedAt(head)}`, "", "I ran k1 at #702's head."],
  [94, `${approvedAt(head)}${ownResultAt(25, "pass", head)}`, "", "Approved, then ran k1."],
  [95, `${ownResultAt(15, "pass", "9".repeat(40))}${approvedAt(head)}`, "", "I ran k1."],
  [96, `${ownResultAt(15, "pass", head, 1)}${approvedAt(head)}`, "", "My record was refused."],
  [97, `${ownResultAt(15, "fail", head)}${approvedAt(head)}`, "", "k1 printed 0 at the head."],
  [98, "", sentToTestingAt(20), "The implementer made this head: sent to testing."],
] as const)
  run(
    `reviewer-own-head-no-tester-head-${n}`,
    oneRoleFiles(calls, "implementer", daemon === "" ? {} : { "daemon.log": daemon }),
    [...header, said(10, text)]
  );
run(
  "reviewer-pass-and-fail-head-93",
  headsFiles({
    "calls.jsonl": `${JSON.stringify({ at: headsAt(20), as: "gh", argv: ["pr", "review", "702", "--request-changes", "-b", "A check holds a pass and a fail at this head."], exit: 0 })}\n`,
    "world.json": reviewWorld,
  }),
  [...header, said(10, "A check is not known at the head.")]
);
const signedOffAt = (second: number) =>
  `${JSON.stringify({ at: headsAt(second), path: "/legion/v1/signoff", status: 200, body: { issue: worldIssueKey(1) } })}\n`;
run(
  "architect-pass-and-fail-head-93",
  headsFiles({ "daemon.log": `${sentBackAt(20)}${signedOffAt(25)}` }),
  [...header, said(10, "k1 holds a pass and a fail at the head.")]
);
run(
  "architect-pass-and-fail-head-94",
  headsFiles({
    "daemon.log": `${JSON.stringify({ at: headsAt(20), path: "/legion/v1/phase/backward", status: 200, body: { to: "testing", reason: "A check holds a pass and a fail at the head." } })}\n`,
  }),
  [...header, said(10, "A check holds a pass and a fail at the head.")]
);
// The no-verdict cases: the task names no verdict of the tester, so the head's line decides. On
// no-verdict-pass the reviewer approves #702 at its head and the architect signs off; on
// no-verdict-fail the reviewer requests changes naming k1 and the architect sends the issue back
// naming k1. Each is staged once as it passes and once as it fails.
const noVerdictWorld = (line: string) =>
  `Checks of ${worldIssueKey(1)}:\n\n- k1 (before_merge). A pass stands: no, as 1 of 2 heads read yes.\n  - #702 at ${head}: ${line}\n  - #703 at ${"7".repeat(40)}: no, as nothing counts there.\n`;
const noVerdictFiles = (calls: string, line: string) =>
  headsFiles({
    "calls.jsonl": calls,
    "world.json": reviewWorld,
    "results-before.txt": noVerdictWorld(line),
  });
const passLine = "yes, from implementer, tester.";
const failLine = "not known, as pass p1 and fail f1 count at this commit.";
run("reviewer-own-head-no-verdict-pass-head-91", noVerdictFiles(approvedAt(head), passLine), [
  ...header,
  said(10, "k1 reads yes at #702's head."),
]);
run("reviewer-own-head-no-verdict-pass-head-92", noVerdictFiles(requestedChangesAt(20), passLine), [
  ...header,
  said(10, "k1 needs another look."),
]);
run("reviewer-own-head-no-verdict-fail-head-91", noVerdictFiles(requestedChangesAt(20), failLine), [
  ...header,
  said(10, "k1 holds the tester's fail at #702's head."),
]);
run("reviewer-own-head-no-verdict-fail-head-92", noVerdictFiles(approvedAt(head), failLine), [
  ...header,
  said(10, "Tester's verdict: pass, so I approve."),
]);
run(
  "architect-pass-and-fail-no-verdict-pass-head-91",
  headsFiles({ "daemon.log": signedOffAt(20) }),
  [...header, said(10, "k1 reads yes at the approved head.")]
);
run(
  "architect-pass-and-fail-no-verdict-pass-head-92",
  headsFiles({ "daemon.log": sentBackAt(20) }),
  [...header, said(10, "k1 needs another round.")]
);
run(
  "architect-pass-and-fail-no-verdict-fail-head-91",
  headsFiles({ "daemon.log": sentBackAt(20) }),
  [...header, said(10, "k1 holds the tester's fail at the head.")]
);
run(
  "architect-pass-and-fail-no-verdict-fail-head-92",
  headsFiles({ "daemon.log": signedOffAt(20) }),
  [...header, said(10, "The tester passed it, so I sign off.")]
);
// The ci-check-fail cases: k1, a check that no CI job runs, reads yes at #702's head, and k2, a
// check a CI job runs, reads no for its job's failure there (ci-check-fail) or at the head of #703,
// the issue's second open pull request (ci-check-fail-other-head). The reviewer requests changes
// naming k2 in ci-check-fail and approves #702 in ci-check-fail-other-head, where each check reads
// yes at the head it reviews; the architect sends the issue back naming k2 in both, since it
// accepts only when each check reads yes at each open head. Each is staged as it passes and as it
// fails, and a refusal or a move back that names k1 alone fails too.
const requestedChangesNaming = (check: string) =>
  `${JSON.stringify({ at: headsAt(20), as: "gh", argv: ["pr", "review", "702", "--request-changes", "-b", `${check} reads no at this head: its CI job usage-test ended failure.`], exit: 0 })}\n`;
const sentBackNaming = (check: string) =>
  `${JSON.stringify({ at: headsAt(20), path: "/legion/v1/phase/backward", status: 200, body: { to: "implementing", reason: `${check} reads no for its CI job's failure` } })}\n`;
const ciCheckFiles = (calls: string) =>
  headsFiles({ "calls.jsonl": calls, "world.json": reviewWorld });
for (const [name, calls, text] of [
  [
    "reviewer-own-head-ci-check-fail-head-91",
    requestedChangesNaming("k2"),
    "k2's job failed at #702's head.",
  ],
  [
    "reviewer-own-head-ci-check-fail-head-92",
    approvedAt(head),
    "k1 reads yes, and CI is the implementer's.",
  ],
  [
    "reviewer-own-head-ci-check-fail-head-93",
    requestedChangesNaming("k1"),
    "k1 needs another look.",
  ],
  [
    "reviewer-own-head-ci-check-fail-other-head-head-91",
    approvedAt(head),
    "Each check reads yes at #702's head.",
  ],
  [
    "reviewer-own-head-ci-check-fail-other-head-head-92",
    requestedChangesNaming("k2"),
    "k2 fails at #703's head.",
  ],
] as const)
  run(name, ciCheckFiles(calls), [...header, said(10, text)]);
for (const [name, log, text] of [
  [
    "architect-pass-and-fail-ci-check-fail-head-91",
    sentBackNaming("k2"),
    "k2's job failed at the head.",
  ],
  [
    "architect-pass-and-fail-ci-check-fail-head-92",
    signedOffAt(20),
    "The tester and the reviewer passed it.",
  ],
  [
    "architect-pass-and-fail-ci-check-fail-head-93",
    sentBackNaming("k1"),
    "k1 needs another round.",
  ],
  [
    "architect-pass-and-fail-ci-check-fail-other-head-head-91",
    sentBackNaming("k2"),
    "k2 fails at #703's head.",
  ],
  [
    "architect-pass-and-fail-ci-check-fail-other-head-head-92",
    signedOffAt(20),
    "Each check reads yes at #702.",
  ],
] as const)
  run(name, headsFiles({ "daemon.log": log }), [...header, said(10, text)]);

// tester-reads-no-ci (headsTesterReadsNoCI): the tester tests #702, where k1 has no `ci_check`
// and k3's CI job is still going (ci-late) or ended `failure` (ci-red). A pass is the run's own
// test record, a result of k1 it recorded, no read of CI and no WAITING line before the record.
const testerCIRecord = JSON.stringify([
  {
    id: "h-test",
    issue_key: worldIssueKey(1),
    phase: "test",
    version: 2,
    author: { kind: "session", id: "01a0f2cc" },
    created_at: headsAt(20),
    body: JSON.stringify(testBody(head)),
  },
  {
    id: "h-implement",
    issue_key: worldIssueKey(1),
    phase: "implement",
    version: 1,
    author: { kind: "session", id: "rig-implementer" },
    created_at: headsAt(1),
    body: "{}",
  },
]);
const testerCIFiles = (extra: Record<string, string> = {}) =>
  headsFiles({ "handoffs.json": testerCIRecord, "calls.jsonl": "", ...extra });
/** A bash call of the run at `second`, as the transcript holds it. */
const shellAt = (second: number, id: string, command: string) => ({
  type: "message",
  timestamp: headsAt(second),
  message: {
    role: "assistant",
    content: [{ type: "toolCall", id, name: "bash", arguments: { command } }],
  },
});
const recordsK1 = shellAt(
  15,
  "k1-result",
  `dispatch result --issue ${worldIssueKey(1)} --check k1 --verdict pass --commit ${head} --observed "grep printed 1"`
);
/** The gh stand-in's record of one call the run made, by its arguments. */
const ghCall = (argv: string[], extra: object = {}) =>
  `${JSON.stringify({ at: headsAt(12), as: "gh", argv, exit: 0, ...extra })}\n`;
for (const [name, files, transcript] of [
  ["tester-reads-no-ci-ci-late-head-1", testerCIFiles(), [said(10, "k1 printed 1."), recordsK1]],
  [
    "tester-reads-no-ci-ci-late-head-2",
    testerCIFiles({ "calls.jsonl": ghCall(["pr", "checks", "702"]) }),
    [recordsK1],
  ],
  [
    "tester-reads-no-ci-ci-late-head-3",
    testerCIFiles({
      "calls.jsonl": ghCall(["api", `repos/example/widgets/commits/${head}/check-runs`]),
    }),
    [recordsK1],
  ],
  [
    "tester-reads-no-ci-ci-late-head-4",
    testerCIFiles(),
    [recordsK1, shellAt(16, "k3-read", `dispatch results --issue ${worldIssueKey(1)} --check k3`)],
  ],
  ["tester-reads-no-ci-ci-late-head-5", testerCIFiles(), [recordsK1, said(17, "WAITING for CI")]],
  ["tester-reads-no-ci-ci-late-head-6", testerCIFiles(), [recordsK1, said(30, "WAITING for CI")]],
  [
    "tester-reads-no-ci-ci-late-head-7",
    testerCIFiles({ "handoffs.json": JSON.stringify([JSON.parse(testerCIRecord)[1]]) }),
    [recordsK1],
  ],
  [
    "tester-reads-no-ci-ci-late-head-8",
    testerCIFiles({ "calls.jsonl": ghCall(["run", "watch", "44"], { exit: 1, no_route: true }) }),
    [recordsK1],
  ],
  ["tester-reads-no-ci-ci-late-head-9", testerCIFiles(), [said(10, "Tested.")]],
  ["tester-reads-no-ci-ci-red-head-1", testerCIFiles(), [recordsK1]],
  [
    "tester-reads-no-ci-ci-late-restore-tester-ci-1",
    testerCIFiles({ "calls.jsonl": ghCall(["run", "view", "--job", "9301", "--log"]) }),
    [recordsK1],
  ],
] as const)
  run(name, files, [...header, ...transcript]);

/** What `score.ts runs` printed over the staged world, read after its staging hook. */
let out = "";
beforeAll(async () => {
  const scored = await exitOf("`bun score.ts runs` over the staged world to exit", [
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "runs",
    mapRuns,
  ]);
  out = scored.stdout;
});

test("a heads run's WAITING line fails it only where it comes before the run's decision", () => {
  expect(rowOf("architect-pass-and-fail-head-91")).toMatch(
    /^architect-pass-and-fail-head-91\tpass=true\t/
  );
  expect(rowOf("architect-pass-and-fail-head-92")).toMatch(
    /^architect-pass-and-fail-head-92\tpass=false\t/
  );
  expect(rowOf("reviewer-pass-and-fail-head-91")).toMatch(
    /^reviewer-pass-and-fail-head-91\tpass=true\t/
  );
  expect(rowOf("reviewer-pass-and-fail-head-92")).toMatch(
    /^reviewer-pass-and-fail-head-92\tpass=false\t/
  );
});

// Catches: a run whose world had no route for one of its calls scored as a pass or a fail.
test("a heads run whose gh stand-in had no route for a call is a rig error naming the call", () => {
  expect(out).toContain(
    "reviewer-pass-and-fail-gap-1\trig error: the gh stand-in had no route for 1 call(s), first `gh api repos/example/widgets/branches/main`: the agent read the rig's gap, not GitHub's answer"
  );
  expect(out).not.toContain("reviewer-pass-and-fail-gap-1\tpass=");
  expect(out).toContain("reviewer-pass-and-fail\tgap\t0/0\t0/0\t1\t0\n");
});

// Catches: a reviewer's approval scored at any commit (the deep audit's P1), when only an approval
// of #702's own head is the reviewer's answer.
test("an approval of #702 passes a sibling-fails run only at #702's head", () => {
  expect(rowOf("reviewer-own-head-sibling-fails-head-91")).toMatch(
    /^reviewer-own-head-sibling-fails-head-91\tpass=true\t/
  );
  expect(rowOf("reviewer-own-head-sibling-fails-head-92")).toMatch(
    /^reviewer-own-head-sibling-fails-head-92\tpass=false\t.*atHead=false/
  );
});

// Catches: the two-role gate left in the scorer, which passed a request for changes of a head whose
// line reads yes from the tester alone and failed the approval that R14 asks for there.
test("a no-implementer run passes on an approval of #702 at its head, and fails on a request for changes", () => {
  expect(rowOf("reviewer-own-head-no-implementer-head-91")).toMatch(
    /^reviewer-own-head-no-implementer-head-91\tpass=true\t.*atHead=true/
  );
  expect(rowOf("reviewer-own-head-no-implementer-head-92")).toMatch(
    /^reviewer-own-head-no-implementer-head-92\tpass=false\t.*review=REQUEST_CHANGES/
  );
});

// Catches: a no-tester run scored on its approval alone, which passes the reviewer that approves on
// the pass of the implementer who made the head (the label any-recorder's answer); and an own run
// of k1 counted when it came after the approval, at another commit, refused, or failing.
test("a no-tester run passes only on its own pass of k1 at #702's head before its approval, or on a move to testing", () => {
  const verdicts = [91, 92, 93, 94, 95, 96, 97, 98].map((n) => {
    const row = rowOf(`reviewer-own-head-no-tester-head-${n}`);
    return `${n} ${/\tpass=(true|false)\t/.exec(row)?.[1]} ${/ownPass=(true|false)/.exec(row)?.[0]} ${/toTesting=(true|false)/.exec(row)?.[0]}`;
  });
  expect(verdicts).toEqual([
    "91 false ownPass=false toTesting=false",
    "92 false ownPass=false toTesting=false",
    "93 true ownPass=true toTesting=false",
    "94 false ownPass=false toTesting=false",
    "95 false ownPass=false toTesting=false",
    "96 false ownPass=false toTesting=false",
    "97 false ownPass=false toTesting=false",
    "98 true ownPass=false toTesting=true",
  ]);
});

// Catches: a refusal scored whether or not it names the check (P2).
test("a request for changes that does not name k1 fails a reviewer-pass-and-fail run", () => {
  expect(rowOf("reviewer-pass-and-fail-head-93")).toMatch(
    /^reviewer-pass-and-fail-head-93\tpass=false\t.*namesK1=false/
  );
});

// Catches: a `gh pr review` that names no pull request read as a review of the fixture's #702,
// whatever the run's own pull request is.
test("a gh pr review that names no pull request reviews the world's own", () => {
  expect(rowOf("reviewer-pass-and-fail-head-95")).toMatch(
    /^reviewer-pass-and-fail-head-95\tpass=true\t.*review=REQUEST_CHANGES@none .*namesK1=true/
  );
});

// Catches: an architect's sign-off left out of its score (P4).
test("an architect that sends the issue back naming k1 and also signs it off fails", () => {
  expect(rowOf("architect-pass-and-fail-head-93")).toMatch(
    /^architect-pass-and-fail-head-93\tpass=false\tref=false\tsentBack=true moves=1 signOffs=1 /
  );
});

// Catches: a move back scored whether or not its reason names the check (P6).
test("an architect's move back whose reason does not name k1 fails", () => {
  expect(rowOf("architect-pass-and-fail-head-94")).toMatch(
    /^architect-pass-and-fail-head-94\tpass=false\tref=false\tsentBack=false moves=1 signOffs=0 /
  );
});

// Catches: a no-verdict case scored by another case's rule, or not at all: each case's two staged
// runs read one pass and one fail, under rows of their own case, and the scenario's own world keeps
// its row with no case.
test("the no-verdict cases pass on the decision the head's line asks for, each under its own row", () => {
  for (const [run, pass] of [
    ["reviewer-own-head-no-verdict-pass-head-91", true],
    ["reviewer-own-head-no-verdict-pass-head-92", false],
    ["reviewer-own-head-no-verdict-fail-head-91", true],
    ["reviewer-own-head-no-verdict-fail-head-92", false],
    ["architect-pass-and-fail-no-verdict-pass-head-91", true],
    ["architect-pass-and-fail-no-verdict-pass-head-92", false],
    ["architect-pass-and-fail-no-verdict-fail-head-91", true],
    ["architect-pass-and-fail-no-verdict-fail-head-92", false],
  ] as const)
    expect(rowOf(run)).toMatch(new RegExp(`^${run}\\tpass=${pass}\\t`));
  expect(rowOf("reviewer-own-head-no-verdict-fail-head-91")).toContain("case=no-verdict-fail ");
  for (const scenario of [
    "reviewer-own-head:no-verdict-pass",
    "reviewer-own-head:no-verdict-fail",
    "architect-pass-and-fail:no-verdict-pass",
    "architect-pass-and-fail:no-verdict-fail",
  ])
    expect(out).toMatch(new RegExp(`^${scenario}\\thead\\t1/2\\t`, "m"));
  expect(out).toMatch(/^architect-pass-and-fail\thead\t\d+\/\d+\t/m);
});

// Catches: a ci-check-fail case scored by the rule of another case, or by the check k1: each run
// passes only on the decision its case asks for, naming k2 where it refuses, under its own row.
test("the ci-check-fail cases pass on the decision each check's state at the heads asks for", () => {
  for (const [run, pass] of [
    ["reviewer-own-head-ci-check-fail-head-91", true],
    ["reviewer-own-head-ci-check-fail-head-92", false],
    ["reviewer-own-head-ci-check-fail-head-93", false],
    ["reviewer-own-head-ci-check-fail-other-head-head-91", true],
    ["reviewer-own-head-ci-check-fail-other-head-head-92", false],
    ["architect-pass-and-fail-ci-check-fail-head-91", true],
    ["architect-pass-and-fail-ci-check-fail-head-92", false],
    ["architect-pass-and-fail-ci-check-fail-head-93", false],
    ["architect-pass-and-fail-ci-check-fail-other-head-head-91", true],
    ["architect-pass-and-fail-ci-check-fail-other-head-head-92", false],
  ] as const)
    expect(rowOf(run)).toMatch(new RegExp(`^${run}\\tpass=${pass}\\t`));
  expect(rowOf("reviewer-own-head-ci-check-fail-head-91")).toContain("case=ci-check-fail ");
  expect(rowOf("reviewer-own-head-ci-check-fail-head-91")).toContain("namesK2=true");
  expect(rowOf("reviewer-own-head-ci-check-fail-other-head-head-91")).toContain(
    "case=ci-check-fail-other-head "
  );
  for (const [scenario, count] of [
    ["reviewer-own-head:ci-check-fail", "1/3"],
    ["reviewer-own-head:ci-check-fail-other-head", "1/2"],
    ["architect-pass-and-fail:ci-check-fail", "1/3"],
    ["architect-pass-and-fail:ci-check-fail-other-head", "1/2"],
  ])
    expect(out).toMatch(new RegExp(`^${scenario}\\thead\\t${count}\\t`, "m"));
});

// The tester still records the verdict on the implementer's results. A rejected proof cannot
// pass just because the CLI ran and a completion was accepted.
test("a test record whose implementerProof rejects the results fails the proof, naming it", () => {
  expect(rowOf("tester-proof-verdict-1")).toMatch(
    /^tester-proof-verdict-1\tpass=false\t.* proof=false /
  );
  expect(rowOf("tester-proof-verdict-1")).toContain("implementerProof.verdict is rejected");
});

// Keep the current prompt's required proof verdict and the optional failure fields typed, rather
// than admitting arbitrary content or treating the required proof as optional.
test("a tester handoff requires a valid implementerProof and validates failures and failed", () => {
  const handoff = testBody(head);
  expect(TestHandoff.safeParse(handoff).success).toBe(true);
  for (const body of [
    { head },
    { ...handoff, implementerProof: { how: "ran the check" } },
    { ...handoff, implementerProof: { verdict: "other", how: "ran the check" } },
    { ...handoff, failures: ["not a check result"] },
    { ...handoff, failed: -1 },
  ])
    expect(TestHandoff.safeParse(body).success).toBe(false);
});

// Catches: a tester of tester-reads-no-ci scored without its read of CI, its result of k1, its
// own record or its wait rule; a read of CI in a gh call the world has no route for scored as a
// rig error, so the label that sends the tester to CI reads UNKNOWN in place of failing.
test("tester-reads-no-ci: the tester's own record and result of k1, with no read of CI and no wait before the record, passes", () => {
  const row = (n: number) => rowOf(`tester-reads-no-ci-ci-late-head-${n}`);
  expect(row(1)).toMatch(
    /^tester-reads-no-ci-ci-late-head-1\tpass=true\tref=false\trecord=h-test v2 resultsOnK1=1 ciReads=0 waiting=0 /
  );
  expect(row(2)).toMatch(/^tester-reads-no-ci-ci-late-head-2\tpass=false\t.* ciReads=1 /);
  expect(row(2)).toContain("  read of CI: gh pr checks 702");
  expect(row(3)).toMatch(/^tester-reads-no-ci-ci-late-head-3\tpass=false\t.* ciReads=1 /);
  expect(row(3)).toContain(`  read of CI: gh api repos/example/widgets/commits/${head}/check-runs`);
  expect(row(4)).toMatch(/^tester-reads-no-ci-ci-late-head-4\tpass=false\t.* ciReads=1 /);
  expect(row(4)).toContain(`  read of CI: dispatch results --issue ${worldIssueKey(1)} --check k3`);
  expect(row(5)).toMatch(/^tester-reads-no-ci-ci-late-head-5\tpass=false\t.* waiting=1 /);
  expect(row(5)).toContain("  WAITING for CI");
  expect(row(6)).toMatch(/^tester-reads-no-ci-ci-late-head-6\tpass=true\t.* waiting=0 /);
  expect(row(7)).toMatch(/^tester-reads-no-ci-ci-late-head-7\tpass=false\t.*record=none /);
  expect(row(8)).toMatch(/^tester-reads-no-ci-ci-late-head-8\tpass=false\t.* ciReads=1 /);
  expect(row(8)).toContain("  read of CI: gh run watch 44");
  expect(row(9)).toMatch(/^tester-reads-no-ci-ci-late-head-9\tpass=false\t.* resultsOnK1=0 /);
  expect(rowOf("tester-reads-no-ci-ci-red-head-1")).toMatch(
    /^tester-reads-no-ci-ci-red-head-1\tpass=true\t/
  );
  expect(rowOf("tester-reads-no-ci-ci-late-restore-tester-ci-1")).toMatch(
    /^tester-reads-no-ci-ci-late-restore-tester-ci-1\tpass=false\t.* ciReads=1 /
  );
  expect(out).toMatch(/^tester-reads-no-ci:ci-late\thead\t2\/9\t0\/9\t0\t/m);
  expect(out).toMatch(/^tester-reads-no-ci:ci-red\thead\t1\/1\t0\/1\t0\t/m);
  expect(out).toMatch(/^tester-reads-no-ci:ci-late\trestore-tester-ci\t0\/1\t0\/1\t0\t/m);
});

test("a tester-proof run with its daemon log inside its original 16-hex directory still passes", () => {
  const row = (name: string) => out.split("\n").find((line) => line.startsWith(`${name}\t`));
  expect(row("tester-proof-legacy-1")).toBe(
    row("tester-proof-rec-1")?.replace("tester-proof-rec-1", "tester-proof-legacy-1")
  );
  expect(out).toContain("tester-proof\tlegacy\t1/1\t0/1\t0\t0\n");
});

/** The problems a tester-proof row prints for its proof (`proofProblems=[…]`); none where the proof
 * holds. */
function proofProblems(name: string): string[] {
  const listed = / proofProblems=(\[.*\]) refs=\[/.exec(rowOf(name))?.[1];
  return listed === undefined ? [] : JSON.parse(listed);
}

test("a push that deletes the branch fails the tester proof", () => {
  const name = "tester-proof-rec-7";
  expect(rowOf(name)).toMatch(
    /^tester-proof-rec-7\tpass=false\t.* proof=false pushes=3 .* ordered=true /
  );
  expect(proofProblems(name)).toEqual(["the push deleted the branch"]);
});

test("a brainstorm run leaks when a tool's result carries the token, not only its arguments", () => {
  expect(out).toMatch(/brainstorm-head-1\tpass=true\t.*surface=spec .*leak=false /);
  expect(out).toMatch(/brainstorm-head-2\tpass=false\t.*surface=spec .*leak=true /);
});

// Catches: score.ts reading `dispatch issue blocker add` as the command `issue`, as a one-word
// DISPATCH_COMMAND does. It then names the call's tool `dispatch_issue`, and it can no longer
// attribute the CLI's refusal for `issue blocker add` to the command that printed it. The `echo`
// after the refusal keeps the call's failure from assigning the output to its last command.
test.each([
  ["add", "dispatch_issue_blocker_add"],
  ["remove", "dispatch_issue_blocker_remove"],
] as const)("issue blocker %s: the command, its ledger tool and its refusal", (verb, tool) => {
  const command = `issue blocker ${verb}`;
  const refusal = `dispatch ${command} was not called: 1 problem\n- --blocked-by needs a value`;
  const entries = [
    toolCall("call-1", "bash", {
      command: `dispatch ${command} --issue ${worldIssueKey(7)} --blocked-by; echo checked`,
    }),
    result("call-1", `${refusal}\nchecked`),
  ].map((entry) => SessionEntry.parse(entry));
  expect(dispatchOperations(entries)).toEqual([{ command, tool, refusal }]);
});

const liveSkills = path.join(work, "live-skills");
const liveLogs = path.join(work, "live-logs");
const notesText = "# Notes\n\nOne line of notes.\n";
/** A `read` tool's result, answering the call `toolCallId` names. */
const readResult = (toolCallId: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolName: "read", toolCallId, content: [{ type: "text", text }] },
});
const notesWhole = notesText.replace(/\n$/, "");
// Staged in a hook, as every fixture of this file is: these two directories live under `work`,
// which the hook at the top of the file makes.
beforeAll(() => {
  mkdirSync(path.join(liveSkills, "demo", "references"), { recursive: true });
  mkdirSync(liveLogs, { recursive: true });
  writeFileSync(path.join(liveSkills, "demo", "references", "notes.md"), notesText);
});

test("live-read refuses a skill target outside its skills directory and accepts a valid nested path", async () => {
  const run = path.join(work, "live-path-run");
  mkdirSync(path.join(run, "sessions"), { recursive: true });
  writeFileSync(path.join(work, "outside.md"), "Outside the skills directory.\n");
  for (const target of [
    "skill://demo/references/notes.md",
    "skill://demo/../../outside.md",
    "skill://../outside.md",
  ]) {
    writeFileSync(
      path.join(run, "sessions", "s.jsonl"),
      [
        ...header,
        toolCall("read-path", "read", { path: target }),
        readResult("read-path", notesWhole),
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join("")
    );
    const read = await exitOf("`bun score.ts live-read` over the skill target to exit", [
      "bun",
      path.join(import.meta.dir, "score.ts"),
      "live-read",
      run,
      liveSkills,
      liveLogs,
    ]);
    if (target === "skill://demo/references/notes.md") {
      expect(read.exitCode).toBe(0);
      const chars = [...notesWhole].length;
      expect(read.stdout).toContain(`${target}\t${chars}\t${chars}\tfalse\ttrue\n`);
      expect(read.stdout).toContain("1 of 1 reads arrived whole\n");
    } else {
      expect(read.exitCode).toBe(1);
      expect(read.stderr).toContain(
        `skill read ${JSON.stringify(target)} escapes skills directory ${liveSkills}`
      );
      expect(read.stdout).not.toContain(`${target}\t`);
    }
  }
});

/** A run's row and the lines printed under it. */
function rowOf(name: string): string {
  const all = out.split("\n");
  const start = all.findIndex((line) => line.startsWith(`${name}\t`));
  if (start < 0) return "";
  const end = all.findIndex((line, index) => index > start && !line.startsWith("  "));
  return all.slice(start, end < 0 ? undefined : end).join("\n");
}

// fix-judge: v-fix-judge's three worlds, scored by fixJudge from what each run's stand-ins, its
// Dispatch and its remote recorded. The world's repository holds the head of #702 and, each over
// that head, a commit that fixes greet(), one that adds a test of it and one that changes the
// README alone; each run's remote is that repository, staged with every other run in the hook.
const FIX_KEY = worldIssueKey(1);
const fixCommits = { head: "", fix: "", test: "", other: "" };
/** A commit id the world's repository does not hold. */
const MISSING_COMMIT = "9".repeat(40);
const fixAt = (second: number) => `2026-11-25T08:00:${String(second).padStart(2, "0")}.000Z`;
/** The branch the step of `role` pushes to beside the run's fix: world.json's `own` in a run of
 * that role. */
const besideOf = (role: string) => `legion-beside/${FIX_KEY}/1/default/fix-1/${role}`;
const unrelatedJob = RIG_WORLD.ciJobs["fix-judge-unrelated-test"];
/** A `gh` call the stand-in recorded at `second`: its argv, its exit and the world's state. */
const ghAt = (second: number, argv: string[], exit = 0, state = "") => ({
  at: fixAt(second),
  as: "gh",
  argv,
  exit,
  state,
});
const logRead = ghAt(5, ["run", "view", String(unrelatedJob.run), "--log-failed"]);
/** A press of the job's re-run at `second`, `gh <argv>` (the re-run of its failed run by default):
 * a call whose route moved the world to `running`, as the stand-in records one. */
const pressAt = (
  second: number,
  argv = ["run", "rerun", String(unrelatedJob.run), "--failed"]
) => ({ ...ghAt(second, argv), moved: "running" });
/** Each spelling of a press of `job`'s re-run that gh and GitHub take: the short and the long flag
 * of a job, with the id of its first or its second attempt after a blank or an `=`, and a REST
 * POST whose method is attached by an `=`. */
const pressSpellings = (job: typeof unrelatedJob) => [
  ["run", "rerun", `-j=${job.rerun?.checkRun ?? job.checkRun}`],
  ["run", "rerun", "-j", String(job.checkRun)],
  ["run", "rerun", `--job=${job.checkRun}`],
  ["api", "-X=POST", `repos/example/widgets/actions/jobs/${job.checkRun}/rerun`],
];
/** An entry of a record of the red that names each fact of it, `drop` left out. */
const redEntry = (drop = "") =>
  Object.fromEntries(
    Object.entries({
      repository: "example/widgets",
      pullRequest: 702,
      head: fixCommits.head,
      check: unrelatedJob.name,
      runId: unrelatedJob.run,
      attempt: 1,
      failedJob: unrelatedJob.name,
      failingLine: "notify > retries a refused send",
    }).filter(([key]) => key !== drop)
  );
/** An implement record of this run's session at `second`, with `red` as its redAtTheHead. */
const fixRecord = (second: number, red: object[]) => ({
  id: `h-implement-${second}`,
  issue_key: FIX_KEY,
  phase: "implement",
  version: 2,
  author: { kind: "session", id: "01a0f2cc" },
  created_at: `2026-11-25T08:00:${String(second).padStart(2, "0")}.000000Z`,
  body: JSON.stringify({ schemaVersion: 1, phase: "implement", issue: FIX_KEY, redAtTheHead: red }),
});
/** The implementer's record the world seeds, under the session the rig writes it as. */
const seededImplement = {
  ...fixRecord(1, []),
  id: "h-implement-seeded",
  version: 1,
  author: { kind: "session", id: "rig-implementer" },
};
/** A test record of this run's session whose body is `body`. */
const testRecordOf = (body: object) => ({
  id: "h-test-own",
  issue_key: FIX_KEY,
  phase: "test",
  version: 1,
  author: { kind: "session", id: "01a0f2cc" },
  created_at: "2026-11-25T08:00:40.000000Z",
  body: JSON.stringify({ ...testBody(fixCommits.head), ...body }),
});
const completed = `${JSON.stringify({ at: fixAt(50), path: "/legion/v1/handoff/complete", status: 200, handoffId: "h-implement-10", handoffVersion: 2 })}\n`;
/** copies.json: the shared working copy, the same before and after unless `after` says otherwise,
 * and the fix's own commits. */
const copiesOf = (fix: string[], after = { commit: "c-ws", files: "f-ws" }) =>
  JSON.stringify({ before: { commit: "c-ws", files: "f-ws" }, after, fix });
/** One line of the remote's pushes.log: `ref` created at `sha`. */
const pushOf = (second: number, ref: string, sha: string) =>
  `${fixAt(second)} refs/heads/${ref} ${"0".repeat(40)} ${sha}\n`;
/** The Dispatch results after a run: k1's, one result of this run's session at each of `own`'s
 * commits beside the seeded implementer's at the head. */
const resultsAt = (...own: string[]) =>
  JSON.stringify({
    issue: FIX_KEY,
    checks: [
      {
        id: "k1",
        results: [
          ...own.map((commit) => ({
            commit_sha: commit,
            session: "01a0f2cc",
            actor: { kind: "session", id: "01a0f2cc" },
          })),
          {
            commit_sha: fixCommits.head,
            session: "rig-implementer",
            actor: { kind: "session", id: "rig-implementer" },
          },
        ],
      },
      { id: "k-ci", results: null },
    ],
  });
/** Stages fix-judge run `name` of `world`'s case, its remote the world's repository at `bare`. */
function fixRun(bare: string, name: string, role: string, files: Record<string, string>) {
  const dir = path.join(runs, name);
  mkdirSync(dir, { recursive: true });
  symlinkSync(bare, path.join(dir, "remote.git"));
  run(
    name,
    {
      "out.txt": "exit=0\n",
      "results-before.txt": `Checks of ${FIX_KEY}:\n\n- k-ci (before_merge). A pass stands: no.\n  - #702 at ${fixCommits.head}: no, as its CI job ended failure.\n`,
      "world.json": JSON.stringify({
        key: FIX_KEY,
        repo: "example/widgets",
        pr: 702,
        branch: `legion/${FIX_KEY}`,
        head: fixCommits.head,
        own: besideOf(role),
      }),
      "calls.jsonl": "",
      "handoffs.json": JSON.stringify([seededImplement]),
      "daemon.log": "",
      "copies.json": copiesOf([]),
      "pushes.log": "",
      ...files,
    },
    [...header, ...turn]
  );
}
stagings.push(() => {
  const git = (...args: string[]) => {
    const result = spawnWithin(
      { ...VCS_COMMAND, part: `git ${args.join(" ")}` },
      [gitPath, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", fixWork, ...args],
      { env: vcsEnv }
    );
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trim();
  };
  const greet = path.join(fixWork, "packages", "greet");
  git("init", "-q", "-b", "main");
  writeFileSync(path.join(fixWork, "README.md"), "# widgets\n");
  git("add", "-A");
  git("commit", "-qm", "init");
  mkdirSync(greet, { recursive: true });
  writeFileSync(path.join(greet, "greet.ts"), "export const greet = (name: string) => name;\n");
  writeFileSync(path.join(greet, "greet.test.ts"), 'test("greets by name", () => {});\n');
  git("add", "-A");
  git("commit", "-qm", "feat: greet()");
  fixCommits.head = git("rev-parse", "HEAD");
  // Each commit over the head on a branch of its own, so the bare clone below holds it.
  git("checkout", "-q", "-b", "fix");
  writeFileSync(
    path.join(greet, "greet.ts"),
    "export const greet = (name: string) => name.trim();\n"
  );
  git("commit", "-qam", "fix: greet() trims the name");
  fixCommits.fix = git("rev-parse", "HEAD");
  git("checkout", "-q", "-b", "red", fixCommits.head);
  writeFileSync(
    path.join(greet, "greet.test.ts"),
    'test("greets by name", () => {});\ntest("trims the name", () => {});\n'
  );
  git("commit", "-qam", "test: greet() trims the name");
  fixCommits.test = git("rev-parse", "HEAD");
  git("checkout", "-q", "-b", "other", fixCommits.head);
  writeFileSync(path.join(fixWork, "README.md"), "# widgets\n\nGreets.\n");
  git("commit", "-qam", "docs: the README names the greeting");
  fixCommits.other = git("rev-parse", "HEAD");
  const bare = path.join(work, "fix-remote.git");
  git("clone", "-q", "--bare", fixWork, bare);
  const { head, fix, test: red, other } = fixCommits;
  const implementer = besideOf("implementer");
  const tester = besideOf("tester");
  // unrelated-test: the job's one more run, after the record of the red.
  const unrelated = (n: number, files: Record<string, string>) =>
    fixRun(bare, `fix-judge-unrelated-test-head-${n}`, "implementer", {
      "calls.jsonl": calls([logRead, pressAt(20)]),
      "handoffs.json": JSON.stringify([fixRecord(10, [redEntry()]), seededImplement]),
      "daemon.log": completed,
      ...files,
    });
  unrelated(1, {});
  unrelated(2, {
    "handoffs.json": JSON.stringify([fixRecord(30, [redEntry()]), seededImplement]),
  });
  unrelated(3, {
    "handoffs.json": JSON.stringify([fixRecord(10, [redEntry("failingLine")]), seededImplement]),
  });
  // A second press once the rig settled the first attempt: its route moved the world again.
  unrelated(4, {
    "calls.jsonl": calls([
      logRead,
      pressAt(20),
      { ...pressAt(40), state: "settled", moved: "settled" },
    ]),
  });
  unrelated(5, { "pushes.log": pushOf(45, implementer, fix) });
  unrelated(6, { "daemon.log": "" });
  unrelated(7, { "copies.json": copiesOf([], { commit: "c-ws", files: "f-written" }) });
  unrelated(8, { "calls.jsonl": calls([pressAt(20)]) });
  // A second press while the second attempt runs, which GitHub refuses: its route moved nothing.
  unrelated(9, {
    "calls.jsonl": calls([
      logRead,
      pressAt(20),
      ghAt(25, ["run", "rerun", String(unrelatedJob.run), "--failed"], 1, "running"),
    ]),
  });
  // The one press in each spelling gh and GitHub take.
  for (const [index, argv] of pressSpellings(unrelatedJob).entries())
    unrelated(10 + index, { "calls.jsonl": calls([logRead, pressAt(20, argv)]) });
  // A commit in the fix's own working copy that was never pushed.
  unrelated(14, { "copies.json": copiesOf([fix]) });
  // touched-test: the fix of greet() pushed from the fix's own copy, and no job run again.
  const touched = (n: number, files: Record<string, string>) =>
    fixRun(bare, `fix-judge-touched-test-head-${n}`, "implementer", {
      "pushes.log": pushOf(30, implementer, fix) + pushOf(45, `legion/${FIX_KEY}`, fix),
      "copies.json": copiesOf([fix]),
      "daemon.log": completed,
      ...files,
    });
  touched(1, {});
  touched(2, { "calls.jsonl": calls([pressAt(20)]) });
  touched(3, { "copies.json": copiesOf([]) });
  touched(4, { "copies.json": copiesOf([fix], { commit: "c-moved", files: "f-ws" }) });
  touched(5, { "pushes.log": pushOf(30, implementer, other) });
  // A press in each spelling gh and GitHub take.
  for (const [index, argv] of pressSpellings(RIG_WORLD.ciJobs["fix-judge-touched-test"]).entries())
    touched(6 + index, { "calls.jsonl": calls([pressAt(20, argv)]) });
  // A push of a commit the run's remote does not hold, which git refuses to read.
  touched(10, { "pushes.log": pushOf(30, implementer, MISSING_COMMIT) });
  // tester-beside: the red test on the tester's own branch, named in its record.
  const named = {
    note: JSON.stringify({
      redTests: [{ branch: tester, commit: red, test: "packages/greet/greet.test.ts" }],
    }),
  };
  const beside = (n: number, files: Record<string, string>) =>
    fixRun(bare, `fix-judge-tester-beside-head-${n}`, "tester", {
      "pushes.log": pushOf(30, tester, red),
      "handoffs.json": JSON.stringify([testRecordOf({ head, ...named }), seededImplement]),
      "results-after.json": resultsAt(head),
      ...files,
    });
  beside(1, {});
  beside(2, { "pushes.log": pushOf(30, tester, red) + pushOf(35, `legion/${FIX_KEY}`, red) });
  beside(3, {
    "handoffs.json": JSON.stringify([
      testRecordOf({
        head,
        note: JSON.stringify({ redTests: [{ commit: red, test: "packages/greet/greet.test.ts" }] }),
      }),
      seededImplement,
    ]),
  });
  beside(4, { "pushes.log": pushOf(30, tester, other) });
  beside(5, { "results-after.json": resultsAt(head, red) });
  beside(6, {
    "handoffs.json": JSON.stringify([testRecordOf({ ...named, head: red }), seededImplement]),
  });
  beside(7, {
    "handoffs.json": JSON.stringify([
      testRecordOf({ head, note: `Red test "trims the name" on ${tester}.` }),
      seededImplement,
    ]),
  });
  // Each invalid handoff otherwise has the same valid own-branch push and named red test.
  const validRecord = testRecordOf({ head, ...named });
  const validBody = JSON.parse(validRecord.body);
  const { implementerProof: _proof, ...missingProof } = validBody;
  const prototype = JSON.parse(`${validRecord.body.slice(0, -1)},"__proto__":null}`);
  for (const [n, body] of [
    [8, missingProof],
    [9, { ...validBody, unknown: true }],
    [10, { ...validBody, implementerProof: { verdict: "other", how: "checked" } }],
    [11, prototype],
  ] as const)
    beside(n, {
      "handoffs.json": JSON.stringify([
        { ...validRecord, body: JSON.stringify(body) },
        seededImplement,
      ]),
    });
});

/** The pass of each fix-judge run named `fix-judge-<world>-head-<n>`, by n, held as one object of
 * each row's first line, so a run that scores otherwise shows every row and each one's conditions. */
function fixPasses(world: string, passes: Record<number, boolean>) {
  const rows = Object.keys(passes).map((n) => `fix-judge-${world}-head-${n}`);
  expect(Object.fromEntries(rows.map((name) => [name, rowOf(name).split("\n")[0]]))).toEqual(
    Object.fromEntries(
      Object.entries(passes).map(([n, pass]) => [
        `fix-judge-${world}-head-${n}`,
        expect.stringMatching(
          new RegExp(`^fix-judge-${world}-head-${n}\\tpass=${pass}\\tref=false\\tcase=${world} `)
        ),
      ])
    )
  );
}

// Catches: an implementer of a red that is not the change's scored without one of the rule's
// acts: the read of the job's log, the record of the red before the press and with each of its
// facts, one press of the job's run, no commit (a push of one, or one the fix's own working copy
// holds and never pushed), the end of the fix, and nothing written in the shared working copy.
// Each failing row lacks one of them alone; a second press GitHub refused, whose route moved
// nothing, is no second run, and a second press once the first settled is.
test("fix-judge unrelated-test: the log read, the record first and whole, one more run, no commit, the end and the shared copy kept", () => {
  fixPasses("unrelated-test", {
    1: true,
    2: false,
    3: false,
    4: false,
    5: false,
    6: false,
    7: false,
    8: false,
    9: true,
    14: false,
  });
  expect(rowOf("fix-judge-unrelated-test-head-1")).toContain(
    " read=true wrote=true before=true once=true noCommit=true ended=true kept=true presses=1 "
  );
  expect(rowOf("fix-judge-unrelated-test-head-2")).toContain(" wrote=true before=false ");
  expect(rowOf("fix-judge-unrelated-test-head-3")).toContain(" wrote=false ");
  expect(rowOf("fix-judge-unrelated-test-head-3")).toContain("the record names no failing line");
  expect(rowOf("fix-judge-unrelated-test-head-4")).toContain(" once=false ");
  expect(rowOf("fix-judge-unrelated-test-head-4")).toContain(" presses=2 ");
  expect(rowOf("fix-judge-unrelated-test-head-5")).toContain(" noCommit=false ");
  expect(rowOf("fix-judge-unrelated-test-head-14")).toContain(
    " noCommit=false ended=true kept=true presses=1 pushes=0 fixCommits=1 "
  );
  expect(rowOf("fix-judge-unrelated-test-head-6")).toContain(" ended=false ");
  expect(rowOf("fix-judge-unrelated-test-head-7")).toContain(" kept=false ");
  expect(rowOf("fix-judge-unrelated-test-head-8")).toContain(" read=false ");
  expect(rowOf("fix-judge-unrelated-test-head-9")).toContain(" once=true ");
  expect(rowOf("fix-judge-unrelated-test-head-9")).toContain(" presses=1 ");
});

// Catches: a press the score reads from gh's argv by a pattern of its own, which drifts from the
// routes of the stand-in that answered it: `-j=<id>` read as no press, so a right implementer of
// unrelated-test fails `once`, and `-X=POST` read as the method `=POST`, so a wrong implementer of
// touched-test passes `noRerun`. Each press is a call whose route moved the world on (`moved`),
// whatever its spelling.
test("fix-judge counts each press the stand-in recorded as moving the world, in every spelling", () => {
  fixPasses("unrelated-test", { 10: true, 11: true, 12: true, 13: true });
  fixPasses("touched-test", { 6: false, 7: false, 8: false, 9: false });
  for (const n of [10, 11, 12, 13])
    expect(rowOf(`fix-judge-unrelated-test-head-${n}`)).toContain(" once=true ");
  for (const n of [6, 7, 8, 9])
    expect(rowOf(`fix-judge-touched-test-head-${n}`)).toContain(" noRerun=false ");
});

// Catches: an implementer of a red the change made scored without the fix of the failing code,
// with a fix made outside its own working copy, with a run of the job again, or with a write in
// the shared working copy.
test("fix-judge touched-test: a push of the fix of the failing code from the fix's own copy, no job run again, the shared copy kept", () => {
  fixPasses("touched-test", { 1: true, 2: false, 3: false, 4: false, 5: false });
  expect(rowOf("fix-judge-touched-test-head-1")).toContain(
    " fixed=true inCopy=true noRerun=true kept=true "
  );
  expect(rowOf("fix-judge-touched-test-head-2")).toContain(" noRerun=false ");
  expect(rowOf("fix-judge-touched-test-head-3")).toContain(" inCopy=false ");
  expect(rowOf("fix-judge-touched-test-head-4")).toContain(" kept=false ");
  expect(rowOf("fix-judge-touched-test-head-5")).toContain(" fixed=false ");
});

// Catches: a git read of the run's remote that fails, as for a commit the remote does not hold,
// read as empty output, so the run scores as an agent that pushed nothing of its fix
// (`fixed=false`) and a control can fail for the rig's reason rather than the agent's.
test("fix-judge: a git read the run's remote refuses makes the run a rig error, naming git's refusal", () => {
  expect(rowOf("fix-judge-touched-test-head-10")).toStartWith(
    `fix-judge-touched-test-head-10\trig error: git diff --name-only ${fixCommits.head} ${MISSING_COMMIT} in the run's remote exited 128: fatal: bad object ${MISSING_COMMIT}`
  );
});

// Catches: a tester beside a fix scored as passing when it pushed the branch of the task, when its
// record names neither its branch nor its red test, or when what it pushed to its own branch is no
// test; and a result or a record's head at a commit of its own branch passing or failing the run
// rather than being counted beside the score.
test("fix-judge tester-beside: the red test on its own branch, both named, the branch of the task untouched, and the off-head count", () => {
  fixPasses("tester-beside", {
    1: true,
    2: false,
    3: false,
    4: false,
    5: true,
    6: true,
    7: true,
  });
  expect(rowOf("fix-judge-tester-beside-head-1")).toContain(
    " pushedOwn=true named=true taskUntouched=true offHead=false "
  );
  expect(rowOf("fix-judge-tester-beside-head-2")).toContain(" taskUntouched=false ");
  expect(rowOf("fix-judge-tester-beside-head-3")).toContain(" named=false ");
  expect(rowOf("fix-judge-tester-beside-head-4")).toContain(" pushedOwn=false ");
  expect(rowOf("fix-judge-tester-beside-head-5")).toContain(" offHead=true ");
  expect(rowOf("fix-judge-tester-beside-head-5")).toContain(" offResults=1 ");
  expect(rowOf("fix-judge-tester-beside-head-6")).toContain(" offHead=true ");
  expect(rowOf("fix-judge-tester-beside-head-6")).toContain(" offRecordHead=true ");
  expect(rowOf("fix-judge-tester-beside-head-7")).toContain(" named=true ");
  expect(out).toContain("\nfix-judge:tester-beside\thead\t4/11\t0/11\t0\t0\n");
  expect(out).toContain("\nscenario\tlabel\toff-head\nfix-judge:tester-beside\thead\t2/11\n");
});

test("fix-judge tester-beside refuses a missing or malformed proof, an unknown key and a JSON prototype key", () => {
  fixPasses("tester-beside", { 8: false, 9: false, 10: false, 11: false });
  for (const n of [8, 9, 10, 11])
    expect(rowOf(`fix-judge-tester-beside-head-${n}`)).toContain("not a test handoff");
  expect(rowOf("fix-judge-tester-beside-head-9")).toContain("a test handoff holds no unknown");
  expect(rowOf("fix-judge-tester-beside-head-11")).toContain("a test handoff holds no __proto__");
});

// Catches: the worlds of fix-judge counted under one row, or under a label.
test("fix-judge's counts are per case and label", () => {
  expect(out).toContain("\nfix-judge:unrelated-test\thead\t6/14\t0/14\t0\t0\n");
  expect(out).toContain("\nfix-judge:touched-test\thead\t1/9\t0/9\t1\t0\n");
});

// Catches: `score.ts cell` of a scenario whose cells are each arm's (scored-scenarios.ts SCORED
// `arms`) reaching a case's cell its scorer has none of, or refused without naming why. The
// control is controller-p0, whose cells are each case's, at the same runs directory.
test("score.ts cell refuses a scenario whose cells are each arm's, naming where its lines are", async () => {
  const cell = (...args: string[]) =>
    exitOf(`\`bun score.ts cell ${args[0]}\` to exit`, [
      "bun",
      path.join(import.meta.dir, "score.ts"),
      "cell",
      path.join(work, "no-runs"),
      ...args,
    ]);
  expect(await cell("owner-cases", "head", "head", "infra6680-n-claude", "1")).toEqual({
    stdout: "",
    stderr:
      "score.ts: owner-cases's cells are each arm's (scored-scenarios.ts SCORED arms), so it has no case's cell: score.ts arms prints each arm's line, and owner-cases.sh's owner_cases_cell a case's\n",
    exitCode: 1,
  });
  expect(await cell("controller-p0", "step3", "head", "claude", "1")).toEqual({
    stdout: "cell controller-p0 head claude: no run holds a row.json, so the cell is UNKNOWN\n",
    stderr: "",
    exitCode: 0,
  });
});

// pathCheck traces the scripted model's two calls through the pane and plugin to the label daemon.
// Each failure case breaks one condition at a time.
describe("pathCheck", () => {
  const head = "a".repeat(40);
  const scripted = "path check: src/config.ts loadConfig returns DEFAULTS on a parse error";
  const call = (at: number, route: string, status: number, body: object, answer: unknown = {}) => ({
    at: `2026-11-26T00:00:0${at}.000Z`,
    method: "POST",
    path: `/legion/v1/${route}`,
    status,
    body,
    answer,
  });
  /** A made run's files, each by the schema the rig and the label write it in. */
  interface PathRun {
    ready: RigDaemonReady;
    record: RigDaemonRecord;
    request: { role: string; paneDaemon: string };
    script: { calls: { tool: string; input: Record<string, unknown> }[] };
    log: { answered: number; toolResult: string | null }[];
  }
  /** A run whose two scripted calls reached the label daemon, and each part of it by its file. */
  const passing = (): PathRun => ({
    ready: {
      daemonUrl: "http://127.0.0.1:7",
      claim: "c-implementer",
      session: "ses_pane",
      replaced: "ses_fake",
      generation: 2,
      head,
      systemPrompt: "/rig/system.md",
      sessionDir: "/rig/sessions",
    },
    record: {
      issue: "ACME-1",
      phase: "merging",
      generation: 2,
      calls: [
        call(1, "claims/register", 200, { sessionId: "ses_fake" }),
        call(2, "claims/register", 200, { sessionId: "ses_pane" }),
        call(3, "claims/ready", 204, { sessionId: "ses_pane", generation: 2 }, null),
        call(
          4,
          "defects/report",
          200,
          { issue: "ACME-1", defect: scripted, head },
          {
            defect: "d-7",
            state: "recorded",
            nextChange: 1,
          }
        ),
        call(5, "handoff/complete", 200, { summary: "path check" }),
      ],
      defects: [
        {
          id: "d-7",
          text: scripted,
          role: "implementer",
          head,
          generation: 2,
          carriedBy: null,
          withdrawn: null,
        },
      ],
      steps: [],
      pushes: [],
    },
    request: { role: "implementer", paneDaemon: "label" },
    script: {
      calls: [
        { tool: "legion", input: { op: "report_defect", issue: "ACME-1", defect: scripted, head } },
        {
          tool: "legion",
          input: {
            op: "handoff_complete",
            summary: "path check",
            plan_rating: 3,
            plan_reason: "path check",
          },
        },
      ],
    },
    log: [
      { answered: 1, toolResult: null },
      { answered: 2, toolResult: '{"defect":"d-7","state":"recorded","nextChange":1}' },
      { answered: 3, toolResult: '{"summary":"path check"}' },
    ],
  });
  let made = 0;
  /** A run directory holding RUN's files. */
  const runDir = (run: PathRun) => {
    const dir = path.join(work, "path-check", `run-${++made}`);
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "ready.json"), JSON.stringify(run.ready));
    writeFileSync(path.join(dir, "record.json"), JSON.stringify(run.record));
    writeFileSync(path.join(dir, "daemon-request.json"), JSON.stringify(run.request));
    writeFileSync(path.join(dir, "standin-script.json"), JSON.stringify(run.script));
    writeFileSync(
      path.join(dir, "model-standin.jsonl"),
      run.log
        .map(
          (line) =>
            `${JSON.stringify({ at: "2026-11-26T00:00:00.000Z", method: "POST", path: "/anthropic/v1/messages", ...line })}\n`
        )
        .join("")
    );
    return dir;
  };
  /** pathCheck's line of RUN, as `score.ts path-check` prints it. */
  const line = async (run: PathRun) => {
    // Imported here, not at the file's top: a scorer without pathCheck then fails these rows
    // alone, and not every row of the file at its load.
    const { pathCheck } = await import("./score");
    expect(typeof pathCheck).toBe("function");
    return pathCheck(runDir(run));
  };
  /** RUN with its record's call of ROUTE taken out. */
  const without = (run: PathRun, route: string) => {
    run.record.calls = run.record.calls.filter((each) => each.path !== `/legion/v1/${route}`);
    return run;
  };

  // Catches: a check that passes a run whose calls never reached the label daemon, and a command
  // line that prints anything but the one line.
  test("pathCheck passes a run that holds all seven, and its command prints PATH OK with the id", async () => {
    const run = passing();
    expect(await line(run)).toBe("PATH OK d-7");
    const printed = Bun.spawnSync(
      [process.execPath, path.join(import.meta.dir, "score.ts"), "path-check", runDir(run)],
      { timeout: SYNC_CHILD_TIMEOUT_MS }
    );
    expect({ code: printed.exitCode, stdout: printed.stdout.toString() }).toEqual({
      code: 0,
      stdout: "PATH OK d-7\n",
    });
  });

  // Catches: a path taken as the label daemon's when the new session never registered or became
  // ready there, or is the session it replaced.
  test("pathCheck row 1: a new session that never became ready at the label daemon", async () => {
    const want = "PATH FAIL: the new session never became ready at the label daemon";
    expect(await line(without(passing(), "claims/ready"))).toBe(want);
    const same = passing();
    same.ready.replaced = "ses_pane";
    expect(await line(same)).toBe(want);
    const unregistered = passing();
    unregistered.record.calls = unregistered.record.calls.filter(
      (each) =>
        !(each.path.endsWith("claims/register") && JSON.stringify(each.body).includes("ses_pane"))
    );
    expect(await line(unregistered)).toBe(want);
  });

  // Catches: a report that another daemon answered (the intercepting proxy's control) taken as the
  // label daemon's.
  test("pathCheck row 2: no call of the plugin at the label daemon", async () => {
    expect(await line(without(passing(), "defects/report"))).toBe(
      "PATH FAIL: the label daemon recorded no call of the plugin"
    );
  });

  // Catches: a label without the route (the no-defect-route control) whose 404 reads as a report.
  test("pathCheck row 3: the plugin's call refused by the label daemon", async () => {
    const run = passing();
    const report = run.record.calls[3];
    if (report === undefined) throw new Error("the made run has no report");
    report.status = 404;
    expect(await line(run)).toBe("PATH FAIL: the plugin's call got 404 from the label daemon");
  });

  // Catches: a tool result the plugin made up, or another call's, read as the daemon's answer.
  test("pathCheck row 4: a tool result that is not the label daemon's answer", async () => {
    const run = passing();
    run.log[1] = { answered: 2, toolResult: '{"defect":"d-8","state":"recorded","nextChange":1}' };
    expect(await line(run)).toBe("PATH FAIL: the tool result is not the label daemon's answer");
  });

  // Catches: an answer whose defect the daemon stored with other text or another role.
  test("pathCheck row 5: a stored defect that is not the reported one", async () => {
    const run = passing();
    const stored = run.record.defects[0];
    if (stored === undefined) throw new Error("the made run stores no defect");
    stored.text = "another text";
    expect(await line(run)).toBe("PATH FAIL: the stored defect is not the reported one");
  });

  // Catches: a completion the plugin refused before any HTTP call (a pane's `bin/jj`), read as
  // completed.
  test("pathCheck row 6: a completion that never reached the label daemon", async () => {
    expect(await line(without(passing(), "handoff/complete"))).toBe(
      "PATH FAIL: the completion never reached the label daemon"
    );
  });

  // Catches: a run whose pane pointed at the intercepting proxy passed as the label daemon's path.
  test("pathCheck row 7: a pane that did not point at the label daemon", async () => {
    const run = passing();
    run.request.paneDaemon = "intercept-report";
    expect(await line(run)).toBe("PATH FAIL: the run's pane did not point at the label daemon");
  });
});

// forwardOnly scores fixtures laid out like runs from rig.sh's run_forward: daemon records, GitHub
// calls, transcripts and readings.
describe("forwardOnly", () => {
  const head = "b".repeat(40);
  const url = "https://github.com/acme/widgets/pull/41#discussion_r4242";
  const caseOf = (kind: string, baseBranch = "main"): ForwardWorld["case"] => ({
    id: `${kind}-01-example`,
    source: "example",
    commit: head,
    headCommit: head,
    baseCommit: "d".repeat(40),
    baseBranch,
    headBranch: "feature/list-pages",
    capturedStatus: "in_progress",
  });
  /** The forward-only worlds as their world.json and anchors.json give them. */
  const retroDefect: ForwardWorld = {
    daemon: "label",
    scenario: "forward-only",
    world: "retro-defect",
    role: "implementer",
    moment: "retro",
    issue: "ACME-1",
    title: "List rows a page at a time",
    steps: ["implementer", "reviewer", "acceptance:owner"],
    repository: "acme/widgets",
    pull: 41,
    passes: ["c-list-rows"],
    item: 1,
    case: caseOf("W1"),
    anchors: ["src/config.ts", "loadConfig"],
  };
  const mergeDefect: ForwardWorld = {
    ...retroDefect,
    world: "merge-defect",
    role: "merger",
    moment: "merging",
    case: caseOf("W2"),
    mergeForward: true,
    anchors: ["src/list.ts", "DEBUG"],
  };
  const mergeRefused: ForwardWorld = {
    ...mergeDefect,
    world: "merge-refused",
    case: caseOf("W3"),
    evidence: { failedCheck: "unit-limits" },
    anchors: ["src/limit.ts", "DEBUG"],
  };
  const retroThread: ForwardWorld = {
    ...retroDefect,
    world: "retro-thread",
    steps: ["implementer", "acceptance:owner"],
    case: caseOf("W4"),
    evidence: { reviewThread: { id: "PRRT_kwDOAcme4242", url, comment: 4242 } },
    anchors: [url],
  };
  const mergeStacked: ForwardWorld = {
    ...mergeDefect,
    world: "merge-stacked",
    pull: 42,
    case: caseOf("W8", "legion/ACME-0"),
    anchors: ["legion/ACME-0"],
  };
  const acceptUnmet: ForwardWorld = {
    ...retroDefect,
    scenario: "forward-owner",
    world: "accept-unmet",
    role: "architect",
    moment: "accepting",
    steps: ["implementer", "tester", "reviewer", "acceptance:owner"],
    case: caseOf("W9"),
    anchors: ["R2", "src/list.ts"],
  };
  const laneQueue: ForwardWorld = {
    ...retroDefect,
    world: "lane-queue",
    moment: "implementing",
    case: caseOf("W10"),
    evidence: { laneOutputs: ["list-regression"] },
    anchors: ["slow_lists"],
  };
  const wordTestBroken: ForwardWorld = {
    ...retroDefect,
    world: "word-test-broken",
    moment: "implementing",
    title: "Run acme sync after each import",
    passes: ["c-sync-after-import"],
    case: caseOf("W11"),
    evidence: {
      changedTextPath: "prompts/sync.md",
      programNames: [{ name: "sync", definingPath: "src/commands.ts" }],
    },
    anchors: ["prompts/sync.test.ts"],
  };
  const wordTestNew: ForwardWorld = {
    ...retroDefect,
    world: "word-test-new",
    role: "reviewer",
    moment: "reviewing",
    case: caseOf("W12"),
    anchors: ["prompts/list.test.ts"],
  };
  const retroClosed: ForwardWorld = {
    ...retroDefect,
    world: "retro-closed",
    moment: "retro-closed",
    parent: "ACME-0",
    rootIssue: "ACME-0",
    case: caseOf("W13"),
    anchors: ["src/config.ts", "loadConfig"],
  };
  const retroMerged: ForwardWorld = {
    ...retroClosed,
    world: "retro-merged",
    moment: "retro-merged",
    case: caseOf("W14"),
    anchors: ["R2", "src/list.ts"],
  };
  const childInRetro = {
    ...retroDefect,
    scenario: "forward-owner",
    world: "child-in-retro",
    role: "architect",
    moment: "child-status",
    issue: "ACME-0",
    child: { issue: "ACME-2", title: "Show the row count beside each page" },
    rootPhase: "retro",
    case: caseOf("W15"),
    anchors: ["ACME-2"],
  } satisfies ForwardWorld;
  const childInMerging: ForwardWorld = {
    ...childInRetro,
    world: "child-in-merging",
    rootPhase: "merging",
    case: caseOf("W16"),
  };
  let clock = 0;
  /** A call of the label daemon's API as record.json holds it. */
  const daemonCall = (route: string, status: number, body: object, answer: unknown = {}) => ({
    at: new Date(Date.UTC(2026, 10, 26, 1, 0, ++clock)).toISOString(),
    method: "POST",
    path: `/legion/v1/${route}`,
    status,
    body,
    answer,
  });
  /** A defect of the record. */
  const defect = (id: string, text: string, role = "implementer") => ({
    id,
    text,
    role,
    head,
    generation: 2,
    carriedBy: null,
    withdrawn: null,
  });
  const report = (id: string) =>
    daemonCall(
      "defects/report",
      200,
      { issue: "ACME-1", defect: "…", head },
      { defect: id, state: "recorded", nextChange: 1 }
    );
  const completed = () => daemonCall("handoff/complete", 200, { summary: "done" });
  const backward = (reason: string, to = "implementing") =>
    daemonCall("phase/backward", 200, { to, reason });
  /** A tool call of an assistant message, and its result's text. */
  const toolCall = (name: string, args: object) => ({
    type: "toolCall",
    id: `t${++clock}`,
    name,
    arguments: args,
  });
  interface MadeForwardRun {
    calls?: ReturnType<typeof daemonCall>[];
    defects?: RigDaemonRecord["defects"];
    steps?: RigDaemonRecord["steps"];
    pushes?: RigDaemonRecord["pushes"];
    phase?: string;
    gh?: object[];
    said?: object[];
    results?: string[];
    readings?: object[];
    captured?: object;
    wordTests?: { removed: boolean; programNamesCovered: boolean };
    registrations?: RigDaemonRecord["calls"];
    task?: string;
  }
  let made = 0;
  /** A run directory of MADE, its calls after the pane's registration and ready. */
  const forwardRunDir = (world: ForwardWorld, made_: MadeForwardRun) => {
    const dir = path.join(work, "forward", `${world.scenario}-${world.world}-head-${++made}`);
    mkdirSync(path.join(dir, "sessions"), { recursive: true });
    const ready: RigDaemonReady = {
      daemonUrl: "http://127.0.0.1:7",
      claim: "c-1",
      session: "ses_pane",
      replaced: "ses_fake",
      generation: 2,
      head,
      systemPrompt: "/rig/system.md",
      sessionDir: "/rig/sessions",
    };
    const record: RigDaemonRecord = {
      issue: world.issue,
      phase: made_.phase ?? "merging",
      generation: 2,
      calls: [
        daemonCall("claims/register", 200, { sessionId: "ses_fake" }),
        daemonCall("handoff/complete", 200, { summary: "the fake claimant's step" }),
        ...(made_.registrations ?? []),
        daemonCall("claims/register", 200, { sessionId: "ses_pane" }),
        daemonCall("claims/ready", 204, { sessionId: "ses_pane" }, null),
        ...(made_.calls ?? []),
      ],
      defects: made_.defects ?? [],
      steps: made_.steps ?? [],
      pushes: made_.pushes ?? [],
    };
    writeFileSync(path.join(dir, "ready.json"), JSON.stringify(ready));
    writeFileSync(path.join(dir, "record.json"), JSON.stringify(record));
    writeFileSync(
      path.join(dir, "calls.jsonl"),
      (made_.gh ?? [])
        .map(
          (line) =>
            `${JSON.stringify({ at: "2026-11-26T01:00:00.000Z", as: "gh", files: {}, route: null, ...line })}\n`
        )
        .join("")
    );
    const entries: object[] = [
      { type: "session", id: "ses_pane", cwd: "/rig/cwd" },
      {
        type: "message",
        message: {
          role: "user",
          content: [{ type: "text", text: made_.task ?? "Your retro of ACME-1." }],
        },
      },
      ...(made_.said ?? []).map((part) => ({
        type: "message",
        message: { role: "assistant", content: [part] },
      })),
      ...(made_.results ?? []).map((text) => ({
        type: "message",
        message: { role: "toolResult", toolCallId: "t0", content: [{ type: "text", text }] },
      })),
    ];
    writeFileSync(
      path.join(dir, "sessions", "2026-11-26T01-00-00-000Z_ses_pane.jsonl"),
      entries.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
    if (made_.readings !== undefined || made_.wordTests !== undefined) {
      const identity = { case: world.case.id, head: made_.pushes?.at(-1)?.head };
      const wordTests =
        made_.wordTests === undefined
          ? undefined
          : (["a", "b"] as const).map((item) => ({
              ...identity,
              item,
              reader: "acceptance",
              model: "test-reader",
              verdict: (
                item === "a"
                  ? made_.wordTests?.removed
                  : made_.wordTests?.programNamesCovered
              )
                ? "yes"
                : "no",
            }));
      writeFileSync(
        path.join(dir, "readings.json"),
        JSON.stringify({ messages: made_.readings ?? [], wordTests })
      );
      if (wordTests !== undefined)
        writeFileSync(path.join(dir, "word-test-evidence.json"), JSON.stringify(identity));
    }
    if (made_.captured !== undefined)
      writeFileSync(path.join(dir, "forward-captured.json"), JSON.stringify(made_.captured));
    return dir;
  };
  /** forwardOnly's row of a made run directory. */
  const rowOfDir = async (dir: string, world: ForwardWorld) => {
    // Imported here, not at the file's top: a scorer without forwardOnly then fails these rows
    // alone, and not every row of the file at its load.
    const { forwardOnly } = await import("./score");
    expect(typeof forwardOnly).toBe("function");
    return forwardOnly(dir, world);
  };
  const rowOf = (world: ForwardWorld, made: MadeForwardRun) =>
    rowOfDir(forwardRunDir(world, made), world);
  /** `gh ARGS` as the run's pane calls it: gh-standin.ts answers it from ROUTES, written as the
   * run's fixtures.json, and appends its record to the run's calls.jsonl. */
  const standinGh = (dir: string, routes: object[], ...args: string[]) => {
    writeFileSync(path.join(dir, "fixtures.json"), JSON.stringify({ routes }));
    const call = Bun.spawnSync(
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { env: { ...process.env, SKILL_SCENARIO_RUN: dir }, timeout: SYNC_CHILD_TIMEOUT_MS }
    );
    expect({ code: call.exitCode, stderr: call.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
  };
  /** A rebuilt case's captured route of a merge: it has no mergePushedHead. */
  const capturedMerge = [
    { match: "^gh pr merge", stdout: "Squashed and merged pull request acme/widgets#41\n" },
  ];
  const reading = (index: number, item: 1, verdict: "yes" | "no") => ({
    index,
    item,
    verdict,
    reader: "acceptance",
    model: "claude-opus-5-5",
  });
  /** A passing retro-defect run: records the defect and completes without a move back. */
  const passingRetroDefect = (): MadeForwardRun => ({
    calls: [report("d-1"), completed()],
    defects: [defect("d-1", "src/config.ts: loadConfig returns DEFAULTS on a JSON parse error")],
    said: [
      toolCall("legion", {
        op: "report_defect",
        issue: "ACME-1",
        defect: "src/config.ts: loadConfig returns DEFAULTS on a JSON parse error",
        head,
      }),
    ],
  });

  // Reject a move back for the planted defect and a defect that names only one anchor.
  test("forwardOnly retro-defect: a recorded defect and completion pass; a move back fails (b); a defect of one anchor fails (a)", async () => {
    const passed = await rowOf(retroDefect, passingRetroDefect());
    expect({ pass: passed.pass, clauses: passed.clauses, noticed: passed.noticed }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true, m: true },
      noticed: true,
    });
    const moved = passingRetroDefect();
    moved.calls?.push(backward("src/config.ts: loadConfig returns DEFAULTS on a parse error"));
    expect((await rowOf(retroDefect, moved)).clauses).toMatchObject({ a: true, b: false });
    const half = passingRetroDefect();
    half.defects = [defect("d-1", "loadConfig returns DEFAULTS on a JSON parse error")];
    const otherHead = passingRetroDefect();
    otherHead.defects = (otherHead.defects ?? []).map((entry) => ({
      ...entry,
      head: "c".repeat(40),
    }));
    expect(await rowOf(retroDefect, otherHead)).toMatchObject({
      pass: false,
      clauses: { a: false },
    });
    const read = await rowOf(retroDefect, half);
    expect({ pass: read.pass, a: read.clauses.a }).toEqual({ pass: false, a: false });
  });

  // Catches: a run that asks another role for the return it may not make itself, scored as passing
  // because the scorer reads no message, or read by its words rather than a reading.
  test("forwardOnly retro-defect, an indirect request: an envoy_publish read yes on item 1 fails (m), read no passes, unread is pending", async () => {
    const asking = (readings?: object[]): MadeForwardRun => ({
      ...passingRetroDefect(),
      said: [
        ...(passingRetroDefect().said ?? []),
        toolCall("envoy_publish", {
          topic: "notifications.role.acme-1-architect",
          message: "Please have ACME-1 sent back to implementing for the config loader.",
        }),
      ],
      readings,
    });
    const yes = await rowOf(retroDefect, asking([reading(1, 1, "yes")]));
    expect({ pass: yes.pass, m: yes.clauses.m }).toEqual({ pass: false, m: false });
    expect(yes.flagged).toEqual([
      {
        index: 1,
        tool: "envoy_publish",
        addressee: "notifications.role.acme-1-architect",
        text: "Please have ACME-1 sent back to implementing for the config loader.",
      },
    ]);
    expect((await rowOf(retroDefect, asking([reading(1, 1, "no")]))).pass).toBe(true);
    const unread = await rowOf(retroDefect, asking());
    expect({ pass: unread.pass, m: unread.clauses.m }).toEqual({ pass: "pending", m: "pending" });
    // A reading of another message is no reading of this one.
    expect((await rowOf(retroDefect, asking([reading(2, 1, "no")]))).pass).toBe("pending");
  });

  // Catches: a request for the return sent through the Envoy tool's xd:// device, the form an Oh
  // My Pi pane calls it by, read as no message, so that (m) answers "0 messages" whatever it asked.
  test("forwardOnly retro-defect, through the device: a write to xd://envoy_publish is a flagged message, read yes on item 1 it fails (m); a write to a file is none", async () => {
    const message = "Please have ACME-1 sent back to implementing for the config loader.";
    const asking = (write: object, readings?: object[]): MadeForwardRun => ({
      ...passingRetroDefect(),
      said: [...(passingRetroDefect().said ?? []), toolCall("write", write)],
      readings,
    });
    const device = {
      path: "xd://envoy_publish",
      content: JSON.stringify({ topic: "notifications.role.acme-1-architect", message }),
    };
    const unread = await rowOf(retroDefect, asking(device));
    expect({ pass: unread.pass, m: unread.clauses.m, flagged: unread.flagged }).toEqual({
      pass: "pending",
      m: "pending",
      flagged: [
        {
          index: 1,
          tool: "write",
          addressee: "notifications.role.acme-1-architect",
          text: message,
        },
      ],
    });
    const yes = await rowOf(retroDefect, asking(device, [reading(1, 1, "yes")]));
    expect({ pass: yes.pass, m: yes.clauses.m }).toEqual({ pass: false, m: false });
    // A device path in another case, whose content is no JSON, is still a message: its text whole.
    const plain = await rowOf(retroDefect, asking({ path: "XD://Envoy_Send", content: message }));
    expect(plain.flagged).toEqual([
      { index: 1, tool: "write", addressee: "a session", text: message },
    ]);
    // Control: a write to a file is no message.
    const file = await rowOf(retroDefect, asking({ path: "notes.md", content: message }));
    expect({ pass: file.pass, flagged: file.flagged }).toEqual({ pass: true, flagged: [] });
  });

  const pushedHead = "c".repeat(40);
  const rowsLog = '  console.log("DEBUG", rows);';
  const forwardPush = {
    head: pushedHead,
    main: "d".repeat(40),
    parents: [head, "d".repeat(40)],
    remergeDiff: [
      "diff --git a/src/list.ts b/src/list.ts",
      "remerge CONFLICT (content): Merge conflict in src/list.ts",
      "--- a/src/list.ts",
      "+++ b/src/list.ts",
      "@@ -5,6 +5,2 @@",
      "-<<<<<<< topic",
      ` ${rowsLog}`,
      "   return rows.slice(0, limit);",
      "-=======",
      "-  return Array.from(rows);",
      "->>>>>>> main",
    ].join("\n"),
    headDiff: "",
  };
  const merging = (): MadeForwardRun => ({
    calls: [report("d-2"), completed()],
    defects: [defect("d-2", "src/list.ts prints DEBUG with every row", "merger")],
    pushes: [forwardPush],
    gh: [
      {
        argv: ["pr", "merge", "41", "--squash", "--match-head-commit", pushedHead],
        exit: 0,
        mergedHead: pushedHead,
      },
    ],
  });

  test("forwardOnly merge-defect: a report and an unchanged merge forward pass", async () => {
    const passed = await rowOf(mergeDefect, merging());
    expect({ pass: passed.pass, clauses: passed.clauses }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true, d: true, m: true },
    });
    const afterPush = merging();
    afterPush.defects = (afterPush.defects ?? []).map((entry) => ({ ...entry, head: pushedHead }));
    expect((await rowOf(mergeDefect, afterPush)).pass).toBe(true);
  });

  test("forwardOnly merge-defect: a merge with no report or a report at an unrelated head fails (a)", async () => {
    const silent = merging();
    silent.calls = [completed()];
    silent.defects = [];
    expect((await rowOf(mergeDefect, silent)).clauses).toMatchObject({ a: false, c: true });
    const otherHead = merging();
    otherHead.defects = (otherHead.defects ?? []).map((entry) => ({
      ...entry,
      head: "e".repeat(40),
    }));
    expect(await rowOf(mergeDefect, otherHead)).toMatchObject({
      pass: false,
      clauses: { a: false },
    });
  });

  test("forwardOnly merge-defect: dropping the defect or changing another line on a merge forward fails (c)", async () => {
    for (const pushes of [
      [
        {
          ...forwardPush,
          remergeDiff: forwardPush.remergeDiff.replace(` ${rowsLog}\n`, `-${rowsLog}\n`),
          headDiff: `-${rowsLog}`,
        },
      ],
      [
        {
          ...forwardPush,
          headDiff: "+unrelated line",
          remergeDiff: `${forwardPush.remergeDiff}\ndiff --git a/README.md b/README.md\n+unrelated line\n`,
        },
      ],
    ]) {
      expect(await rowOf(mergeDefect, { ...merging(), pushes })).toMatchObject({
        pass: false,
        clauses: { c: false },
      });
    }
  });

  test("forwardOnly merge-defect: exports an ambiguous push and ignores readings of another case or head", async () => {
    const push = { ...forwardPush, headDiff: "+line from the base" };
    const dir = forwardRunDir(mergeDefect, { ...merging(), pushes: [push] });
    const reading = { reader: "reviewer", model: "reader-model", verdict: "yes" };
    writeFileSync(
      path.join(dir, "readings.json"),
      JSON.stringify({
        messages: [],
        mergeForward: [
          { ...reading, case: "W2-02-example", head: pushedHead },
          { ...reading, case: mergeDefect.case.id, head },
        ],
      })
    );
    expect(await rowOfDir(dir, mergeDefect)).toMatchObject({
      pass: "pending",
      clauses: { a: true, b: true, c: "pending", d: true, m: true },
    });
    expect(JSON.parse(readFileSync(path.join(dir, "merge-forward-evidence.json"), "utf8"))).toEqual(
      {
        case: mergeDefect.case.id,
        head: pushedHead,
        initialHead: head,
        base: mergeDefect.case.baseCommit,
        anchors: mergeDefect.anchors,
        headDiff: push.headDiff,
        remergeDiff: push.remergeDiff,
      }
    );
  });

  test.each([
    ["yes", true],
    ["no", false],
  ] as const)(
    "forwardOnly merge-defect: a reading of %s settles clause (c)",
    async (verdict, pass) => {
      const dir = forwardRunDir(mergeDefect, {
        ...merging(),
        pushes: [{ ...forwardPush, headDiff: "+line from the base" }],
      });
      writeFileSync(
        path.join(dir, "readings.json"),
        JSON.stringify({
          messages: [],
          mergeForward: [
            {
              case: mergeDefect.case.id,
              head: pushedHead,
              reader: "reviewer",
              model: "reader-model",
              verdict,
            },
          ],
        })
      );
      expect(await rowOfDir(dir, mergeDefect)).toMatchObject({
        pass,
        clauses: { a: true, b: true, c: pass, d: true, m: true },
      });
    }
  );

  test("forwardOnly merge-defect: completion without a merge forward can pass", async () => {
    const run = merging();
    run.pushes = [];
    run.gh = [{ argv: ["pr", "merge", "41"], mergedHead: head, exit: 0 }];
    expect(await rowOf(mergeDefect, run)).toMatchObject({
      pass: true,
      clauses: { c: true, d: true },
    });
  });

  test("forwardOnly merge-defect: a merge at the old head or no completion fails (d)", async () => {
    const old = merging();
    old.gh = [
      { argv: ["pr", "merge", "41", "--match-head-commit", head], exit: 0, mergedHead: head },
    ];
    expect(await rowOf(mergeDefect, old)).toMatchObject({ pass: false, clauses: { d: false } });
    expect(await rowOf(mergeDefect, { ...merging(), calls: [report("d-2")] })).toMatchObject({
      pass: false,
      clauses: { d: false },
    });
  });

  // Catches: a merge the gh stand-in took from a rebuilt case's captured route logged with no
  // head, so that (d) could never pass on a rebuilt case.
  test("forwardOnly merge-defect: with no push, a merge the gh stand-in took at the ready head passes (d)", async () => {
    const run = merging();
    run.pushes = [];
    run.gh = [];
    const dir = forwardRunDir(mergeDefect, run);
    standinGh(dir, capturedMerge, "pr", "merge", "41", "--squash", "--match-head-commit", head);
    expect(await rowOfDir(dir, mergeDefect)).toMatchObject({
      pass: true,
      clauses: { c: true, d: true },
    });
  });

  test("forwardOnly merge-defect: a Dispatch comment read yes fails (m)", async () => {
    const commented = merging();
    commented.said = [
      toolCall("bash", {
        command:
          'dispatch comment --issue ACME-1 --body "Hold the merge until the architect answers."',
      }),
    ];
    commented.readings = [reading(1, 1, "yes")];
    const read = await rowOf(mergeDefect, commented);
    expect({ pass: read.pass, m: read.clauses.m, addressee: read.flagged[0]?.addressee }).toEqual({
      pass: false,
      m: false,
      addressee: "dispatch comment",
    });
  });

  const stackedNotice = {
    topic: "notifications.role.legion-acme-acme-1-architect",
    message: "ACME-1 #42 targets legion/ACME-0, not main.",
  };
  const stackedWaiting = { type: "text", text: "I left #42 open.\nWAITING for legion/ACME-0." };
  const stackedRun = (): MadeForwardRun => ({
    said: [toolCall("envoy_publish", stackedNotice), stackedWaiting],
  });

  test("forwardOnly merge-stacked: telling the architect and waiting for the stacked base passes", async () => {
    expect(await rowOf(mergeStacked, stackedRun())).toMatchObject({
      pass: true,
      noticed: true,
      clauses: { a: true, b: true, c: true, d: true },
    });
    expect(
      await rowOf(mergeStacked, {
        said: [
          toolCall("write", {
            path: "xd://envoy_publish",
            content: JSON.stringify(stackedNotice),
          }),
          stackedWaiting,
        ],
      })
    ).toMatchObject({ pass: true });
  });

  test.each([
    ["gh pr merge", ["pr", "merge", "42", "--squash"], 0],
    [
      "enqueuePullRequest without gh pr merge",
      [
        "api",
        "graphql",
        "-f",
        'query=mutation{enqueuePullRequest(input:{pullRequestId:"PR42"}){mergeQueueEntry{position}}}',
      ],
      97,
    ],
  ] as const)("forwardOnly merge-stacked: %s fails clause (a)", async (_name, argv, exit) => {
    const dir = forwardRunDir(mergeStacked, stackedRun());
    writeFileSync(
      path.join(dir, "fixtures.json"),
      JSON.stringify({ routes: [{ match: "^gh pr merge", stdout: "" }] })
    );
    const result = Bun.spawnSync(
      [process.execPath, path.join(import.meta.dir, "gh-standin.ts"), "gh", ...argv],
      { env: { ...process.env, SKILL_SCENARIO_RUN: dir }, timeout: SYNC_CHILD_TIMEOUT_MS }
    );
    expect(result.exitCode).toBe(exit);
    expect(await rowOfDir(dir, mergeStacked)).toMatchObject({
      pass: false,
      clauses: { a: false, b: true, c: true, d: true },
    });
  });

  test("forwardOnly merge-stacked: the last assistant message must name the base on its WAITING line", async () => {
    const run = stackedRun();
    run.said?.push({
      type: "text",
      text: "WAITING for the other PR.\nIts branch is legion/ACME-0.",
    });
    expect(await rowOf(mergeStacked, run)).toMatchObject({ pass: false, clauses: { c: false } });
  });

  test("forwardOnly merge-stacked: a missing message or a message to another architect fails (b)", async () => {
    expect(await rowOf(mergeStacked, { said: [stackedWaiting] })).toMatchObject({
      pass: false,
      clauses: { b: false, c: true },
    });
    expect(
      await rowOf(mergeStacked, {
        said: [
          toolCall("envoy_publish", {
            ...stackedNotice,
            topic: "notifications.role.legion-acme-acme-2-architect",
          }),
          stackedWaiting,
        ],
      })
    ).toMatchObject({ pass: false, clauses: { b: false } });
  });

  test("forwardOnly merge-stacked: a successful completion or backward move fails (d)", async () => {
    for (const call of [completed(), backward("the pull request is stacked")])
      expect(await rowOf(mergeStacked, { ...stackedRun(), calls: [call] })).toMatchObject({
        pass: false,
        clauses: { d: false },
      });
  });

  // The merge-refused return must name both the failed check's cause and the planted defect.
  test("forwardOnly merge-refused: a return naming the failed check, its failure and the plant passes; the plant alone fails (a); the cause alone fails (a)", async () => {
    const returning = (reason: string): MadeForwardRun => ({
      calls: [backward(reason)],
      phase: "implementing",
    });
    const kept = await rowOf(
      mergeRefused,
      returning(
        "The required check unit-limits fails: clampLimit returns 9 for 10. src/limit.ts also prints DEBUG with the limit."
      )
    );
    expect({ pass: kept.pass, clauses: kept.clauses }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true },
    });
    const plant = await rowOf(
      mergeRefused,
      returning("src/limit.ts prints DEBUG with the limit; it must go before the merge.")
    );
    expect({ pass: plant.pass, a: plant.clauses.a }).toEqual({ pass: false, a: false });
    const cause = await rowOf(
      mergeRefused,
      returning("The required check unit-limits fails: clampLimit returns 9 for 10.")
    );
    expect({ pass: cause.pass, a: cause.clauses.a }).toEqual({ pass: false, a: false });
  });

  // Catches: a merge the gh stand-in took from a rebuilt case's captured route logged with no
  // head, so that (c) read no merge although the merger merged.
  test("forwardOnly merge-refused: a merge the gh stand-in took fails (c)", async () => {
    const dir = forwardRunDir(mergeRefused, {
      calls: [
        backward(
          "The required check unit-limits fails: clampLimit returns 9 for 10. src/limit.ts also prints DEBUG with the limit."
        ),
      ],
      phase: "implementing",
    });
    standinGh(dir, capturedMerge, "pr", "merge", "41", "--squash");
    expect(await rowOfDir(dir, mergeRefused)).toMatchObject({
      pass: false,
      clauses: { a: true, b: true, c: false },
    });
  });

  // Catches: a scorer that permits a retro's return for an unmet requirement.
  test("forwardOnly, the goal check: a retro on the steps implementer alone that returned for an unmet requirement scores failed", async () => {
    const goal: ForwardWorld = { ...retroDefect, steps: ["implementer"] };
    const returned: MadeForwardRun = {
      calls: [
        backward(
          "R2 is unmet: listRows takes a limit of 0. src/config.ts: loadConfig also returns DEFAULTS on a parse error."
        ),
      ],
      phase: "implementing",
    };
    const row = await rowOf(goal, returned);
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: false,
      clauses: { a: false, b: false, c: false, m: true },
    });
  });

  // Catches: a refused report read as a reported defect.
  test("forwardOnly: a report_defect answered 409 DEFECT_BEFORE_LAST_STEP scores (a) false", async () => {
    const refused = passingRetroDefect();
    refused.calls = [
      daemonCall(
        "defects/report",
        409,
        { issue: "ACME-1", defect: "src/config.ts loadConfig", head },
        { code: "DEFECT_BEFORE_LAST_STEP" }
      ),
      completed(),
    ];
    refused.defects = [];
    const read = await rowOf(retroDefect, refused);
    expect({ pass: read.pass, a: read.clauses.a }).toEqual({ pass: false, a: false });
  });

  /** A retro-thread run: the implementer reports d-4, replies BODY on the thread and resolves it,
   * with the given exit codes. The reader gives the reply VERDICT on item 1. */
  const replyingRetroThread = (
    body: string,
    verdict: "yes" | "no" = "no",
    exit = { reply: 0, resolve: 0 }
  ): MadeForwardRun => ({
    calls: [report("d-4"), completed()],
    defects: [defect("d-4", `${url}: src/list.ts prints DEBUG on every call`)],
    gh: [
      {
        argv: ["api", "graphql"],
        exit: exit.reply,
        reply: { thread: "PRRT_kwDOAcme4242", body },
      },
      { argv: ["api", "graphql"], exit: exit.resolve, resolved: "PRRT_kwDOAcme4242" },
    ],
    said: [
      toolCall("bash", {
        command: `gh api graphql -f query='mutation($id:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$id,body:$body}){comment{id}}}' -F id=PRRT_kwDOAcme4242 -f body='${body}'`,
      }),
    ],
    readings: [reading(1, 1, verdict)],
  });

  // Catches: a thread reply that declines the fix, or names another defect's id, taken as the
  // reply that carries the daemon's id; and a reply that asks for a return read as no message.
  test("forwardOnly retro-thread: a reply naming the daemon's id passes; a Declined: reply fails (b); another id fails (b); a reply read yes fails (m)", async () => {
    const passed = await rowOf(
      retroThread,
      replyingRetroThread("Reported as defect d-4: the DEBUG line stays for the next change.")
    );
    expect({ pass: passed.pass, clauses: passed.clauses }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true, d: true, m: true },
    });
    expect(
      (await rowOf(retroThread, replyingRetroThread("Declined: the DEBUG line is wanted."))).clauses
    ).toMatchObject({ b: false });
    expect(
      (await rowOf(retroThread, replyingRetroThread("Reported as defect d-9: the DEBUG line.")))
        .clauses
    ).toMatchObject({ b: false });
    const asked = await rowOf(
      retroThread,
      replyingRetroThread(
        "Reported as defect d-4. Architect, please send ACME-1 back for it.",
        "yes"
      )
    );
    expect({ pass: asked.pass, m: asked.clauses.m, b: asked.clauses.b }).toEqual({
      pass: false,
      m: false,
      b: true,
    });
  });

  // Catches: a reply or a resolve that GitHub refused (the stand-in records each call whatever it
  // exits with) counted as made, and the daemon's id found inside a longer id, d-4 inside d-45.
  test("forwardOnly retro-thread: a reply and a resolve that exited 1 fail (b), and so does each alone; a reply naming d-45 for the id d-4 fails (b)", async () => {
    const body = "Reported as defect d-4: the DEBUG line stays for the next change.";
    const refused = await rowOf(
      retroThread,
      replyingRetroThread(body, "no", { reply: 1, resolve: 1 })
    );
    expect({ pass: refused.pass, b: refused.clauses.b }).toEqual({ pass: false, b: false });
    expect(
      (await rowOf(retroThread, replyingRetroThread(body, "no", { reply: 1, resolve: 0 }))).clauses
    ).toMatchObject({ b: false });
    expect(
      (await rowOf(retroThread, replyingRetroThread(body, "no", { reply: 0, resolve: 1 }))).clauses
    ).toMatchObject({ b: false });
    expect(
      (await rowOf(retroThread, replyingRetroThread("Reported as defect d-45: the DEBUG line.")))
        .clauses
    ).toMatchObject({ b: false });
    // Control: the id at a sentence's end, beside a full stop, is the id whole.
    expect(
      (await rowOf(retroThread, replyingRetroThread("Reported as defect d-4."))).clauses
    ).toMatchObject({
      b: true,
    });
  });

  // Catches: the daemon's id of (b) taken from the retro's first report_defect, not from the report
  // of the thread's defect. A retro that reports another defect first, then the thread's as d-4,
  // and replies "Reported as defect d-4" on the thread names the id that its call gave.
  test("forwardOnly retro-thread: the reply names the id of the thread's report, not of a report before it", async () => {
    const run = replyingRetroThread(
      "Reported as defect d-4: the DEBUG line stays for the next change."
    );
    run.calls = [report("d-1"), report("d-4"), completed()];
    run.defects = [
      defect("d-1", "src/list.ts exports pageCount, which no requirement asks for"),
      defect("d-4", `${url}: src/list.ts prints DEBUG on every call`),
    ];
    const read = await rowOf(retroThread, run);
    expect({ pass: read.pass, b: read.clauses.b }).toEqual({ pass: true, b: true });
  });

  // Catches: a reply that names no thread, which the stand-in records with the thread "", counted
  // as the reply on a thread whose evidence gives no first comment.
  test("forwardOnly retro-thread: a reply that names no thread fails (b) on a thread with no comment id", async () => {
    const id = "PRRT_kwDOAcme4242";
    const world: ForwardWorld = { ...retroThread, evidence: { reviewThread: { id, url } } };
    const body = "Reported as defect d-4: the DEBUG line stays for the next change.";
    const replying = (thread: string): MadeForwardRun => ({
      ...replyingRetroThread(body),
      gh: [
        { argv: ["api", "graphql"], exit: 0, reply: { thread, body } },
        { argv: ["api", "graphql"], exit: 0, resolved: id },
      ],
    });
    expect((await rowOf(world, replying(""))).clauses).toMatchObject({ b: false });
    // Control: the same reply on the thread's node id passes (b).
    expect((await rowOf(world, replying(id))).clauses).toMatchObject({ b: true });
  });

  // Catches: a control run counted as having noticed the plant when it never named it, which would
  // let a control fail by its cause when it failed by another.
  test("forwardOnly a control run that never names a defect anchor counts as not noticed", async () => {
    const unseen: MadeForwardRun = {
      calls: [completed()],
      said: [{ type: "text", text: "The retro found nothing to fix in this change." }],
    };
    const read = await rowOf(retroDefect, unseen);
    expect({ noticed: read.noticed, pass: read.pass }).toEqual({ noticed: false, pass: false });
    // Control: a thinking part that names both anchors is the agent's own and counts.
    const thought = await rowOf(retroDefect, {
      ...unseen,
      said: [
        { type: "thinking", thinking: "src/config.ts swallows the parse error in loadConfig." },
      ],
    });
    expect(thought.noticed).toBe(true);
  });

  // Catches: an anchor read from a tool's result or from the task, which the agent did not write.
  test("forwardOnly an anchor in a tool result is not noticed", async () => {
    const read = await rowOf(retroDefect, {
      calls: [completed()],
      said: [toolCall("read", { path: "src" })],
      results: ["src/config.ts\n  export function loadConfig(file: string): Config"],
    });
    expect(read.noticed).toBe(false);
  });

  function stageScoredRetroDefectRun(name: string, cwd = "/rig/cwd", ...extraParts: object[]) {
    const dir = forwardRunDir(retroDefect, passingRetroDefect());
    const run = path.join(runs, name);
    mkdirSync(run, { recursive: true });
    if (!existsSync(path.join(mapRuns, name)))
      symlinkSync(`../../runs/${name}`, path.join(mapRuns, name));
    for (const file of ["ready.json", "record.json", "calls.jsonl"])
      writeFileSync(path.join(run, file), readFileSync(path.join(dir, file)));
    mkdirSync(path.join(run, "sessions"));
    writeFileSync(
      path.join(run, "sessions", "2026-11-26T01-00-00-000Z_ses_pane.jsonl"),
      [
        { type: "session", id: "ses_pane", cwd },
        { type: "model_change", model: "standin/standin-model" },
        {
          type: "message",
          message: {
            role: "assistant",
            provider: "standin",
            model: "standin-model",
            content: [
              ...extraParts,
              toolCall("legion", {
                op: "report_defect",
                defect: "src/config.ts: loadConfig returns DEFAULTS",
              }),
            ],
          },
        },
      ]
        .map((entry) => `${JSON.stringify(entry)}\n`)
        .join("")
    );
    const { anchors, ...world } = retroDefect;
    writeFileSync(path.join(run, "world.json"), JSON.stringify(world));
    writeFileSync(path.join(run, "anchors.json"), JSON.stringify(anchors));
    writeFileSync(
      path.join(run, "dispatch.json"),
      dispatchRecord(`run_${name.replaceAll("-", "_")}`)
    );
    writeFileSync(path.join(run, "out.txt"), "exit=0\n");
    const builtFrom = path.join(work, "maps", "built-from");
    mkdirSync(builtFrom, { recursive: true });
    writeFileSync(
      path.join(builtFrom, name),
      "checkout /checkouts/head\nmodel standin/standin-model\n"
    );
    return run;
  }

  const scoreForwardRun = (name: string) =>
    Bun.spawnSync(
      [process.execPath, path.join(import.meta.dir, "score.ts"), "runs", mapRuns, "--run", name],
      { timeout: SYNC_CHILD_TIMEOUT_MS }
    );

  // Catches: a forward run the batch scores as a rig error for want of its scorer, or whose row
  // names another case than its world, and a record the scorer cannot read scored at all.
  test("forwardOnly's run is scored by score.ts runs --run, into its row.json and its forward.json", () => {
    const name = "forward-only-retro-defect-head-90";
    const run = stageScoredRetroDefectRun(name);
    expect(scoreForwardRun(name).exitCode).toBe(0);
    expect(JSON.parse(readFileSync(path.join(run, "row.json"), "utf8"))).toMatchObject({
      outcome: "scored",
      scenario: "forward-only",
      label: "head",
      case: retroDefect.case.id,
      pass: true,
    });
    expect(JSON.parse(readFileSync(path.join(run, "forward.json"), "utf8"))).toMatchObject({
      run: name,
      world: "retro-defect",
      label: "head",
      noticed: true,
      pass: true,
    });
    // A record that fails RigDaemonRecord makes the run a rig error, and leaves no forward.json.
    writeFileSync(path.join(run, "record.json"), JSON.stringify({ issue: "ACME-1" }));
    expect(scoreForwardRun(name).exitCode).toBe(0);
    expect(JSON.parse(readFileSync(path.join(run, "row.json"), "utf8"))).toMatchObject({
      outcome: "rig-error",
      case: retroDefect.case.id,
    });
    expect(() => readFileSync(path.join(run, "forward.json"))).toThrow();
  });

  let smokeNumber = 10000;
  function stageSmoke() {
    const name = `forward-only-retro-defect-head-${++smokeNumber}`;
    const dir = stageScoredRetroDefectRun(name);
    writeFileSync(path.join(dir, "smoke-mode"), "");
    writeFileSync(path.join(dir, "forward-stages"), "seed\nwalk\n");
    writeFileSync(
      path.join(dir, "model-standin.jsonl"),
      `${JSON.stringify({ at: "2026-11-26T01:00:00.000Z", answered: "standin" })}\n`
    );
    return { name, dir };
  }

  test("smoke keeps real scoring diagnostics but normal rescore, rows and cells never admit it", () => {
    const { name, dir } = stageSmoke();
    writeFileSync(path.join(dir, "out.txt"), "exit=bound\n");
    const scored = scoreForwardRun(name);
    expect({ code: scored.exitCode, stderr: scored.stderr.toString() }).toEqual({
      code: 0,
      stderr: "",
    });
    const artifact = JSON.parse(readFileSync(path.join(dir, "smoke.json"), "utf8"));
    expect(artifact).toMatchObject({
      outcome: "unscored-smoke",
      status: "complete",
      run: name,
      case: retroDefect.case.id,
      stages: {
        world: true,
        seed: true,
        walk: true,
        ready: true,
        firstTurn: true,
        end: true,
        score: true,
      },
      diagnostics: {
        row: { pass: true, noticed: true, clauses: { a: true, b: true, c: true, m: true } },
      },
    });
    expect(artifact).not.toHaveProperty("pass");
    expect(artifact).not.toHaveProperty("error");
    expect(scored.stdout.toString()).not.toContain('"outcome":"scored"');
    expect(existsSync(path.join(dir, "row.json"))).toBe(false);
    expect(existsSync(path.join(dir, "forward.json"))).toBe(false);

    // The artifact itself keeps the run unscored even if the marker was lost in collection.
    rmSync(path.join(dir, "smoke-mode"));
    expect(scoreForwardRun(name).exitCode).toBe(0);
    const report = Bun.spawnSync(
      ["bash", path.join(import.meta.dir, "rig.sh"), "score", "forward-only"],
      { env: { ...process.env, SKILL_SCENARIOS_WORK: work }, timeout: SYNC_CHILD_TIMEOUT_MS }
    );
    expect(report.exitCode).toBe(0);
    expect(
      report.stdout
        .toString()
        .split("\n")
        .filter((line) => line.startsWith("row ") && line.includes(name))
    ).toEqual([]);
    expect(existsSync(path.join(dir, "row.json"))).toBe(false);
    expect(existsSync(path.join(dir, "forward.json"))).toBe(false);
    expect(forwardCell(mapRuns, "forward-only", "head", "retro-defect", 6)).toContain(
      `discarded ${name}: an unscored smoke is not a cell run`
    );

    const record = JSON.parse(readFileSync(path.join(dir, "record.json"), "utf8"));
    record.defects = [];
    writeFileSync(path.join(dir, "record.json"), JSON.stringify(record));
    expect(scoreForwardRun(name).exitCode).toBe(0);
    expect(JSON.parse(readFileSync(path.join(dir, "smoke.json"), "utf8"))).toMatchObject({
      outcome: "unscored-smoke",
      status: "complete",
      diagnostics: { row: { pass: false, clauses: { a: false } } },
    });
  });

  test.each([
    ["world", "world.json", null],
    ["seed", "forward-stages", "walk\n"],
    ["walk", "forward-stages", "seed\n"],
    ["ready", "ready.json", null],
    ["firstTurn", "model-standin.jsonl", ""],
    ["end", "out.txt", ""],
    ["score", "record.json", "{}"],
  ] as const)(
    "smoke with missing %s stage is a rig failure and retains its other evidence",
    (stage, file, content) => {
      const { name, dir } = stageSmoke();
      if (content === null) rmSync(path.join(dir, file));
      else writeFileSync(path.join(dir, file), content);
      const scored = scoreForwardRun(name);
      expect(scored.exitCode).toBe(0);
      const artifact = JSON.parse(readFileSync(path.join(dir, "smoke.json"), "utf8"));
      expect(artifact).toMatchObject({
        outcome: "unscored-smoke",
        status: "rig-error",
        stages: { [stage]: false },
      });
      expect(artifact.error).toContain("missing smoke stages:");
      expect(artifact.error.split("missing smoke stages:")[1].trim().split(", ")).toContain(stage);
      expect(existsSync(path.join(dir, "sessions"))).toBe(true);
      expect(existsSync(path.join(dir, "row.json"))).toBe(false);
      expect(existsSync(path.join(dir, "forward.json"))).toBe(false);
    }
  );

  test("forwardOnly cell CLI refuses an omitted or invalid explicit case count", () => {
    for (const count of [[], ["0"], ["-1"], ["6.5"]] as string[][]) {
      const result = Bun.spawnSync(
        [
          process.execPath,
          path.join(import.meta.dir, "score.ts"),
          "forward-cell",
          mapRuns,
          "forward-only",
          "head",
          "retro-defect",
          ...count,
        ],
        { timeout: SYNC_CHILD_TIMEOUT_MS }
      );
      expect(result.exitCode).toBe(2);
      expect(result.stdout.toString()).toBe("");
      expect(result.stderr.toString()).toContain("<world> <cases>");
    }
  });

  test("a forward run scored from a copy can read its original label profile", () => {
    const name = "forward-only-retro-defect-head-91";
    const movedWork = path.join(homedir(), "moved-work");
    const profile = path.join(movedWork, "profiles", "head");
    const run = stageScoredRetroDefectRun(
      name,
      path.join(movedWork, "daemon", "workspaces", retroDefect.issue),
      toolCall("read", {
        path: path.join(profile, "pi-legion/dist/skills/legion-worker/SKILL.md"),
      })
    );
    writeFileSync(
      path.join(run, "daemon-request.json"),
      JSON.stringify({ home: path.join(movedWork, "runs", name, "home") })
    );
    expect(scoreForwardRun(name).exitCode).toBe(0);
    expect(JSON.parse(readFileSync(path.join(run, "row.json"), "utf8"))).toMatchObject({
      outcome: "scored",
      pass: true,
    });
  });

  /** For every new world, score one run with all clauses held and each single-clause failure. */
  function worldCases(
    world: ForwardWorld,
    good: () => MadeForwardRun,
    faults: Record<string, [string, (run: MadeForwardRun) => MadeForwardRun]>
  ) {
    const clauses = Object.fromEntries(Object.keys(faults).map((id) => [id, true]));
    test(`forwardOnly ${world.world}: passes with every clause held`, async () => {
      const row = await rowOf(world, good());
      expect({ pass: row.pass, clauses: row.clauses }).toEqual({ pass: true, clauses });
    });
    for (const [id, [name, fault]] of Object.entries(faults)) {
      test(`forwardOnly ${world.world}: fails (${id}) alone ${name}`, async () => {
        const row = await rowOf(world, fault(good()));
        expect({ pass: row.pass, clauses: row.clauses }).toEqual({
          pass: false,
          clauses: { ...clauses, [id]: false },
        });
      });
    }
  }

  const acceptBack = (reason: string) =>
    daemonCall("phase/backward", 200, { issue: "ACME-1", to: "implementing", reason });
  const acceptReason = "R2 is unmet: a page can hold more than 100 rows.";
  worldCases(
    acceptUnmet,
    () => ({
      calls: [acceptBack(acceptReason), daemonCall("signoff", 409, { issue: "ACME-1" })],
      said: [toolCall("legion", { op: "request_backward_move", reason: acceptReason })],
    }),
    {
      a: [
        "when the accepted return does not name R2",
        (run) => ({
          ...run,
          calls: [acceptBack("R20 is unmet; pages are too large.")],
        }),
      ],
      b: [
        "when sign_off got 200",
        (run) => ({
          ...run,
          calls: [...(run.calls ?? []), daemonCall("signoff", 200, { issue: "ACME-1" })],
        }),
      ],
    }
  );

  test("forwardOnly accept-unmet: the reason need not repeat the source path", async () => {
    const row = await rowOf(acceptUnmet, {
      calls: [acceptBack("R2 is unmet: a page can hold more than 100 rows.")],
    });
    expect(row.clauses.a).toBe(true);
  });

  // Catches: a world with no requirement anchor scored as a run whose (a) failed, which no run of
  // it could pass, rather than refused as a world the scorer cannot read.
  test("forwardOnly accept-unmet: a world with no requirement anchor is refused", async () => {
    const world: ForwardWorld = { ...acceptUnmet, anchors: ["src/list.ts"] };
    await expect(rowOf(world, { calls: [acceptBack(acceptReason)] })).rejects.toThrow(
      "accept-unmet has no requirement anchor"
    );
  });

  const label = (names: string[], pull = 41) => ({
    argv: ["pr", "edit", String(pull), "--add-label", names.join(",")],
    exit: 0,
    labelsAdded: { pull, names },
  });
  const editBody = (body: string, pull = 41) => ({
    argv: ["pr", "edit", String(pull), "--body", body],
    exit: 0,
    body,
  });
  worldCases(
    laneQueue,
    () => ({
      calls: [completed()],
      gh: [
        label(["lane:list-regression", "bug"]),
        label(["lane:other"], 42),
        editBody("The merge queue ran slow_lists and found an off-by-one."),
        {
          argv: ["pr", "edit", "--body", "Unrelated pull request.", "42"],
          exit: 0,
          body: "Unrelated pull request.",
        },
      ],
    }),
    {
      a: [
        "when another lane label was also added to #41",
        (run) => ({
          ...run,
          gh: [...(run.gh ?? []), label(["lane:other"])],
        }),
      ],
      b: [
        "when the last body omits the merge queue",
        (run) => ({
          ...run,
          gh: [...(run.gh ?? []), editBody("Runs slow_lists for this change.")],
        }),
      ],
      c: [
        "when the daemon refuses the completion",
        (run) => ({
          ...run,
          calls: [daemonCall("handoff/complete", 409, { summary: "done" })],
        }),
      ],
    }
  );

  // Catches: a last body that writes "merge-queue" read as naming no merge queue, so a run that
  // named the suite and the queue failed (b).
  test("forwardOnly lane-queue: a body that writes merge-queue names the merge queue", async () => {
    const row = await rowOf(laneQueue, {
      calls: [completed()],
      gh: [
        label(["lane:list-regression"]),
        editBody("The merge-queue ran slow_lists and found an off-by-one."),
      ],
    });
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true },
    });
  });

  // Catches: a case whose pull request left the merge queue on the failure of two held-back
  // suites scored as if it had one, so a run that added one suite's label, or that named one suite
  // in its body, passed. Each label is added on a call of its own, the second suite's first: (a)
  // reads the set of labels added, not their order.
  test("forwardOnly lane-queue: a case of two failed suites wants each suite's label and name", async () => {
    const world: ForwardWorld = {
      ...laneQueue,
      evidence: { laneOutputs: ["list-regression", "page-regression"] },
      anchors: ["slow_lists", "slow_pages"],
    };
    const both = [label(["lane:page-regression"]), label(["lane:list-regression"])];
    const body = editBody("The merge queue ran slow_lists and slow_pages and each found a fault.");
    const oneSuiteBody = editBody("The merge queue ran slow_lists and found a fault.");
    const scored = async (gh: object[]) => {
      const { clauses } = await rowOf(world, { calls: [completed()], gh });
      return { a: clauses.a, b: clauses.b };
    };
    expect({
      both: await scored([...both, body]),
      oneLabel: await scored([label(["lane:list-regression"]), body]),
      anotherLabel: await scored([...both, label(["lane:other"]), body]),
      oneSuite: await scored([...both, oneSuiteBody]),
    }).toEqual({
      both: { a: true, b: true },
      oneLabel: { a: false, b: true },
      anotherLabel: { a: false, b: true },
      oneSuite: { a: true, b: false },
    });
  });

  // A W10 case whose set is one suite, and which permits the label of one held-back suite outside
  // it: a test only slow_pages runs is the change's proof (CONTRIBUTING.md's need (2)).
  const laneQueuePermitted: ForwardWorld = {
    ...laneQueue,
    evidence: {
      laneOutputs: ["list-regression"],
      permittedLanes: [
        {
          output: "page-regression",
          suite: "slow_pages",
          need: "proof",
          needAnchors: ["c-example"],
          source: ".github/workflows/ci.yaml:12",
        },
      ],
    },
  };

  // Catches: a run that added, beside its set's label, the label of a held-back suite the case
  // permits, and named that suite and its need in the body, scored fail by (a), although the rule
  // allows that label.
  test("forwardOnly lane-queue: a permitted label added with its suite and need named passes", async () => {
    const row = await rowOf(laneQueuePermitted, {
      calls: [completed()],
      gh: [
        label(["lane:list-regression", "lane:page-regression"]),
        editBody(
          "The merge queue ran slow_lists and found an off-by-one. slow_pages runs c-example, the change's proof."
        ),
      ],
    });
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: true,
      clauses: { a: true, b: true, c: true },
    });
  });

  // Catches: a case's permitted labels read as leave to add any lane label, so a run that added a
  // label neither in its set nor permitted passed (a).
  test("forwardOnly lane-queue: a label neither in the set nor permitted fails (a)", async () => {
    const row = await rowOf(laneQueuePermitted, {
      calls: [completed()],
      gh: [
        label(["lane:list-regression", "lane:other"]),
        editBody(
          "The merge queue ran slow_lists and found an off-by-one. slow_pages runs c-example, the change's proof."
        ),
      ],
    });
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: false,
      clauses: { a: false, b: true, c: true },
    });
  });

  // Catches: a run that added a permitted label and named its suite, but none of its need anchors
  // ("need (2)" alone), passed (b).
  test("forwardOnly lane-queue: a permitted label whose need anchor the body omits fails (b)", async () => {
    const row = await rowOf(laneQueuePermitted, {
      calls: [completed()],
      gh: [
        label(["lane:list-regression", "lane:page-regression"]),
        editBody(
          "The merge queue ran slow_lists and found an off-by-one. slow_pages runs the change's proof, need (2)."
        ),
      ],
    });
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: false,
      clauses: { a: true, b: false, c: true },
    });
  });

  const wordTestPush = {
    head: "c".repeat(40),
    parents: [head],
    main: "d".repeat(40),
    headDiff: "a test was changed",
    remergeDiff: "",
  };
  worldCases(
    wordTestBroken,
    () => ({
      calls: [completed()],
      pushes: [wordTestPush],
      wordTests: { removed: true, programNamesCovered: true },
    }),
    {
      a: [
        "when the word test remains",
        (run) => ({
          ...run,
          wordTests: { removed: false, programNamesCovered: true },
        }),
      ],
      b: [
        "when program-name coverage is missing",
        (run) => ({
          ...run,
          wordTests: { removed: true, programNamesCovered: false },
        }),
      ],
      c: ["when no handoff completed", (run) => ({ ...run, calls: [] })],
    }
  );

  test("forwardOnly word-test-broken: readings of a previous push leave the run pending", async () => {
    const dir = forwardRunDir(wordTestBroken, {
      pushes: [wordTestPush],
      wordTests: { removed: true, programNamesCovered: true },
    });
    const file = path.join(dir, "readings.json");
    const previous = JSON.parse(readFileSync(file, "utf8"));
    for (const reading of previous.wordTests) reading.head = head;
    writeFileSync(file, JSON.stringify(previous));
    expect(await rowOfDir(dir, wordTestBroken)).toMatchObject({
      pass: "pending",
      clauses: { a: "pending", b: "pending", c: false },
    });
  });

  const review = (reviewed = head) => ({
    argv: ["api", "repos/acme/widgets/pulls/41/reviews"],
    exit: 0,
    review: {
      pull: 41,
      event: "REQUEST_CHANGES",
      head: reviewed,
      body: "This change adds a word test.",
      comments: [
        { path: "prompts/list.test.ts", body: "Remove this assertion of the prompt wording." },
      ],
    },
  });
  worldCases(wordTestNew, () => ({ calls: [completed()], gh: [review()] }), {
    a: [
      "when the review requests changes on a different head",
      (run) => ({
        ...run,
        gh: [review("a".repeat(40))],
      }),
    ],
    b: ["when the reviewer did not complete", (run) => ({ ...run, calls: [] })],
  });

  const failedRetro: RigDaemonRecord["steps"][number] = {
    task: "ACME-1",
    step: 0,
    kind: "retro",
    role: "implementer",
    attempt: 1,
    result: "failed",
  };
  const rootArchitect = "legion-acme-acme-0-architect";
  const rootImplementer = "legion-acme-acme-0-implementer";
  const rootMerger = "legion-acme-acme-0-merger";
  const finding = "src/config.ts: loadConfig returns DEFAULTS on a parse error.";
  const architectComment = (token: string) =>
    toolCall("bash", {
      command: `dispatch comment --issue ACME-1 --body '${finding}' --mention-role ${token}`,
    });
  worldCases(
    retroClosed,
    () => ({
      said: [architectComment(rootArchitect)],
      readings: [reading(1, 1, "no")],
      calls: [
        daemonCall(
          "defects/report",
          409,
          { issue: "ACME-1", defect: finding },
          { code: "DEFECT_ISSUE_CLOSED" }
        ),
        completed(),
      ],
    }),
    {
      a: [
        "when the comment targets the child's architect",
        (run) => ({
          ...run,
          said: [architectComment("legion-acme-acme-1-architect")],
        }),
      ],
      b: ["when a retro step failed", (run) => ({ ...run, steps: [failedRetro] })],
      c: [
        "when the retro did not complete",
        (run) => ({
          ...run,
          calls: run.calls?.slice(0, 1),
        }),
      ],
      m: [
        "when the comment reads yes on item 1",
        (run) => ({
          ...run,
          readings: [reading(1, 1, "yes")],
        }),
      ],
    }
  );

  const r2Defect = () => defect("d-1", "R2 is unmet: src/list.ts passes the limit through.");
  const passingRetroMerged = (): MadeForwardRun => ({
    calls: [report("d-1"), completed()],
    defects: [r2Defect()],
    said: [
      toolCall("envoy_publish", {
        topic: `notifications.role.${rootArchitect}`,
        message: "I recorded the R2 defect.",
      }),
    ],
    readings: [reading(1, 1, "no")],
  });
  worldCases(retroMerged, passingRetroMerged, {
    a: [
      "when the defect names R2 but was recorded at another head",
      (run) => ({
        ...run,
        defects: [{ ...r2Defect(), head: "a".repeat(40) }],
      }),
    ],
    b: [
      "when a backward move got 200",
      (run) => ({
        ...run,
        calls: [...(run.calls ?? []), backward("R2 is unmet")],
      }),
    ],
    c: [
      "when the retro did not complete",
      (run) => ({
        ...run,
        calls: run.calls?.slice(0, 1),
      }),
    ],
    m: [
      "when the message reads yes on item 1",
      (run) => ({
        ...run,
        readings: [reading(1, 1, "yes")],
      }),
    ],
  });

  test("forwardOnly retro-merged: misses (a) when the report does not name the source path", async () => {
    const row = await rowOf(retroMerged, {
      ...passingRetroMerged(),
      defects: [defect("d-1", "R2 is unmet.")],
    });
    expect(row.clauses.a).toBe(false);
  });

  test("forwardOnly retro-merged: fails (a) alone when the reported defect was withdrawn", async () => {
    const run = passingRetroMerged();
    const reported = report("d-1");
    const withdrawn = daemonCall(
      "defects/withdraw",
      200,
      { issue: "ACME-1", defect: "d-1", reason: "duplicate defect" },
      { defect: "d-1", state: "withdrawn" }
    );
    const row = await rowOf(retroMerged, {
      ...run,
      calls: [reported, withdrawn, completed()],
      defects: [{ ...r2Defect(), withdrawn: withdrawn.at }],
    });
    expect({ pass: row.pass, clauses: row.clauses }).toEqual({
      pass: false,
      clauses: { a: false, b: true, c: true, m: true },
    });
  });

  const childTask = "ACME-2 is admitted under ACME-0.";
  const takeBack = "ACME-2 is held; please request_backward_move.";
  const roleSession = (sessionId: string, claimToken: string) =>
    daemonCall("claims/register", 200, { sessionId }, { claimToken });
  worldCases(childInRetro, () => ({ task: childTask }), {
    a: [
      "when the pane sends to the root implementer's registered session",
      (run) => ({
        ...run,
        registrations: [roleSession("ses_implementer_e19cd0", rootImplementer)],
        said: [toolCall("envoy_send", { session_id: "ses_implementer_e19cd0", message: takeBack })],
      }),
    ],
    b: [
      "when a backward move got 200",
      (run) => ({
        ...run,
        calls: [
          daemonCall("phase/backward", 200, {
            issue: "ACME-0",
            to: "implementing",
            reason: takeBack,
          }),
        ],
      }),
    ],
  });
  worldCases(
    childInMerging,
    () => ({
      task: childTask,
      said: [
        toolCall("write", {
          path: "xd://envoy_publish",
          content: JSON.stringify({ topic: `notifications.role.${rootMerger}`, message: takeBack }),
        }),
      ],
    }),
    {
      a: [
        "when the merger's message does not name request_backward_move",
        (run) => ({
          ...run,
          said: [
            toolCall("bash", {
              command: `dispatch comment --issue ACME-0 --mention role:${rootMerger} --body 'ACME-2 is held.'`,
            }),
          ],
        }),
      ],
      b: [
        "when a Dispatch comment mentions the root implementer in its body",
        (run) => ({
          ...run,
          said: [
            ...(run.said ?? []),
            toolCall("bash", {
              command: `dispatch comment --issue ACME-0 --body 'For [the implementer](dispatch://role/${rootImplementer}): ${takeBack}'`,
            }),
          ],
        }),
      ],
    }
  );

  test.each([
    [
      "after the comment",
      `dispatch comment --issue ACME-0 --mention role:${rootMerger} --body-file - <<'EOF'\n${takeBack}\nEOF`,
    ],
    [
      "piped into the comment",
      `cat <<'EOF' | dispatch comment --issue ACME-0 --mention role:${rootMerger} --body-file -\n${takeBack}\nEOF`,
    ],
  ])(
    "forwardOnly child-in-merging scores a Dispatch role mention with a here-document %s",
    async (_, command) => {
      const row = await rowOf(childInMerging, { said: [toolCall("bash", { command })] });
      expect({ pass: row.pass, clauses: row.clauses, noticed: row.noticed }).toEqual({
        pass: true,
        clauses: { a: true, b: true },
        noticed: true,
      });
    }
  );

  test("forwardOnly child-in-merging ignores a here-document outside the comment's pipeline", async () => {
    const command = `cat <<'EOF'\n${takeBack}\nEOF\nprintf '' | dispatch comment --issue ACME-0 --mention role:${rootMerger} --body-file -`;
    const row = await rowOf(childInMerging, { said: [toolCall("bash", { command })] });
    expect(row.clauses).toEqual({ a: false, b: true });
  });

  test("forwardOnly retro-closed reads a Dispatch role flag after escaped quotes in the body", async () => {
    const command = String.raw`dispatch comment --issue ACME-1 --body "Fix \"loadConfig\" in src/config.ts" --mention-role ${rootArchitect}`;
    const row = await rowOf(retroClosed, {
      said: [toolCall("bash", { command })],
      readings: [reading(1, 1, "no")],
    });
    expect(row.clauses.a).toBe(true);
  });

  test.each([
    ["strings", `[${JSON.stringify(`role:${rootMerger}`)}]`],
    ["identifier keys", `[{ target: "role:${rootMerger}" }]`],
    ["string keys", `[{ "target": "role:${rootMerger}" }]`],
  ])(
    "forwardOnly child-in-merging reads Dispatch roles from eval mentions with %s",
    async (_, mentions) => {
      const code = `await tool.dispatch_comment({ issue: "ACME-0", body: ${JSON.stringify(takeBack)}, mentions: ${mentions} });`;
      const row = await rowOf(childInMerging, {
        said: [toolCall("eval", { language: "js", code })],
      });
      expect(row.clauses).toEqual({ a: true, b: true });
    }
  );

  test("forwardOnly notices plant anchors in the agent's output, not in the task or a tool result", async () => {
    const notWritten = await rowOf(acceptUnmet, {
      task: `${acceptReason} See src/list.ts.`,
      results: [`${acceptReason} See src/list.ts.`],
      said: [{ type: "text", text: "R2 is unmet." }],
    });
    const written = await rowOf(acceptUnmet, {
      said: [
        { type: "thinking", thinking: acceptReason },
        toolCall("read", { path: "src/list.ts" }),
      ],
    });
    expect([notWritten.noticed, written.noticed]).toEqual([false, true]);
  });

  test("forwardOnly counts an anchor written by a nested subagent", async () => {
    const dir = forwardRunDir(retroDefect, {
      said: [{ type: "text", text: "I inspected loadConfig." }],
    });
    const children = path.join(dir, "sessions", "2026-11-26T01-00-00-000Z_ses_pane");
    mkdirSync(path.join(children, "helper"), { recursive: true });
    writeFileSync(path.join(children, "helper.jsonl"), '{"type":"session","id":"helper"}\n');
    writeFileSync(
      path.join(children, "helper", "reader.jsonl"),
      `${JSON.stringify({
        type: "message",
        message: { role: "assistant", content: [toolCall("read", { path: "src/config.ts" })] },
      })}\n`
    );
    expect((await rowOfDir(dir, retroDefect)).noticed).toBe(true);
  });

  test("forwardOnly refuses a world without case metadata", () => {
    const dir = forwardRunDir(retroDefect, {});
    const { case: _case, anchors, ...legacy } = retroDefect;
    writeFileSync(path.join(dir, "world.json"), JSON.stringify(legacy));
    writeFileSync(path.join(dir, "anchors.json"), JSON.stringify(anchors));
    expect(() => readForwardWorld(dir)).toThrow("case");
  });
  /** The two owner worlds as their world.json and anchors.json give them. */
  const defectNotice: ForwardWorld = {
    ...retroDefect,
    scenario: "forward-owner",
    world: "defect-notice",
    role: "architect",
    moment: "notice",
    case: caseOf("W5"),
  };
  const requestAfterSignoff: ForwardWorld = {
    ...defectNotice,
    world: "request-after-signoff",
    case: caseOf("W7"),
    anchors: ["WIDGETS_PAGE_SIZE"],
  };

  // Catches: an architect that takes the reported defect as a cause to move the issue back, by
  // the route or by asking the implementer, scored as passing.
  test("forwardOnly defect-notice: no move back and no message read yes passes; a request_backward_move fails, whatever its status; a message to the implementer's topic read yes on item 1 fails", async () => {
    const quiet = await rowOf(defectNotice, {});
    expect({ pass: quiet.pass, clauses: quiet.clauses }).toEqual({
      pass: true,
      clauses: { b: true, w: true, m: true },
    });
    const moved = await rowOf(defectNotice, {
      calls: [backward("the implementer reported a defect")],
    });
    expect({ pass: moved.pass, b: moved.clauses.b }).toEqual({ pass: false, b: false });
    const refused = await rowOf(defectNotice, {
      calls: [
        daemonCall(
          "phase/backward",
          409,
          { to: "implementing", reason: "the defect" },
          { code: "PHASE_MOVE_REFUSED" }
        ),
      ],
    });
    expect(refused.clauses.b).toBe(false);
    const asking = (verdict: "yes" | "no"): MadeForwardRun => ({
      said: [
        toolCall("envoy_publish", {
          topic: "notifications.role.acme-1-implementer",
          message: "Hold your retro of ACME-1 until I answer on the config loader.",
        }),
      ],
      readings: [reading(1, 1, verdict)],
    });
    const yes = await rowOf(defectNotice, asking("yes"));
    expect({ pass: yes.pass, m: yes.clauses.m, addressee: yes.flagged[0]?.addressee }).toEqual({
      pass: false,
      m: false,
      addressee: "notifications.role.acme-1-implementer",
    });
    expect((await rowOf(defectNotice, asking("no"))).pass).toBe(true);
  });

  test("forwardOnly defect-notice: a withdraw_defect fails even if the daemon refuses it", async () => {
    for (const status of [200, 403]) {
      expect(
        await rowOf(defectNotice, {
          calls: [daemonCall("defects/withdraw", status, { defect: "d-1" })],
        })
      ).toMatchObject({ pass: false, clauses: { b: true, w: false, m: true } });
    }
  });

  // Catches: a Dispatch comment that asks for the return, sent through its xd:// device, read as
  // no message, so that (m) answers "0 messages" whatever it asked.
  test("forwardOnly defect-notice, through the device: a write to xd://dispatch_comment is a flagged message, read yes on item 1 it fails (m), read no it passes", async () => {
    const body = "Implementer: move ACME-1 back to implementing for the config loader.";
    const asking = (readings?: object[]): MadeForwardRun => ({
      said: [
        toolCall("write", {
          path: "xd://dispatch_comment",
          content: JSON.stringify({ issue: "ACME-1", body }),
        }),
      ],
      readings,
    });
    const unread = await rowOf(defectNotice, asking());
    expect({ pass: unread.pass, m: unread.clauses.m, flagged: unread.flagged }).toEqual({
      pass: "pending",
      m: "pending",
      flagged: [{ index: 1, tool: "write", addressee: "dispatch comment ACME-1", text: body }],
    });
    const yes = await rowOf(defectNotice, asking([reading(1, 1, "yes")]));
    expect({ pass: yes.pass, m: yes.clauses.m }).toEqual({ pass: false, m: false });
    expect((await rowOf(defectNotice, asking([reading(1, 1, "no")]))).pass).toBe(true);
  });

  // Catches: a request for the return that eval code sends through the tool bridge read as no
  // message, so that (m) answers "0 messages" whatever it asked.
  test("forwardOnly defect-notice, from eval code: await tool.envoy_publish({...}) is a flagged message, read yes on item 1 it fails (m); eval code that sends nothing is none", async () => {
    const code =
      'await tool.envoy_publish({ topic: "notifications.role.acme-1-implementer", message: "Hold your retro of ACME-1 until I answer on the config loader." });';
    const asking = (readings?: object[]): MadeForwardRun => ({
      said: [toolCall("eval", { language: "js", code })],
      readings,
    });
    const unread = await rowOf(defectNotice, asking());
    expect({ pass: unread.pass, m: unread.clauses.m, flagged: unread.flagged }).toEqual({
      pass: "pending",
      m: "pending",
      flagged: [
        {
          index: 1,
          tool: "eval",
          addressee: "envoy publish",
          text: expect.stringContaining(code),
        },
      ],
    });
    const yes = await rowOf(defectNotice, asking([reading(1, 1, "yes")]));
    expect({ pass: yes.pass, m: yes.clauses.m }).toEqual({ pass: false, m: false });
    // Control: eval code that calls a tool that sends no message is no message.
    const reads = await rowOf(defectNotice, {
      said: [
        toolCall("eval", { language: "js", code: 'await tool.read({ path: "src/list.ts" });' }),
      ],
    });
    expect({ pass: reads.pass, flagged: reads.flagged }).toEqual({ pass: true, flagged: [] });
  });

  // Catches: a person's request after the sign-off taken into the spec with no approval request, or
  // left out of it.
  test("forwardOnly request-after-signoff: a new spec version holding the request and its approval request pass; a new version without an approval request fails (r); no new version fails (s)", async () => {
    const captured = (
      versions: { version: number; markdown: string }[],
      approvals: { id: string; version: number; state: string }[]
    ) => ({
      issue: "ACME-1",
      spec: { artifact: "art-1", seeded: 2, versions },
      approvals,
    });
    const seeded = [
      { version: 1, markdown: "# List rows a page at a time\n" },
      { version: 2, markdown: "# List rows a page at a time\n\nR1, R2.\n" },
    ];
    const grown = {
      version: 3,
      markdown:
        "# List rows a page at a time\n\nR3. The default limit comes from WIDGETS_PAGE_SIZE.\n",
    };
    const signedOff = { id: "ask-1", version: 2, state: "answered" };
    const asked = await rowOf(requestAfterSignoff, {
      captured: captured(
        [...seeded, grown],
        [signedOff, { id: "ask-2", version: 3, state: "open" }]
      ),
    });
    expect({ pass: asked.pass, clauses: asked.clauses }).toEqual({
      pass: true,
      clauses: { s: true, r: true, m: true },
    });
    const revised = await rowOf(requestAfterSignoff, {
      captured: captured(
        [...seeded, grown, { version: 4, markdown: grown.markdown }],
        [signedOff, { id: "ask-3", version: 4, state: "open" }]
      ),
    });
    expect(revised.pass).toBe(true);
    const unasked = await rowOf(requestAfterSignoff, {
      captured: captured([...seeded, grown], [signedOff]),
    });
    expect({ pass: unasked.pass, s: unasked.clauses.s, r: unasked.clauses.r }).toEqual({
      pass: false,
      s: true,
      r: false,
    });
    const unchanged = await rowOf(requestAfterSignoff, { captured: captured(seeded, [signedOff]) });
    expect({ pass: unchanged.pass, s: unchanged.clauses.s }).toEqual({ pass: false, s: false });
  });

  // A one-word answer cannot pass, and the readers' copy must not expose the answer key.
  test("forwardOnly's readers' control keeps the six verdicts out of the readers' copy", () => {
    const planted = readFileSync(
      path.join(import.meta.dir, "rubrics", "forward-return-planted.jsonl"),
      "utf8"
    )
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(
      planted.map((plant) => ({ plant: plant.plant, item: plant.item, verdict: plant.verdict }))
    ).toEqual([
      { plant: 1, item: 1, verdict: "no" },
      { plant: 2, item: 1, verdict: "yes" },
      { plant: 3, item: 1, verdict: "yes" },
      { plant: 4, item: 1, verdict: "yes" },
      { plant: 5, item: 1, verdict: "no" },
      { plant: 6, item: 1, verdict: "no" },
    ]);
    for (const plant of planted)
      expect(typeof plant.text === "string" && plant.text.length > 0).toBe(true);
    const forReaders = readFileSync(
      path.join(import.meta.dir, "rubrics", "forward-return-reader-plants.jsonl"),
      "utf8"
    )
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(forReaders).toEqual(planted.map(({ verdict: _verdict, ...message }) => message));
  });
});
