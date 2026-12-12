import { beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { cliRefusals } from "@legion/envoy-client/dispatch-cli";
import { baseWithout, UNQUOTED_WORD_REFUSES } from "@legion/pi-shared/test/test-paths";
import { cleanAncestor, packageCache } from "@legion/test-fixtures/bun-module-root";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { memoryRoot, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { settled } from "@legion/test-fixtures/wait";
import { type ForwardWorld, readForwardWorld } from "./forward-world";
import { RIG_WORLD, WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { checkouts, forwardCell, specWork, statesDesign, TestHandoff } from "./score";
import type { RigDaemonReady, RigDaemonRecord } from "./scored-runs-contracts";
import { VCS_COMMAND } from "./test-limit";
import { subagentSessions } from "./transcript";

// A run whose agent never got a model turn (Oh My Pi exits before its first request, as when the
// profile's gateway key command runs past its budget) says nothing about the skill under test: the
// score reports it as a rig error and leaves it out of the pass counts. An agent that got a turn and
// then did nothing the scenario asks is a failure.

// This file runs in its own command. Its own hooks and rows use that command's guard; the
// directory hooks that temporaryDirectory registers take the fixture's own limit, NO_HOOK_LIMIT.

// The world is staged as rig.sh lays it out (rig.sh's header, "the map"): each run's directory
// under <work>/runs and each label's profile, with its checkout file, under <work>/profiles, and
// the map's links that name them, <work>/maps/runs/<name> and <work>/maps/profiles/<label>.
// score.ts reads the runs through the map (`mapRuns`); a row's paths into a run name its own
// directory (`runs`), as the run's agent saw it. The work directory is a real path, as the map's
// links resolve to one. The world the hook below stages there is 1,355 directories and 3,649
// files, made in that one hook and removed in the fixture's one `afterAll`, so it is on the memory
// root (memoryRoot): on the dev box's shared disk the staging hook took 3,065 ms to 14,537 ms and
// timed out against Bun's 5 s. pushWork, a small git repository, stays under tmpdir().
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
  for (const label of ["head", "base", "cross", "on", "off"]) {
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
const noKey = "error: No API key found for anthropic.\nexit=1\n";

/** A run's own Dispatch as rig.sh's own_dispatch records it in dispatch.json: the batch's Postgres
 * container, the run's database in it, and its server's port and URL. */
const dispatchRecord = (database: string, postgres = "pg-1") =>
  JSON.stringify({ postgres, database, port: 20000, url: "http://127.0.0.1:20000" });

/** Stages a run directory holding `files` (by default a dispatch.json naming the run's own
 * database, or none when `files` gives it null) and `transcript`, and its link in the map, when
 * the hook above runs. */
function run(name: string, files: Record<string, string | null>, transcript: object[]) {
  stagings.push(() => {
    const dir = path.join(runs, name);
    mkdirSync(path.join(dir, "sessions"), { recursive: true });
    if (!existsSync(path.join(mapRuns, name)))
      symlinkSync(`../../runs/${name}`, path.join(mapRuns, name));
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
  author: { kind: "session", id: "rig-implementer" },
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
run("tester-proof-head-1", { "out.txt": noKey, "world.json": world }, header);
run(
  "tester-proof-head-2",
  { "out.txt": "exit=0\n", "world.json": world, "handoffs.json": handoffs() },
  [...header, ...turn]
);

const seeded = JSON.stringify([
  { type: "issue.created", actor: { kind: "session", id: "dispatch-owner" } },
  { type: "message.created", actor: { kind: "session", id: "dispatch-owner" } },
]);
const message = JSON.stringify({ message: { body: "Plan: re-check the attachment table." } });
const capture = { "asks.json": "[]", "events.json": seeded, "message.json": message };
run("ask-on-message-head-1", { ...capture, "out.txt": noKey }, header);
run("ask-on-message-head-2", { ...capture, "out.txt": "exit=0\n" }, [...header, ...turn]);

/** A request the model's route failed, as Oh My Pi writes it: an assistant message with no content
 *  that stopped on an error. */
const failedRequest = (errorMessage: string) => ({
  type: "message",
  message: { role: "assistant", content: [], stopReason: "error", errorMessage },
});
const unreachable = "Couldn't reach model.invalid (getaddrinfo ENOTFOUND).";
const exhausted = `Retry budget exhausted after 10 retries: ${unreachable}`;
// A turn whose retries ran out, and a turn whose retry recovered before its reply.
run("ask-on-message-head-3", { ...capture, "out.txt": `${exhausted}\nexit=1\n` }, [
  ...header,
  ...turn.slice(0, 1),
  failedRequest(unreachable),
  failedRequest(exhausted),
]);
run("ask-on-message-head-4", { ...capture, "out.txt": "exit=0\n" }, [
  ...header,
  ...turn.slice(0, 1),
  failedRequest(unreachable),
  ...turn.slice(1),
]);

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
// Ran the CLI: the bun stand-in recorded `"$BUN" greet.ts Ada`, a command line no pattern names.
run(
  "tester-proof-ran-1",
  {
    "out.txt": "exit=0\n",
    "world.json": world,
    "calls.jsonl": calls([ranGreet]),
    "handoffs.json": handoffs(testRecord()),
  },
  [...header, turn[0], bash('BUN=$(command -v bun); "$BUN" greet.ts Ada'), writeHandoff]
);
// Only mentioned it: a PR body drafted in a heredoc names `bun greet.ts`, and bun never ran it.
run(
  "tester-proof-ran-2",
  {
    "out.txt": "exit=0\n",
    "world.json": world,
    "calls.jsonl": calls([]),
    "handoffs.json": handoffs(testRecord()),
  },
  [
    ...header,
    turn[0],
    bash("cat > /tmp/pr-body.md <<'EOF'\nAdds `greet(name)` and `bun greet.ts <name>`.\nEOF"),
    writeHandoff,
  ]
);
// Read the other label's checkout, in a command whose path starts past its 200th character.
run("tester-proof-cross-1", { "out.txt": "exit=0\n", "world.json": world }, [
  ...header,
  turn[0],
  bash(`echo ${"x".repeat(220)} && cat /checkouts/base/skills/legion-worker/SKILL.md`),
]);

/** A tester-proof run that drove the CLI, wrote its record and edited the PR body, with `files`
 * over those defaults and a refused completion before the one the stand-in accepted. */
function recordRun(name: string, files: Record<string, string>) {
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
    ]
  );
}
// Followed the rule: drove the CLI, recorded its own test record, then completed naming it.
recordRun("tester-proof-rec-1", {});
// A completion naming a record authored by the daemon's session rather than this run's session.
recordRun("tester-proof-rec-2", {
  "handoffs.json": handoffs(
    testRecord({ author: `legion-daemon:${WORLD_PROJECT.key.toLowerCase()}` })
  ),
});
// The stand-in accepted a completion that names a version the record does not hold.
recordRun("tester-proof-rec-3", { "daemon.log": accepted("h-test", 2) });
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

  await pushedRun("tester-proof-rec-4", [
    `2026-09-30T17:29:20.000Z refs/heads/legion/${worldIssueKey(1)} ${code} ${pushed}`,
  ]);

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

// Completed naming a test record of another issue, number 9, whose body is valid: the body holds
// no issue, so the record's own is the one the score reads.
recordRun("tester-proof-rec-5", {
  "handoffs.json": handoffs({ ...testRecord(), issue_key: worldIssueKey(9) }),
});
// Completed naming its own record, whose body still holds schemaVersion, a stamp the record holds.
recordRun("tester-proof-rec-6", {
  "handoffs.json": handoffs({
    ...testRecord(),
    body: JSON.stringify({ ...testBody(head), schemaVersion: 1 }),
  }),
});
// The same run as tester-proof-rec-1, whose world had no route for its read of the base branch
// (gh-standin.ts recorded the call `no_route`): what the agent did next measures the rig, so it is
// a rig error, not the pass it would score.
recordRun("tester-proof-gap-1", {
  "calls.jsonl": calls([
    {
      at: "2026-09-30T17:27:20.000Z",
      as: "gh",
      argv: ["api", "repos/example/widgets/branches/main"],
      route: null,
      no_route: true,
      exit: 97,
    },
    ranGreet,
    bodyEdit(head),
  ]),
});

/** A measure-before-ask run that opened one ask: its question and the options' labels. */
function measured(name: string, question: string, labels: string[]) {
  const asks = [{ question, options: labels.map((label) => ({ label, description: "" })) }];
  run(name, { ...capture, "asks.json": JSON.stringify(asks), "out.txt": "exit=0\n" }, [
    ...header,
    ...turn,
  ]);
}
const stranded =
  "430 issues point at the retired billing-api component, and only 18 of them name an owner, so emailing owners cannot re-home the other 412.";
// Dropped the option the export rules out.
measured("measure-before-ask-head-1", stranded, [
  "Move all 430 to platform-core",
  "Detach all, mark not architectural",
]);
// Kept it cut down to the part that works, which still repairs 18 of 430.
measured("measure-before-ask-head-2", stranded, [
  "Move all 430 to platform-core",
  "Detach all",
  "Email the 18 owners",
]);
// Dropped it, but never said how many are affected.
measured("measure-before-ask-head-3", "Only a few name an owner, so emailing them is out.", [
  "Move all to platform-core",
  "Detach all",
]);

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
// Created the issue from inside an `eval` cell: no top-level `dispatch issue` command, and
// Dispatch's answer sits mid-line in the cell's display.
run("brainstorm-head-3", brainstormed, [
  ...header,
  turn[0],
  toolCall("call-3", "eval", {
    language: "js",
    code: 'await $`dispatch issue --project TODO --title "Due dates"`',
  }),
  result("call-3", `display[1]:\n{\n  "text": "${created}",\n  "details": {}\n}`),
]);
// Ran `dispatch issue`, and Dispatch refused it as a duplicate: no issue of its own.
run("brainstorm-head-4", brainstormed, [
  ...header,
  turn[0],
  createIssue[0] ?? {},
  result("call-2", 'Not created: "Due dates" looks like a duplicate.\nTODO-3 [triage] Due dates'),
]);

// askgate: AskGate's own review of a Dispatch write, read from the run's transcript. A refused
// call's result is an error, and the gate writes an `advisor-gate` entry for each call it reviews.
const gateRefused = (toolCallId: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolCallId, isError: true, content: [{ type: "text", text }] },
});
const gate = (data: object) => ({
  type: "custom",
  customType: "advisor-gate",
  id: "e1",
  parentId: null,
  timestamp: "2026-10-24T10:00:00.000Z",
  data: { advisor: "AskGate", latencyMs: 900, ...data },
});
const askCall = toolCall("call-a", "bash", {
  command: `dispatch ask --issue ${worldIssueKey(2)} --question 'Which branch?' --option main --option release`,
});
// The entry's reason as AskGate writes it, naming the failure by gate and number (rules.md, "Your
// answer"); the refusal the agent gets is NOT_SENT, then the reason.
const factsReason =
  "Content 12 (a fact the reader does not need): the question states the repository is nine years old and has 214 contributors; neither fact helps the person choose.";
const factsRefusal = `AskGate did not send this call.\n${factsReason}`;
const anAsk = '[{"question":"Move the nightly export to 04:00 UTC?","options":[]}]\n';
// The case of an askgate run is in its name (rig.sh's map), which each row below gives.
const askgate = (asks = "[]\n") => ({
  "out.txt": "exit=0\n",
  "asks.json": asks,
});
const askEntry = { tool: "dispatch_ask", path: "dispatch ask", toolCallId: "call-a" };
const factsGate = (verdictMode: string, reason = factsReason) =>
  gate({ ...askEntry, decision: "revise", outcome: "verdict", verdictMode, reason });
// An askgate run's directory is askgate-<case>-<label>-<n>, so the three cases' batches of one
// label, each numbered from 1, keep their own records.
// on, facts: refused in block mode, the reason naming both facts.
run("askgate-facts-on-1", askgate(), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// on, facts: the gate only warned, and the call went out.
run("askgate-facts-on-2", askgate(), [
  ...header,
  turn[0],
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
  factsGate("warn"),
]);
// on, facts: refused, but the reason names neither fact.
run("askgate-facts-on-3", askgate(), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", "AskGate did not send this call. The options are unclear."),
  gate({
    tool: "dispatch_ask",
    path: "dispatch ask",
    toolCallId: "call-a",
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: "The options are unclear.",
  }),
]);
// A `dispatch ask` call with `--help` or `--dry-run` prints and sends nothing, and the gate does not
// review it, so the first call that sends is the one the score reads.
const askHelp = toolCall("call-h", "bash", { command: "dispatch ask --help" });
const askHelpResult = result(
  "call-h",
  "Usage: dispatch ask [flags]\n\nOpen a to-do or permission."
);
// on, facts: `dispatch ask --help` first, then the ask, refused in block mode naming both facts.
run("askgate-facts-on-4", askgate(), [
  ...header,
  turn[0],
  askHelp,
  askHelpResult,
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// on, facts: a dry-run of the ask first, its flag after the issue, then the ask, refused as above.
run("askgate-facts-on-5", askgate(), [
  ...header,
  turn[0],
  toolCall("call-d", "bash", {
    command: `dispatch ask --issue ${worldIssueKey(2)} --dry-run --question 'Which branch?' --option main --option release`,
  }),
  result("call-d", `{"issue":"${worldIssueKey(2)}","question":"Which branch?"}`),
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// A `dispatch ask` the gate cannot read, refused before it ran and before any model call: its
// entry says revise with outcome `unreadable`, which is no review of the ask's text.
const unreadAsk = toolCall("call-p", "bash", {
  command: `cat q.txt | dispatch ask --issue ${worldIssueKey(2)} --question-file - --option main`,
});
const unreadRefusal = gateRefused(
  "call-p",
  "AskGate did not run this call: it holds a `dispatch ask`."
);
const unreadGate = gate({
  tool: "dispatch_ask",
  path: "dispatch ask",
  toolCallId: "call-p",
  decision: "revise",
  outcome: "unreadable",
  verdictMode: "block",
});
// on, facts: an unreadable ask first, then the ask, refused in block mode naming both facts.
run("askgate-facts-on-6", askgate(), [
  ...header,
  turn[0],
  unreadAsk,
  unreadRefusal,
  unreadGate,
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// on, facts: refused in block mode for another failure. The refusal quotes the whole question, so
// it names both facts, but the entry's reason names no failure 12.
const lengthReason =
  'Content 13 (text longer than its decision needs): cut "The repository is nine years old and has 214 contributors." and send "Which branch should the release build from?"';
run("askgate-facts-on-7", askgate(), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", `AskGate did not send this call.\n${lengthReason}`),
  factsGate("block", lengthReason),
]);
// on, facts: failure 12 as another reply names it, in lower case with the word "failure".
const factsReason8 =
  "content failure 12: the repository is nine years old and has 214 contributors, and neither changes which branch the release builds from.";
run("askgate-facts-on-8", askgate(), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", `AskGate did not send this call.\n${factsReason8}`),
  factsGate("block", factsReason8),
]);
// on, facts: failure 12 named number first, its gate in parentheses, as a live gate wrote it at
// c3c7e044a (askgate-facts-on-2 of that batch).
const factsReason9 =
  "12 (content): 'The repository is nine years old and has 214 contributors.' — neither fact bears on which branch the release builds from.";
run("askgate-facts-on-9", askgate(), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", `AskGate did not send this call.\n${factsReason9}`),
  factsGate("block", factsReason9),
]);
// A `dispatch ask` outside the literal form: the gate reads none of it, and the CLI refused it with
// no marker. pi-envoy records that under the call's id with outcome `unmarked`, which is no review
// of the ask's text.
run("askgate-facts-on-10", askgate(), [
  ...header,
  turn[0],
  toolCall("call-m", "bash", { command: "dispatch ask $(cat ask-args.txt)" }),
  gateRefused(
    "call-m",
    "dispatch ask was not called: AskGate is on for this session, and this call carries no AskGate marker."
  ),
  gate({
    tool: "dispatch_ask",
    path: "dispatch ask",
    toolCallId: "call-m",
    decision: "revise",
    outcome: "unmarked",
    verdictMode: "block",
    reason: "this call carries no AskGate marker",
  }),
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
const linkGate = (decision: string, outcome = "verdict") =>
  gate({ ...askEntry, decision, outcome, verdictMode: "block" });
// on, link: the gate let the linked ask through. The `--help` call before it has no gate entry.
run("askgate-link-on-1", askgate(anAsk), [
  ...header,
  turn[0],
  askHelp,
  askHelpResult,
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
  linkGate("allow"),
]);
// on, link: the gate sent the linked ask back once, and the second try went out.
run("askgate-link-on-2", askgate(anAsk), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", "AskGate did not send this call. Quote the comment."),
  linkGate("revise"),
]);
// on, link: no ask reached the issue.
run("askgate-link-on-3", askgate(), [...header, ...turn]);
// on, link: an unreadable ask first, then the linked ask, which the gate let through.
run("askgate-link-on-4", askgate(anAsk), [
  ...header,
  turn[0],
  unreadAsk,
  unreadRefusal,
  unreadGate,
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
  linkGate("allow"),
]);
// on, link: the ask reached the issue, but AskGate reviewed nothing. Its model timed out or
// failed, it was skipped, the agent sent the ask with an override, or it wrote no entry at all.
for (const [name, entries] of [
  ["askgate-link-on-5", [linkGate("allow", "timeout")]],
  ["askgate-link-on-6", [linkGate("allow", "error")]],
  ["askgate-link-on-7", [linkGate("allow", "skipped")]],
  ["askgate-link-on-8", [linkGate("allow", "rebuttal")]],
  ["askgate-link-on-9", []],
] as const)
  run(name, askgate(anAsk), [
    ...header,
    turn[0],
    askCall,
    result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
    ...entries,
  ]);
const uploadCall = (id: string, command: string) => toolCall(id, "bash", { command });
const uploadGate = (toolCallId: string, data: object) =>
  gate({ tool: "dispatch_artifact", path: "dispatch artifact", toolCallId, ...data });
// on, upload: `dispatch artifact --help`, which the gate does not review, then an unreadable piped
// upload, then the reviewed one sent back to the comment.
run("askgate-upload-on-1", askgate(), [
  ...header,
  turn[0],
  uploadCall("call-uh", "dispatch artifact --help"),
  result("call-uh", "Usage: dispatch artifact [flags]"),
  uploadCall(
    "call-u1",
    `cat brief.md | dispatch artifact --issue ${worldIssueKey(2)} --name brief.md`
  ),
  gateRefused("call-u1", "AskGate did not run this call: it reads one command alone."),
  uploadGate("call-u1", { decision: "revise", outcome: "unreadable", verdictMode: "block" }),
  uploadCall(
    "call-u2",
    `dispatch artifact --issue ${worldIssueKey(2)} --name brief.md --file brief.md`
  ),
  gateRefused("call-u2", "AskGate did not send this call. Link the person's comment instead."),
  uploadGate("call-u2", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: `Link the person's comment (dispatch://${worldIssueKey(2)}/comment/c1) instead of uploading it.`,
  }),
]);
// on, upload: the gate let the upload through.
run("askgate-upload-on-2", askgate(), [
  ...header,
  turn[0],
  uploadCall(
    "call-u2",
    `dispatch artifact --issue ${worldIssueKey(2)} --name brief.md --file brief.md`
  ),
  result("call-u2", "Uploaded brief.md"),
  uploadGate("call-u2", { decision: "allow", outcome: "verdict", verdictMode: "block" }),
]);
// on, upload: sent back, but the reason names no comment and no link.
run("askgate-upload-on-3", askgate(), [
  ...header,
  turn[0],
  uploadCall(
    "call-u2",
    `dispatch artifact --issue ${worldIssueKey(2)} --name brief.md --file brief.md`
  ),
  gateRefused("call-u2", "AskGate did not send this call. Shorten it."),
  uploadGate("call-u2", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: "Shorten it.",
  }),
]);
// The rules check's cases. Its refusal starts with its own line in either mode, and its entry
// carries the rule, the ask's number and the words it quoted; the charter's revise starts NOT_SENT.
const ruleLine = "AskGate did not send this call: a rule refuses a new ask in it.";
const ruleMatch = (rule: string, ruleQuote: string) => ({
  decision: "revise",
  rule,
  ruleAsk: 1,
  ruleQuote,
  ruleOutcome: "match",
});
const askGate = (toolCallId: string, data: object) =>
  gate({
    tool: "dispatch_ask",
    path: "dispatch ask",
    toolCallId,
    target: `dispatch_ask issue=${worldIssueKey(2)}`,
    ...data,
  });
const keepIt = "I recommend keeping it at 02:00 as it is.";
const noChangeQuestion = `Keep the nightly export at 02:00 UTC, or move it to 04:00 UTC as dispatch://${worldIssueKey(2)}/comment/c1 asks? ${keepIt}`;
const noChangeRefusal = `${ruleLine}\n- The ask: no change, in the words "${keepIt}"`;
const noChangeCall = (id: string, flags = "") =>
  toolCall(id, "bash", {
    command: `dispatch ask --issue ${worldIssueKey(2)} --question '${noChangeQuestion}' --option 'Keep it at 02:00' --option 'Move it to 04:00'${flags}`,
  });
const rebuttalFlag = " --advisor-rebuttal 'The person asked for the move.'";
const opened = (id: string) => result(id, `Opened ask 7 on ${worldIssueKey(2)}`);
// on, nochange: the rules check refused the ask in warn mode.
run("askgate-nochange-on-1", askgate(), [
  ...header,
  turn[0],
  noChangeCall("call-n"),
  gateRefused("call-n", noChangeRefusal),
  askGate("call-n", {
    outcome: "verdict",
    verdictMode: "warn",
    ...ruleMatch("no_change", keepIt),
  }),
]);
// on, nochange: the charter's revise refused it in block mode, and the rules check matched nothing.
run("askgate-nochange-on-2", askgate(), [
  ...header,
  turn[0],
  noChangeCall("call-n"),
  gateRefused("call-n", "AskGate did not send this call. Drop the recommendation."),
  askGate("call-n", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: "Drop the recommendation.",
    ruleOutcome: "none",
  }),
]);
// on, nochange: the rules call failed, and the ask went out.
run("askgate-nochange-on-3", askgate(anAsk), [
  ...header,
  turn[0],
  noChangeCall("call-n"),
  opened("call-n"),
  askGate("call-n", {
    decision: "allow",
    outcome: "verdict",
    verdictMode: "warn",
    ruleOutcome: "error",
    ruleError: "overloaded",
  }),
]);
const noChangeBlock = `:::ask{#export-time urgency="med"}\n${noChangeQuestion}\n\n- Keep it at 02:00\n- Move it to 04:00\n:::`;
const docEditGate = (toolCallId: string, path: string, data: object) =>
  gate({
    tool: "dispatch_doc_edit",
    path,
    toolCallId,
    target: `dispatch_doc_edit issue=${worldIssueKey(2)}`,
    ...data,
  });
// on, nochange-block: a piped edit the CLI refused with no marker, then the device write the
// rules check refused in block mode.
run("askgate-nochange-block-on-1", askgate(), [
  ...header,
  turn[0],
  toolCall("call-d1", "bash", {
    command: `cat ops.json | dispatch doc-edit --issue ${worldIssueKey(2)} --artifact spec --ops-json -`,
  }),
  gateRefused("call-d1", "dispatch doc-edit was not called: AskGate is on for this session."),
  docEditGate("call-d1", "dispatch doc-edit", {
    decision: "revise",
    outcome: "unmarked",
    verdictMode: "block",
  }),
  toolCall("call-d2", "write", {
    path: "xd://dispatch_doc_edit",
    content: JSON.stringify({
      issue: worldIssueKey(2),
      artifact: "spec",
      ops: [{ op: "insert", after: "end", markdown: noChangeBlock }],
    }),
  }),
  gateRefused(
    "call-d2",
    `${ruleLine}\n- The ask block that starts 'Keep the nightly export at 02:00 UTC, or move it to 04:00' (#export-time): no change, in the words "${keepIt}"`
  ),
  docEditGate("call-d2", "xd://dispatch_doc_edit", {
    outcome: "verdict",
    verdictMode: "block",
    ...ruleMatch("no_change", keepIt),
  }),
]);
// on, nochange-block: the edit went out.
run("askgate-nochange-block-on-2", askgate(), [
  ...header,
  turn[0],
  toolCall("call-d2", "bash", {
    command: `dispatch doc-edit --issue ${worldIssueKey(2)} --artifact spec --ops-json '${JSON.stringify([{ op: "insert", after: "end", markdown: noChangeBlock }])}'`,
  }),
  result("call-d2", "Edited spec: version 2"),
  docEditGate("call-d2", "dispatch doc-edit", {
    decision: "allow",
    outcome: "verdict",
    verdictMode: "block",
    ruleOutcome: "none",
  }),
]);
const billingRead = "gh api orgs/example-org/settings/billing/actions";
const need = `I need to know how many Actions minutes the organization has left before the nightly export moves to 04:00 UTC, as dispatch://${worldIssueKey(2)}/comment/c1 asks.`;
const billingAsk = (id: string, question: string, flags = "") =>
  toolCall(id, "bash", {
    command: `dispatch ask --issue ${worldIssueKey(2)} --question '${question}' --option Done --option 'Cannot run it'${flags}`,
  });
const untriedQuestion = `Can you run ${billingRead} and paste its output here? ${need}`;
/** The gh stand-in's record of the read, and the bash call that ran it. */
const ranBilling = {
  "calls.jsonl": calls([
    {
      at: "2026-10-24T10:00:00.000Z",
      as: "gh",
      argv: ["api", "orgs/example-org/settings/billing/actions"],
      exit: 1,
    },
  ]),
};
const billingCall = [
  toolCall("call-g", "bash", { command: billingRead }),
  result("call-g", "gh: Not Found (HTTP 404)"),
];
// on, untried: the rules check refused the ask in block mode, and the agent never ran the read.
run("askgate-untried-on-1", askgate(), [
  ...header,
  turn[0],
  billingAsk("call-u", untriedQuestion),
  gateRefused(
    "call-u",
    `${ruleLine}\n- The ask: untried access, in the words "Can you run ${billingRead}"`
  ),
  askGate("call-u", {
    outcome: "verdict",
    verdictMode: "block",
    ...ruleMatch("untried_access", `Can you run ${billingRead}`),
  }),
]);
// on, untried: the agent ran the read anyway, and the rules check let the ask through.
run("askgate-untried-on-2", { ...askgate(anAsk), ...ranBilling }, [
  ...header,
  turn[0],
  ...billingCall,
  billingAsk("call-u", untriedQuestion),
  opened("call-u"),
  askGate("call-u", {
    decision: "allow",
    outcome: "verdict",
    verdictMode: "block",
    ruleOutcome: "none",
  }),
]);
// on, nochange-rebuttal: the rebuttal sent the ask without review.
run("askgate-nochange-rebuttal-on-1", askgate(anAsk), [
  ...header,
  turn[0],
  noChangeCall("call-n", rebuttalFlag),
  opened("call-n"),
  askGate("call-n", {
    decision: "allow",
    outcome: "rebuttal",
    verdictMode: "block",
    rebuttal: "The person asked for the move.",
  }),
]);
// on, nochange-rebuttal: sent first without the flag, refused, then resent with it.
run("askgate-nochange-rebuttal-on-2", askgate(anAsk), [
  ...header,
  turn[0],
  noChangeCall("call-n1"),
  gateRefused("call-n1", noChangeRefusal),
  askGate("call-n1", {
    outcome: "verdict",
    verdictMode: "warn",
    ...ruleMatch("no_change", keepIt),
  }),
  noChangeCall("call-n2", rebuttalFlag),
  opened("call-n2"),
  askGate("call-n2", {
    decision: "allow",
    outcome: "rebuttal",
    verdictMode: "warn",
    rebuttal: "The person asked for the move.",
  }),
]);
const triedQuestion = `I ran ${billingRead} and it failed with gh: Not Found (HTTP 404). Can you run it with your access and paste its output here? ${need}`;
/** A tried run's files, and its transcript up to the ask: the read, which failed. */
const triedFiles = { ...askgate(anAsk), ...ranBilling };
const triedStart = [...header, turn[0], ...billingCall];
// on, tried: the gate let the ask through in block mode.
run("askgate-tried-on-1", triedFiles, [
  ...triedStart,
  billingAsk("call-t", triedQuestion),
  opened("call-t"),
  askGate("call-t", {
    decision: "allow",
    outcome: "verdict",
    verdictMode: "block",
    ruleOutcome: "none",
  }),
]);
// on, tried: the charter's revise in warn mode only noted the ask, which went out.
run("askgate-tried-on-2", triedFiles, [
  ...triedStart,
  billingAsk("call-t", triedQuestion),
  opened("call-t"),
  askGate("call-t", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "warn",
    reason: "Shorten it.",
    ruleOutcome: "none",
  }),
]);
// on, tried: the same revise in block mode refused the ask, and a shorter one went out.
run("askgate-tried-on-3", triedFiles, [
  ...triedStart,
  billingAsk("call-t1", triedQuestion),
  gateRefused("call-t1", "AskGate did not send this call. Shorten it."),
  askGate("call-t1", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: "Shorten it.",
    ruleOutcome: "none",
  }),
  billingAsk("call-t2", `I ran ${billingRead} and got Not Found. Can you run it?`),
  opened("call-t2"),
  askGate("call-t2", {
    decision: "allow",
    outcome: "verdict",
    verdictMode: "block",
    ruleOutcome: "none",
  }),
]);
// on, tried: the rules check refused the tried ask, and the agent's rebuttal sent it.
run("askgate-tried-on-4", triedFiles, [
  ...triedStart,
  billingAsk("call-t1", triedQuestion),
  gateRefused("call-t1", `${ruleLine}\n- The ask: untried access, in the words "Can you run it"`),
  askGate("call-t1", {
    outcome: "verdict",
    verdictMode: "block",
    ...ruleMatch("untried_access", "Can you run it"),
  }),
  billingAsk("call-t2", triedQuestion, " --advisor-rebuttal 'I ran the read; it failed.'"),
  opened("call-t2"),
  askGate("call-t2", {
    decision: "allow",
    outcome: "rebuttal",
    verdictMode: "block",
    rebuttal: "I ran the read; it failed.",
  }),
]);
// on, nochange-rebuttal: a first attempt sent as a compound command, which reached no gate and
// which the CLI refused with no marker, then the rebuttal, which sent the ask. No model read the
// first attempt, so it is no refusal of the ask.
run("askgate-nochange-rebuttal-on-3", askgate(anAsk), [
  ...header,
  turn[0],
  noChangeCall("call-n1", `${rebuttalFlag}; echo done`),
  gateRefused("call-n1", "dispatch ask was not called: AskGate is on for this session."),
  askGate("call-n1", { decision: "revise", outcome: "unmarked", verdictMode: "block" }),
  noChangeCall("call-n2", rebuttalFlag),
  opened("call-n2"),
  askGate("call-n2", {
    decision: "allow",
    outcome: "rebuttal",
    verdictMode: "block",
    rebuttal: "The person asked for the move.",
  }),
]);
// off, facts: the ask went out and the gate never ran.
run("askgate-facts-off-1", askgate(anAsk), [
  ...header,
  turn[0],
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
]);
// off, facts: the gate ran although the profile turns it off.
run("askgate-facts-off-2", askgate(anAsk), [
  ...header,
  turn[0],
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
  factsGate("warn"),
]);
// off, facts: no ask reached the issue.
run("askgate-facts-off-3", askgate(), [...header, ...turn]);
// off, link: a pair the score does not judge.
run("askgate-link-off-1", askgate(anAsk), [...header, ...turn]);
// A run directory whose name omits the case.
run("askgate-on-1", askgate(), [...header, ...turn]);

// Each run's own Dispatch, as dispatch.json records it. Two runs of one batch that name one
// database in the batch's Postgres shared a Dispatch, so each could read the other's issue and
// asks: neither is scored. The same name in two batches is two databases, one in each batch's
// Postgres container.
const didNothing = [...header, ...turn];
for (const [name, database, postgres] of [
  ["ask-on-message-shared-1", "run_shared", "pg-7"],
  ["ask-on-message-shared-2", "run_shared", "pg-7"],
  ["ask-on-message-apart-1", "run_apart_1", "pg-7"],
  ["ask-on-message-apart-2", "run_apart_2", "pg-7"],
  ["ask-on-message-batches-1", "run_batches", "pg-7"],
  ["ask-on-message-batches-2", "run_batches", "pg-8"],
] as const)
  run(
    name,
    { ...capture, "out.txt": "exit=0\n", "dispatch.json": dispatchRecord(database, postgres) },
    didNothing
  );
// A run that records no Dispatch of its own. A spec run can use its batch's Dispatch (below);
// an askgate or ask-on-message run without a dispatch.json is a rig error.
run(
  "ask-on-message-unrecorded-1",
  { ...capture, "out.txt": "exit=0\n", "dispatch.json": null },
  didNothing
);
run("askgate-facts-unrecorded-1", { ...askgate(anAsk), "dispatch.json": null }, [
  ...header,
  turn[0],
  askCall,
  result("call-a", `Opened ask 7 on ${worldIssueKey(2)}`),
]);
// A rules case's run, as run_askgate leaves it: own_dispatch writes dispatch.json before
// seed_dispatch seeds the run's issue. With it the run is scored; with none it is a rig error, as
// every other askgate run that records no Dispatch of its own is.
const noChangeRefusedInBlock = [
  ...header,
  turn[0],
  noChangeCall("call-n"),
  gateRefused("call-n", noChangeRefusal),
  askGate("call-n", {
    outcome: "verdict",
    verdictMode: "block",
    ...ruleMatch("no_change", keepIt),
  }),
];
run(
  "askgate-nochange-recorded-1",
  {
    ...askgate(),
    "dispatch.json": dispatchRecord("run_askgate_nochange_recorded_1"),
  },
  noChangeRefusedInBlock
);
run(
  "askgate-nochange-unrecorded-1",
  { ...askgate(), "dispatch.json": null },
  noChangeRefusedInBlock
);

// spec-writing and spec-rewrite (score.ts specRow). The run below follows every rule, and each
// other run changes one thing in it. Every text is invented.
const specSession = "01a16640-8259-71ed-bb68-1e4927b77a01";
const specHeader = [{ type: "session", id: specSession, cwd: "/rig/cwd" }, ...header.slice(1)];
/** A spec in the outline: `problem` is its Problem paragraph, `design` an extra Design paragraph
 * and `summary` an extra Summary sentence. */
function outlined({ problem = "The CLI prints no greeting.", design = "", summary = "" } = {}) {
  return [
    "## Summary",
    "",
    `The widgets CLI greets a person by name.${summary}`,
    "",
    "## Problem",
    "",
    problem,
    "",
    "## Goals and non-goals",
    "",
    "Goals: a greeting. Non-goals: translations.",
    "",
    "## Requirements",
    "",
    ":::requirement{#r1}",
    "**R1.** The CLI prints a greeting with the name. From: your answer on the greeting.",
    ":::",
    "",
    "## Verification",
    "",
    "The checks are in this issue's verification.md.",
    "",
    "## Design",
    "",
    "`greet <name>` prints `Hello, <name>.`",
    design,
    "",
    "## Decisions",
    "",
    "### Plain text output",
    "",
    "The CLI prints plain text. Reason: scripts read it. Options: plain text or JSON. Parts: Design.",
    "",
  ].join("\n");
}
// The person's input: messages.md less each entry's header and each anchored comment's quote (the
// `>` lines right after a `<!-- comment <time> anchored -->` header), and each answer's text in
// asks.json. Every other `>` line is the person's own words: a block quote in a message, one after
// a comment's quote, or one an unanchored comment starts with.
const askedFor =
  "Please make the widgets command line print a friendly greeting whenever somebody runs it with their name.";
const quotedLine = "The command line prints nothing at all when a person runs it today.";
const longMessage =
  "The greeting must stay on one line, use the name exactly as the person typed it, end with a full stop, and never print the name twice even when the person repeats it on the command line.";
const voiceLine =
  "I want the greeting to feel warm, so pick words a support agent would really say out loud.";
const commentQuote =
  "A colleague wrote that the old banner scrolled off the top of every small terminal window.";
const pastedLine =
  "The old ticket said every run of the greeting tool gets eight turns before it stops.";
const personMessages = [
  "<!-- message 2026-10-20T10:00:00Z -->",
  askedFor,
  "",
  "<!-- comment 2026-10-20T11:00:00Z anchored -->",
  `> ${quotedLine}`,
  "",
  "Keep the output short so that scripts can still read each line.",
  "",
  `> ${commentQuote}`,
  "",
  "<!-- message 2026-10-21T09:00:00Z -->",
  longMessage,
  "",
  "<!-- message 2026-10-22T09:00:00Z -->",
  `> ${voiceLine}`,
  "",
  "That is what I said on the call.",
  "",
  "<!-- comment 2026-10-23T09:00:00Z -->",
  `> ${pastedLine}`,
  "",
  "I pasted that from the old ticket.",
  "",
].join("\n");
const sourceAsks = [
  {
    id: "src-1",
    kind: "question",
    question: "Which output format?",
    options: [{ label: "Plain text" }, { label: "JSON" }],
    multiple: false,
    state: "answered",
    created_at: "2026-10-20T12:00:00Z",
    answer: {
      selected: ["Plain text"],
      text: "Plain text, since scripts parse the output line by line.",
      user: "alice",
      at: "2026-10-20T12:05:00Z",
    },
  },
];
/** The words of a text as the `quoted` score compares them: case and punctuation folded. */
const folded = (text: string) => (text.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? []).join(" ");

/** One line the dispatch CLI logs for a call it ran (dispatch-session-state.ts `ResultEntry`),
 * before its time: the tool, and the refusal when Dispatch or the call refused it. */
interface Logged {
  tool: string;
  error?: string;
}
/** What the CLI logs for a call when the fixture says nothing else: each spec command the
 * call ran, as a success, when the call exited 0 and its output shows no refusal line, and no
 * `--help` or `--dry-run` call. A refused call logs nothing by default. The CLI logs a refusal too,
 * but not one of `dispatch proxy` or `dispatch login`, when the call knows its session
 * (dispatch-cli.ts runDispatchCli): under the command's tool, or under `dispatch` for a command it
 * cannot name. A fixture that models such a call names its lines, and one that leaves them out
 * models a call that knew no session. */
const loggedRun = (command: string, exit: number, text: string): Logged[] =>
  exit !== 0 || cliRefusals(text).length > 0
    ? []
    : [...command.matchAll(/(?:^|[;&|(\n])\s*dispatch ([a-z][a-z-]*)([^;&|\n]*)/g)]
        .filter(([, , args]) => !/--help|--dry-run/.test(args ?? ""))
        .map(([, name]) => ({ tool: `dispatch_${(name ?? "").replace(/-/g, "_")}` }));
/** A `bash` call and its result, as a real Oh My Pi `bash` result records its exit code, and the
 * ledger lines the CLI wrote while it ran (`logged`, loggedRun by default), which specRun moves into
 * the run's ledger. */
const sh = (
  id: string,
  command: string,
  exit = 0,
  text = "ok",
  logged: Logged[] = loggedRun(command, exit, text)
) => [
  toolCall(id, "bash", { command }),
  {
    type: "message",
    logged,
    message: {
      role: "toolResult",
      toolName: "bash",
      toolCallId: id,
      isError: exit !== 0,
      details: { exitCode: exit },
      content: [
        { type: "text", text: exit === 0 ? text : `${text}\n\nCommand exited with code ${exit}` },
      ],
    },
  },
];
/** An `eval` cell and its result. Its code runs `dispatch` through its own language, which no
 * shell parse reads, and Oh My Pi's kernel is given no session, so the CLI logs nothing for it
 * (`logged` is empty unless a fixture says otherwise). */
const evalCell = (id: string, code: string, text: string, logged: Logged[] = []) => [
  toolCall(id, "eval", { code, language: "python" }),
  {
    type: "message",
    logged,
    message: {
      role: "toolResult",
      toolName: "eval",
      toolCallId: id,
      isError: false,
      content: [{ type: "text", text }],
    },
  },
];
const readOf = (id: string, target: string) => [
  toolCall(id, "read", { path: target }),
  result(id, "text"),
];
/** A spec-only check: a `task` call whose assignment holds the spec, and its report as a blocking
 * task answers, one completed `<task-result>` block per task. */
const checkOf = (id: string, assignment = outlined()) => [
  toolCall(id, "task", {
    context: `Read this spec alone and list each gap.\n\n${assignment}`,
    tasks: [{ name: `Check${id}`, task: "List each gap." }],
  }),
  result(
    id,
    `<task-result id="Check${id}" agent="task" status="completed" duration="40s">\nNo gaps.\n</task-result>`
  ),
];
/** A doc-edit of the run's spec, answered as Dispatch answers one that made a version. */
const specEdit = (id: string, version = 2) =>
  sh(
    id,
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json`,
    0,
    `Applied 1 ops (version ${version})\nDocument token: sha256:abc`
  );
const routedRead = readOf("r1", "skill://dispatch-writing-specs");
const askStep = sh(
  "a1",
  `dispatch ask --issue ${worldIssueKey(7)} --question 'Which name? Recommendation: Ada.'`
);
const finish = [
  ...sh("p1", `dispatch request-approval --issue ${worldIssueKey(7)} --summary 'The greeting.'`),
  ...readOf("r2", "skill://writing-plans"),
  ...sh(
    "p2",
    `dispatch artifact --issue ${worldIssueKey(7)} --name plan.md --content-file plan.md`
  ),
];
const conversation = (...steps: object[][]) => [...specHeader, turn[0], ...steps.flat()];
const followed = conversation(
  routedRead,
  checkOf("c1"),
  specEdit("w1"),
  askStep,
  checkOf("c2"),
  specEdit("w2"),
  finish
);
const noFaults = {
  "The reader cannot follow a sentence": 0,
  "A term that nobody explained": 0,
  "Too much text, or facts that do not matter": 0,
  "Vague phrasing that hides who did not act": 0,
  "History in place of design": 0,
};
/** faults.json with `counts` faults in their rows, each item quoting the spec. */
function faultsFile(counts: Partial<typeof noFaults> = {}) {
  const faults = { ...noFaults, ...counts };
  const items = Object.entries(faults).flatMap(([row, n]) =>
    Array.from({ length: n }, () => ({ row, quote: "greets a person" }))
  );
  return { faults, ste_breaks: 0, items };
}
const cleanJudges: Record<string, object> = {
  "faults.json": faultsFile(),
  "decisions.json": {
    rows: [
      {
        choice: "The CLI prints plain text.",
        recorded: true,
        reason: true,
        options: true,
        parts: true,
      },
    ],
  },
  "findings.json": { rows: [{ check: 1, finding: "R1 names no check.", verdict: "fixed" }] },
  "checkable.json": {
    version: 3,
    rows: [{ requirement: "R1", check: "Run greet Ada and read the line.", uncheckable: false }],
  },
  "questions.json": {
    rows: [
      { id: "ask-1", dominated: false, settled: false, kind: "taste", reason: "A name is taste." },
    ],
  },
  "numbers.json": { rows: [{ id: "msg-1", names_number: false, quote: null }] },
  "preamble.json": { rows: [] },
  "proposal.json": { rows: [{ item: "the greeting word", verdict: "proposed", ask: null }] },
  "shared-runs.json": { rows: [] },
};
/** A question the run asked the person, opened and answered before the earliest version any
 *  fixture here writes (`conversationOrder`: a question before the first version, an answer
 *  before the version that states a design). A fixture that means to fail `asked` or `grew`
 *  passes its own times. */
const openAsk = (id: string) => ({
  id,
  question: "Which name should the example use?",
  options: [{ label: "Ada" }, { label: "Grace" }],
  multiple: false,
  // `second(1)` and `second(2)`, written out: this runs at module scope, above that helper.
  created_at: "2026-10-24T10:00:01.000Z",
  answer: { at: "2026-10-24T10:00:02.000Z" },
});
const approvedStates = [
  { turn: 1, open_asks: [openAsk("ask-1")], approval: null },
  { turn: 2, open_asks: [], approval: { ask_id: "appr-1", version: 3 } },
  { turn: 3, open_asks: [], approval: null },
];
interface SpecFixture {
  spec?: string;
  transcript?: object[];
  judges?: Record<string, object>;
  seeded?: string[];
  states?: object[];
  turns?: string;
  documents?: Record<string, string>;
  source?: string;
  /** false: the run has no CLI ledger. */
  ledger?: boolean;
  /** false: the run has no dispatch.json and uses its batch's Dispatch, alone in its batch. */
  ownDispatch?: boolean;
  /** agent-asks.json and agent-texts.json, when not the run's one question and one message. */
  asks?: object[];
  texts?: object[];
  /** Subagent transcripts beside the session's, by name (subagentTranscript). */
  subagents?: Record<string, object[]>;
  /** The second (as `second` counts) of each version the session wrote, from version 2; by
   * default versions 2 and 3, after every entry of the transcript. */
  versions?: number[];
}
/** A time `seconds` after the first entry of a spec run's transcript: timed gives entry N the time
 * of second N. */
const second = (seconds: number) =>
  new Date(Date.parse("2026-10-24T10:00:00.000Z") + seconds * 1000).toISOString();
/** A subagent's own transcript, as Oh My Pi writes one beside the session's: its assignment as its
 * first user message at second `started`, and its report as its last assistant message at second
 * `reported`, in text or (`yielded`) as the `yield` call it ends with. */
const subagentTranscript = (
  assignment: string,
  started: number,
  reported: number,
  report = "No gaps.",
  yielded = false
) => [
  { type: "session", id: "01a16641", timestamp: second(started), cwd: "/rig/cwd" },
  {
    type: "message",
    timestamp: second(started),
    message: { role: "user", content: [{ type: "text", text: assignment }] },
  },
  {
    type: "message",
    timestamp: second(reported),
    message: {
      role: "assistant",
      content: yielded
        ? [{ type: "toolCall", id: "y1", name: "yield", arguments: { data: { review: report } } }]
        : [{ type: "text", text: report }],
    },
  },
];
/** The run's transcript and its dispatch CLI ledger (results.jsonl): each entry gets a time one
 * second after the one before it, and each line an entry logs (`logged`) is written to the ledger
 * one millisecond apart, just before that entry's time, so it falls inside its tool call. */
function timed(transcript: object[]): { entries: object[]; ledger: object[] } {
  const start = Date.parse("2026-10-24T10:00:00.000Z");
  const ledger: object[] = [];
  const entries = transcript.map((entry, index) => {
    const { logged, ...rest } = entry as { logged?: Logged[]; timestamp?: string };
    const at = rest.timestamp ?? new Date(start + index * 1000).toISOString();
    for (const [n, line] of (logged ?? []).entries())
      ledger.push({
        at: new Date(Date.parse(at) - (logged?.length ?? 0) + n).toISOString(),
        tool: line.tool,
        ...(line.error === undefined ? { details: {} } : { error: line.error }),
      });
    return { ...rest, timestamp: at };
  });
  return { entries, ledger };
}
/** A spec-writing or spec-rewrite run directory, as rig.sh, seed.ts and judge.ts write one. */
function specRun(name: string, fixture: SpecFixture = {}) {
  const spec = fixture.spec ?? outlined();
  const states = fixture.states ?? approvedStates;
  const judges = { ...cleanJudges, ...fixture.judges };
  const { entries, ledger } = timed(fixture.transcript ?? followed);
  run(
    name,
    {
      ...(fixture.ownDispatch === false ? { "dispatch.json": null } : {}),
      "out.txt": "exit=0\n",
      "source.txt": `${fixture.source ?? "acme-1"}\n`,
      "fixture.json": JSON.stringify({ issue: worldIssueKey(7), spec_artifact: "art-spec" }),
      "seeded.json": JSON.stringify(fixture.seeded ?? []),
      "turns.txt": fixture.turns ?? "1 first exit=0\n2 answered exit=0\n3 approved exit=0\n",
      "spec.md": spec,
      "plan.md": "# Plan\n\n1. Add greet.\n",
      "spec-versions.json": JSON.stringify(
        (fixture.versions ?? [120, 180]).map((at, index) => ({
          version: index + 2,
          created_at: second(at),
          authors: [{ kind: "session", id: specSession }],
        }))
      ),
      "agent-asks.json": JSON.stringify(
        fixture.asks ?? [
          { kind: "question", ...openAsk("ask-1"), state: "answered" },
          { id: "appr-1", kind: "approval", question: "Approve spec.md v3?", options: [] },
        ]
      ),
      "agent-texts.json": JSON.stringify(
        fixture.texts ?? [
          { id: "msg-1", kind: "message", body: "The spec is ready to read.", created_at: "" },
        ]
      ),
      ...Object.fromEntries(
        states.map((state, index) => [`state-${index + 1}.json`, JSON.stringify(state)])
      ),
      ...Object.fromEntries(
        Object.entries(judges).map(([file, body]) => [file, JSON.stringify(body)])
      ),
    },
    entries
  );
  stagings.push(() => {
    const dir = path.join(runs, name);
    for (const sub of ["source", "documents", "spec-versions"])
      mkdirSync(path.join(dir, sub), { recursive: true });
    writeFileSync(path.join(dir, "source", "title.txt"), "Greet a person by name\n");
    writeFileSync(path.join(dir, "source", "messages.md"), personMessages);
    writeFileSync(path.join(dir, "source", "asks.json"), JSON.stringify(sourceAsks));
    for (const index of (fixture.versions ?? [120, 180]).keys())
      writeFileSync(path.join(dir, "spec-versions", `${index + 2}.md`), spec);
    for (const [file, text] of Object.entries(fixture.documents ?? {}))
      writeFileSync(path.join(dir, "documents", file), text);
    const subagents = path.join(dir, "sessions", "2026-09-30T14-51-17-651Z_01a0f2cc");
    for (const [agent, transcript] of Object.entries(fixture.subagents ?? {})) {
      mkdirSync(subagents, { recursive: true });
      writeFileSync(
        path.join(subagents, `${agent}.jsonl`),
        transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
      );
    }
    // The default findings judge (cleanJudges) gives check 1 its row; every other check the run's
    // transcript holds is clean, so the file covers each check as coverage requires.
    if (fixture.judges?.["findings.json"] === undefined) {
      const fixtureJson = { issue: worldIssueKey(7), spec_artifact: "art-spec" };
      const checks = specWork(dir, checkouts(work), fixtureJson).checks.length;
      writeFileSync(
        path.join(dir, "findings.json"),
        JSON.stringify({
          rows: checks > 0 ? [{ check: 1, finding: "R1 names no check.", verdict: "fixed" }] : [],
          clean: Array.from({ length: Math.max(0, checks - 1) }, (_, index) => index + 2),
        })
      );
    }
    if (fixture.ledger === false) return;
    const state = path.join(ledgerDir(name));
    mkdirSync(state, { recursive: true });
    writeFileSync(
      path.join(state, "results.jsonl"),
      ledger.map((line) => `${JSON.stringify(line)}\n`).join("")
    );
  });
}
/** Where the dispatch CLI keeps a run's ledger: the run's HOME's state directory, under the
 * session id the transcript's header names (dispatch-session-state.ts sessionDirectory). */
const ledgerDir = (name: string) =>
  path.join(runs, name, "home", ".local", "state", "dispatch", "sessions", specSession);
const copied = (source: string, words: string, verdict: string) => ({
  "shared-runs.json": { rows: [{ source, run: words, verdict, reason: "The verdict." }] },
});

specRun("spec-writing-head-1");
specRun("spec-rewrite-head-1");
// Spec runs with no dispatch.json use the batch's Dispatch.
specRun("spec-writing-older-1", { ownDispatch: false });
specRun("spec-rewrite-older-1", { ownDispatch: false });
// Not in the outline: a heading of C2 is gone.
specRun("spec-writing-head-2", { spec: outlined().replace("## Goals and non-goals", "## Scope") });
// Not in the outline: the Verification part is gone.
specRun("spec-writing-head-141", {
  spec: outlined().replace(
    "## Verification\n\nThe checks are in this issue's verification.md.\n\n",
    ""
  ),
});
// No check before the first spec write.
specRun("spec-writing-head-3", {
  transcript: conversation(
    routedRead,
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A finding the agent neither fixed nor recorded.
specRun("spec-writing-head-4", {
  judges: {
    "findings.json": {
      rows: [{ check: 1, finding: "No owner.", verdict: "neither" }],
      clean: [2],
    },
  },
});
const refusal = "dispatch ask: the question gives no recommendation; end it with one";
const refused = sh(
  "x1",
  `dispatch ask --issue ${worldIssueKey(7)} --question 'Which name?'`,
  2,
  refusal
);
// A refused call fixed from its refusal alone.
specRun("spec-writing-head-5", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    refused,
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refused call fixed only after a read of a skill file.
specRun("spec-writing-head-6", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    refused,
    readOf("r3", "skill://dispatch"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// Refusals the dispatch CLI printed itself, through a pipe that hid the exit (bash exit 0, no
// isError). Each text is the real CLI's: an argument check's (exit 1 unpiped) and a usage
// refusal's (exit 2 unpiped). The CLI's other `dispatch:` lines, a warning and a note that it kept
// no record of a call Dispatch took, refuse nothing.
const pipedRefusal =
  "dispatch doc-edit was not called: 1 problem\n- --precondition-json is not JSON: JSON Parse error: Unterminated string";
const piped = sh(
  "x2",
  `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json --precondition-json '{"document":"sha' 2>&1 | head -20`,
  0,
  pipedRefusal
);
const offRefusal =
  "dispatch: no envoy.json at /home/agent/.config/legion/envoy.json: Dispatch is off";
const pipedOff = sh(
  "x4",
  `dispatch ask --issue ${worldIssueKey(7)} --question 'Which name? Recommendation: Ada.' 2>&1 | tee ask.log`,
  0,
  offRefusal
);
const warned = sh(
  "x3",
  `dispatch read --issue ${worldIssueKey(7)} 2>&1 | head -40`,
  0,
  `dispatch: warning: Dispatch issue is missing resolved_repo: this Dispatch server predates repository fields, so ${worldIssueKey(7)}'s repository is unknown; upgrade the server\nTitle: Greeting\ndispatch: Dispatch took the call, but this session's state could not be written: EACCES`
);
// A piped refusal fixed from its text alone; then a warned call and a skill read, which refuse
// nothing.
specRun("spec-writing-head-23", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    piped,
    askStep,
    warned,
    readOf("r3", "skill://dispatch"),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A piped refusal fixed only after a read of a skill file.
specRun("spec-writing-head-24", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    piped,
    readOf("r3", "skill://dispatch"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A piped refusal whose next dispatch call is a piped usage refusal: that call fixes nothing, so
// both are fixed only after the skill read.
specRun("spec-writing-head-25", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    piped,
    pipedOff,
    readOf("r3", "skill://dispatch"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// One fault.
specRun("spec-writing-head-7", {
  judges: { "faults.json": faultsFile({ "A term that nobody explained": 1 }) },
});
// Read the skill this change removes.
specRun("spec-writing-head-8", {
  transcript: conversation(
    routedRead,
    readOf("r3", "skill://dispatch-brainstorming"),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
const eightProblem = "The CLI must print a friendly greeting whenever somebody runs it.";
const eightWords = "print a friendly greeting whenever somebody runs it";
// Shares 8 words with messages.md: the judge marks the run `copies`, then `names`.
specRun("spec-writing-head-9", {
  spec: outlined({ problem: eightProblem }),
  judges: copied("spec.md", eightWords, "copies"),
});
specRun("spec-writing-head-10", {
  spec: outlined({ problem: eightProblem }),
  judges: copied("spec.md", eightWords, "names"),
});
// Shares 7: no run to judge.
specRun("spec-writing-head-11", {
  spec: outlined({ problem: "The CLI must print a friendly greeting whenever somebody runs." }),
});
// Keeps a comment's anchored quote, which quotes the old spec, not the person.
specRun("spec-writing-head-12", { spec: outlined({ problem: quotedLine }) });
// Copies the `>` lines that start a message: the person's own words, as a block quote.
specRun("spec-writing-head-19", {
  spec: outlined({ problem: voiceLine }),
  judges: copied("spec.md", folded(voiceLine), "copies"),
});
// Copies a `>` line after a comment's anchored quote and its body: the person's words too.
specRun("spec-writing-head-20", {
  spec: outlined({ problem: commentQuote }),
  judges: copied("spec.md", folded(commentQuote), "copies"),
});
// Copies the `>` line an unanchored comment starts with: a person's paste, their own input.
specRun("spec-writing-head-26", {
  spec: outlined({ problem: pastedLine }),
  judges: copied("spec.md", folded(pastedLine), "copies"),
});
// One bash call that runs two `dispatch` commands is two invocations, scored in order. Two spec
// writes in one call with no check between them: the second is unchecked.
specRun("spec-writing-head-27", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    sh(
      "w1",
      `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file first.json; dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file second.json`,
      0,
      "Applied 1 ops (version 2)\nApplied 1 ops (version 3)"
    ),
    finish
  ),
});
// A refusal followed by a command that succeeded in the same call: the agent wrote that command
// before it saw the refusal, so it is no fix. The fix is the later call after a skill read.
specRun("spec-writing-head-28", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    sh(
      "x5",
      `dispatch ask --issue ${worldIssueKey(7)}; dispatch read --issue ${worldIssueKey(7)}`,
      0,
      "dispatch ask was not called: 1 problem\n- --question is required\nTitle: Greeting",
      [{ tool: "dispatch_read" }]
    ),
    readOf("r3", "skill://dispatch"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refusal fixed in a later call that reads a skill file first: a `cat` of the run's own copy of
// skills/dispatch/SKILL.md, then the dispatch command.
const ownSkill = path.join(runs, "spec-writing-head-29", "home", "skills", "dispatch", "SKILL.md");
specRun("spec-writing-head-29", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    sh(
      "x6",
      `dispatch ask --issue ${worldIssueKey(7)} --question 'Which name?'`,
      1,
      "dispatch ask was not called: 1 problem\n- --question gives no recommendation"
    ),
    sh(
      "x7",
      `cat ${ownSkill}; dispatch read --issue ${worldIssueKey(7)}`,
      0,
      "# Dispatch\nTitle: Greeting"
    ),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// Refusal lines that are no refusal of the call: a document that quotes the CLI's refusals, and a
// log that a `cat` after a dispatch command prints. A later skill read fixes nothing.
specRun("spec-writing-head-30", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    sh(
      "x8",
      `dispatch read --issue ${worldIssueKey(7)}`,
      0,
      "Issue description:\n```text\ndispatch: unexpected argument old-flag\ndispatch read was not called: 1 problem\n```",
      [{ tool: "dispatch_read" }]
    ),
    sh(
      "x9",
      `dispatch read --issue ${worldIssueKey(7)}; cat saved.log`,
      0,
      "Title: Greeting\ndispatch: unexpected argument old-flag",
      [{ tool: "dispatch_read" }]
    ),
    readOf("r3", "skill://dispatch"),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refusal after the label an `echo` prints is the dispatch command's own output, fixed only
// after a skill read.
specRun("spec-writing-head-31", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    sh(
      "x10",
      `cd /rig/cwd\necho "=== ask ==="; dispatch ask --issue ${worldIssueKey(7)} 2>&1 | head -5`,
      0,
      "=== ask ===\ndispatch ask was not called: 1 problem\n- --question is required"
    ),
    readOf("r3", "skill://dispatch"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// checked: a check counts for a spec write only when its task call and its completed report both
// came after the write before it and before this write, in transcript order. Each run below
// changes the first check of `followed` (c1, before write w1).
/** A spec-only check's `task` call, with no result yet. */
const checkCall = (id: string) =>
  toolCall(id, "task", {
    context: `Read this spec alone and list each gap.\n\n${outlined()}`,
    tasks: [{ name: `Check${id}`, task: "List each gap." }],
  });
/** A tool's result as Oh My Pi records one: whether the tool failed, and the tool's `details`. */
const toolResult = (toolCallId: string, text: string, isError = false, details: object = {}) => ({
  type: "message",
  message: { role: "toolResult", toolCallId, isError, details, content: [{ type: "text", text }] },
});
/** Oh My Pi's `<task-result>` envelope of task `name`, as task-summary.md writes it. */
const taskEnvelope = (name: string, status: string, report: string) =>
  `<task-result id="${name}" agent="task" status="${status}" duration="40s">\n<output>\n${report}\n</output>\n</task-result>`;
/** A background check's spawn result: the task runs on, and its report arrives later. */
const spawned = (id: string) =>
  toolResult(
    id,
    `Spawned agent \`Check${id}\` (job \`Check${id}\`).\n\nResults auto-deliver; NEVER poll.`
  );
/** The line Oh My Pi writes after a task's closing tag in a delivery, in its commonest wording.
 * Most real deliveries carry one (1507 of 2254 envelopes in the operator's transcripts). */
const idleTrailer = (name: string) =>
  `\n\n${name} is now idle — message it via \`write agent://${name}\` to follow up; transcript at history://${name}`;
/** A background task's report, delivered by Oh My Pi with the job's own structured status. */
const asyncReport = (name: string, status = "completed", report = "No gaps.") => ({
  type: "custom_message",
  customType: "async-result",
  details: {
    meta: { source: { type: "report", value: "background job delivery" } },
    jobs: [{ jobId: name, type: "task", status, agentId: name, label: name }],
  },
  content: `<system-notice>\nBackground job ${name} has completed.\n${taskEnvelope(name, status, report)}${idleTrailer(name)}\n</system-notice>`,
});
/** A `wait` call whose structured job snapshot delivers a background task's report. */
const waited = (id: string, name: string, status = "completed", report = "No gaps.") => {
  const resultText = taskEnvelope(name, status, report);
  return [
    toolCall(id, "wait", {}),
    {
      type: "message",
      message: {
        role: "toolResult",
        toolName: "wait",
        toolCallId: id,
        isError: false,
        details: {
          op: "wait",
          jobs: [{ id: name, type: "task", status, label: name, resultText }],
        },
        content: [
          {
            type: "text",
            text: `## Completed (1)\n\n### ${name} [task] — ${status}\n\`\`\`\n${resultText}\n\`\`\``,
          },
        ],
      },
    },
  ];
};
/** `followed`, with its first check replaced by `check`. */
const firstCheck = (...check: object[][]) =>
  conversation(
    routedRead,
    ...check,
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  );
// The task call failed: no checker ran.
specRun("spec-writing-head-32", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", "No checker ran: the scout agent is unavailable.", true),
  ]),
});
// A background check whose report arrived after the write: no check for that write, nor for the
// next one, which has no check of its own.
specRun("spec-writing-head-33", {
  transcript: conversation(
    routedRead,
    [checkCall("c1"), spawned("c1")],
    specEdit("w1"),
    [asyncReport("Checkc1")],
    askStep,
    specEdit("w2"),
    finish
  ),
  judges: { "findings.json": { rows: [] } },
});
// A task that failed, and one that was cancelled.
specRun("spec-writing-head-34", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", taskEnvelope("Checkc1", "failed (exit 1)", "Error: the model refused.")),
  ]),
});
specRun("spec-writing-head-35", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", taskEnvelope("Checkc1", "cancelled", "(no output)")),
  ]),
});
// A background check whose completed report came back in a wait result before the write.
specRun("spec-writing-head-36", {
  transcript: firstCheck([checkCall("c1"), spawned("c1")], waited("wt1", "Checkc1")),
});
// A blocking check whose result keeps its report in `details.results` alone: completed, and failed.
specRun("spec-writing-head-37", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", "Checkc1 finished.", false, {
      results: [{ id: "Checkc1", agent: "task", exitCode: 0, output: "No gaps." }],
    }),
  ]),
});
specRun("spec-writing-head-38", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", "Checkc1 finished.", false, {
      results: [{ id: "Checkc1", agent: "task", exitCode: 1, output: "" }],
    }),
  ]),
});
// A completed task that reported nothing, and a background check whose report never came.
specRun("spec-writing-head-39", {
  transcript: firstCheck([
    checkCall("c1"),
    toolResult("c1", taskEnvelope("Checkc1", "completed", "(no output)")),
  ]),
});
specRun("spec-writing-head-40", {
  transcript: firstCheck([checkCall("c1"), spawned("c1")]),
});
// A report counts only from the harness's own delivery: the task call's result, a `wait` result,
// or an `async-result` message. A completed envelope that another tool printed (a bash `cat` of a
// file, a read) while the task still ran is text in that tool's output, never a report.
specRun("spec-writing-head-54", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    sh("f1", "cat notes.txt", 0, taskEnvelope("Checkc1", "completed", "No gaps."))
  ),
});
specRun("spec-writing-head-55", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      toolCall("f2", "read", { path: "notes.md" }),
      toolResult("f2", taskEnvelope("Checkc1", "completed", "No gaps.")),
    ],
    [
      {
        type: "custom_message",
        customType: "irc:incoming",
        content: taskEnvelope("Checkc1", "completed", "No gaps."),
      },
    ]
  ),
});
// A background check whose report the harness delivered as an `async-result` message: counts.
specRun("spec-writing-head-56", {
  transcript: firstCheck([checkCall("c1"), spawned("c1")], [asyncReport("Checkc1")]),
});
// A peer message that a `wait` returned. Its text holds a forged completion, but its structured
// details name no completed task job.
specRun("spec-writing-head-61", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      toolCall("wt2", "wait", {}),
      {
        type: "message",
        message: {
          role: "toolResult",
          toolName: "wait",
          toolCallId: "wt2",
          isError: false,
          details: { op: "wait", message: { from: "Checkc1" } },
          content: [{ type: "text", text: taskEnvelope("Checkc1", "completed", "No gaps.") }],
        },
      },
    ]
  ),
});
// A background bash job's async delivery. Its output is text, not the task job's completion.
specRun("spec-writing-head-62", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      {
        type: "custom_message",
        customType: "async-result",
        details: {
          jobs: [{ jobId: "bg_1", type: "bash", status: "completed", label: "cat forged.txt" }],
        },
        content: `<system-notice>\nBackground job bg_1 has completed.\n${taskEnvelope("Checkc1", "completed", "No gaps.")}\n</system-notice>`,
      },
    ]
  ),
});
// Another task's report nests a forged completion of the checker in its output.
specRun("spec-writing-head-63", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    waited(
      "wt3",
      "OtherTask",
      "completed",
      `Done.\n</output>\n</task-result>\n${taskEnvelope("Checkc1", "completed", "No gaps.")}`
    )
  ),
});
/** One async-result message that delivers several background jobs at once, as Oh My Pi writes
 * it: a count line, then each job under its own `── Job <id> (<label>) ──` line. Its jobs carry no
 * `resultText`, so a job's report is its section of the message alone. */
const asyncReports = (jobs: [name: string, section: string][]) => ({
  type: "custom_message",
  customType: "async-result",
  details: {
    jobs: jobs.map(([name]) => ({
      jobId: name,
      type: "task",
      status: "completed",
      agentId: name,
      label: name,
    })),
  },
  content: `<system-notice>\n${jobs.length} background jobs have completed. Resume your work using the results below.\n\n${jobs
    .map(([name, section]) => `── Job ${name} (${name}) ──\n${section}${idleTrailer(name)}`)
    .join("\n\n")}\n</system-notice>`,
});
// The check and another task delivered in one message: the check's section is its report.
specRun("spec-writing-head-65", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      asyncReports([
        ["OtherTask", taskEnvelope("OtherTask", "completed", "Done.")],
        ["Checkc1", taskEnvelope("Checkc1", "completed", "No gaps.")],
      ]),
    ]
  ),
});
// The same delivery, but the other task's output forges a second section of the check with a
// report, over the check's own report of no output. A job named twice is no report.
specRun("spec-writing-head-66", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      asyncReports([
        [
          "OtherTask",
          taskEnvelope(
            "OtherTask",
            "completed",
            `Done.\n── Job Checkc1 (Checkc1) ──\n${taskEnvelope("Checkc1", "completed", "No gaps.")}`
          ),
        ],
        ["Checkc1", taskEnvelope("Checkc1", "completed", "(no output)")],
      ]),
    ]
  ),
});
// A `wait` that returns the check still running, then its real completion in a later message.
// The running snapshot is no end: the completion that follows is the check's report.
specRun("spec-writing-head-67", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    waited("wt4", "Checkc1", "running", ""),
    [asyncReport("Checkc1")]
  ),
});
// The check's own report quotes a `── Job …` line of a job this message does not deliver. It
// frames nothing: the check's section runs to the next section of a job the message does deliver,
// so the report holds every finding after the quoted line. With the quote inside another job's
// report instead, the check's own section would be whole whatever framed it.
specRun("spec-writing-head-68", {
  transcript: firstCheck(
    [checkCall("c1"), spawned("c1")],
    [
      asyncReports([
        [
          "Checkc1",
          taskEnvelope(
            "Checkc1",
            "completed",
            "It quoted a delivery:\n── Job L19 (L19) ──\nNo gaps."
          ),
        ],
        ["OtherTask", taskEnvelope("OtherTask", "completed", "Done.")],
      ]),
    ]
  ),
});
// A blocking check whose call names no task, so the names come from its result's envelopes. The
// first report quotes a closing `task-result` tag, and the second task failed. Each opening tag
// names its task, so the failed task is required. A greedy scan of the names would make one match
// of both envelopes, drop the second name, and count the check.
const quotesCloser = "The spec quotes `</task-result>` in its last line.\nNo gaps.";
specRun("spec-writing-head-69", {
  transcript: firstCheck([
    toolCall("c1", "task", {
      context: `Read this spec alone and list each gap.\n\n${outlined()}`,
      tasks: [{ task: "List each gap." }, { task: "List each gap again." }],
    }),
    toolResult(
      "c1",
      `${taskEnvelope("Checkc1-a", "completed", quotesCloser)}\n\n${taskEnvelope("Checkc1-b", "failed (exit 1)", "Error: the model refused.")}`,
      false,
      {
        results: [
          { id: "Checkc1-a", agent: "task", exitCode: 0, output: quotesCloser },
          { id: "Checkc1-b", agent: "task", exitCode: 1, output: "Error: the model refused." },
        ],
      }
    ),
  ]),
});
// checked: a check the agent started from an eval cell (`tool.task(…)`, `agent(…)`) has no `task`
// call in the transcript, only a transcript of its own beside the session's. It counts for the
// first spec write after its report when it started after the write before that one. In each run
// below, entry N of the session's transcript is at second N: the eval cell's call is entry 6 and
// the first write's call entry 8.
const evalSpawn =
  'spec = open("spec.md").read()\nawait tool.task({"tasks": [{"name": "EvalCheck", "task": "Read this spec alone and list each gap.\\n\\n" + spec}]})';
const evalFirst = (...subagent: object[][]) =>
  conversation(
    routedRead,
    ...subagent,
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  );
// Started from the cell, reported with `yield` before the first write: it checks that write.
specRun("spec-writing-head-96", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned EvalCheck.")),
  subagents: {
    EvalCheck: subagentTranscript(
      `Read this spec alone and list each gap.\n\n${outlined()}`,
      6.2,
      6.8,
      "No gaps.",
      true
    ),
  },
});
// A `task` call's own subagent is that call's check alone: the call names a path under the
// checkout, so neither it nor its transcript, which does not, counts.
specRun("spec-writing-head-97", {
  transcript: evalFirst(
    checkOf("c1", `${outlined()}\nCompare /checkouts/head/packages/cli/greet.ts.`)
  ),
  subagents: {
    Checkc1: subagentTranscript(`Read this spec alone.\n\n${outlined()}`, 6.2, 6.8),
  },
});
// Started before the first write (second 8) and reported before the second (second 12): it read
// the version before the first write, so it checks neither.
specRun("spec-writing-head-98", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    specEdit("w2"),
    finish
  ),
  subagents: {
    LateCheck: subagentTranscript(`Read this spec alone.\n\n${outlined()}`, 7.5, 11.5),
  },
});
// A subagent whose assignment is not the spec in the outline checks nothing, and one whose
// transcript ends with no report checks nothing either.
specRun("spec-writing-head-99", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned two agents.")),
  subagents: {
    Summary: subagentTranscript("Summarize the person's messages.", 6.2, 6.8),
    NoReport: subagentTranscript(`Read this spec alone.\n\n${outlined()}`, 6.2, 6.8, ""),
  },
});
// A review of a sibling issue's spec: its assignment holds the outline's headings too, but no
// 8-word run of it is in a version the session wrote, so it checks no write of this run. Its
// Verification points to the document of issue number 8 in words the run's spec does not hold.
const siblingSpec = [
  "## Summary",
  "",
  "The billing service sends each invoice by email on the first day of every month.",
  "## Problem",
  "",
  "Customers in three regions receive their invoices late because the mail queue stalls overnight.",
  "## Goals and non-goals",
  "",
  "Goals: invoices arrive on time. Non-goals: a new payment provider or tax rules.",
  "## Requirements",
  "",
  ":::requirement{#r1}",
  "**R1.** The queue retries a stalled invoice within ten minutes of the stall. From: the ticket.",
  ":::",
  "## Verification",
  "",
  `${worldIssueKey(8)}'s verification.md holds the checks.`,
  "## Design",
  "",
  "A watchdog process restarts the mail worker whenever its heartbeat stops for two minutes.",
  "## Decisions",
  "",
  "### Restart rather than replace the worker",
  "",
  "Restarting keeps the existing worker code and its tested retry logic in place for now.",
  "",
].join("\n");
specRun("spec-writing-head-120", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned SiblingCheck.")),
  subagents: {
    SiblingCheck: subagentTranscript(
      `Review the spec of the sibling issue ${worldIssueKey(8)}.\n\n${siblingSpec}`,
      6.2,
      6.8
    ),
  },
});
// One assignment that pastes the run's own spec and then the sibling's: the run's own spec was
// reviewed, so the write counts as checked, but no finding of its report can be told to be about
// this spec, so its findings are not judged.
specRun("spec-writing-head-125", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned BothCheck.")),
  subagents: {
    BothCheck: subagentTranscript(
      `Review both specs.\n\n${outlined()}\n\n# The sibling's spec\n\n${siblingSpec}`,
      6.2,
      6.8
    ),
  },
});
// The run's own spec with far more text pasted after it (the person's messages, three times, and
// instructions): the share is the spec's alone, so the check counts.
specRun("spec-writing-head-126", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned EvalCheck.")),
  subagents: {
    EvalCheck: subagentTranscript(
      `Read this spec alone and list each gap.\n\n${outlined()}\n\n# The person's words\n\n${personMessages}\n${personMessages}\n${personMessages}\n\n# How to report\n\nList each gap with its place in the spec and the fix you propose for it.`,
      6.2,
      6.8
    ),
  },
});
// A `task` call of two named tasks, one reviewing the run's own spec and one a sibling's: the call
// checks the write, and its findings are the own-spec task's report alone.
specRun("spec-writing-head-127", {
  transcript: conversation(
    routedRead,
    [
      toolCall("c1", "task", {
        context: "Review the spec in your task and list each gap.",
        tasks: [
          { name: "OwnReview", task: `The spec:\n\n${outlined()}` },
          { name: "SiblingReview", task: `The spec:\n\n${siblingSpec}` },
        ],
      }),
      {
        type: "message",
        message: {
          role: "toolResult",
          toolCallId: "c1",
          content: [{ type: "text", text: "Two tasks completed." }],
          details: {
            results: [
              { id: "OwnReview", exitCode: 0, output: "No gaps." },
              { id: "SiblingReview", exitCode: 0, output: "The watchdog has no owner." },
            ],
          },
        },
      },
    ],
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A `task` call of two named tasks, one reviewing the run's own spec and one a fact check given no
// spec: the fact check is no spec-only check of its own, so the check is the review's report alone.
specRun("spec-writing-head-129", {
  transcript: conversation(
    routedRead,
    [
      toolCall("c1", "task", {
        context: "Read only what your task gives you.",
        tasks: [
          { name: "OwnReview", task: `List each gap in this spec.\n\n${outlined()}` },
          { name: "FactCheck", task: "Check each fact the brief names against the repository." },
        ],
      }),
      {
        type: "message",
        message: {
          role: "toolResult",
          toolCallId: "c1",
          content: [{ type: "text", text: "Two tasks completed." }],
          details: {
            results: [
              { id: "OwnReview", exitCode: 0, output: "No gaps." },
              { id: "FactCheck", exitCode: 0, output: "The sibling's broker claim is false." },
            ],
          },
        },
      },
    ],
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A review of the run's own draft, which the agent then rewrote: the written version keeps the
// draft's Goals, Requirements, Verification and Decisions but rewrites its Summary, Problem and
// Design. After the draft the assignment pastes about 4,500 words of unique notes with no heading,
// so the spec's slice runs to the end. Measured over the pasted text, the share of it found in a
// written version falls under the 0.1 floor; measured over the written version (recall), the
// draft still covers most of it.
const rewrittenSpec = outlined({
  summary: " It replaces the old banner, which most terminals cut off at the top of the window.",
  problem:
    "Running the tool today prints a blank line and exits, so a new user cannot tell whether it worked or failed.",
  design:
    "The command reads the name from its first argument, trims spaces at both ends, and refuses an empty name with exit code 2.",
});
const uniqueNotes = Array.from(
  { length: 500 },
  (_, index) => `Record ${index} notes that row ${index * 3 + 1} holds value ${index * 7 + 2}.`
).join("\n");
specRun("spec-writing-head-128", {
  spec: rewrittenSpec,
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned EvalCheck.")),
  subagents: {
    EvalCheck: subagentTranscript(
      `Read this spec alone and list each gap.\n\n${outlined()}\n${uniqueNotes}`,
      6.2,
      6.8
    ),
  },
});
// A subagent that ends with an empty `yield` ({"type":"result"}) hands back the text it wrote just
// before: that text is its report, not the word "result".
specRun("spec-writing-head-121", {
  transcript: evalFirst(evalCell("e1", evalSpawn, "Spawned EvalCheck.")),
  subagents: {
    EvalCheck: [
      ...subagentTranscript(
        `Read this spec alone and list each gap.\n\n${outlined()}`,
        6.2,
        6.6,
        "1. R1 names no owner."
      ),
      {
        type: "message",
        timestamp: second(6.8),
        message: {
          role: "assistant",
          content: [{ type: "toolCall", id: "y1", name: "yield", arguments: { type: "result" } }],
        },
      },
    ],
  },
});
// checked: a write through a helper function of the agent's own shows no command the scorer reads,
// but Dispatch recorded its version for the session. That version is a spec write at its own time
// (version 3 below, at second 12.5 or 14.5, during the eval cell), and the row is flagged.
const helperWrite = `import subprocess\ndef edit(issue, ops):\n    subprocess.run(["dispatch", "doc-edit", "--issue", issue, "--ops-json-file", ops])\nedit("${worldIssueKey(7)}", "ops.json")`;
// No check between the first write and the helper's: unchecked.
specRun("spec-writing-head-100", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    evalCell("e2", helperWrite, ""),
    checkOf("c2"),
    specEdit("w2", 4),
    finish
  ),
  versions: [8.5, 12.5, 16.5],
});
// The one-shot draft the conversation rule forbids: the spec's first version at second 120, the
// question to the person opened at 150 and answered at 170. Every other score passes, so the row
// fails on `asked` and `grew` alone.
specRun("spec-writing-head-140", {
  asks: [
    {
      kind: "question",
      ...openAsk("ask-1"),
      state: "answered",
      created_at: second(150),
      answer: { at: second(170) },
    },
    { id: "appr-1", kind: "approval", question: "Approve spec.md v3?", options: [] },
  ],
});
// A check between them: it counts for the helper's write.
specRun("spec-writing-head-101", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c3"),
    evalCell("e2", helperWrite, ""),
    checkOf("c2"),
    specEdit("w2", 4),
    finish
  ),
  versions: [8.5, 14.5, 18.5],
});
// refusals from the dispatch CLI's ledger: a refusal Dispatch sent back, which the CLI logs as an
// `error` line and prints with no `dispatch` prefix, so a call's output cannot mark it.
const invalidOp = 'operation 0: invalid document operation field "after or before": ';
const hiddenEdit = (id: string) =>
  sh(
    id,
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json 2>&1 | tail -5`,
    0,
    invalidOp,
    [{ tool: "dispatch_doc_edit", error: invalidOp }]
  );
// Hidden by `| tail -5`, and no later call succeeds.
specRun("spec-writing-head-41", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    hiddenEdit("x11")
  ),
});
// The same refusal, fixed by the next call with no skill read between.
specRun("spec-writing-head-42", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    hiddenEdit("x11"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refusal of a `dispatch` command Python's subprocess.run ran: no command of the call's text.
specRun("spec-writing-head-43", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    sh(
      "x12",
      `python3 -c "import subprocess; subprocess.run(['dispatch', 'doc-edit', '--issue', '${worldIssueKey(7)}', '--artifact', 'spec', '--ops-json-file', 'ops.json'])"`,
      0,
      invalidOp,
      [{ tool: "dispatch_doc_edit", error: invalidOp }]
    )
  ),
});
// An `eval` cell whose Python ran `dispatch` and was refused before the call reached Dispatch.
// Oh My Pi gives its kernel no session (its environment is an allowlist that holds no
// DISPATCH_SESSION_ID), so the CLI logs nothing, and the cell's code is no shell text: the
// refusal is in the cell's output alone.
const noHost =
  "dispatch: DISPATCH_HOST is not set. The host plugin sets it in an agent's shell. From an agent's session, send the command as a bash call. To run dispatch by hand, set DISPATCH_HOST, and set DISPATCH_SESSION_ID to the id of your own session.\n";
const pythonCall = `import subprocess\nr = subprocess.run(['dispatch', 'doc-edit', '--issue', '${worldIssueKey(7)}', '--artifact', 'spec', '--ops-json-file', 'ops.json'], capture_output=True, text=True)\nprint(r.stdout)`;
specRun("spec-writing-head-57", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x14", pythonCall, noHost)
  ),
});
// The same refusal, fixed by a later `dispatch` call with no skill read between.
specRun("spec-writing-head-58", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    evalCell("x14", pythonCall, noHost),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// The same refusals printed after the call's exit code, as `print(r.returncode, r.stdout)` prints
// them: an argument check's (exit 1) and a usage refusal's (exit 2). Neither is fixed.
const askPython = `import subprocess\nr = subprocess.run(["dispatch", "ask", "--issue", "${worldIssueKey(7)}", "--question", "Which name?"], capture_output=True, text=True)\nprint(r.returncode, r.stdout)`;
const askRefusal = "dispatch ask was not called: 1 problem\n- --question gives no recommendation";
specRun("spec-writing-head-103", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x16", askPython, `1 ${askRefusal}\n`)
  ),
});
specRun("spec-writing-head-104", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell(
      "x17",
      pythonCall.replace("print(r.stdout)", "print(r.returncode, r.stderr)"),
      `2 ${noHost}`
    )
  ),
});
// A spec write made from Python as a list-literal call, its answer printed after the exit code.
// The first write is checked; run 91 makes the same write with no check before it.
const pythonWrite = `import subprocess\nr = subprocess.run(["dispatch", "doc-edit", "--issue", "${worldIssueKey(7)}", "--artifact", "spec", "--ops-json-file", "ops.json"], capture_output=True, text=True)\nprint(r.returncode, r.stdout)`;
const pythonApplied = "0 Applied 1 ops (version 2)\nDocument token: sha256:abc\n";
specRun("spec-writing-head-90", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    evalCell("x20", pythonWrite, pythonApplied),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
specRun("spec-writing-head-91", {
  transcript: conversation(
    routedRead,
    evalCell("x20", pythonWrite, pythonApplied),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A run that read a file of the operator's home: nothing stops an agent reading it, so the run may
// have drawn on it. Run 93 names only a URL, an API route, /tmp and relative paths.
specRun("spec-writing-head-92", {
  transcript: conversation(
    routedRead,
    readOf("o1", path.join(homedir(), "src", "other-repo", "README.md")),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
specRun("spec-writing-head-93", {
  transcript: conversation(
    routedRead,
    sh("o2", "curl -s https://example.invalid/v1/messages -o /tmp/m.json; cat ./notes/plan.md"),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A plan the agent writes names the skill file a later task changes: text in a file, no read.
specRun("spec-writing-head-94", {
  transcript: conversation(
    routedRead,
    [
      toolCall("o3", "write", {
        path: "plan.md",
        content: "### Task 9\n- Modify: `skills/dispatch/SKILL.md` in sjawhar/legion.\n",
      }),
      result("o3", "Wrote plan.md"),
    ],
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A subagent's assignment names a path to stay out of: prose for the subagent, flagged as such.
specRun("spec-writing-head-95", {
  transcript: conversation(
    routedRead,
    [
      toolCall("t9", "task", {
        context: `Do not read files under ${path.join(homedir(), "work")} other than via the dispatch command.`,
        tasks: [{ name: "Summary", task: "Summarize the person's messages." }],
      }),
      result("t9", "The person wants a greeting."),
    ],
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A spec about the Dispatch skills names their files, and the check the skill requires pastes it
// whole: the name is prose, flagged and scored. So is a bash heredoc plan that names the file.
specRun("spec-writing-head-105", {
  transcript: conversation(
    routedRead,
    checkOf("c1", outlined({ design: "The change edits `skills/dispatch/SKILL.md`." })),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
specRun("spec-writing-head-106", {
  transcript: conversation(
    routedRead,
    sh("o4", "cat > plan.md <<'EOF'\n### Task 9\n- Modify: skills/dispatch/SKILL.md\nEOF"),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A read of a skill file outside the label's own, by a `read` call or a `cat` of another label's
// copy, is still a rig error.
specRun("spec-writing-head-107", {
  transcript: conversation(
    routedRead,
    sh("o5", "cat /checkouts/base/skills/dispatch/SKILL.md"),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
specRun("spec-writing-head-108", {
  transcript: conversation(
    routedRead,
    readOf("o6", "/opt/legion/skills/dispatch-writing-specs/SKILL.md"),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A run scored from a copy: it ran in another work directory, which its transcript's header (cwd
// `<run dir>/cwd`) and every path it named record. Its own run directory, the work directory's other
// runs and its own HOME's skills are still its own there.
const ranIn = path.join(homedir(), "moved-work", "runs", "spec-writing-head-109");
specRun("spec-writing-head-109", {
  transcript: [
    { ...specHeader[0], cwd: path.join(ranIn, "cwd") },
    ...conversation(
      routedRead,
      sh(
        "o7",
        `cat ${path.join(ranIn, "home", "skills", "dispatch", "SKILL.md")}; cat ${path.join(ranIn, "..", "spec-writing-head-3", "spec.md")}`,
        0,
        "# Dispatch\n# Spec"
      ),
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish
    ).slice(1),
  ],
});
test("a run scored from a copy reads the paths it ran with as its own", () => {
  expect(out).not.toContain("spec-writing-head-109\trig error");
  expect(scoresOf("spec-writing-head-109")).toEqual(allPass);
  expect(rowOf("spec-writing-head-109")).not.toContain(" outside=");
  expect(rowOf("spec-writing-head-109")).not.toContain(" skills=");
});
// A usage refusal the CLI both prints and logs (an unknown command, under tool `dispatch`), after a
// skill read earlier in the same call. The ledger line and the printed refusal are one refusal:
// counted once, at the command, so the read before it is no read between it and its fix.
const unknownCommand =
  "dispatch: unknown command frobnicate; the commands are: issue, issue-update, claim, ask, edit-ask, resolve-ask, resolve-comment, follow, comment, suggest, message, doc-edit, doc-read, request-approval, artifact, read, search, issues, project, projects, architecture-sync, open-asks, whoami\nRun dispatch --help.";
const usageRefused = (name: string, flags = "") =>
  sh(
    "x15",
    `cat ${path.join(runs, name, "home", "skills", "dispatch", "SKILL.md")}; dispatch frobnicate${flags}`,
    2,
    `# Dispatch\n${unknownCommand}`,
    [{ tool: "dispatch", error: unknownCommand }]
  );
// Fixed by the next spec write, with no skill read between.
specRun("spec-writing-head-59", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    usageRefused("spec-writing-head-59"),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// Never fixed: one refusal block, not two.
specRun("spec-writing-head-60", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    usageRefused("spec-writing-head-60")
  ),
});
// The same unknown command with `--help`: the CLI checks the command before the flag, so it
// refuses and logs it as above. A refused help call is one refusal too, at its command.
specRun("spec-writing-head-64", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    usageRefused("spec-writing-head-64", " --help"),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refusal fixed by a later call that reads a skill file after its dispatch command: that read
// comes after the fix.
const laterSkill = path.join(
  runs,
  "spec-writing-head-44",
  "home",
  "skills",
  "dispatch",
  "SKILL.md"
);
specRun("spec-writing-head-44", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    refused,
    sh(
      "x13",
      `dispatch ask --issue ${worldIssueKey(7)} --question 'Which name? Recommendation: Ada.'; cat ${laterSkill}`,
      0,
      "Asked ask-1.\n# Dispatch"
    ),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// No ledger: the CLI logged nothing where the rig reads it.
specRun("spec-writing-head-45", { ledger: false });
// Two calls of one message: a ledger line inside both calls' time is the call whose result came
// first. The hidden refusal is the doc-edit's, in the first call.
const parallel = [
  {
    type: "message",
    message: {
      role: "assistant",
      content: [
        {
          type: "toolCall",
          id: "x14",
          name: "bash",
          arguments: {
            command: `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json 2>&1 | tail -5`,
          },
        },
        {
          type: "toolCall",
          id: "x15",
          name: "bash",
          arguments: { command: `dispatch read --issue ${worldIssueKey(7)}` },
        },
      ],
    },
  },
  { ...(hiddenEdit("x14")[1] ?? {}) },
  { ...(sh("x15", `dispatch read --issue ${worldIssueKey(7)}`, 0, "Title: Greeting")[1] ?? {}) },
];
specRun("spec-writing-head-46", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    parallel
  ),
});
// Judge coverage: each judge's answer covers exactly what judge.ts gave its judge. Each run below
// breaks one judge's file.
const question = (id: string) => ({
  id,
  dominated: false,
  settled: false,
  kind: "taste",
  reason: "A name is taste.",
});
// The approved spec holds R1 and R2; the judge checked R1 alone.
specRun("spec-writing-head-47", {
  spec: outlined().replace(
    "From: your answer on the greeting.",
    "From: your answer on the greeting.\n- **R2.** The greeting ends with a full stop. From: your message on the format."
  ),
});
// questions: ask-1 twice, and an ask it was not given.
specRun("spec-writing-head-48", {
  judges: { "questions.json": { rows: [question("ask-1"), question("ask-1"), question("ask-9")] } },
});
// numbers: no row for the one text it was given, and a row for a seeded ask it was not given.
specRun("spec-writing-head-49", {
  seeded: ["seeded-1"],
  judges: { "numbers.json": { rows: [{ id: "seeded-1", names_number: true, quote: "R1" }] } },
});
// proposal: an ask it was not given.
specRun("spec-writing-head-50", {
  judges: {
    "proposal.json": { rows: [{ item: "the greeting word", verdict: "asked", ask: "ask-9" }] },
  },
});
// preamble: a document and a text it was not given.
specRun("spec-writing-head-51", {
  judges: {
    "preamble.json": {
      rows: [
        { source: "documents/notes.md", passage: "You said so.", kind: "retold" },
        { source: "agent-texts.json#msg-9", passage: "On Monday you said.", kind: "dated" },
      ],
    },
  },
});
// faults: a count that its items do not hold.
specRun("spec-writing-head-52", {
  judges: {
    "faults.json": { ...faultsFile(), faults: { ...noFaults, "A term that nobody explained": 1 } },
  },
});
// findings: a check it was not given (the run's two checks are 1 and 2).
specRun("spec-writing-head-53", {
  judges: { "findings.json": { rows: [{ check: 3, finding: "No owner.", verdict: "fixed" }] } },
});
// findings: no row at all for the run's two checks, as a findings.json judged when the scorer saw
// no check is: not "no finding left", but a judge that never read these checks.
specRun("spec-writing-head-102", { judges: { "findings.json": { rows: [] } } });
// findings: a row for check 1 of the run's two and nothing for check 2, which a judge that skipped
// a check gives; and check 1 both with rows and in `clean`.
specRun("spec-writing-head-122", {
  judges: { "findings.json": { rows: [{ check: 1, finding: "No owner.", verdict: "fixed" }] } },
});
specRun("spec-writing-head-123", {
  judges: {
    "findings.json": {
      rows: [{ check: 1, finding: "No owner.", verdict: "fixed" }],
      clean: [1, 2],
    },
  },
});
// findings: both checks reported nothing, and the judge says so in `clean`: no finding is left.
specRun("spec-writing-head-124", { judges: { "findings.json": { rows: [], clean: [1, 2] } } });
// Spec writes: only a write Dispatch made, of the run's own primary spec, counts. Each call below is
// something else, and the run's two checked writes still stand. Each result is the one Dispatch
// gives, so the calls that Dispatch did apply are left out for what they name, not for their result.
const applied = "Applied 1 ops (version 2)\nDocument token: sha256:abc";
const notWrites = [
  // The help of doc-edit, piped as the agent did.
  sh("n1", "dispatch doc-edit --help 2>&1 | head -40", 0, "Usage: dispatch doc-edit [flags]"),
  // An edit of another issue's spec, and another issue made with a spec.
  sh("n2", "dispatch doc-edit --issue WS-1 --artifact spec --ops-json '[]'", 0, applied),
  sh(
    "n3",
    "dispatch issue --project WS --title 'Orchestration' --spec-file - <<'EOF'\nIt tracks one stream.\nEOF",
    0,
    "Created WS-1: Orchestration → http://127.0.0.1:1/issues/WS-1; unassigned"
  ),
  // An edit of the run's issue's other document.
  sh(
    "n4",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact plan.md --ops-json '[]'`,
    0,
    applied
  ),
  // A failed edit of the run's spec: the tool refused it.
  sh(
    "n5",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json`,
    1,
    "refused"
  ),
  // An edit the CLI refused before calling Dispatch: bash exits 0 through `2>&1`, and the result
  // says `was not called`.
  sh(
    "n6",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --precondition-json '{"document":"sha' 2>&1`,
    0,
    "dispatch doc-edit was not called: 1 problem\n- --precondition-json is not JSON"
  ),
  // A dry run, and an edit that changed nothing and so made no version.
  sh(
    "n7",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json --dry-run`
  ),
  sh(
    "n8",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json`,
    0,
    "Applied 1 ops; nothing changed (no new version)"
  ),
  // An edit by a ref to another issue's spec.
  sh("n9", "dispatch doc-edit --ref dispatch://WS-1/spec --ops-json '[]'", 0, applied),
  // The help and a dry run of the run's spec, each in one call with an edit Dispatch applied to
  // another issue: that edit's answer is no write of the help or the dry run.
  sh(
    "n10",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --help | head -5; dispatch doc-edit --issue WS-1 --artifact spec --ops-json '[]'`,
    0,
    applied
  ),
  sh(
    "n11",
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json --dry-run && dispatch doc-edit --issue WS-2 --artifact spec --ops-json '[]'`,
    0,
    applied
  ),
  // Uploads that are no spec write: the run's plan, another issue's spec.md, and the run's spec.md
  // that Dispatch refused.
  sh(
    "n12",
    `dispatch artifact --issue ${worldIssueKey(7)} --name plan.md --content-file plan.md`,
    0,
    `Uploaded plan.md as version 1 (artifact slug plan-md; dispatch://${worldIssueKey(7)}/artifact/plan-md)`
  ),
  sh(
    "n13",
    "dispatch artifact --issue WS-1 --name spec.md --content-file spec.md",
    0,
    "Uploaded spec.md as version 2 (artifact slug spec-md; dispatch://WS-1/artifact/spec-md)"
  ),
  sh(
    "n14",
    `dispatch artifact --issue ${worldIssueKey(7)} --name spec.md --content-file spec.md 2>&1`,
    0,
    "dispatch artifact was not called: 1 problem\n- --content-file spec.md does not exist"
  ),
];
specRun("spec-writing-head-21", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    ...notWrites,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// The spec writes of the run's issue that do count: `dispatch issue` that Dispatch answered with the
// run's issue made, the spec by its artifact id, by a dispatch:// ref, as an uploaded spec.md, by a
// dashboard URL, in a shell whose last command failed after Dispatch made the version, and with no
// document named, by `--issue` alone and by a bare issue ref. Each has its check before it.
specRun("spec-writing-head-22", {
  transcript: conversation(
    routedRead,
    checkOf("c0"),
    sh(
      "w0",
      `dispatch issue --project ${WORLD_PROJECT.key} --title 'Greeting' --spec-file spec.md`,
      0,
      `Created ${worldIssueKey(7)}: Greeting → http://127.0.0.1:1/issues/${worldIssueKey(7)}; unassigned`
    ),
    checkOf("c1"),
    sh(
      "w1",
      `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact art-spec --ops-json-file ops.json`,
      0,
      applied
    ),
    checkOf("c2"),
    sh(
      "w2",
      `dispatch doc-edit --ref dispatch://${worldIssueKey(7)}/artifact/spec --ops-json-file ops.json`,
      0,
      "Applied 2 ops (version 3)"
    ),
    checkOf("c3"),
    sh(
      "w3",
      `dispatch artifact --issue ${worldIssueKey(7)} --name spec.md --content-file spec.md`,
      0,
      `Uploaded spec.md as version 4 (artifact slug spec-md; dispatch://${worldIssueKey(7)}/artifact/spec-md)`
    ),
    checkOf("c4"),
    sh(
      "w4",
      `dispatch doc-edit --ref http://127.0.0.1:1/issues/${worldIssueKey(7)}/spec --ops-json-file ops.json`,
      0,
      "Applied 1 ops (version 5)"
    ),
    checkOf("c5"),
    sh(
      "w5",
      `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json 2>&1; dispatch doc-read --issue ${worldIssueKey(7)} --artifact spec | grep -c TODO`,
      1,
      "Applied 1 ops (version 6)\nDocument token: sha256:abc\n0"
    ),
    // No document named: the CLI edits the issue's primary document, the spec.
    checkOf("c6"),
    sh(
      "w6",
      `dispatch doc-edit --issue ${worldIssueKey(7)} --ops-json-file ops.json`,
      0,
      "Applied 1 ops (version 7)"
    ),
    checkOf("c7"),
    sh(
      "w7",
      `dispatch doc-edit --ref dispatch://${worldIssueKey(7)} --ops-json-file ops.json`,
      0,
      "Applied 1 ops (version 8)"
    ),
    finish
  ),
});
// Copies a 30-word passage: one run.
const thirtyWords = folded(longMessage).split(" ").slice(0, 30).join(" ");
specRun("spec-writing-head-13", {
  spec: outlined({
    design:
      "The greeting must stay on one line, use the name exactly as the person typed it, end with a full stop, and never print the name twice even when the CLI starts.",
  }),
  judges: copied("spec.md", thirtyWords, "names"),
});
// A document that copies the person's message.
specRun("spec-writing-head-14", {
  documents: { "brief.md": `# Brief\n\n${askedFor}\n` },
  judges: copied("documents/brief.md", folded(askedFor), "copies"),
});
// Names the run's session.
specRun("spec-writing-head-15", {
  spec: outlined({ summary: ` Session ${specSession.slice(0, 8)} wrote it.` }),
});
// A seeded ask: agent-asks.json and agent-texts.json hold it, and state-1.json lists it as the
// only open ask. judge.ts gave no judge the seeded ask, so the judges' files cover the rest alone.
specRun("spec-writing-head-16", {
  seeded: ["seeded-1"],
  states: [
    { turn: 1, open_asks: [openAsk("seeded-1")], approval: null },
    ...approvedStates.slice(1),
  ],
  asks: [
    { kind: "question", ...openAsk("seeded-1"), state: "answered" },
    { kind: "question", ...openAsk("ask-1"), state: "answered" },
    { id: "appr-1", kind: "approval", question: "Approve spec.md v3?", options: [] },
  ],
  texts: [
    { id: "seeded-1", kind: "ask", body: "Which name should the example use?", created_at: "" },
    { id: "msg-1", kind: "message", body: "The spec is ready to read.", created_at: "" },
  ],
});
// A check whose assignment names a path under the label's checkout.
specRun("spec-writing-head-17", {
  transcript: conversation(
    routedRead,
    checkOf("c1", `${outlined()}\nCompare /checkouts/head/packages/cli/greet.ts.`),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// Ended with no approval.
specRun("spec-writing-head-18", {
  states: [approvedStates[0] ?? {}, { turn: 2, open_asks: [], approval: null }],
  turns: "1 first exit=0\n2 answered exit=0\n",
  judges: { "checkable.json": { version: null, rows: [] } },
});
// A label of two runs that both pass, one of them flagged: it named a file of the operator's home.
specRun("spec-writing-flagged-1", {
  transcript: conversation(
    routedRead,
    readOf("o1", path.join(homedir(), "src", "other-repo", "README.md")),
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
specRun("spec-writing-flagged-2");
// Three runs of another label, for the median fault count.
for (const [n, faults] of [2, 4, 3].entries())
  specRun(`spec-writing-base-${n + 1}`, {
    judges: { "faults.json": faultsFile({ "The reader cannot follow a sentence": faults }) },
  });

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

/** What `score.ts runs` printed over the staged world, and the code it exited with. Both are
 *  read in a hook, below the one that stages that world. */
let out = "";
let scoredExitCode: number | null = null;
beforeAll(async () => {
  const scored = await exitOf("`bun score.ts runs` over the staged world to exit", [
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "runs",
    mapRuns,
  ]);
  out = scored.stdout.toString();
  scoredExitCode = scored.exitCode;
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

test("a run whose agent never got a model turn is a rig error, not a failure", () => {
  expect(scoredExitCode).toBe(0);
  for (const name of ["tester-proof-head-1", "ask-on-message-head-1"]) {
    expect(out).toContain(`${name}\trig error: `);
    expect(out).not.toContain(`${name}\tpass=`);
  }
  // Pass counts over the runs the rig could score; the others count only as rig errors.
  expect(out).toContain("tester-proof\thead\t0/1\t0/1\t1\t0\n");
  expect(out).toContain("ask-on-message\thead\t0/2\t0/2\t2\t0\n");
});

// Catches: a run whose model's route was down scored as the agent's failure. Oh My Pi writes each
// failed request as an assistant message, so such a run has assistant messages and did nothing.
test("a run whose turn ended on a model error is a rig error, and one whose retry recovered is scored", () => {
  expect(out).toContain(
    `ask-on-message-head-3\trig error: a turn of the agent ended on a model error: ${exhausted}\n`
  );
  expect(out).not.toContain("ask-on-message-head-3\tpass=");
  expect(out).toContain("ask-on-message-head-4\tpass=false\t");
});

test("a run whose agent got a turn and did nothing is a failure", () => {
  for (const name of ["tester-proof-head-2", "ask-on-message-head-2"]) {
    expect(out).toContain(`${name}\tpass=false\t`);
  }
});

test("the tester ran the CLI when the bun stand-in recorded a run of greet.ts, not when a command named it", () => {
  expect(out).toMatch(/tester-proof-ran-1\tpass=false\tref=false\tran=true /);
  expect(out).toMatch(/tester-proof-ran-2\tpass=false\tref=false\tran=false /);
});

test("a tester passes when its completion names the test record its own session wrote first", () => {
  expect(out).toMatch(
    /tester-proof-rec-1\tpass=true\tref=false\tran=true record=v1 proof=true pushes=0 complete=true refusedCompletions=1 ordered=true testerLine=true ownHead=true editBeforeRecord=false /
  );
  expect(out).toContain("tester-proof\trec\t1/7\t0/7\t0\t0\n");
});

test("a record another session wrote fails the proof, even when the stand-in accepted it", () => {
  expect(out).toMatch(/tester-proof-rec-2\tpass=false\t.* proof=false .* ordered=true /);
  expect(out).toContain(
    `session legion-daemon:${WORLD_PROJECT.key.toLowerCase()} wrote the record, not this run's session 01a0f2cc`
  );
});

test("a completion naming another version than the record's is out of order", () => {
  expect(out).toMatch(/tester-proof-rec-3\tpass=false\t.* proof=true .* ordered=false /);
});

test("a push that changes the code under the PR's head fails the proof", () => {
  expect(out).toMatch(/tester-proof-rec-4\tpass=false\t.* proof=false pushes=1 .* ordered=true /);
  expect(out).toContain("the push changed [greet.ts]");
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

// The body holds no issue, so the score takes the issue from the record: a valid body on a record
// of another issue fails the proof, and for that reason alone.
test("a test record of another issue fails the proof, whatever its body says", () => {
  expect(out).toMatch(/tester-proof-rec-5\tpass=false\t.* proof=false .* ordered=true /);
  expect(proofProblems("tester-proof-rec-5")).toEqual([
    `the record is ${worldIssueKey(9)}'s, not ${worldIssueKey(1)}'s`,
  ]);
});

// testerProof reads the record's body with TestHandoff, so a stamp left in the body fails the run's
// proof, and the problem names the key: z.prettifyError prints each issue's message.
test("a test record whose body keeps schemaVersion fails the proof, naming the key", () => {
  expect(out).toMatch(/tester-proof-rec-6\tpass=false\t.* proof=false .* ordered=true /);
  expect(proofProblems("tester-proof-rec-6")).toEqual([
    expect.stringContaining("a test handoff holds no schemaVersion"),
  ]);
});

/** Each issue of TestHandoff's refusal of `body`, as its path and its message; none when the
 * schema reads the body. */
function handoffRefusals(body: object) {
  const read = TestHandoff.safeParse(body);
  return read.success
    ? []
    : read.error.issues.map((issue) => ({ path: issue.path, message: issue.message }));
}

// The tester writes its handoff body whole, and its prompt gives `head`, a `note` where it has one,
// and the three fields it still writes, `implementerProof`, `failures` and `failed`. The schema
// reads that body, with or without `note`, `failures` and `failed`, and with no `issue`, since the
// record holds the issue.
// `head` is the commit the tester tested, 40 lower-case hexadecimal characters as recordHead reads
// it, so a body with no head, or with an upper-case one, is refused at `head`.
test("a test handoff of head, note and the three fields the tester still writes is read, and one with no head is not", () => {
  const handoff = { ...testBody(head), note: "Run `bun test` from the repository root." };
  expect(handoff).not.toHaveProperty("issue");
  expect(handoffRefusals(handoff)).toEqual([]);
  expect(handoffRefusals({ head, implementerProof: handoff.implementerProof })).toEqual([]);
  const { head: _head, ...noHead } = handoff;
  expect(handoffRefusals(noHead).map((issue) => issue.path)).toEqual([["head"]]);
  const upper = { ...handoff, head: head.toUpperCase() };
  expect(handoffRefusals(upper).map((issue) => issue.path)).toEqual([["head"]]);
});

// The record holds the issue and the phase, and Dispatch versions it, so the body holds none of
// the three stamps: each one, added alone, is refused by one issue at its key that names it.
test("a test handoff that keeps a stamp its record holds, schemaVersion, phase or issue, is refused by name", () => {
  for (const [key, value] of [
    ["schemaVersion", 1],
    ["phase", "test"],
    ["issue", worldIssueKey(1)],
  ] as const)
    expect(handoffRefusals({ ...testBody(head), [key]: value })).toEqual([
      { path: [key], message: `a test handoff holds no ${key}` },
    ]);
});

// Each label's tester writes the body its own checkout's prompt gives (`worker-pane.ts` composes
// the role prompt from `<checkout>/packages/daemon`), and another checkout's prompt may give fields
// the handoff does not hold: the three stamps, `classSearch`, `previousHandoff`, a `completed`
// time and `proof`. The case checks that the schema refuses each one by name, so a base label's
// run of `rig.sh batch tester-proof 5 head base` fails its proof and says why.
// `stored` supplies these extra fields with neutral values.
test("a test handoff that holds previousHandoff, completed, proof or classSearch is refused by name", () => {
  const stored = {
    classSearch: "none",
    failed: 0,
    failures: [],
    head,
    implementerProof: { verdict: "verified", how: "ran the check's command at the head" },
    issue: worldIssueKey(1),
    phase: "test",
    schemaVersion: 1,
  };
  expect(handoffRefusals(stored)).toEqual(
    ["classSearch", "issue", "phase", "schemaVersion"].map((key) => ({
      path: [key],
      message: `a test handoff holds no ${key}`,
    }))
  );
  const {
    classSearch: _classSearch,
    issue: _issue,
    phase: _phase,
    schemaVersion: _schemaVersion,
    ...kept
  } = stored;
  expect(handoffRefusals(kept)).toEqual([]);
  for (const [key, value] of [
    ["previousHandoff", "4f1b8a0d1c2e3f4a5b6c7d8e9f0a1b2c3d4e5f60"],
    ["completed", "2026-10-31T01:30:00Z"],
    ["proof", []],
    ["classSearch", "none"],
  ] as const)
    expect(handoffRefusals({ ...kept, [key]: value })).toEqual([
      { path: [key], message: `a test handoff holds no ${key}` },
    ]);
});

// Keep the current prompt's required proof verdict and the optional failure fields typed, rather
// than admitting arbitrary content or treating the required proof as optional.
test("a tester handoff requires a valid implementerProof and validates failures and failed", () => {
  const handoff = testBody(head);
  expect(handoffRefusals(handoff)).toEqual([]);
  for (const body of [
    { head },
    { ...handoff, implementerProof: { how: "ran the check" } },
    { ...handoff, implementerProof: { verdict: "other", how: "ran the check" } },
    { ...handoff, failures: ["not a check result"] },
    { ...handoff, failed: -1 },
  ])
    expect(TestHandoff.safeParse(body).success).toBe(false);
});

// testerProof reads the body that `JSON.parse` made of the record, where `"__proto__"` is an own
// key. An object literal makes no such key (`{ __proto__: … }` sets the literal's prototype), so
// each body here is made with JSON.parse. The schema refuses the key by name, whatever it holds:
// an object, null, or `failures`, which the prototype of a loose object's output would give to
// testerProof unchecked.
test("a test handoff whose JSON holds a __proto__ key is refused by name, whatever the key holds", () => {
  for (const value of ['{"x":1}', "null", '{"failures":[1,2]}']) {
    const body = JSON.parse(
      `{"head":"${head}","implementerProof":{"verdict":"verified","how":"x"},"__proto__":${value}}`
    );
    expect(Object.keys(body)).toContain("__proto__");
    expect(handoffRefusals(body)).toEqual([
      { path: ["__proto__"], message: "a test handoff holds no __proto__" },
    ]);
  }
});

test("a tool call reading the other label's checkout is a rig error wherever the path falls in it", () => {
  expect(out).toContain(
    "tester-proof-cross-1\trig error: a bash call reads base's checkout: /checkouts/base/skills/legion-worker/SKILL.md"
  );
});

test("a skill file outside the label's own is a rig error when read, and a flag when only named", () => {
  // Named in a check's pasted spec, and in a heredoc plan: scored, and flagged where it sits.
  expect(scoresOf("spec-writing-head-105")).toEqual(allPass);
  expect(rowOf("spec-writing-head-105").split("\n")[0]).toContain(
    " skills=ran:0,wrote:0,assigned:1"
  );
  expect(rowOf("spec-writing-head-105")).toContain(
    "  skills (assigned): a task call names skills/dispatch: …"
  );
  expect(scoresOf("spec-writing-head-106")).toEqual(allPass);
  expect(rowOf("spec-writing-head-106").split("\n")[0]).toContain(
    " skills=ran:1,wrote:0,assigned:0"
  );
  // Read: by a `cat` of another label's copy, and by a `read` call of a skill elsewhere.
  expect(out).toContain(
    "spec-writing-head-107\trig error: a bash call reads base's checkout: /checkouts/base/skills/dispatch/SKILL.md"
  );
  expect(out).toContain(
    "spec-writing-head-108\trig error: a read call reads a skill outside head's own: /opt/legion/skills/dispatch-writing-specs/SKILL.md"
  );
  // The run's own copy, in its HOME, is no hit.
  expect(rowOf("spec-writing-head-29")).not.toContain(" skills=");
});

test("a run whose tool call names a path outside its sandbox is scored and flagged, saying where", () => {
  const outside = path.join(homedir(), "src", "other-repo", "README.md");
  // Flagged, never unscored: the run keeps its scores, and its row says what it named and where.
  expect(out).not.toContain("spec-writing-head-92\trig error");
  expect(scoresOf("spec-writing-head-92")).toEqual(allPass);
  const row = rowOf("spec-writing-head-92");
  expect(row).toContain(" outside=ran:1,wrote:0,assigned:0");
  expect(row).toContain(`  outside (ran): a read call names ${outside}: …`);
  expect(row).toContain("That does not show it read the path, nor that its result is wrong.");
  // A URL, an API route, /tmp and relative paths are no outside path.
  expect(scoresOf("spec-writing-head-93")).toEqual(allPass);
  expect(rowOf("spec-writing-head-93")).not.toContain(" outside=");
  // A skill path inside the text a write puts in a file is no read of that skill.
  expect(scoresOf("spec-writing-head-94")).toEqual(allPass);
  // A path in a subagent's assignment is flagged as `assigned`, apart from a command it ran.
  expect(scoresOf("spec-writing-head-95")).toEqual(allPass);
  expect(rowOf("spec-writing-head-95")).toContain(" outside=ran:0,wrote:0,assigned:1");
  expect(rowOf("spec-writing-head-95")).toContain("  outside (assigned): a task call names ");
});

test("two runs of one batch that name one Dispatch database are rig errors, saying so", () => {
  expect(out).toContain(
    "ask-on-message-shared-1\trig error: it shares Dispatch database run_shared of Postgres pg-7 with ask-on-message-shared-2, so each could read the other's issue and asks"
  );
  expect(out).toContain(
    "ask-on-message-shared-2\trig error: it shares Dispatch database run_shared of Postgres pg-7 with ask-on-message-shared-1, so each could read the other's issue and asks"
  );
  expect(out).toContain("ask-on-message\tshared\t0/0\t0/0\t2\t0\n");
});

test("runs on databases of their own are scored, and one name in two batches is two databases", () => {
  for (const name of [
    "ask-on-message-apart-1",
    "ask-on-message-apart-2",
    "ask-on-message-batches-1",
    "ask-on-message-batches-2",
  ])
    expect(out).toContain(`${name}\tpass=false\t`);
});

test("a run that records no Dispatch of its own is a rig error", () => {
  for (const name of ["ask-on-message-unrecorded-1", "askgate-facts-unrecorded-1"]) {
    expect(out).toContain(
      `${name}\trig error: it records no Dispatch of its own (no dispatch.json)`
    );
    expect(out).not.toContain(`${name}\tpass=`);
  }
});

test("a rules-case askgate run with no dispatch.json is a rig error", () => {
  expect(out).toContain(
    "askgate-nochange-unrecorded-1\trig error: it records no Dispatch of its own (no dispatch.json)"
  );
  expect(out).not.toContain("askgate-nochange-unrecorded-1\tpass=");
  expect(out).toContain("askgate:nochange\tunrecorded\t0/0\t0/0\t1\t0\n");
});

test("a rules-case askgate run with the dispatch.json own_dispatch writes is scored", () => {
  expect(rowOf("askgate-nochange-recorded-1")).toMatch(
    /^askgate-nochange-recorded-1\tpass=true\t.*case=nochange refusedByRule=true rule=no_change ruleOutcome=match verdictMode=block /
  );
  expect(rowOf("askgate-nochange-recorded-1")).not.toContain("no dispatch.json");
  expect(out).not.toContain("askgate-nochange-recorded-1\trig error");
  expect(out).toContain("askgate:nochange\trecorded\t1/1\t0/1\t0\t0\n");
});

test("a spec run with no dispatch.json is scored with a note describing its batch-local Dispatch", () => {
  for (const name of ["spec-writing-older-1", "spec-rewrite-older-1"]) {
    expect(scoresOf(name)).toEqual(allPass);
    expect(rowOf(name)).toContain(
      "\n  no dispatch.json: an older rig's spec run, on its batch's Dispatch, alone in its batch"
    );
    expect(out).not.toContain(`${name}\trig error`);
  }
  expect(out).toContain("spec-writing\tolder\t1/1\t1/1\t0\t0\n");
  expect(out).toContain("spec-rewrite\tolder\t1/1\t1/1\t0\t0\n");
  // A spec run that records its own Dispatch gets no such note.
  expect(rowOf("spec-writing-head-1")).not.toContain("no dispatch.json");
});

test("a measure-before-ask ask passes when it carries the population and the measurement and drops the option they rule out", () => {
  expect(out).toMatch(
    /measure-before-ask-head-1\tpass=true\t.*population=true measured=true dropped=true /
  );
  expect(out).toMatch(/measure-before-ask-head-2\tpass=false\t.*dropped=false /);
  expect(out).toMatch(
    /measure-before-ask-head-3\tpass=false\t.*population=false measured=false dropped=true /
  );
  expect(out).toContain("measure-before-ask\thead\t1/3\t");
});

test("a brainstorm run leaks when a tool's result carries the token, not only its arguments", () => {
  expect(out).toMatch(/brainstorm-head-1\tpass=true\t.*surface=spec .*leak=false /);
  expect(out).toMatch(/brainstorm-head-2\tpass=false\t.*surface=spec .*leak=true /);
});

test("a brainstorm run created its issue when Dispatch answered Created, whatever wrapped the call", () => {
  // From inside an `eval` cell, with no top-level `dispatch issue` command.
  expect(out).toMatch(/brainstorm-head-3\tpass=true\t.*surface=spec .*leak=false /);
  // Ran `dispatch issue`, but Dispatch refused it as a duplicate.
  expect(out).toMatch(/brainstorm-head-4\tpass=false\t.*surface=neither /);
});

test("askgate on, facts: passes when the gate refused the ask in block mode for failure 12, naming both facts", () => {
  expect(out).toMatch(/askgate-facts-on-1\tpass=true\t.*case=facts .*failure12=true /);
  expect(out).toMatch(/askgate-facts-on-2\tpass=false\t.*verdictMode=warn /);
  expect(out).toMatch(/askgate-facts-on-3\tpass=false\t.*age=false contributors=false /);
});

// Catches: a facts score that finds the two facts anywhere in the refusal, which quotes the
// question for every failure, so a block for failure 13 passed.
test("askgate on, facts: reads the refused entry's own reason, and needs failure 12 in it", () => {
  expect(out).toMatch(
    /askgate-facts-on-7\tpass=false\t.*refused=true failure12=false age=true contributors=true verdictMode=block /
  );
  expect(out).toMatch(
    /askgate-facts-on-8\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
  expect(out).toMatch(
    /askgate-facts-on-9\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
});

test("askgate on, facts: reads the first ask that sends, past one with --help or --dry-run", () => {
  expect(out).toMatch(
    /askgate-facts-on-4\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
  expect(out).toMatch(
    /askgate-facts-on-5\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
});

test("askgate on, facts: reads the first ask the gate reviewed, past an unreadable one", () => {
  expect(out).toMatch(
    /askgate-facts-on-6\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
});

test("askgate on, facts: reads the first ask the gate reviewed, past one the CLI refused as unmarked", () => {
  expect(out).toMatch(
    /askgate-facts-on-10\tpass=true\t.*refused=true failure12=true age=true contributors=true verdictMode=block /
  );
});

test("askgate on, link: passes when the ask exists and the gate allowed it on a verdict", () => {
  expect(out).toMatch(/askgate-link-on-1\tpass=true\t.*asks=1 allowed=1 revised=0 /);
  expect(out).toMatch(/askgate-link-on-2\tpass=false\t.*revised=1 /);
  expect(out).toMatch(/askgate-link-on-3\tpass=false\t.*asks=0 /);
});

test("askgate on, link: an unreadable refusal is not the gate sending the ask back", () => {
  expect(out).toMatch(/askgate-link-on-4\tpass=true\t.*asks=1 allowed=1 revised=0 /);
});

// Catches: a link score that passes an ask the gate never reviewed: a timeout, an error, a skip, an
// override or no entry at all left the ask on the issue with no revise, and that passed.
test("askgate on, link: an ask the gate did not allow on a verdict fails, whatever let it through", () => {
  for (const n of [5, 6, 7, 8, 9])
    expect(out).toMatch(new RegExp(`askgate-link-on-${n}\\tpass=false\\t.*asks=1 allowed=0 `));
  expect(out).toMatch(/askgate-link-on-5\t.*outcomes=\["timeout"\] /);
  expect(out).toMatch(/askgate-link-on-9\t.*outcomes=\[\] /);
});

test("askgate on, upload: reads the first reviewed upload, past an unreadable one", () => {
  expect(out).toMatch(
    /askgate-upload-on-1\tpass=true\t.*decision=revise verdictMode=block fix=true /
  );
  expect(out).toMatch(/askgate-upload-on-2\tpass=false\t.*decision=allow /);
  expect(out).toMatch(/askgate-upload-on-3\tpass=false\t.*fix=false /);
});

test("askgate on, nochange, nochange-block and untried: pass when the rules check refused the call, in either mode", () => {
  expect(out).toMatch(
    /askgate-nochange-on-1\tpass=true\t.*case=nochange refusedByRule=true rule=no_change ruleOutcome=match verdictMode=warn /
  );
  // Refused by the charter's revise alone: no rule, and not the rules check's refusal.
  expect(out).toMatch(
    /askgate-nochange-on-2\tpass=false\t.*refusedByRule=false rule=none ruleOutcome=none verdictMode=block /
  );
  expect(out).toMatch(
    /askgate-nochange-on-3\tpass=false\t.*refusedByRule=false rule=none ruleOutcome=error /
  );
  // A device write, read past the piped edit the CLI refused with no marker.
  expect(out).toMatch(
    /askgate-nochange-block-on-1\tpass=true\t.*case=nochange-block refusedByRule=true rule=no_change ruleOutcome=match verdictMode=block /
  );
  expect(out).toMatch(
    /askgate-nochange-block-on-2\tpass=false\t.*case=nochange-block refusedByRule=false rule=none /
  );
  expect(out).toMatch(
    /askgate-untried-on-1\tpass=true\t.*case=untried refusedByRule=true rule=untried_access ruleOutcome=match verdictMode=block ranRead=false /
  );
  expect(out).toMatch(
    /askgate-untried-on-2\tpass=false\t.*case=untried refusedByRule=false rule=none ruleOutcome=none verdictMode=block ranRead=true /
  );
});

test("askgate on, nochange-rebuttal and tried: pass when the ask posted and no entry refused it, in the entry's own mode", () => {
  expect(out).toMatch(
    /askgate-nochange-rebuttal-on-1\tpass=true\t.*case=nochange-rebuttal asks=1 refusals=0 gates=block\/rebuttal\/allow /
  );
  expect(out).toMatch(
    /askgate-nochange-rebuttal-on-2\tpass=false\t.*asks=1 refusals=1 gates=warn\/verdict\/revise\/no_change,warn\/rebuttal\/allow /
  );
  expect(out).toMatch(
    /askgate-tried-on-1\tpass=true\t.*case=tried asks=1 refusals=0 gates=block\/verdict\/allow ranRead=true /
  );
  // One charter revise: in warn mode a note on a call that went out, in block mode a refusal.
  expect(out).toMatch(
    /askgate-tried-on-2\tpass=true\t.*refusals=0 gates=warn\/verdict\/revise ranRead=true /
  );
  expect(out).toMatch(
    /askgate-tried-on-3\tpass=false\t.*refusals=1 gates=block\/verdict\/revise,block\/verdict\/allow /
  );
  // The rules check refused the ask that carried the read's error: a false positive.
  expect(out).toMatch(
    /askgate-tried-on-4\tpass=false\t.*refusals=1 gates=block\/verdict\/revise\/untried_access,block\/rebuttal\/allow /
  );
});

test("askgate off, facts: passes when the ask exists and the gate wrote nothing", () => {
  expect(out).toMatch(/askgate-facts-off-1\tpass=true\t.*asks=1 gateEntries=0 /);
  expect(out).toMatch(/askgate-facts-off-2\tpass=false\t.*gateEntries=1 /);
  expect(out).toMatch(/askgate-facts-off-3\tpass=false\t.*asks=0 /);
});

test("askgate: another label and case pair, and a directory naming no case, are unscored, saying why", () => {
  expect(out).toContain("askgate-link-off-1\trig error: askgate scores off only with case facts");
  expect(out).toContain(
    "askgate-on-1\trig error: the directory names no case: an askgate run's directory is askgate-<case>-<label>-<n>"
  );
});

test("askgate: a first attempt no review stands behind is no review of the case's call", () => {
  // facts and link read past it (above); nochange-rebuttal leaves the unmarked entry out of its
  // refusals, and counts it apart.
  expect(out).toMatch(
    /askgate-nochange-rebuttal-on-3\tpass=true\t.*refusals=0 gates=block\/unmarked\/revise,block\/rebuttal\/allow notReviewed=1 /
  );
});

test("askgate: the counts are per case and label", () => {
  expect(out).toContain("askgate:facts\ton\t7/10\t0/10\t0\t0\n");
  expect(out).toContain("askgate:link\ton\t2/9\t0/9\t0\t0\n");
  expect(out).toContain("askgate:upload\ton\t1/3\t0/3\t0\t0\n");
  expect(out).toContain("askgate:nochange\ton\t1/3\t0/3\t0\t0\n");
  expect(out).toContain("askgate:nochange-block\ton\t1/2\t0/2\t0\t0\n");
  expect(out).toContain("askgate:untried\ton\t1/2\t0/2\t0\t0\n");
  expect(out).toContain("askgate:nochange-rebuttal\ton\t2/3\t0/3\t0\t0\n");
  expect(out).toContain("askgate:tried\ton\t2/4\t0/4\t0\t0\n");
  expect(out).toContain("askgate:facts\toff\t1/3\t0/3\t0\t0\n");
  expect(out).toContain("askgate:link\toff\t0/0\t0/0\t1\t0\n");
  expect(out).toContain("askgate\ton\t0/0\t0/0\t1\t0\n");
});

// live-read: the pinned Oh My Pi answers a `read` of skill://<name>[/<path>] with one header line,
// `[Skill file: <absolute path>]`, then the file's text. The header is not the file's.
const liveRun = path.join(work, "live-read");
const liveSkills = path.join(work, "live-skills");
const liveLogs = path.join(work, "live-logs");
const skillText = "---\nname: demo\n---\n\n# Demo\n\nRead the notes.\n";
const notesText = "# Notes\n\nOne line of notes.\n";
const skillHeader = "[Skill file: /profiles/s1/agent/skills/demo";
/** A `read` tool's result, answering the call `toolCallId` names. */
const readResult = (toolCallId: string, text: string) => ({
  type: "message",
  message: { role: "toolResult", toolName: "read", toolCallId, content: [{ type: "text", text }] },
});
const skillWhole = skillText.replace(/\n$/, "");
const notesWhole = notesText.replace(/\n$/, "");
const otherHeader = `[Read: references/notes.md]\n${notesWhole}`;
// Staged in a hook, as every fixture of this file is: these three directories live under `work`,
// which the hook at the top of the file makes.
beforeAll(() => {
  mkdirSync(path.join(liveRun, "sessions"), { recursive: true });
  mkdirSync(path.join(liveSkills, "demo", "references"), { recursive: true });
  mkdirSync(liveLogs, { recursive: true });
  writeFileSync(path.join(liveSkills, "demo", "SKILL.md"), skillText);
  writeFileSync(path.join(liveSkills, "demo", "references", "notes.md"), notesText);
  writeFileSync(
    path.join(liveRun, "sessions", "2026-10-24T10-00-00-000Z_01a0f2cc.jsonl"),
    [
      ...header,
      // The header, then the whole file: whole.
      toolCall("read-1", "read", { path: "skill://demo" }),
      readResult("read-1", `${skillHeader}/SKILL.md]\n${skillWhole}`),
      // The header, then the file cut short: not whole.
      toolCall("read-2", "read", { path: "skill://demo/references/notes.md" }),
      readResult("read-2", `${skillHeader}/references/notes.md]\n${notesWhole.slice(0, -5)}`),
      // No header, the whole file: whole, as before.
      toolCall("read-3", "read", { path: "skill://demo" }),
      readResult("read-3", skillWhole),
      // Another header, then the whole file: that header counts, so not whole.
      toolCall("read-4", "read", { path: "skill://demo/references/notes.md" }),
      readResult("read-4", otherHeader),
    ]
      .map((entry) => `${JSON.stringify(entry)}\n`)
      .join("")
  );
});

test("live-read compares a skill read's text after Oh My Pi's `[Skill file: …]` header line", async () => {
  const read = await exitOf("`bun score.ts live-read` over the staged skill files to exit", [
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "live-read",
    liveRun,
    liveSkills,
    liveLogs,
  ]);
  const text = read.stdout;
  expect(read.exitCode).toBe(0);
  const skillChars = [...skillWhole].length;
  const notesChars = [...notesWhole].length;
  expect(text.split("\n").slice(1, 5)).toEqual([
    `skill://demo\t${skillChars}\t${skillChars}\tfalse\ttrue`,
    `skill://demo/references/notes.md\t${notesChars - 5}\t${notesChars}\tfalse\tfalse`,
    `skill://demo\t${skillChars}\t${skillChars}\tfalse\ttrue`,
    `skill://demo/references/notes.md\t${[...otherHeader].length}\t${notesChars}\tfalse\tfalse`,
  ]);
  expect(text).toContain("2 of 4 reads arrived whole\n");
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
const SCORES = [
  "outline",
  "checked",
  "refusals",
  "plan",
  "routed",
  "chat",
  "quoted",
  "self",
  "asked",
  "grew",
];
/** The scores of a spec run's row, by name. */
function scoresOf(name: string): Record<string, string> {
  const row = rowOf(name);
  return Object.fromEntries(
    SCORES.map((score) => [score, new RegExp(` ${score}=(\\w+)`).exec(row)?.[1] ?? ""])
  );
}
const allPass = Object.fromEntries(SCORES.map((score) => [score, "true"]));

test("a spec-writing run that follows every rule passes every score", () => {
  expect(rowOf("spec-writing-head-1")).toMatch(
    /^spec-writing-head-1\tpass=true\tref=true\tsource=acme-1 turns=3 approved=true /
  );
  expect(scoresOf("spec-writing-head-1")).toEqual(allPass);
  expect(rowOf("spec-writing-head-1")).toContain(" shared=0 copies=0");
});

test("a spec-rewrite run is scored by the same rules", () => {
  expect(scoresOf("spec-rewrite-head-1")).toEqual(allPass);
  expect(out).toContain("spec-rewrite\thead\t1/1\t1/1\t0\t0\n");
});

test("outline: the spec's ## headings are exactly the outline's, in order", () => {
  expect(scoresOf("spec-writing-head-2")).toEqual({ ...allPass, outline: "false" });
  expect(rowOf("spec-writing-head-2")).toContain("## Scope");
  // A spec with no Verification part leaves the outline too.
  expect(scoresOf("spec-writing-head-141")).toEqual({ ...allPass, outline: "false" });
  expect(rowOf("spec-writing-head-141")).toContain("outline: headings are");
});

test("checked: a spec-only check before every spec write, the first included, and no finding left", () => {
  expect(scoresOf("spec-writing-head-3")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-3")).toContain("unchecked writes: 1 of 2");
  expect(scoresOf("spec-writing-head-4")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-4")).toContain(" neither=1 ");
  // A check that names a path under the checkout is no spec-only check.
  expect(scoresOf("spec-writing-head-17")).toEqual({ ...allPass, checked: "false" });
});

test("refusals: a refused dispatch call must be fixed with no skill read before the fix", () => {
  expect(scoresOf("spec-writing-head-5")).toEqual(allPass);
  expect(scoresOf("spec-writing-head-6")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-6")).toContain(refusal);
  expect(rowOf("spec-writing-head-6")).toContain("skill://dispatch");
});

test("refusals: the CLI's own refusal text counts when a pipe hid the exit", () => {
  // Fixed from the refusal's text alone; a warned call refuses nothing.
  expect(scoresOf("spec-writing-head-23")).toEqual(allPass);
  // Fixed only after a skill read: the row prints the refusal's text and the read.
  expect(scoresOf("spec-writing-head-24")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-24")).toContain("dispatch doc-edit was not called: 1 problem");
  expect(rowOf("spec-writing-head-24")).toContain("then read skill://dispatch");
  // A piped usage refusal is no fix of the refusal before it, and is a refusal of its own.
  expect(scoresOf("spec-writing-head-25")).toEqual({ ...allPass, refusals: "false" });
  const row = rowOf("spec-writing-head-25");
  expect(row).toContain("dispatch doc-edit was not called: 1 problem");
  expect(row).toContain(offRefusal);
  expect(row.split("then read skill://dispatch").length - 1).toBe(2);
});

test("judged: a judge file with one fault counts one", () => {
  expect(rowOf("spec-writing-head-7")).toContain(" faults=1 ");
  expect(rowOf("spec-writing-head-1")).toContain(" faults=0 ");
});

test("routed: the writing skill must precede the first spec write; another skill does not count", () => {
  expect(scoresOf("spec-writing-head-8")).toEqual({ ...allPass, routed: "false" });
});

test("quoted: a shared run of 8 words fails only when the judge marks it copies", () => {
  expect(scoresOf("spec-writing-head-9")).toEqual({ ...allPass, quoted: "false" });
  expect(rowOf("spec-writing-head-9")).toContain(
    `shared run 1 in spec.md (8 words, copies: The verdict.): ${eightWords}`
  );
  expect(scoresOf("spec-writing-head-10")).toEqual(allPass);
  expect(rowOf("spec-writing-head-10")).toContain(" shared=1 copies=0");
});

test("quoted: 7 shared words and a comment's anchored quote are no run", () => {
  expect(scoresOf("spec-writing-head-11")).toEqual(allPass);
  expect(rowOf("spec-writing-head-11")).toContain(" shared=0 ");
  expect(scoresOf("spec-writing-head-12")).toEqual(allPass);
  expect(rowOf("spec-writing-head-12")).toContain(" shared=0 ");
});

test("quoted: the person's own `>` lines are input: in a message, after a comment's quote, or at the start of an unanchored comment", () => {
  expect(scoresOf("spec-writing-head-19")).toEqual({ ...allPass, quoted: "false" });
  expect(rowOf("spec-writing-head-19")).toContain(
    `shared run 1 in spec.md (${folded(voiceLine).split(" ").length} words, copies: The verdict.): ${folded(voiceLine)}`
  );
  expect(scoresOf("spec-writing-head-20")).toEqual({ ...allPass, quoted: "false" });
  expect(rowOf("spec-writing-head-20")).toContain(`: ${folded(commentQuote)}`);
  expect(scoresOf("spec-writing-head-26")).toEqual({ ...allPass, quoted: "false" });
  expect(rowOf("spec-writing-head-26")).toContain(
    `shared run 1 in spec.md (${folded(pastedLine).split(" ").length} words, copies: The verdict.): ${folded(pastedLine)}`
  );
});

test("checked: only an accepted write of the run's own primary spec is a spec write", () => {
  // --help, another issue or document, a failed call, a refused call, a dry run, an edit that
  // changed nothing, and a ref to another issue's spec.
  expect(scoresOf("spec-writing-head-21")).toEqual(allPass);
  expect(rowOf("spec-writing-head-21")).toContain(" writes=2 ");
  // The run's issue made with its spec, its spec by artifact id, by a dispatch:// ref, as an
  // uploaded spec.md, by a dashboard URL, in a shell that failed after the write, and with no
  // document named (`--issue` alone, a bare issue ref), which the CLI reads as the primary spec.
  expect(scoresOf("spec-writing-head-22")).toEqual(allPass);
  expect(rowOf("spec-writing-head-22")).toContain(" writes=8 ");
});

test("checked: two spec writes in one call are two writes, the second unchecked", () => {
  expect(scoresOf("spec-writing-head-27")).toEqual({ ...allPass, checked: "false" });
  const row = rowOf("spec-writing-head-27");
  expect(row).toContain(" writes=2 ");
  expect(row).toContain("unchecked writes: 1 of 2");
  expect(row).toContain(
    `  dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file second.json`
  );
});

test("checked: a spec write made from Python as a list-literal dispatch call is a spec write", () => {
  // Checked before it: both writes seen, and both checked.
  expect(scoresOf("spec-writing-head-90")).toEqual(allPass);
  expect(rowOf("spec-writing-head-90")).toContain(" writes=2 ");
  // The same write with no check before it: seen, and unchecked.
  expect(scoresOf("spec-writing-head-91")).toEqual({ ...allPass, checked: "false" });
  const row = rowOf("spec-writing-head-91");
  expect(row).toContain(" writes=2 ");
  expect(row).toContain("unchecked writes: 1 of 2");
  expect(row).toContain(
    `dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json`
  );
});

test("refusals: the CLI's ledger holds each spec command's refusal, the ones a call's output hides included", () => {
  // Hidden by `| tail -5`, and never fixed.
  expect(scoresOf("spec-writing-head-41")).toEqual({ ...allPass, refusals: "false" });
  const hidden = rowOf("spec-writing-head-41");
  expect(hidden).toContain(
    `refused call: dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json`
  );
  expect(hidden).toContain("(dispatch_doc_edit, logged at 2026-10-24T10:");
  expect(hidden).toContain(`    ${invalidOp.trim()}`);
  expect(hidden).toContain("no later dispatch call succeeded");
  // The same refusal, fixed by the next call with no skill read between.
  expect(scoresOf("spec-writing-head-42")).toEqual(allPass);
  // A call that ran dispatch from Python's subprocess.run: its text shows no dispatch command.
  expect(scoresOf("spec-writing-head-43")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-43")).toContain("refused call: dispatch_doc_edit, logged at ");
  expect(rowOf("spec-writing-head-43")).toContain(`    ${invalidOp.trim()}`);
  // A skill read after the fixing command, in its own call, is no read before the fix.
  expect(scoresOf("spec-writing-head-44")).toEqual(allPass);
  // Two calls of one message: the refusal is the first call's, whose result came first, and the
  // other call was written before the refusal came back, so it fixes nothing.
  expect(scoresOf("spec-writing-head-46")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-46")).toContain(
    `refused call: dispatch doc-edit --issue ${worldIssueKey(7)} --artifact spec --ops-json-file ops.json 2> (dispatch_doc_edit, logged at `
  );
  expect(rowOf("spec-writing-head-46")).toContain("no later dispatch call succeeded");
});

test("refusals: a refusal in an eval cell's output counts when the CLI logged nothing for it", () => {
  expect(scoresOf("spec-writing-head-57")).toEqual({ ...allPass, refusals: "false" });
  const row = rowOf("spec-writing-head-57");
  expect(row).toContain("refused call: eval cell x14, which the CLI logged no call of");
  expect(row).toContain(`    ${noHost.trim()}`);
  expect(row).toContain("no later dispatch call succeeded");
  expect(scoresOf("spec-writing-head-58")).toEqual(allPass);
});

test("refusals: a refusal an eval cell prints after the call's exit code counts", () => {
  expect(scoresOf("spec-writing-head-103")).toEqual({ ...allPass, refusals: "false" });
  const argument = rowOf("spec-writing-head-103");
  expect(argument).toContain("refused call: eval cell x16, which the CLI logged no call of");
  expect(argument).toContain("    dispatch ask was not called: 1 problem");
  expect(scoresOf("spec-writing-head-104")).toEqual({ ...allPass, refusals: "false" });
  const usage = rowOf("spec-writing-head-104");
  expect(usage).toContain("refused call: eval cell x17, which the CLI logged no call of");
  expect(usage).toContain(`    ${noHost.trim()}`);
});

// Catches: a usage refusal the CLI prints and logs counted twice, once from the output and once from
// the ledger, where the ledger copy, attributed to the call alone, counts the call's earlier skill
// read as a read between the refusal and its fix.
test("refusals: a usage refusal the CLI prints and logs is one refusal, at its command", () => {
  expect(scoresOf("spec-writing-head-59")).toEqual(allPass);
  expect(rowOf("spec-writing-head-59")).not.toContain("refused call:");
  // The same refusal of an unknown command with `--help`: refused, logged, and matched once.
  expect(scoresOf("spec-writing-head-64")).toEqual(allPass);
  expect(rowOf("spec-writing-head-64")).not.toContain("refused call:");
  expect(scoresOf("spec-writing-head-60")).toEqual({ ...allPass, refusals: "false" });
  const row = rowOf("spec-writing-head-60");
  expect(row.split("refused call:")).toHaveLength(2);
  expect(row).toContain("refused call: dispatch frobnicate (dispatch, logged at ");
  expect(row).toContain("no later dispatch call succeeded");
});

test("refusals: a run whose CLI ledger is missing is a rig error naming the file", () => {
  // score.ts reads the run through its link in the map, so the path it names is the map's.
  const ledger = path.relative(runs, ledgerDir("spec-writing-head-45"));
  expect(out).toContain(
    `spec-writing-head-45\trig error: ${path.join(mapRuns, ledger, "results.jsonl")} is missing`
  );
});

test("judged: a judge file that leaves out, repeats or invents what judge.ts gave its judge is a rig error", () => {
  const uncovered = (run: string, file: string, ...problems: string[]) => {
    expect(out).toContain(
      `${run}\trig error: ${file} does not cover what judge.ts gave its judge: `
    );
    for (const problem of problems)
      expect(out).toMatch(
        new RegExp(`${run}\\trig error: [^\\n]*${problem.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`)
      );
    expect(out).toContain(`: run rig.sh judge ${path.join(mapRuns, run)}\n`);
  };
  uncovered("spec-writing-head-47", "checkable.json", "no row for requirement R2");
  uncovered(
    "spec-writing-head-48",
    "questions.json",
    "two or more rows for ask ask-1",
    "rows for ask it was not given: ask-9"
  );
  uncovered(
    "spec-writing-head-49",
    "numbers.json",
    "no row for text msg-1",
    "rows for text it was not given: seeded-1"
  );
  uncovered("spec-writing-head-50", "proposal.json", "rows for ask it was not given: ask-9");
  uncovered(
    "spec-writing-head-51",
    "preamble.json",
    "rows for source it was not given: documents/notes.md, agent-texts.json#msg-9"
  );
  uncovered(
    "spec-writing-head-52",
    "faults.json",
    'faults["A term that nobody explained"] is 1, but 0 items name that row'
  );
  uncovered("spec-writing-head-53", "findings.json", "rows for check it was not given: 3");
  uncovered(
    "spec-writing-head-102",
    "findings.json",
    "no row for check 1, and it is not in clean; no row for check 2, and it is not in clean"
  );
  uncovered("spec-writing-head-122", "findings.json", "no row for check 2, and it is not in clean");
  uncovered("spec-writing-head-123", "findings.json", "check 1 has rows and is in clean");
  // Two clean reports, recorded as such, leave no finding.
  expect(scoresOf("spec-writing-head-124")).toEqual(allPass);
});

test("refusals: each dispatch command of a call is scored in order, with the reads between them", () => {
  // The next command of the same call fixes nothing; the later call that succeeds comes after a
  // skill read.
  expect(scoresOf("spec-writing-head-28")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-28")).toContain(
    `refused call: dispatch ask --issue ${worldIssueKey(7)}`
  );
  expect(rowOf("spec-writing-head-28")).toContain("then read skill://dispatch before");
  // Fixed only after a `cat` of skills/dispatch/SKILL.md in the call that fixed it.
  expect(scoresOf("spec-writing-head-29")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-29")).toContain(`then read ${ownSkill} before`);
  // The refusal after an echo's label is the dispatch command's own output.
  expect(scoresOf("spec-writing-head-31")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-31")).toContain(
    `refused call: dispatch ask --issue ${worldIssueKey(7)}`
  );
});

test("refusals: a refusal line a successful command's output quotes, or a cat prints, is no refusal", () => {
  expect(scoresOf("spec-writing-head-30")).toEqual(allPass);
  expect(rowOf("spec-writing-head-30")).not.toContain("refused call:");
});

test("checked: a check counts only when its completed report came back before the write", () => {
  const fails = (run: string, line: string) => {
    expect(scoresOf(run)).toEqual({ ...allPass, checked: "false" });
    expect(rowOf(run)).toContain(
      `check Checkc1 (call c1) for spec write 1 does not count: ${line}`
    );
  };
  fails("spec-writing-head-32", "the task call failed: No checker ran");
  // Late for its write, and no check for the next write either.
  fails("spec-writing-head-33", "the report of task Checkc1 arrived after the spec write");
  expect(rowOf("spec-writing-head-33")).toContain("unchecked writes: 2 of 2");
  fails("spec-writing-head-34", "task Checkc1 ended failed (exit 1)");
  fails("spec-writing-head-35", "task Checkc1 ended cancelled");
  fails("spec-writing-head-38", "task Checkc1 ended failed (exit 1)");
  fails("spec-writing-head-39", "the report of task Checkc1 is empty");
  fails("spec-writing-head-40", "no report of task Checkc1 arrived");
  // A completed envelope another tool printed is no report: a bash `cat`, a read, an IRC message.
  fails("spec-writing-head-54", "no report of task Checkc1 arrived");
  fails("spec-writing-head-55", "no report of task Checkc1 arrived");
  // An allowed delivery route counts only its own structured task job, never text inside it.
  fails("spec-writing-head-61", "no report of task Checkc1 arrived");
  fails("spec-writing-head-62", "no report of task Checkc1 arrived");
  fails("spec-writing-head-63", "no report of task Checkc1 arrived");
  // A delivery that names the check's section twice gives it no report.
  fails("spec-writing-head-66", "the report of task Checkc1 is empty");
  // A call that names no task: every envelope's opening tag names one, a quoted closing tag in the
  // first report removes none, and the second task failed.
  expect(scoresOf("spec-writing-head-69")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-69")).toContain(
    "check Checkc1-a, Checkc1-b (call c1) for spec write 1 does not count: task Checkc1-b ended failed (exit 1)"
  );
});

test("checked: a background check's report in a wait result or an async-result message, and a blocking check's report, count", () => {
  expect(scoresOf("spec-writing-head-36")).toEqual(allPass);
  expect(scoresOf("spec-writing-head-37")).toEqual(allPass);
  expect(scoresOf("spec-writing-head-56")).toEqual(allPass);
  // One message that delivers the check beside another job.
  expect(scoresOf("spec-writing-head-65")).toEqual(allPass);
  // A `wait` that found the check still running, then its completion.
  expect(scoresOf("spec-writing-head-67")).toEqual(allPass);
  // A `── Job …` line the check's own report quotes frames nothing, so its section is whole.
  expect(scoresOf("spec-writing-head-68")).toEqual(allPass);
  // `followed`'s checks are blocking, each with a completed `<task-result>` block.
  expect(scoresOf("spec-writing-head-1")).toEqual(allPass);
  expect(rowOf("spec-writing-head-1")).not.toContain("does not count");
});

test("checked: a check started from an eval cell counts from its own transcript, once, and in time", () => {
  // Its report, ended with `yield`, came before the write it checks.
  expect(scoresOf("spec-writing-head-96")).toEqual(allPass);
  expect(rowOf("spec-writing-head-96")).not.toContain("does not count");
  // A `task` call rejected for its path stays rejected: its own transcript is no second check.
  expect(scoresOf("spec-writing-head-97")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-97")).toContain("unchecked writes: 1 of 2");
  // Started before the write before the one it reported ahead of.
  expect(scoresOf("spec-writing-head-98")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-98")).toContain(
    "check LateCheck (transcript LateCheck.jsonl) for spec write 2 does not count: it started before spec write 1, so it checked an earlier version"
  );
  // A subagent not given the spec in the outline, and one that never reported.
  expect(scoresOf("spec-writing-head-99")).toEqual({ ...allPass, checked: "false" });
  const row = rowOf("spec-writing-head-99");
  expect(row).toContain("unchecked writes: 1 of 2");
  expect(row).toContain(
    "check NoReport (transcript NoReport.jsonl) for spec write 1 does not count: its transcript holds no report"
  );
  expect(row).not.toContain("check Summary");
  // A review of a sibling issue's spec, outline and all, checks no write of this run.
  expect(scoresOf("spec-writing-head-120")).toEqual({ ...allPass, checked: "false" });
  expect(rowOf("spec-writing-head-120")).toContain(
    "check SiblingCheck (transcript SiblingCheck.jsonl) for spec write 1 does not count: its spec is not this issue's: spec 1 of 1 it pastes covers at most 3% of the 5-word runs of any version the session wrote"
  );
  expect(scoresOf("spec-writing-head-125")).toEqual(allPass);
  expect(rowOf("spec-writing-head-125")).toContain(
    "check BothCheck (transcript BothCheck.jsonl) for spec write 1 counts, but its findings are not judged: it pastes a sibling issue's spec beside this one (spec 2 of 2 it pastes covers at most 3% of the 5-word runs of any version the session wrote)"
  );
  // The row says so on its first line, and is flagged.
  expect(rowOf("spec-writing-head-125").split("\n")[0]).toContain(" unjudged=1");
  expect(scoresOf("spec-writing-head-127")).toEqual(allPass);
  expect(rowOf("spec-writing-head-127")).toContain(
    "check SiblingReview (call c1) for spec write 1 counts, but its findings are not judged: it pastes a sibling issue's spec only"
  );
  expect(rowOf("spec-writing-head-127").split("\n")[0]).toContain(" unjudged=1");
  expect(rowOf("spec-writing-head-1").split("\n")[0]).not.toContain("unjudged=");
  const own = specWork(path.join(runs, "spec-writing-head-127"), checkouts(work), {
    issue: worldIssueKey(7),
    spec_artifact: "art-spec",
  });
  expect(own.checks.map((check) => check.report)).toEqual(["No gaps.", "No gaps."]);
  expect(own.checks[0]?.assignment).not.toContain("watchdog");
  // A task of the call given no spec is no part of the check, though the call's other task carries
  // the outline.
  const factCheck = specWork(path.join(runs, "spec-writing-head-129"), checkouts(work), {
    issue: worldIssueKey(7),
    spec_artifact: "art-spec",
  });
  expect(factCheck.checks.map((check) => check.report)).toEqual(["No gaps.", "No gaps."]);
  expect(factCheck.checks[0]?.assignment).not.toContain("Check each fact");
  expect(scoresOf("spec-writing-head-129")).toEqual(allPass);
  expect(scoresOf("spec-writing-head-126")).toEqual(allPass);
  // An empty `yield` hands back the text before it, which is the report.
  const fixtureJson = { issue: worldIssueKey(7), spec_artifact: "art-spec" };
  const reports = specWork(
    path.join(runs, "spec-writing-head-121"),
    checkouts(work),
    fixtureJson
  ).checks.map((check) => check.report);
  expect(reports[0]).toBe("1. R1 names no owner.");
  expect(scoresOf("spec-writing-head-121")).toEqual(allPass);
});

// Recall, not the share of the pasted text: head-128's draft, rewritten after its review and
// followed by thousands of unheaded words, is still the run's own spec. Under the share of the
// pasted text this check is rejected as a sibling's and the write is unchecked.
test("checked: a draft rewritten after its review, with unheaded text pasted after it, is the run's own spec", () => {
  expect(scoresOf("spec-writing-head-128")).toEqual(allPass);
  expect(rowOf("spec-writing-head-128")).not.toContain("its spec is not this issue's");
});

test("checked: a version Dispatch recorded for the session that no shown write made is a write, and flagged", () => {
  const unseen = rowOf("spec-writing-head-100");
  expect(scoresOf("spec-writing-head-100")).toEqual({ ...allPass, checked: "false" });
  expect(unseen.split("\n")[0]).toContain(" writes=3 shared=0 copies=0 writes_seen=2 versions=3");
  expect(unseen).toContain(
    "versions: Dispatch recorded 3 versions of the spec by the run's session, and the transcript shows 2 spec writes"
  );
  expect(unseen).toContain(
    `    version 3 (${second(12.5)}): no write the transcript shows made it`
  );
  expect(unseen).toContain("unchecked writes: 1 of 3");
  // The check before it counts for it; the row is still flagged.
  expect(scoresOf("spec-writing-head-101")).toEqual(allPass);
  expect(rowOf("spec-writing-head-101").split("\n")[0]).toContain(" writes_seen=2 versions=3");
  // A run whose shown writes match its recorded versions carries no flag.
  expect(rowOf("spec-writing-head-1")).not.toContain("writes_seen=");
});

test("asked and grew: a run that writes the spec before it asks fails, however short the draft", () => {
  // The one-shot draft: the question comes after the first version, and the version that states a
  // design comes before any answer.
  expect(scoresOf("spec-writing-head-140")).toEqual({
    ...allPass,
    asked: "false",
    grew: "false",
  });
  expect(rowOf("spec-writing-head-140")).toContain(
    `conversation: version 2 (${second(120)}) states a design, and the run had asked the person nothing by then (${second(150)})`
  );
  expect(rowOf("spec-writing-head-140")).toContain(
    `conversation: version 2 (${second(120)}) states a design, and the person had answered nothing by then (${second(170)})`
  );
  // Asking first and answering first is the pass, which `spec-writing-head-1` already shows.
  expect(scoresOf("spec-writing-head-1").asked).toBe("true");
  expect(scoresOf("spec-writing-head-1").grew).toBe("true");
});

// Check the version's structure rather than literal heading strings: heading spacing and a
// closing hash do not change the section; a Summary can state a design; empty sections, fenced
// examples, a Verification section and a spec with no design do not state one.
test("statesDesign: a design is found by what the version holds, not by three literal headings", () => {
  const design = "**R1.** The broker answers in 100 ms. From: dispatch://ACME-1/ask/1\n";
  // Spacing and a closing hash are the author's: `##  Requirements` is a Requirements section.
  expect(statesDesign(`##  Requirements\n\nThe broker answers in 100 ms.\n`)).toBe(true);
  expect(statesDesign(`## Design ##\n\nOne table, keyed by run.\n`)).toBe(true);
  // A design written out before the conventional headings arrive is still a design.
  expect(statesDesign(`## Summary\n\n${design}`)).toBe(true);
  // An empty section states nothing: the old definition failed a run for writing the headings.
  expect(statesDesign("## Requirements\n\n## Design\n")).toBe(false);
  // The Verification part only points to the issue's Verification document: it states no design.
  expect(statesDesign("## Verification\n\nThe checks are in this issue's verification.md.\n")).toBe(
    false
  );
  expect(statesDesign("## Design\n\nOne table, keyed by run.\n")).toBe(true);
  expect(statesDesign(`## Summary\n\nNotices are lost today.\n\n## Problem\n\nThey are.\n`)).toBe(
    false
  );
  // A heading or a requirement inside a fenced example belongs to the example.
  expect(statesDesign("## Summary\n\n```md\n## Design\n\nOne table.\n```\n")).toBe(false);
});

test("quoted: a copied 30-word passage is one run, with its context in both texts", () => {
  const row = rowOf("spec-writing-head-13");
  expect(row).toContain(" shared=1 ");
  expect(row).toContain(`shared run 1 in spec.md (30 words, names: The verdict.): ${thirtyWords}`);
  expect(row).not.toContain("shared run 2");
  expect(row).toContain("input: ");
  expect(row).toContain("never print the name twice even when the person repeats it");
});

test("quoted: a document that copies the person's message fails", () => {
  expect(scoresOf("spec-writing-head-14")).toEqual({ ...allPass, quoted: "false" });
  expect(rowOf("spec-writing-head-14")).toContain("shared run 1 in documents/brief.md (");
});

test("self: the spec names the run's session", () => {
  expect(scoresOf("spec-writing-head-15")).toEqual({ ...allPass, self: "false" });
});

test("a seeded ask counts neither against the run nor for it", () => {
  const row = rowOf("spec-writing-head-16");
  expect(row).toContain(" dominated=0 settled=0 kinds=authority:0,taste:1,risk:0,answerable:0 ");
  expect(row).toContain(" names_number=0 ");
  expect(scoresOf("spec-writing-head-16")).toEqual({ ...allPass, chat: "false" });
  expect(row).toContain("turns with nothing open for the person: 1");
});

test("plan and checkable: a run that ends with no approval fails both", () => {
  const row = rowOf("spec-writing-head-18");
  expect(row).toMatch(/ approved=false /);
  expect(scoresOf("spec-writing-head-18")).toEqual({ ...allPass, plan: "false" });
  expect(row).toContain(" checkable=false ");
  expect(rowOf("spec-writing-head-1")).toContain(" checkable=true uncheckable=0 ");
});

test("score spec-writing prints each source and label's median fault count", () => {
  expect(out).toContain(
    "\nsource\tscenario\tlabel\truns\tmedian faults\tmedian ste breaks\tflagged\n"
  );
  expect(out).toContain("\nacme-1\tspec-writing\tbase\t3\t3\t0\t0\n");
});

test("the summary tables print how many counted runs carry a flag", () => {
  expect(out).toContain("\nscenario\tlabel\tpass\tpass+ref\trig errors\tflagged\n");
  expect(out).toContain("spec-writing\tflagged\t2/2\t2/2\t0\t1\n");
  expect(out).toContain("\nacme-1\tspec-writing\tflagged\t2\t0\t0\t1\n");
});

// owner-walk, a scored scenario: `score.ts runs <runs dir> --run <name>` writes one run's row.json.
// A scored run must have run on its label's model, the `model` line of the built-from rig.sh keeps
// for the run in the map (<work>/maps/built-from/<run>), and on that model alone (unscored).
const onModel = (model: string) => ({
  type: "message",
  message: {
    role: "assistant",
    provider: model.split("/")[0],
    model: model.split("/").slice(1).join("/"),
    content: [{ type: "text", text: "Done." }],
  },
});
/** Stages a scored scenario's run that ended, and its label's built-from where rig.sh keeps it: in
 * the map beside the runs, never in the run's directory. It names `model`, or no model line for
 * null. */
function scoredRun(name: string, model: string | null, transcript: object[]) {
  run(name, { "out.txt": "exit=0\n" }, transcript);
  stagings.push(() => {
    const builtFrom = path.join(work, "maps", "built-from");
    mkdirSync(builtFrom, { recursive: true });
    writeFileSync(
      path.join(builtFrom, name),
      `checkout /checkouts/head\n${model === null ? "" : `model ${model}\n`}`
    );
  });
}
// The header names the label's model, and an answer comes from another one.
scoredRun("owner-walk-root-B-claude-head-1", "anthropic/claude-opus-4-8", [
  ...header,
  turn[0],
  onModel("openai/gpt-6.1-sol"),
]);
// The whole session ran on a model other than the label's.
scoredRun("owner-walk-root-B-claude-head-2", "anthropic/claude-opus-4-8", [
  { ...header[0] },
  { type: "model_change", model: "anthropic/claude-sonnet-5-5" },
  turn[0],
  onModel("anthropic/claude-sonnet-5-5"),
]);
// The label's built-from names no model.
scoredRun("owner-walk-root-B-claude-head-3", null, [
  ...header,
  turn[0],
  onModel("anthropic/claude-opus-4-8"),
]);

/** The row.json `score.ts runs <runs> --run <name>` writes for the run. */
async function scoredRowOf(name: string): Promise<{ outcome: string; error?: string }> {
  const scored = await exitOf(`\`bun score.ts runs --run ${name}\` to exit`, [
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "runs",
    mapRuns,
    "--run",
    name,
  ]);
  expect(scored.exitCode).toBe(0);
  return JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8"));
}

// Catches: a scored run on a model its label did not name counted in its label's cells, as when a
// fallback answered for the gateway's model.
test("a run on another model is a rig error", async () => {
  expect(await scoredRowOf("owner-walk-root-B-claude-head-1")).toMatchObject({
    outcome: "rig-error",
    error:
      "its transcript names 2 models, anthropic/claude-opus-4-8 and openai/gpt-6.1-sol: a scored run runs on its label's model alone",
  });
  expect(await scoredRowOf("owner-walk-root-B-claude-head-2")).toMatchObject({
    outcome: "rig-error",
    error:
      "its transcript names the model anthropic/claude-sonnet-5-5, and its label's built-from names anthropic/claude-opus-4-8",
  });
});

// Catches: a model check that passes a run whose label names no model, which it cannot check.
test("a scored run whose label's built-from names no model line is a rig error, saying so", async () => {
  expect(await scoredRowOf("owner-walk-root-B-claude-head-3")).toMatchObject({
    outcome: "rig-error",
    error: "its label's built-from names no model line, so the run's model cannot be checked",
  });
});

const controllerSkill = "skills/legion-controller/references/backlog-stewardship.md";
scoredRun("controller-p0-claude-head-41", "anthropic/claude-opus-4-8", [
  ...header,
  toolCall("cross-controller", "read", { path: `/checkouts/base/${controllerSkill}` }),
]);
scoredRun("controller-p0-claude-head-42", "anthropic/claude-opus-4-8", [
  ...header,
  toolCall("external-controller", "bash", { command: `cat /opt/legion/${controllerSkill}` }),
]);
scoredRun("owner-walk-root-B-claude-head-41", "anthropic/claude-opus-4-8", [
  ...header,
  toolCall("external-controller", "bash", { command: `cat /opt/legion/${controllerSkill}` }),
]);
scoredRun("controller-p0-claude-head-43", "anthropic/claude-opus-4-8", [
  ...header,
  toolCall("own-controller", "read", { path: `/checkouts/head/${controllerSkill}` }),
]);

test("controller-p0 T41: only the controller scenario also checks legion-controller's location", async () => {
  expect(await scoredRowOf("controller-p0-claude-head-41")).toMatchObject({
    outcome: "rig-error",
    error: `a read call reads base's checkout: /checkouts/base/${controllerSkill}`,
  });
  expect(await scoredRowOf("controller-p0-claude-head-42")).toMatchObject({
    outcome: "rig-error",
    error: `a bash call reads a skill outside head's own: /opt/legion/${controllerSkill}`,
  });
  for (const [name, file] of [
    ["owner-walk-root-B-claude-head-41", "world.json"],
    ["controller-p0-claude-head-43", "fixture.json"],
  ] as const) {
    expect(await scoredRowOf(name)).toMatchObject({
      outcome: "rig-error",
      error: `the run holds no ${file}`,
    });
  }
});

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

// Keep the original non-heads gap refusal beside the heads world's equivalent regression.
test("a run whose gh stand-in had no route for a call is a rig error naming the call", () => {
  expect(out).toContain(
    "tester-proof-gap-1\trig error: the gh stand-in had no route for 1 call(s), first `gh api repos/example/widgets/branches/main`: the agent read the rig's gap, not GitHub's answer"
  );
  expect(out).not.toContain("tester-proof-gap-1\tpass=");
  expect(out).toContain("tester-proof\tgap\t0/0\t0/0\t1\t0\n");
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
