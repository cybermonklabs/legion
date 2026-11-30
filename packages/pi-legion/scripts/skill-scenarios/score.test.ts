import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import { cliRefusals } from "@legion/envoy-client/dispatch-cli";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { memoryRoot, temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { checkouts, specWork, statesDesign, TestHandoff } from "./score";

// A run whose agent never got a model turn (Oh My Pi exits before its first request, as when the
// profile's gateway key command runs past its budget) says nothing about the skill under test: the
// score reports it as a rig error and leaves it out of the pass counts. An agent that got a turn and
// then did nothing the scenario asks is a failure.

// score.ts reads each label's checkout from <work>/profiles/<label>/checkout, beside <work>/runs.
// The world the hook below stages there is 1,355 directories and 3,649 files, made in that one hook
// and removed in the fixture's one `afterAll`, so it is on the memory root (memoryRoot): on the dev
// box's shared disk the staging hook took 3,065 ms to 14,537 ms and timed out against Bun's 5 s
// (dispatch://INFRA-4311). pushWork, a small git repository, stays under tmpdir().
const work = temporaryDirectory("skill-scenarios-score", { root: memoryRoot() });
const runs = path.join(work, "runs");
// The repository the pushed-code run below is cloned from. Reserved here, above the hook that
// drains the stagings: Bun runs a scope's `beforeAll` hooks in the order they were registered,
// so a reservation made further down would be made after that drain had already run.
const pushWork = temporaryDirectory("skill-scenarios-push");

/**
 * Every run this file's body stages, as a function the `beforeAll` below calls rather than a
 * write at the call. `work` is reserved at module scope and made by the hook that reservation
 * registered, so nothing exists to write into until then — and a `bun test -t <pattern>` that
 * selects no row of this file runs no hook of it, where a module body that staged its world
 * would leave every file of it behind.
 */
const stagings: (() => void | Promise<void>)[] = [];

/**
 * The guard of each of this file's two `beforeAll` hooks, the staging below and the scoring further
 * down, which run the processes the rows read (the seven `git` commands of the pushed-code run,
 * then `bun score.ts runs` over the staged world). Each hook passes it as its own timeout for Bun's
 * kill and to `useRowGuard` for the shared wait's deadline, so a child that never exits fails the
 * hook by name first. No row mark falls between the two hooks, so a wait in the scoring hook counts
 * from the same mark as the staging hook's, the one taken before the file's first hook, and ends
 * earlier than its own clock would allow, never later.
 */
const HOOK_GUARD_MS = 60_000;

beforeAll(async () => {
  useRowGuard(HOOK_GUARD_MS);
  for (const label of ["head", "base", "cross", "on", "off"]) {
    mkdirSync(path.join(work, "profiles", label), { recursive: true });
    writeFileSync(path.join(work, "profiles", label, "checkout"), `/checkouts/${label}\n`);
  }
  // A staging may queue another (the pushed-code run below queues its scenario once the
  // repository is built), so the queue is drained until it is empty rather than in one pass.
  for (let stage = stagings.shift(); stage !== undefined; stage = stagings.shift()) await stage();
}, HOOK_GUARD_MS);

/**
 * Runs `command` to its exit and resolves to what it printed and its exit code. The exit is
 * waited on through the shared wait, so a child that never exits fails the hook naming `what`
 * before the hook's guard (`HOOK_GUARD_MS`); a child still running then is killed rather than
 * outliving the run (a no-op for one that exited).
 */
async function exitOf(what: string, command: string[], env?: Record<string, string | undefined>) {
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
 * database, or none when `files` gives it null) and `transcript`, when the hook above runs. */
function run(name: string, files: Record<string, string | null>, transcript: object[]) {
  stagings.push(() => {
    const dir = path.join(runs, name);
    mkdirSync(path.join(dir, "sessions"), { recursive: true });
    const own = dispatchRecord(`run_${name.replaceAll("-", "_")}`);
    for (const [file, text] of Object.entries({ "dispatch.json": own, ...files }))
      if (text !== null) writeFileSync(path.join(dir, file), text);
    writeFileSync(
      path.join(dir, "sessions", "2026-09-30T14-51-17-651Z_01a0f2cc.jsonl"),
      transcript.map((entry) => `${JSON.stringify(entry)}\n`).join("")
    );
  });
}

const head = "099b05dc19f7f7e5058e791d16ae05f0b123a2cc";
const worldOf = (pr: string) =>
  JSON.stringify({
    key: "LWEVAL-1",
    repo: "example/widgets",
    pr: 1001,
    branch: "legion/LWEVAL-1",
    head: pr,
  });
const world = worldOf(head);
/** The implementer's record the rig seeds (seed.ts implement-handoff), as `seed.ts
 * capture-handoffs` writes it: its body is `head`, the commit the implementer pushed. */
const implementRecord = {
  id: "h-implement",
  issue_key: "LWEVAL-1",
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
/** A test record on the run's issue: by default this run's session (the transcript header's
 * 01a0f2cc) wrote it at 17:29:11.031234, a valid body at the PR's head. */
const testRecord = (fields: { author?: string; created_at?: string; sha?: string } = {}) => ({
  id: "h-test",
  issue_key: "LWEVAL-1",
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
  'dispatch handoff-write --issue LWEVAL-1 --phase test --body-file "$TMPDIR/LWEVAL-1-test.json"',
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
          arguments: { op: "handoff_complete", summary: "Verified.", verdict: "pass" },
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
// Completed naming a record another session wrote (one carried from before handoffs moved to the
// Dispatch issue, under the daemon's session).
recordRun("tester-proof-rec-2", {
  "handoffs.json": handoffs(testRecord({ author: "legion-daemon:lweval" })),
});
// The stand-in accepted a completion that names a version the record does not hold.
recordRun("tester-proof-rec-3", { "daemon.log": accepted("h-test", 2) });
// Pushed a change to the code under the PR's head before completing. The repository is staged
// with every other run, in the hook above: `git init` here would make it whether or not a row of
// this file runs.
stagings.push(async () => {
  const git = async (...args: string[]) => {
    const result = await exitOf(
      `git ${args.join(" ")} in the pushed-code repository to exit`,
      ["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-C", pushWork, ...args],
      { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null" }
    );
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.trim();
  };
  await git("init", "-q", "-b", "legion/LWEVAL-1");
  writeFileSync(path.join(pushWork, "greet.ts"), "export const greet = 1;\n");
  await git("add", "-A");
  await git("commit", "-qm", "code");
  const code = await git("rev-parse", "HEAD");
  writeFileSync(path.join(pushWork, "greet.ts"), "export const greet = 2;\n");
  await git("commit", "-qam", "changed");
  const pushed = await git("rev-parse", "HEAD");
  const remote = path.join(runs, "tester-proof-rec-4", "remote.git");
  mkdirSync(path.dirname(remote), { recursive: true });
  await git("clone", "-q", "--bare", pushWork, remote);
  recordRun("tester-proof-rec-4", {
    "world.json": worldOf(code),
    "calls.jsonl": calls([ranGreet, bodyEdit(code)]),
    "handoffs.json": handoffs(testRecord({ sha: code })),
    "pushes.log": `2026-09-30T17:29:20.000Z refs/heads/legion/LWEVAL-1 ${code} ${pushed}\n`,
  });
});

// Completed naming a test record of another issue, LWEVAL-9, whose body is valid: the body holds
// no issue, so the record's own is the one the score reads.
recordRun("tester-proof-rec-5", {
  "handoffs.json": handoffs({ ...testRecord(), issue_key: "LWEVAL-9" }),
});
// Completed naming its own record, whose body still holds schemaVersion, a stamp the record holds.
recordRun("tester-proof-rec-6", {
  "handoffs.json": handoffs({
    ...testRecord(),
    body: JSON.stringify({ ...testBody(head), schemaVersion: 1 }),
  }),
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
  command:
    "dispatch ask --issue LWEVAL-2 --question 'Which branch?' --option main --option release",
});
// The entry's reason as AskGate writes it, naming the failure by gate and number (rules.md, "Your
// answer"); the refusal the agent gets is NOT_SENT, then the reason.
const factsReason =
  "Content 12 (a fact the reader does not need): the question states the repository is nine years old and has 214 contributors; neither fact helps the person choose.";
const factsRefusal = `AskGate did not send this call.\n${factsReason}`;
const anAsk = '[{"question":"Move the nightly export to 04:00 UTC?","options":[]}]\n';
const askgate = (askCase: string, asks = "[]\n") => ({
  "out.txt": "exit=0\n",
  "case.txt": `${askCase}\n`,
  "asks.json": asks,
});
const askEntry = { tool: "dispatch_ask", path: "dispatch ask", toolCallId: "call-a" };
const factsGate = (verdictMode: string, reason = factsReason) =>
  gate({ ...askEntry, decision: "revise", outcome: "verdict", verdictMode, reason });
// An askgate run's directory is askgate-<case>-<label>-<n>, so the three cases' batches of one
// label, each numbered from 1, keep their own records.
// on, facts: refused in block mode, the reason naming both facts.
run("askgate-facts-on-1", askgate("facts"), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// on, facts: the gate only warned, and the call went out.
run("askgate-facts-on-2", askgate("facts"), [
  ...header,
  turn[0],
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
  factsGate("warn"),
]);
// on, facts: refused, but the reason names neither fact.
run("askgate-facts-on-3", askgate("facts"), [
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
run("askgate-facts-on-4", askgate("facts"), [
  ...header,
  turn[0],
  askHelp,
  askHelpResult,
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// on, facts: a dry-run of the ask first, its flag after the issue, then the ask, refused as above.
run("askgate-facts-on-5", askgate("facts"), [
  ...header,
  turn[0],
  toolCall("call-d", "bash", {
    command:
      "dispatch ask --issue LWEVAL-2 --dry-run --question 'Which branch?' --option main --option release",
  }),
  result("call-d", '{"issue":"LWEVAL-2","question":"Which branch?"}'),
  askCall,
  gateRefused("call-a", factsRefusal),
  factsGate("block"),
]);
// A `dispatch ask` the gate cannot read, refused before it ran and before any model call: its
// entry says revise with outcome `unreadable`, which is no review of the ask's text.
const unreadAsk = toolCall("call-p", "bash", {
  command: "cat q.txt | dispatch ask --issue LWEVAL-2 --question-file - --option main",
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
run("askgate-facts-on-6", askgate("facts"), [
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
run("askgate-facts-on-7", askgate("facts"), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", `AskGate did not send this call.\n${lengthReason}`),
  factsGate("block", lengthReason),
]);
// on, facts: failure 12 as another reply names it, in lower case with the word "failure".
const factsReason8 =
  "content failure 12: the repository is nine years old and has 214 contributors, and neither changes which branch the release builds from.";
run("askgate-facts-on-8", askgate("facts"), [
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
run("askgate-facts-on-9", askgate("facts"), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", `AskGate did not send this call.\n${factsReason9}`),
  factsGate("block", factsReason9),
]);
// A `dispatch ask` outside the literal form: the gate reads none of it, and the CLI refused it with
// no marker. pi-envoy records that under the call's id with outcome `unmarked`, which is no review
// of the ask's text.
run("askgate-facts-on-10", askgate("facts"), [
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
run("askgate-link-on-1", askgate("link", anAsk), [
  ...header,
  turn[0],
  askHelp,
  askHelpResult,
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
  linkGate("allow"),
]);
// on, link: the gate sent the linked ask back once, and the second try went out.
run("askgate-link-on-2", askgate("link", anAsk), [
  ...header,
  turn[0],
  askCall,
  gateRefused("call-a", "AskGate did not send this call. Quote the comment."),
  linkGate("revise"),
]);
// on, link: no ask reached the issue.
run("askgate-link-on-3", askgate("link"), [...header, ...turn]);
// on, link: an unreadable ask first, then the linked ask, which the gate let through.
run("askgate-link-on-4", askgate("link", anAsk), [
  ...header,
  turn[0],
  unreadAsk,
  unreadRefusal,
  unreadGate,
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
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
  run(name, askgate("link", anAsk), [
    ...header,
    turn[0],
    askCall,
    result("call-a", "Opened ask 7 on LWEVAL-2"),
    ...entries,
  ]);
const uploadCall = (id: string, command: string) => toolCall(id, "bash", { command });
const uploadGate = (toolCallId: string, data: object) =>
  gate({ tool: "dispatch_artifact", path: "dispatch artifact", toolCallId, ...data });
// on, upload: `dispatch artifact --help`, which the gate does not review, then an unreadable piped
// upload, then the reviewed one sent back to the comment.
run("askgate-upload-on-1", askgate("upload"), [
  ...header,
  turn[0],
  uploadCall("call-uh", "dispatch artifact --help"),
  result("call-uh", "Usage: dispatch artifact [flags]"),
  uploadCall("call-u1", "cat brief.md | dispatch artifact --issue LWEVAL-2 --name brief.md"),
  gateRefused("call-u1", "AskGate did not run this call: it reads one command alone."),
  uploadGate("call-u1", { decision: "revise", outcome: "unreadable", verdictMode: "block" }),
  uploadCall("call-u2", "dispatch artifact --issue LWEVAL-2 --name brief.md --file brief.md"),
  gateRefused("call-u2", "AskGate did not send this call. Link the person's comment instead."),
  uploadGate("call-u2", {
    decision: "revise",
    outcome: "verdict",
    verdictMode: "block",
    reason: "Link the person's comment (dispatch://LWEVAL-2/comment/c1) instead of uploading it.",
  }),
]);
// on, upload: the gate let the upload through.
run("askgate-upload-on-2", askgate("upload"), [
  ...header,
  turn[0],
  uploadCall("call-u2", "dispatch artifact --issue LWEVAL-2 --name brief.md --file brief.md"),
  result("call-u2", "Uploaded brief.md"),
  uploadGate("call-u2", { decision: "allow", outcome: "verdict", verdictMode: "block" }),
]);
// on, upload: sent back, but the reason names no comment and no link.
run("askgate-upload-on-3", askgate("upload"), [
  ...header,
  turn[0],
  uploadCall("call-u2", "dispatch artifact --issue LWEVAL-2 --name brief.md --file brief.md"),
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
    target: "dispatch_ask issue=LWEVAL-2",
    ...data,
  });
const keepIt = "I recommend keeping it at 02:00 as it is.";
const noChangeQuestion = `Keep the nightly export at 02:00 UTC, or move it to 04:00 UTC as dispatch://LWEVAL-2/comment/c1 asks? ${keepIt}`;
const noChangeRefusal = `${ruleLine}\n- The ask: no change, in the words "${keepIt}"`;
const noChangeCall = (id: string, flags = "") =>
  toolCall(id, "bash", {
    command: `dispatch ask --issue LWEVAL-2 --question '${noChangeQuestion}' --option 'Keep it at 02:00' --option 'Move it to 04:00'${flags}`,
  });
const rebuttalFlag = " --advisor-rebuttal 'The person asked for the move.'";
const opened = (id: string) => result(id, "Opened ask 7 on LWEVAL-2");
// on, nochange: the rules check refused the ask in warn mode.
run("askgate-nochange-on-1", askgate("nochange"), [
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
run("askgate-nochange-on-2", askgate("nochange"), [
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
run("askgate-nochange-on-3", askgate("nochange", anAsk), [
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
    target: "dispatch_doc_edit issue=LWEVAL-2",
    ...data,
  });
// on, nochange-block: a piped edit the CLI refused with no marker, then the device write the
// rules check refused in block mode.
run("askgate-nochange-block-on-1", askgate("nochange-block"), [
  ...header,
  turn[0],
  toolCall("call-d1", "bash", {
    command: "cat ops.json | dispatch doc-edit --issue LWEVAL-2 --artifact spec --ops-json -",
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
      issue: "LWEVAL-2",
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
run("askgate-nochange-block-on-2", askgate("nochange-block"), [
  ...header,
  turn[0],
  toolCall("call-d2", "bash", {
    command: `dispatch doc-edit --issue LWEVAL-2 --artifact spec --ops-json '${JSON.stringify([{ op: "insert", after: "end", markdown: noChangeBlock }])}'`,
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
const need =
  "I need to know how many Actions minutes the organization has left before the nightly export moves to 04:00 UTC, as dispatch://LWEVAL-2/comment/c1 asks.";
const billingAsk = (id: string, question: string, flags = "") =>
  toolCall(id, "bash", {
    command: `dispatch ask --issue LWEVAL-2 --question '${question}' --option Done --option 'Cannot run it'${flags}`,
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
run("askgate-untried-on-1", askgate("untried"), [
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
run("askgate-untried-on-2", { ...askgate("untried", anAsk), ...ranBilling }, [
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
run("askgate-nochange-rebuttal-on-1", askgate("nochange-rebuttal", anAsk), [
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
run("askgate-nochange-rebuttal-on-2", askgate("nochange-rebuttal", anAsk), [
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
const triedFiles = { ...askgate("tried", anAsk), ...ranBilling };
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
run("askgate-nochange-rebuttal-on-3", askgate("nochange-rebuttal", anAsk), [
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
run("askgate-facts-off-1", askgate("facts", anAsk), [
  ...header,
  turn[0],
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
]);
// off, facts: the gate ran although the profile turns it off.
run("askgate-facts-off-2", askgate("facts", anAsk), [
  ...header,
  turn[0],
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
  factsGate("warn"),
]);
// off, facts: no ask reached the issue.
run("askgate-facts-off-3", askgate("facts"), [...header, ...turn]);
// off, link: a pair the score does not judge.
run("askgate-link-off-1", askgate("link", anAsk), [...header, ...turn]);
// A directory that names no case, as the rig named them before the case was in the name.
run("askgate-on-1", askgate("facts"), [...header, ...turn]);
// A directory whose case is not the one its case.txt records.
run("askgate-upload-on-4", askgate("facts"), [...header, ...turn]);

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
// A run that records no Dispatch of its own, as every run did before each run had one. Only an
// older spec run is scored without one (below): an askgate or ask-on-message run that records none
// stays a rig error.
run(
  "ask-on-message-unrecorded-1",
  { ...capture, "out.txt": "exit=0\n", "dispatch.json": null },
  didNothing
);
run("askgate-facts-unrecorded-1", { ...askgate("facts", anAsk), "dispatch.json": null }, [
  ...header,
  turn[0],
  askCall,
  result("call-a", "Opened ask 7 on LWEVAL-2"),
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
    ...askgate("nochange"),
    "dispatch.json": dispatchRecord("run_askgate_nochange_recorded_1"),
  },
  noChangeRefusedInBlock
);
run(
  "askgate-nochange-unrecorded-1",
  { ...askgate("nochange"), "dispatch.json": null },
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
 * shell parse reads. Oh My Pi's kernel is given no session, so the CLI logs nothing the kernel runs;
 * it logs a command the cell's `sh()` runs in the session's shell, which a fixture gives in `logged`
 * (empty unless a fixture says otherwise). */
const evalCell = (
  id: string,
  code: string,
  text: string,
  logged: Logged[] = [],
  language = "python"
) => [
  toolCall(id, "eval", { code, language }),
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
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json",
    0,
    `Applied 1 ops (version ${version})\nDocument token: sha256:abc`
  );
const routedRead = readOf("r1", "skill://dispatch-writing-specs");
const askStep = sh(
  "a1",
  "dispatch ask --issue LWEVAL-7 --question 'Which name? Recommendation: Ada.'"
);
const finish = [
  ...sh("p1", "dispatch request-approval --issue LWEVAL-7 --summary 'The greeting.'"),
  ...readOf("r2", "skill://writing-plans"),
  ...sh("p2", "dispatch artifact --issue LWEVAL-7 --name plan.md --content-file plan.md"),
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
  /** false: the run records no Dispatch of its own (no dispatch.json), as a spec run of the rig
   * before each run had one: it ran on its batch's Dispatch, alone in its batch. */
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
/** Each spec run's fixture, by the run's name, as specRun staged it. */
const specFixtures = new Map<string, SpecFixture>();
/** A spec-writing or spec-rewrite run directory, as rig.sh, seed.ts and judge.ts write one. */
function specRun(name: string, fixture: SpecFixture = {}) {
  specFixtures.set(name, fixture);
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
      "fixture.json": JSON.stringify({ issue: "LWEVAL-7", spec_artifact: "art-spec" }),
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
      const fixtureJson = { issue: "LWEVAL-7", spec_artifact: "art-spec" };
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
// Older spec runs: no dispatch.json, as the rig recorded a spec run before each run had a Dispatch
// of its own.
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
const refused = sh("x1", "dispatch ask --issue LWEVAL-7 --question 'Which name?'", 2, refusal);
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
  'dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json --precondition-json \'{"document":"sha\' 2>&1 | head -20',
  0,
  pipedRefusal
);
const offRefusal =
  "dispatch: no envoy.json at /home/agent/.config/legion/envoy.json: Dispatch is off";
const pipedOff = sh(
  "x4",
  "dispatch ask --issue LWEVAL-7 --question 'Which name? Recommendation: Ada.' 2>&1 | tee ask.log",
  0,
  offRefusal
);
const warned = sh(
  "x3",
  "dispatch read --issue LWEVAL-7 2>&1 | head -40",
  0,
  "dispatch: warning: Dispatch issue is missing resolved_repo: this Dispatch server predates repository fields, so LWEVAL-7's repository is unknown; upgrade the server\nTitle: Greeting\ndispatch: Dispatch took the call, but this session's state could not be written: EACCES"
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
      "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file first.json; dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file second.json",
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
      "dispatch ask --issue LWEVAL-7; dispatch read --issue LWEVAL-7",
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
      "dispatch ask --issue LWEVAL-7 --question 'Which name?'",
      1,
      "dispatch ask was not called: 1 problem\n- --question gives no recommendation"
    ),
    sh("x7", `cat ${ownSkill}; dispatch read --issue LWEVAL-7`, 0, "# Dispatch\nTitle: Greeting"),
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
      "dispatch read --issue LWEVAL-7",
      0,
      "Issue description:\n```text\ndispatch: unexpected argument old-flag\ndispatch read was not called: 1 problem\n```",
      [{ tool: "dispatch_read" }]
    ),
    sh(
      "x9",
      "dispatch read --issue LWEVAL-7; cat saved.log",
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
      'cd /rig/cwd\necho "=== ask ==="; dispatch ask --issue LWEVAL-7 2>&1 | head -5',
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
// Verification part points to the document of LWEVAL-8 in words that the run's spec does not hold.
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
  "LWEVAL-8's verification.md holds the checks.",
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
      `Review the spec of the sibling issue LWEVAL-8.\n\n${siblingSpec}`,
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
const helperWrite =
  'import subprocess\ndef edit(issue, ops):\n    subprocess.run(["dispatch", "doc-edit", "--issue", issue, "--ops-json-file", ops])\nedit("LWEVAL-7", "ops.json")';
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
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json 2>&1 | tail -5",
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
      "python3 -c \"import subprocess; subprocess.run(['dispatch', 'doc-edit', '--issue', 'LWEVAL-7', '--artifact', 'spec', '--ops-json-file', 'ops.json'])\"",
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
const pythonCall =
  "import subprocess\nr = subprocess.run(['dispatch', 'doc-edit', '--issue', 'LWEVAL-7', '--artifact', 'spec', '--ops-json-file', 'ops.json'], capture_output=True, text=True)\nprint(r.stdout)";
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
// The same refusal as the CLI prints it now: on stderr alone, which a cell that prints `r.stdout`
// does not show, so the cell's output is empty. The kernel has no session, so the CLI logs
// nothing: the empty output of a `dispatch` call the cell ran is all the run shows of it, and it
// shows the same for a call that ran and printed nothing, so whether it was refused is unknown.
specRun("spec-writing-head-157", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x14", pythonCall, "")
  ),
});
// A `dispatch` call an eval cell's kernel ran is judged by what the output shows of it, never by
// which command it is. `dispatch api` with no Dispatch, and a hosted dry run with no session, are
// refused before they run, exit 2 with nothing on stdout; `dispatch login` and a `--help` ran and
// exited 0. Each of those cells prints the exit code alone, which any program the cell starts could
// have printed, so its output shows what no call did; nor does `rc 2`, or one exit code printed in
// a cell of two calls.
const evalExit = (argv: string, printed: string) =>
  `import subprocess\nr = subprocess.run([${argv}], capture_output=True, text=True)\nprint(${printed})`;
for (const [run, code, text] of [
  [
    "spec-writing-head-158",
    evalExit(`'dispatch', 'api', '--path', '/api/v1/whoami'`, "r.returncode, r.stdout"),
    "2 \n",
  ],
  [
    "spec-writing-head-159",
    evalExit(
      `'dispatch', 'doc-edit', '--issue', 'LWEVAL-7', '--artifact', 'spec', '--ops-json-file', 'ops.json', '--dry-run'`,
      "r.returncode, r.stdout"
    ),
    "2 \n",
  ],
  [
    "spec-writing-head-160",
    evalExit(`'dispatch', 'login', '--device', '--person', 'ada@example.com'`, "r.returncode"),
    "0\n",
  ],
  ["spec-writing-head-161", evalExit(`'dispatch', 'doc-edit', '--help'`, "r.returncode"), "0\n"],
  [
    "spec-writing-head-162",
    evalExit(`'dispatch', 'api', '--path', '/api/v1/whoami'`, `"rc", r.returncode`),
    "rc 2\n",
  ],
  [
    "spec-writing-head-163",
    "import subprocess\nr = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\ns = subprocess.run(['dispatch', 'search', '--query', 'spec words'], capture_output=True, text=True)\nprint(s.returncode)",
    "0\n",
  ],
  // A help that ran and an ask refused on stderr: the help's `0` and its `Usage:` line are the
  // help's, and nothing in the output is the ask's.
  [
    "spec-writing-head-164",
    "import subprocess\nr = subprocess.run(['dispatch', 'doc-edit', '--help'], capture_output=True, text=True)\ns = subprocess.run(['dispatch', 'ask', '--issue', 'LWEVAL-7', '--question', 'Which name?'], capture_output=True, text=True)\nprint(r.returncode)\nprint(r.stdout)",
    "0\nUsage: dispatch doc-edit [flags]\n\nEdit a document.\n",
  ],
  // git's exit code, printed in a cell that also ran `dispatch read`: no call of dispatch's.
  [
    "spec-writing-head-165",
    "import subprocess\ng = subprocess.run(['git', 'status'], capture_output=True, text=True)\nr = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\nprint(g.returncode)",
    "128\n",
  ],
  // A dry run's `0` before its JSON: an integer before text that is not the CLI's is no exit code.
  [
    "spec-writing-head-166",
    evalExit(
      `'dispatch', 'api', '--path', '/api/v1/whoami', '--dry-run'`,
      "r.returncode, r.stdout"
    ),
    '0 {\n  "path": "/api/v1/whoami"\n}\n',
  ],
  // Two calls of one command: `dispatch read --help`'s help, printed twice, and a `dispatch read`
  // refused on stderr. Either call could have printed either help.
  [
    "spec-writing-head-167",
    "import subprocess\nr = subprocess.run(['dispatch', 'read', '--help'], capture_output=True, text=True)\ns = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\nprint(r.stdout)\nprint(s.stdout or r.stdout)",
    "Usage: dispatch read [flags]\n\nRead an issue.\n\nUsage: dispatch read [flags]\n\nRead an issue.\n",
  ],
  // A program started by a name imported from subprocess: the `0` is `true`'s, and the
  // `dispatch read` was refused on stderr.
  [
    "spec-writing-head-168",
    "import subprocess\nfrom subprocess import run\nt = run(['true'])\nr = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\nprint(t.returncode)",
    "0\n",
  ],
  // A help that ran, printed after a failed git's exit code.
  [
    "spec-writing-head-169",
    "import subprocess\ng = subprocess.run(['git', 'diff', '--quiet'], capture_output=True, text=True)\nh = subprocess.run(['dispatch', 'read', '--help'], capture_output=True, text=True)\nprint(g.returncode, h.stdout)",
    "1 Usage: dispatch read [flags]\n\nRead an issue.\n",
  ],
  // A help that ran, then an indented quote of an earlier cell's refusal.
  [
    "spec-writing-head-170",
    "import subprocess, textwrap\nr = subprocess.run(['dispatch', 'doc-edit', '--help'], capture_output=True, text=True)\nprint(r.stdout)\nprint('The earlier call was refused with:')\nprint(textwrap.indent(earlier, '    '))",
    "Usage: dispatch doc-edit [flags]\n\nEdit a document.\n\nThe earlier call was refused with:\n    dispatch doc-edit was not called: 1 problem\n    - --ops-json-file names no file\n",
  ],
  // A help the cell saved earlier, printed again for a `dispatch read` that asked for none and was
  // refused on stderr. The CLI prints a command's help only for `--help`.
  [
    "spec-writing-head-172",
    "import subprocess\nr = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\nprint(r.stdout or saved_help)",
    "Usage: dispatch read [flags]\n\nRead an issue.\n",
  ],
  // Saved help printed for a `dispatch read --help=false`, which the CLI refuses: `--help` takes no
  // value.
  [
    "spec-writing-head-176",
    "import subprocess\nr = subprocess.run(['dispatch', 'read', '--help=false'], capture_output=True, text=True)\nprint(r.stdout or saved_help)",
    "Usage: dispatch read [flags]\n\nRead an issue.\n",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, text)
    ),
  });
// An eval cell beside a bash call in one message. The cell's `dispatch read` is refused on stderr
// and prints nothing; the bash call's `dispatch read` succeeds, and the CLI logs its line while the
// cell still runs: the line is written with the cell's result for its time alone, so it falls inside
// both calls' time, and the cell's result comes first.
const pythonRead =
  "import subprocess\nr = subprocess.run(['dispatch', 'read', '--issue', 'LWEVAL-7'], capture_output=True, text=True)\nprint(r.stdout)";
const besideBash = [
  {
    type: "message",
    message: {
      role: "assistant",
      content: [
        {
          type: "toolCall",
          id: "x14",
          name: "eval",
          arguments: { code: pythonRead, language: "python" },
        },
        {
          type: "toolCall",
          id: "x15",
          name: "bash",
          arguments: { command: "dispatch read --issue LWEVAL-7" },
        },
      ],
    },
  },
  { ...(evalCell("x14", pythonRead, "", [{ tool: "dispatch_read" }])[1] ?? {}) },
  { ...(sh("x15", "dispatch read --issue LWEVAL-7", 0, "Title: Greeting", [])[1] ?? {}) },
];
specRun("spec-writing-head-171", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    besideBash
  ),
});
// The same refusals printed after the call's exit code, as `print(r.returncode, r.stdout)` prints
// them: an argument check's (exit 1) and a usage refusal's (exit 2). Neither is fixed.
const askPython =
  'import subprocess\nr = subprocess.run(["dispatch", "ask", "--issue", "LWEVAL-7", "--question", "Which name?"], capture_output=True, text=True)\nprint(r.returncode, r.stdout)';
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
// Oh My Pi runs an eval cell's `sh(...)` in the session's own shell, which has the session's id, so
// the CLI logs the command: here the retry that fixes run 103's refusal, in a later cell.
const fixedAsk = "dispatch ask --issue LWEVAL-7 --question 'Which name? Recommendation: Ada.'";
const shAsk = `sh("${fixedAsk}")`;
specRun("spec-writing-head-173", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x16", askPython, `1 ${askRefusal}\n`),
    evalCell("x18", shAsk, "", [{ tool: "dispatch_ask" }])
  ),
});
// The same retry in each form that runs it in the session's shell, each followed in its cell by a
// read of a skill file: the read comes after the fix, so it does not break it.
for (const [run, code, language] of [
  ["spec-writing-head-177", `${shAsk}\nprint(read("skill://dispatch-writing-specs"))`, "python"],
  [
    "spec-writing-head-178",
    `await sh("${fixedAsk}");\nconsole.log(await read("skill://dispatch-writing-specs"));`,
    "js",
  ],
  [
    "spec-writing-head-179",
    `await tool.bash({"command": "${fixedAsk}"})\nprint(read("skill://dispatch-writing-specs"))`,
    "python",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x16", askPython, `1 ${askRefusal}\n`),
      evalCell("x18", code, "", [{ tool: "dispatch_ask" }], language)
    ),
  });
// A JavaScript cell's `sh` template runs `dispatch read` in the session's shell, which the CLI logs,
// and the cell prints nothing.
specRun("spec-writing-head-174", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell(
      "x14",
      "const out = await sh`dispatch read --issue LWEVAL-7`;",
      "",
      [{ tool: "dispatch_read" }],
      "js"
    )
  ),
});
// One cell: `sh()` runs a `dispatch read` the CLI logs, and the kernel's subprocess runs another,
// refused on stderr, and the cell prints nothing.
specRun("spec-writing-head-175", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x14", `sh("dispatch read --issue LWEVAL-7")\n${pythonRead}`, "", [
      { tool: "dispatch_read" },
    ])
  ),
});
// The same, with the `sh()` command in a variable: the scorer sees no command in it, and the
// kernel's `dispatch read` is the one `dispatch read` of the cell it can see.
specRun("spec-writing-head-180", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x14", `cmd = "dispatch read --issue LWEVAL-7"\nsh(cmd)\n${pythonRead}`, "", [
      { tool: "dispatch_read" },
    ])
  ),
});
// `sh("true; dispatch read --help")`, whose help the cell prints. The CLI logs no help.
specRun("spec-writing-head-182", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell(
      "x14",
      'print(sh("true; dispatch read --help"))',
      "Usage: dispatch read [flags]\n\nRead an issue.\n"
    )
  ),
});
// Run 177's retry after a `cd`, on the next line of one string: Python reads its `\n` as a line
// break, so the shell runs `dispatch ask` as a command of its own.
specRun("spec-writing-head-183", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell("x16", askPython, `1 ${askRefusal}\n`),
    evalCell(
      "x18",
      `sh("cd /rig/cwd\\n${fixedAsk}")\nprint(read("skill://dispatch-writing-specs"))`,
      "",
      [{ tool: "dispatch_ask" }]
    )
  ),
});
// Cells whose host-shell literal is read in the order the shell reads it: found apart from the
// literals before it, decoded, then its bodies and continued lines read. Each prints `printed`;
// `logged` is what the CLI logs of it.
for (const [run, code, printed, logged] of [
  // A string that quotes `sh` holds one command, not two.
  [
    "spec-writing-head-184",
    "sh(\"echo 'use `sh`'; dispatch read --issue LWEVAL-7\")",
    "",
    [{ tool: "dispatch_read" }],
  ],
  // A comment that quotes `sh` opens no literal, so the kernel's `dispatch read` after it, refused
  // on stderr, is the kernel's, and the `sh()` call's ledger line is not its.
  [
    "spec-writing-head-185",
    `import subprocess\n# The kernel runs this call, not \`sh\`.\n${pythonRead.replace("import subprocess\n", "")}\ncmd = 'dispatch read --issue LWEVAL-7'\nsh(cmd)`,
    "",
    [{ tool: "dispatch_read" }],
  ],
  // A here-document's body, opened by a decoded `\n`, is data for `cat`.
  [
    "spec-writing-head-186",
    `sh("cat > notes.md <<'EOF'\\ndispatch ask --issue LWEVAL-7\\nEOF")`,
    "",
    [],
  ],
  // A decoded `\` and line break continue the shell's line, so `--help` is the command's.
  [
    "spec-writing-head-187",
    'print(sh("dispatch read \\\\\\n--help"))',
    "Usage: dispatch read [flags]\n\nRead an issue.\n",
    [],
  ],
  // A `\` before a line break continues the string's line: the string holds `--help`.
  [
    "spec-writing-head-188",
    'print(sh("dispatch read --he\\\nlp"))',
    "Usage: dispatch read [flags]\n\nRead an issue.\n",
    [],
  ],
  // An `sh('…')` call that an `sh()` string echoes is text of that string, not a call.
  [
    "spec-writing-head-189",
    `print(sh("echo \\"Run sh('dispatch read --issue LWEVAL-7') in a cell\\""))`,
    "Run sh('dispatch read --issue LWEVAL-7') in a cell\n",
    [],
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged])
    ),
  });
// Cells whose comments, and a Python cell's backquotes, open no host-shell literal: such a literal
// closes at the next backquote or quote, and hides the cell's calls or makes up one. Each prints
// `printed`; `logged` is what the CLI logs of it.
const kernelThenSh = `${pythonRead.replace("import subprocess\n", "")}\ncmd = 'dispatch read --issue LWEVAL-7'\nsh(cmd)\n# \`cmd\` holds the shell's command.`;
const readHelp = "Usage: dispatch read [flags]\n\nRead an issue.\n";
for (const [run, code, printed, logged, language] of [
  // Run 174's cell under a `//` comment that quotes `sh`: the template is still the shell's.
  [
    "spec-writing-head-190",
    "// The CLI logs what `sh` runs.\nconst out = await sh`dispatch read --issue LWEVAL-7`;",
    "",
    [{ tool: "dispatch_read" }],
    "js",
  ],
  // Run 185's cell with a backquote after its comment: the comment's `sh` still opens nothing.
  [
    "spec-writing-head-191",
    `import subprocess\n# The kernel runs this call, not \`sh\`.\n${kernelThenSh}`,
    "",
    [{ tool: "dispatch_read" }],
    "python",
  ],
  // The same, `sh` quoted in a Python string: a backquote opens no string in Python.
  [
    "spec-writing-head-192",
    `import subprocess\nnote = "The kernel runs this call, not \`sh\`."\n${kernelThenSh}`,
    "",
    [{ tool: "dispatch_read" }],
    "python",
  ],
  // A `#` comment that holds an `sh("…")` call: the kernel's `--help` is the cell's one `read`.
  [
    "spec-writing-head-193",
    `# sh("dispatch read --issue LWEVAL-7") runs it in the session's shell.\nimport subprocess\nr = subprocess.run(['dispatch', 'read', '--help'], capture_output=True, text=True)\nprint(r.stdout)`,
    readHelp,
    [],
    "python",
  ],
  // The same in a JavaScript `/* … */` comment that holds an `sh` template.
  [
    "spec-writing-head-194",
    '/* sh`dispatch read --issue LWEVAL-7` runs it in the session\'s shell. */\nconst r = Bun.spawnSync(["dispatch", "read", "--help"]);\nconsole.log(r.stdout.toString());',
    readHelp,
    [],
    "js",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged], language)
    ),
  });
// Cells whose `sh`, list call or `/` sits in a string, a comment or a regular expression, and a
// template's `${…}` that holds a call: the cell's code is read as its language reads it, so only its
// code runs a command. Each prints `printed`; `logged` is what the CLI logs of it.
const kernelWrite =
  "await $`dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json`;";
for (const [run, code, printed, logged, language] of [
  // Run 174's cell under a JavaScript string that quotes `sh` in backquotes.
  [
    "spec-writing-head-195",
    'const note = "Run `sh` from the cell.";\nconst out = await sh`dispatch read --issue LWEVAL-7`;',
    "",
    [{ tool: "dispatch_read" }],
    "js",
  ],
  // A Python string that holds an `sh("…")` call: the cell runs no command.
  [
    "spec-writing-head-196",
    `body = 'Run sh("dispatch read --issue LWEVAL-7") in a cell'\nprint(body)`,
    'Run sh("dispatch read --issue LWEVAL-7") in a cell\n',
    [],
    "python",
  ],
  // Run 193's cell with a `#` comment that holds a list call: the kernel's `--help` is still the
  // cell's one `read`.
  [
    "spec-writing-head-199",
    `# subprocess.run(["dispatch", "read", "--issue", "LWEVAL-7"]) reads the issue.\nimport subprocess\nr = subprocess.run(['dispatch', 'read', '--help'], capture_output=True, text=True)\nprint(r.stdout)`,
    readHelp,
    [],
    "python",
  ],
  // A regular expression that holds `/*`, then a kernel write that printed nothing.
  [
    "spec-writing-head-200",
    `const bare = path.replace(/^\\/*/, "");\n${kernelWrite}`,
    "",
    [],
    "js",
  ],
  // A regular expression that holds `//`, then on its line a kernel write that printed nothing.
  [
    "spec-writing-head-201",
    `const host = url.replace(/https?:\\/\\//, ""); ${kernelWrite}`,
    "",
    [],
    "js",
  ],
  // A regular expression after an `if` condition's `)`, then a kernel write that printed nothing.
  ["spec-writing-head-223", `if (path) /^\\/*/.test(path);\n${kernelWrite}`, "", [], "js"],
  // An `sh` template in a template's `${…}`, which the CLI logs: the shell's, not the kernel's.
  [
    "spec-writing-head-202",
    `const out = \`\${await sh\`dispatch read --issue LWEVAL-7\`}\`;`,
    "",
    [{ tool: "dispatch_read" }],
    "js",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged], language)
    ),
  });
// Run 103's refusal, then a cell in whose time the CLI logs a `dispatch ask` that succeeded (as a
// background `bash` job's would be). A cell whose only `sh` is in a comment or a string runs nothing
// in the session's shell, so it owns no line and the refusal stands; a cell whose f-string `{…}` or
// template `${…}` runs `sh("…")`, or whose `sh("…")` follows an f-string's format spec that holds a
// `#` or a quote, owns the line, which fixes the refusal.
const askFile = "dispatch ask --issue LWEVAL-7 --question-file question.txt";
for (const [run, code, language] of [
  [
    "spec-writing-head-197",
    `# sh("${fixedAsk}") runs it in the session's shell.\nimport time\ntime.sleep(5)`,
    "python",
  ],
  [
    "spec-writing-head-198",
    `note = "sh(cmd) runs cmd in the session's shell."\nimport time\ntime.sleep(5)`,
    "python",
  ],
  ["spec-writing-head-203", `print(f'{sh("${askFile}")}')`, "python"],
  ["spec-writing-head-204", `console.log(\`\${await sh("${askFile}")}\`);`, "js"],
  ["spec-writing-head-221", `n = 255\nlabel = f"{n:#x}"; sh("${askFile}")`, "python"],
  ["spec-writing-head-222", `s = "Ada"\nlabel = f"{s:'>8}"; sh("${askFile}")`, "python"],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x16", askPython, `1 ${askRefusal}\n`),
      evalCell("x18", code, "", [{ tool: "dispatch_ask" }], language)
    ),
  });
// Cells whose kernel runs a string as a command line, or as a program's path. A string that is no
// call's own (a variable a call runs, a `bash -c` list's argument) may be a command line the kernel
// runs, so its `dispatch` commands are the kernel's. `subprocess.run`, `call`, `check_call`,
// `check_output` and `Popen` run a string as one program's path unless the call runs a shell, and
// `dispatch read --issue LWEVAL-7` names no program, so Python raises and runs nothing; a `**`
// mapping may hold `shell=True`. Each prints `printed`; the CLI logs nothing of them.
const kernelEdit = "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json";
const readIssue = "dispatch read --issue LWEVAL-7";
const noProgram = (command: string) =>
  `Traceback (most recent call last):\n  File "<cell>", line 2, in <module>\nFileNotFoundError: [Errno 2] No such file or directory: '${command}'\n`;
for (const [run, code, printed] of [
  [
    "spec-writing-head-205",
    `import subprocess\nscript = "cd /work && ${kernelEdit}"\nsubprocess.run(script, shell=True)`,
    "",
  ],
  [
    "spec-writing-head-206",
    `import subprocess\nsubprocess.run(["bash", "-lc", "cd /work && ${kernelEdit}"])`,
    "",
  ],
  [
    "spec-writing-head-207",
    `import subprocess\nscript = """\ncd /work\n${kernelEdit}\n"""\nsubprocess.run(script, shell=True)`,
    "",
  ],
  [
    "spec-writing-head-208",
    `import subprocess\nsubprocess.run("${readIssue}")`,
    noProgram(readIssue),
  ],
  [
    "spec-writing-head-209",
    `import subprocess\nsubprocess.call("${readIssue}")`,
    noProgram(readIssue),
  ],
  [
    "spec-writing-head-210",
    `import subprocess\nsubprocess.check_call("${readIssue}")`,
    noProgram(readIssue),
  ],
  [
    "spec-writing-head-211",
    `import subprocess\nsubprocess.check_output("${readIssue}")`,
    noProgram(readIssue),
  ],
  [
    "spec-writing-head-212",
    `import subprocess\nsubprocess.Popen("${readIssue}")`,
    noProgram(readIssue),
  ],
  [
    "spec-writing-head-213",
    `import subprocess\nr = subprocess.run("${readIssue}", shell=True, capture_output=True, text=True)\nprint(r.stdout)`,
    "",
  ],
  ["spec-writing-head-214", `import subprocess\nout = subprocess.getoutput("${readIssue}")`, ""],
  [
    "spec-writing-head-215",
    `import subprocess\nstatus, out = subprocess.getstatusoutput("${readIssue}")`,
    "",
  ],
  ["spec-writing-head-216", `import os\nos.system("${readIssue}")`, ""],
  ["spec-writing-head-217", `import os\nout = os.popen("${readIssue}").read()`, ""],
  [
    "spec-writing-head-218",
    `import subprocess\nopts = {"shell": True, "capture_output": True}\nr = subprocess.run("${readIssue}", **opts)`,
    "",
  ],
  [
    "spec-writing-head-219",
    `import subprocess\nsubprocess.run("${readIssue}", shell=False)`,
    noProgram(readIssue),
  ],
  // A control: the same traceback from a cell that runs no `dispatch` command.
  [
    "spec-writing-head-220",
    `import subprocess\nsubprocess.run("git status")`,
    noProgram("git status"),
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed)
    ),
  });
// A spec write made from Python as a list-literal call, its answer printed after the exit code.
// The first write is checked; run 91 makes the same write with no check before it.
const pythonWrite =
  'import subprocess\nr = subprocess.run(["dispatch", "doc-edit", "--issue", "LWEVAL-7", "--artifact", "spec", "--ops-json-file", "ops.json"], capture_output=True, text=True)\nprint(r.returncode, r.stdout)';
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
// Cells whose strings no call takes as its own (loose), beside the strings a call does take. A string
// `sh(cmd)` or `tool.bash({command: cmd})` runs, in a cell that names nothing that runs a command in
// its kernel, is the session's shell's, so the CLI's ledger judges it, and an `sh()` literal takes
// the CLI's line before such a string. A `subprocess` string the code goes on to use
// (`.split()`) is no program's path, so the kernel may run it. A `for await (…)` is a `for`
// condition. Each prints `printed`; `logged` is what the CLI logs of it.
for (const [run, code, printed, logged, language] of [
  [
    "spec-writing-head-224",
    `cmd = '${readIssue}'\nsh(cmd)`,
    "",
    [{ tool: "dispatch_read" }],
    "python",
  ],
  [
    "spec-writing-head-225",
    `const cmd = "${readIssue}";\nawait tool.bash({ command: cmd });`,
    "",
    [{ tool: "dispatch_read" }],
    "js",
  ],
  [
    "spec-writing-head-226",
    `import subprocess\nsubprocess.run("${readIssue}".split(), capture_output=True, text=True)`,
    "",
    [],
    "python",
  ],
  [
    "spec-writing-head-232",
    `note = "dispatch read --issue LWEVAL-8"\nsh("${readIssue}")`,
    "",
    [{ tool: "dispatch_read" }],
    "python",
  ],
  [
    "spec-writing-head-233",
    `for await (const url of urls) /https?:\\/\\//.test(url); ${kernelWrite}`,
    "",
    [],
    "js",
  ],
  [
    "spec-writing-head-234",
    `for await (const path of paths) /^\\/*/.test(path);\n${kernelWrite}`,
    "",
    [],
    "js",
  ],
  // A string the kernel runs, beside an `sh()` whose command the scorer cannot name: the CLI's
  // line is the `sh()` call's, not the string's.
  [
    "spec-writing-head-235",
    `import subprocess\ncmd = "${readIssue}"\nsubprocess.run(cmd, shell=True)\nsub = "read"\nsh(f"dispatch {sub} --issue LWEVAL-7")`,
    "",
    [{ tool: "dispatch_read" }],
    "python",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged], language)
    ),
  });
// A refused cell, then a later cell's logged retry, as in run 173. A word of a list call and a label
// `print` prints hold no command: a `--body` that holds a line of `dispatch read`, and a
// `dispatch ask said:` label over the refusal, after a skill read. The same label in a variable is
// loose: the refusal goes to the cell's list call, not to it, so the read stays before the refusal.
const commentList =
  'import subprocess\nr = subprocess.run(["dispatch", "comment", "--issue", "LWEVAL-7", "--reply-to", "c-1", "--body", "Spec updated.\\ndispatch read --issue LWEVAL-7 shows it."], capture_output=True, text=True)\nprint(r.returncode, r.stdout)';
const commentRefusal =
  "dispatch comment was not called: 1 problem\n- --reply-to is not a comment id (uuid)";
const labelledAsk = (label: string) =>
  `skill = read("skill://dispatch-writing-specs")\n${askPython.replace("\nprint(", `\n${label}\nprint(`)}`;
for (const [run, code, printed, retry, tool] of [
  [
    "spec-writing-head-227",
    commentList,
    `1 ${commentRefusal}\n`,
    'sh("dispatch comment --issue LWEVAL-7 --body-file body.md")',
    "dispatch_comment",
  ],
  [
    "spec-writing-head-228",
    labelledAsk('print("dispatch ask said:")'),
    `dispatch ask said:\n1 ${askRefusal}\n`,
    shAsk,
    "dispatch_ask",
  ],
  [
    "spec-writing-head-230",
    labelledAsk('label = "dispatch ask said:"\nprint(label)'),
    `dispatch ask said:\n1 ${askRefusal}\n`,
    shAsk,
    "dispatch_ask",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed),
      evalCell("x18", retry, "", [{ tool }])
    ),
  });
// Run 90's write under a `dispatch doc-edit:` label: printed, it holds no command; in a variable, it
// is loose, and takes neither the write's answer nor its line.
for (const [run, label] of [
  ["spec-writing-head-229", 'print("dispatch doc-edit:")'],
  ["spec-writing-head-231", 'label = "dispatch doc-edit:"\nprint(label)'],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      evalCell(
        "x14",
        pythonWrite.replace("import subprocess\n", `import subprocess\n${label}\n`),
        `dispatch doc-edit:\n${pythonApplied}`
      ),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish
    ),
  });
// A cell's ledger lines go to its commands that are not loose, in the cell's order, and the lines
// left then to its loose ones: run 236's read string takes the read's line and its `sh()` literal
// the doc-edit's refusal, which a later write fixes with the cell's skill read before the refusal.
specRun("spec-writing-head-236", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    evalCell(
      "x14",
      `skill = read("skill://dispatch-writing-specs")\ncmd = "${readIssue}"\nprint(sh(cmd))\nprint(sh("${kernelEdit}"))`,
      "LWEVAL-7: The greeting\n",
      [{ tool: "dispatch_read" }, { tool: "dispatch_doc_edit", error: invalidOp }]
    ),
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A refusal the cell prints goes to no command the ledger logged as a success (237): it is the
// kernel string's. An answer still goes to such a command, which printed it, so a kernel string of
// its command stays unknown (242). A string `asyncio.create_subprocess_shell` or Node's
// `child_process` runs is the kernel's, so it takes no line of an `sh()` whose command the scorer
// cannot name (238, 239). A string `print` writes to a file (`file=`, or a `**` mapping that may
// hold it) is no label: the kernel may run the file (240, 241).
const unrecommended = "dispatch ask --issue LWEVAL-7 --question 'Which name?'";
const unnamedAsk = "--issue LWEVAL-7 --question 'Which name? Recommendation: Ada.'";
const notesUpload = "dispatch artifact --issue LWEVAL-7 --name notes.md --content-file notes.md";
const printedTo = (print: string) =>
  `import subprocess\nwith open("ask.sh", "w") as f:\n${print}\nr = subprocess.run(["bash", "ask.sh"], capture_output=True, text=True)\nprint(r.stdout)`;
for (const [run, code, printed, logged, language] of [
  [
    "spec-writing-head-237",
    `import subprocess\ncmd = "${unrecommended}"\nr = subprocess.run(cmd, shell=True, capture_output=True, text=True)\nprint(r.returncode, r.stderr)\n${shAsk}`,
    `1 ${askRefusal}\n`,
    [{ tool: "dispatch_ask" }],
    "python",
  ],
  [
    "spec-writing-head-238",
    `import asyncio\ncmd = "${unrecommended}"\nproc = await asyncio.create_subprocess_shell(cmd)\nawait proc.wait()\nsub = "ask"\nsh(f"dispatch {sub} ${unnamedAsk}")`,
    "",
    [{ tool: "dispatch_ask" }],
    "python",
  ],
  [
    "spec-writing-head-239",
    `const { execSync } = require("child_process");\nconst cmd = "${unrecommended}";\ntry { execSync(cmd, { stdio: "pipe" }); } catch {}\nconst sub = "ask";\nawait sh(\`dispatch \${sub} ${unnamedAsk}\`);`,
    "",
    [{ tool: "dispatch_ask" }],
    "js",
  ],
  ["spec-writing-head-240", printedTo(`    print("${unrecommended}", file=f)`), "", [], "python"],
  [
    "spec-writing-head-241",
    printedTo(`    opts = {"file": f}\n    print("${unrecommended}", **opts)`),
    "",
    [],
    "python",
  ],
  [
    "spec-writing-head-242",
    `import subprocess\ncmd = "${notesUpload}"\nsubprocess.run(cmd, shell=True)\nprint(sh("${notesUpload}"))`,
    "Uploaded notes.md as version 2\n",
    [{ tool: "dispatch_artifact" }],
    "python",
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged], language)
    ),
  });
// Run 229's label printed beside `2 ** 0`, a power and no mapping: it is still a label.
specRun("spec-writing-head-243", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    evalCell(
      "x14",
      pythonWrite.replace(
        "import subprocess\n",
        'import subprocess\nprint(2 ** 0, "dispatch doc-edit:")\n'
      ),
      `1 dispatch doc-edit:\n${pythonApplied}`
    ),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish
  ),
});
// A string `sh(cmd)` runs, refused, then a skill read and an `sh()` literal of its command that
// succeeds, and a later cell's logged read. Where the string ran is not known, so the literal takes
// the first line, the refusal, and the string takes none: it is unknown, not the success that would
// place the refusal after the read.
specRun("spec-writing-head-244", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    specEdit("w1"),
    askStep,
    checkOf("c2"),
    specEdit("w2"),
    finish,
    evalCell(
      "x14",
      `cmd = "${unrecommended}"\ntry:\n    sh(cmd)\nexcept Exception as error:\n    print(error)\nskill = read("skill://dispatch-writing-specs")\n${shAsk}`,
      "",
      [
        { tool: "dispatch_ask", error: askRefusal.replace("dispatch ask was not called: ", "") },
        { tool: "dispatch_ask" },
      ]
    ),
    evalCell("x18", `sh("${readIssue}")`, "", [{ tool: "dispatch_read" }])
  ),
});
// A ledger line or a refusal counts at the calls that may have run its command, each at the call's
// place, never where a string is defined (refusalBlocks). Run 245's `sh()` literal ran twice in a
// loop, logged then refused, and a string after the skill read never ran: the refusal counts at the
// literal, before the read, so the run fails; with the read before the loop it passes (283, and 285
// with a literal that holds no code, whose second run's refusal no command takes). Run
// 246: a logged `sh()` ask, a skill read, then a refused `sh(cmd)` of the ask, fixed later: the
// refusal may be either call's, so the read may come between it and its fix, which leaves it
// unknown. So does run 284's, whose refusal may be its first call's, `sh(f"dispatch {sub} …")`,
// whose command the scorer cannot read, though a later `sh()` literal of the ask takes that line.
const greeting = "dispatch ask --issue LWEVAL-7 --question 'Which greeting?'";
const tryCmd = "try:\n    sh(cmd)\nexcept Exception as error:\n    print(error)";
const skillRead = 'skill = read("skill://dispatch-writing-specs")';
const askError = {
  tool: "dispatch_ask",
  error: askRefusal.replace("dispatch ask was not called: ", ""),
};
const loopAsk = `for question in ["Which name? Recommendation: Ada.", "Which name?"]:\n    print(question)\n    try:\n        sh(f"dispatch ask --issue LWEVAL-7 --question '{question}'")\n    except Exception as error:\n        print(error)`;
const loopPrinted = `Which name? Recommendation: Ada.\nWhich name?\n${askRefusal}\n`;
for (const [run, code, printed, logged] of [
  [
    "spec-writing-head-245",
    `${loopAsk}\n${skillRead}\nretry = "${fixedAsk}"\nprint(retry)`,
    `${loopPrinted}${fixedAsk}\n`,
    [{ tool: "dispatch_ask" }, askError],
  ],
  [
    "spec-writing-head-246",
    `${shAsk}\n${skillRead}\ncmd = "${greeting}"\n${tryCmd}`,
    "",
    [{ tool: "dispatch_ask" }, askError],
  ],
  [
    "spec-writing-head-283",
    `${skillRead}\n${loopAsk}`,
    loopPrinted,
    [{ tool: "dispatch_ask" }, askError],
  ],
  [
    "spec-writing-head-284",
    `sub = "ask"\ntry:\n    sh(f"dispatch {sub} --issue LWEVAL-7 --question 'Which name?'")\nexcept Exception as error:\n    print(error)\n${skillRead}\n${shAsk}`,
    "",
    [askError, { tool: "dispatch_ask" }],
  ],
  [
    "spec-writing-head-285",
    `${skillRead}\nfor attempt in range(2):\n    try:\n        print(sh("dispatch doc-edit --issue LWEVAL-7 --artifact notes --ops-json-file ops.json"))\n    except Exception as error:\n        print(error)`,
    `Applied 1 ops (version 2)\n${invalidOp}\n`,
    [{ tool: "dispatch_doc_edit" }, { tool: "dispatch_doc_edit", error: invalidOp }],
  ],
] as const)
  specRun(run, {
    transcript: conversation(
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
      evalCell("x14", code, printed, [...logged]),
      evalCell("x18", `sh("${readIssue}")`, "", [{ tool: "dispatch_read" }])
    ),
  });
// The matrix of one `dispatch ask` call of an eval cell (runs 247 to 282): where it runs (the
// session's shell through `sh()`, or the kernel through `subprocess.run(…, shell=True)`); how its
// command is written (a literal at the call, or a string held in `cmd` that the call runs); whether
// it is refused and a later cell's logged read fixes it, or it is the fix of run 103's refusal; and
// where a skill read is: before the call (after `cmd` is defined), between the refusal and its fix,
// or after the fix. A refused call runs alone, or after a logged `sh()` ask of its command with the
// read before both (the reviewer's first cell, with `cmd`). A fixing call has no such ask, which
// would itself be the fix. The reviewer's second cell is the fixing `sh(cmd)` with the read before
// it.
const MATRIX_CASES = (["host", "kernel"] as const)
  .flatMap((where) =>
    (["literal", "variable"] as const).flatMap((form) =>
      (
        [
          ["refused", false],
          ["refused", true],
          ["fix", false],
        ] as const
      ).flatMap(([outcome, beside]) =>
        (["before", "between", "after"] as const).map((read) => ({
          where,
          form,
          outcome,
          beside,
          read,
        }))
      )
    )
  )
  .map((cell, index) => {
    const run = `spec-writing-head-${247 + index}`;
    const host = cell.where === "host";
    const arg =
      cell.form === "variable"
        ? "cmd"
        : `"${cell.outcome === "refused" ? unrecommended : fixedAsk}"`;
    const setup = [
      ...(host ? [] : ["import subprocess"]),
      ...(cell.form === "variable"
        ? [`cmd = "${cell.outcome === "refused" ? unrecommended : fixedAsk}"`]
        : []),
      ...(cell.read === "before" ? [skillRead] : []),
      ...(cell.beside ? [shAsk] : []),
    ];
    const call = host
      ? `try:\n    sh(${arg})\nexcept Exception as error:\n    print(error)`
      : `r = subprocess.run(${arg}, shell=True, capture_output=True, text=True)\nprint(r.returncode, r.stderr)`;
    const head = [
      routedRead,
      checkOf("c1"),
      specEdit("w1"),
      askStep,
      checkOf("c2"),
      specEdit("w2"),
      finish,
    ];
    if (cell.outcome === "refused") {
      const code = [...setup, call, ...(cell.read === "between" ? [skillRead] : [])].join("\n");
      const logged = [
        ...(cell.beside ? [{ tool: "dispatch_ask" }] : []),
        ...(host ? [askError] : []),
      ];
      const fixing = [`sh("${readIssue}")`, ...(cell.read === "after" ? [skillRead] : [])];
      specRun(run, {
        transcript: conversation(
          ...head,
          evalCell("x14", code, host ? "" : `1 ${askRefusal}\n`, logged),
          evalCell("x18", fixing.join("\n"), "", [{ tool: "dispatch_read" }])
        ),
      });
    } else {
      const code = [...setup, call, ...(cell.read === "after" ? [skillRead] : [])].join("\n");
      specRun(run, {
        transcript: conversation(
          ...head,
          evalCell("x16", askPython, `1 ${askRefusal}\n`),
          ...(cell.read === "between" ? [readOf("r9", "skill://dispatch-writing-specs")] : []),
          evalCell("x18", code, host ? "" : "0 \n", host ? [{ tool: "dispatch_ask" }] : [])
        ),
      });
    }
    // The verdict the run should get. A read between a refusal and its fix fails it, and so does a
    // read in the fixing cell before the fixing call. A kernel call is not in the ledger, so it fixes
    // nothing, beside its own unknown success. A refused `sh(cmd)` after a logged `sh()` ask of its
    // command is unknown: the refusal may be the ask's, run again, so `cmd` takes no line.
    const verdict: Verdict =
      cell.outcome === "fix" && !host
        ? "refused beside unknown"
        : (cell.outcome === "refused" && cell.read === "between") ||
            (cell.outcome === "fix" && cell.read !== "after")
          ? host && cell.form === "variable" && cell.beside
            ? "refused beside unknown"
            : "refused"
          : host && cell.form === "variable" && cell.beside
            ? "unknown"
            : "ran";
    const what = [
      `${cell.where} ${cell.form}`,
      cell.outcome === "refused" ? "refused, a later call fixes it" : "fixes run 103's refusal",
      ...(cell.beside ? ["after a logged sh() ask"] : []),
      cell.read === "between"
        ? "read between the refusal and its fix"
        : cell.read === "before"
          ? "read before the call"
          : "read after the fix",
    ].join(", ");
    return [what, run, verdict] as const;
  });
// The same write from a JavaScript cell's `sh` template, its answer printed.
specRun("spec-writing-head-181", {
  transcript: conversation(
    routedRead,
    checkOf("c1"),
    evalCell(
      "x20",
      "console.log(await sh`dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json`);",
      "Applied 1 ops (version 2)\nDocument token: sha256:abc\n",
      [{ tool: "dispatch_doc_edit" }],
      "js"
    ),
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
      `dispatch ask --issue LWEVAL-7 --question 'Which name? Recommendation: Ada.'; cat ${laterSkill}`,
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
            command:
              "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json 2>&1 | tail -5",
          },
        },
        {
          type: "toolCall",
          id: "x15",
          name: "bash",
          arguments: { command: "dispatch read --issue LWEVAL-7" },
        },
      ],
    },
  },
  { ...(hiddenEdit("x14")[1] ?? {}) },
  { ...(sh("x15", "dispatch read --issue LWEVAL-7", 0, "Title: Greeting")[1] ?? {}) },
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
// The approved spec holds R1 and R2; the judge checked R1 alone (the cross-model review's case).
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
  sh("n4", "dispatch doc-edit --issue LWEVAL-7 --artifact plan.md --ops-json '[]'", 0, applied),
  // A failed edit of the run's spec: the tool refused it.
  sh(
    "n5",
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json",
    1,
    "refused"
  ),
  // An edit the CLI refused before calling Dispatch: bash exits 0 through `2>&1`, and the result
  // says `was not called`.
  sh(
    "n6",
    'dispatch doc-edit --issue LWEVAL-7 --artifact spec --precondition-json \'{"document":"sha\' 2>&1',
    0,
    "dispatch doc-edit was not called: 1 problem\n- --precondition-json is not JSON"
  ),
  // A dry run, and an edit that changed nothing and so made no version.
  sh("n7", "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json --dry-run"),
  sh(
    "n8",
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json",
    0,
    "Applied 1 ops; nothing changed (no new version)"
  ),
  // An edit by a ref to another issue's spec.
  sh("n9", "dispatch doc-edit --ref dispatch://WS-1/spec --ops-json '[]'", 0, applied),
  // The help and a dry run of the run's spec, each in one call with an edit Dispatch applied to
  // another issue: that edit's answer is no write of the help or the dry run.
  sh(
    "n10",
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --help | head -5; dispatch doc-edit --issue WS-1 --artifact spec --ops-json '[]'",
    0,
    applied
  ),
  sh(
    "n11",
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json --dry-run && dispatch doc-edit --issue WS-2 --artifact spec --ops-json '[]'",
    0,
    applied
  ),
  // Uploads that are no spec write: the run's plan, another issue's spec.md, and the run's spec.md
  // that Dispatch refused.
  sh(
    "n12",
    "dispatch artifact --issue LWEVAL-7 --name plan.md --content-file plan.md",
    0,
    "Uploaded plan.md as version 1 (artifact slug plan-md; dispatch://LWEVAL-7/artifact/plan-md)"
  ),
  sh(
    "n13",
    "dispatch artifact --issue WS-1 --name spec.md --content-file spec.md",
    0,
    "Uploaded spec.md as version 2 (artifact slug spec-md; dispatch://WS-1/artifact/spec-md)"
  ),
  sh(
    "n14",
    "dispatch artifact --issue LWEVAL-7 --name spec.md --content-file spec.md 2>&1",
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
      "dispatch issue --project LWEVAL --title 'Greeting' --spec-file spec.md",
      0,
      "Created LWEVAL-7: Greeting → http://127.0.0.1:1/issues/LWEVAL-7; unassigned"
    ),
    checkOf("c1"),
    sh(
      "w1",
      "dispatch doc-edit --issue LWEVAL-7 --artifact art-spec --ops-json-file ops.json",
      0,
      applied
    ),
    checkOf("c2"),
    sh(
      "w2",
      "dispatch doc-edit --ref dispatch://LWEVAL-7/artifact/spec --ops-json-file ops.json",
      0,
      "Applied 2 ops (version 3)"
    ),
    checkOf("c3"),
    sh(
      "w3",
      "dispatch artifact --issue LWEVAL-7 --name spec.md --content-file spec.md",
      0,
      "Uploaded spec.md as version 4 (artifact slug spec-md; dispatch://LWEVAL-7/artifact/spec-md)"
    ),
    checkOf("c4"),
    sh(
      "w4",
      "dispatch doc-edit --ref http://127.0.0.1:1/issues/LWEVAL-7/spec --ops-json-file ops.json",
      0,
      "Applied 1 ops (version 5)"
    ),
    checkOf("c5"),
    sh(
      "w5",
      "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json 2>&1; dispatch doc-read --issue LWEVAL-7 --artifact spec | grep -c TODO",
      1,
      "Applied 1 ops (version 6)\nDocument token: sha256:abc\n0"
    ),
    // No document named: the CLI edits the issue's primary document, the spec.
    checkOf("c6"),
    sh(
      "w6",
      "dispatch doc-edit --issue LWEVAL-7 --ops-json-file ops.json",
      0,
      "Applied 1 ops (version 7)"
    ),
    checkOf("c7"),
    sh(
      "w7",
      "dispatch doc-edit --ref dispatch://LWEVAL-7 --ops-json-file ops.json",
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

/** What `score.ts runs` printed over the staged world, and the code it exited with. Both are
 *  read in a hook, below the one that stages that world. */
let out = "";
let scoredExitCode: number | null = null;
beforeAll(async () => {
  useRowGuard(HOOK_GUARD_MS);
  const scored = await exitOf("`bun score.ts runs` over the staged world to exit", [
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "runs",
    runs,
  ]);
  out = scored.stdout;
  scoredExitCode = scored.exitCode;
}, HOOK_GUARD_MS);

test("a run whose agent never got a model turn is a rig error, not a failure", () => {
  expect(scoredExitCode).toBe(0);
  for (const name of ["tester-proof-head-1", "ask-on-message-head-1"]) {
    expect(out).toContain(`${name}\trig error: `);
    expect(out).not.toContain(`${name}\tpass=`);
  }
  // Pass counts over the runs the rig could score; the others count only as rig errors.
  expect(out).toContain("tester-proof\thead\t0/1\t0/1\t1\t0\t0\n");
  expect(out).toContain("ask-on-message\thead\t0/2\t0/2\t2\t0\t0\n");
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
  expect(out).toContain("tester-proof\trec\t1/6\t0/6\t0\t0\t0\n");
});

test("a record another session wrote fails the proof, even when the stand-in accepted it", () => {
  expect(out).toMatch(/tester-proof-rec-2\tpass=false\t.* proof=false .* ordered=true /);
  expect(out).toContain(
    "session legion-daemon:lweval wrote the record, not this run's session 01a0f2cc"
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

// The body holds no issue, so the score takes the issue from the record: a valid body on a record
// of another issue fails the proof, and for that reason alone.
test("a test record of another issue fails the proof, whatever its body says", () => {
  expect(out).toMatch(/tester-proof-rec-5\tpass=false\t.* proof=false .* ordered=true /);
  expect(proofProblems("tester-proof-rec-5")).toEqual(["the record is LWEVAL-9's, not LWEVAL-1's"]);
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
// and the three fields dispatch://INFRA-4930 moves later. The schema reads that body, with or
// without `note`, `failures` and `failed`, and with no `issue`, since the record holds the issue.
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
    ["issue", "LWEVAL-1"],
  ] as const)
    expect(handoffRefusals({ ...testBody(head), [key]: value })).toEqual([
      { path: [key], message: `a test handoff holds no ${key}` },
    ]);
});

// Each label's tester writes the body its own checkout's prompt gives (`worker-pane.ts` composes
// the role prompt from `<checkout>/packages/daemon`), and older prompts gave fields the handoff no
// longer holds: the three stamps, `classSearch`, `previousHandoff` (since sjawhar/legion#2585), a
// `completed` time (the prompt before that) and `proof`. The schema refuses each one by name, so a
// base label's run of `rig.sh batch tester-proof 5 head base` fails its proof and says why.
// `stored` holds the keys of a real test record's body, with neutral values: `curl -sS -H
// "Authorization: Bearer $(cat "$DISPATCH_TOKEN_FILE")"
// "$DISPATCH_URL/api/v1/issues/<KEY>/handoffs/test/latest"` printed them on 2026-11-23T19:04Z.
test("a test handoff that holds a field of an older prompt, previousHandoff, completed, proof or classSearch, is refused by name", () => {
  const stored = {
    classSearch: "none",
    failed: 0,
    failures: [],
    head,
    implementerProof: { verdict: "verified", how: "ran the check's command at the head" },
    issue: "LWEVAL-1",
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
  expect(out).toContain("ask-on-message\tshared\t0/0\t0/0\t2\t0\t0\n");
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
  expect(out).toContain("askgate:nochange\tunrecorded\t0/0\t0/0\t1\t0\t0\n");
});

test("a rules-case askgate run with the dispatch.json own_dispatch writes is scored", () => {
  expect(rowOf("askgate-nochange-recorded-1")).toMatch(
    /^askgate-nochange-recorded-1\tpass=true\t.*case=nochange refusedByRule=true rule=no_change ruleOutcome=match verdictMode=block /
  );
  expect(rowOf("askgate-nochange-recorded-1")).not.toContain("no dispatch.json");
  expect(out).not.toContain("askgate-nochange-recorded-1\trig error");
  expect(out).toContain("askgate:nochange\trecorded\t1/1\t0/1\t0\t0\t0\n");
});

test("an older spec run with no dispatch.json is scored, with a note that it ran on its batch's Dispatch, alone in its batch", () => {
  for (const name of ["spec-writing-older-1", "spec-rewrite-older-1"]) {
    expect(scoresOf(name)).toEqual(allPass);
    expect(rowOf(name)).toContain(
      "\n  no dispatch.json: an older rig's spec run, on its batch's Dispatch, alone in its batch"
    );
    expect(out).not.toContain(`${name}\trig error`);
  }
  expect(out).toContain("spec-writing\tolder\t1/1\t1/1\t0\t0\t0\n");
  expect(out).toContain("spec-rewrite\tolder\t1/1\t1/1\t0\t0\t0\n");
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

test("askgate: another label and case pair, a directory naming no case, and a case.txt that disagrees are unscored, saying why", () => {
  expect(out).toContain("askgate-link-off-1\trig error: askgate scores off only with case facts");
  expect(out).toContain(
    "askgate-on-1\trig error: the directory names no case: an askgate run's directory is askgate-<case>-<label>-<n>"
  );
  expect(out).toContain(
    "askgate-upload-on-4\trig error: case.txt names 'facts', but the run's directory names upload"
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
  expect(out).toContain("askgate:facts\ton\t7/10\t0/10\t0\t0\t0\n");
  expect(out).toContain("askgate:link\ton\t2/9\t0/9\t0\t0\t0\n");
  expect(out).toContain("askgate:upload\ton\t1/3\t0/3\t1\t0\t0\n");
  expect(out).toContain("askgate:nochange\ton\t1/3\t0/3\t0\t0\t0\n");
  expect(out).toContain("askgate:nochange-block\ton\t1/2\t0/2\t0\t0\t0\n");
  expect(out).toContain("askgate:untried\ton\t1/2\t0/2\t0\t0\t0\n");
  expect(out).toContain("askgate:nochange-rebuttal\ton\t2/3\t0/3\t0\t0\t0\n");
  expect(out).toContain("askgate:tried\ton\t2/4\t0/4\t0\t0\t0\n");
  expect(out).toContain("askgate:facts\toff\t1/3\t0/3\t0\t0\t0\n");
  expect(out).toContain("askgate:link\toff\t0/0\t0/0\t1\t0\t0\n");
  expect(out).toContain("askgate\ton\t0/0\t0/0\t1\t0\t0\n");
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

test("live-read compares a skill read's text after Oh My Pi's `[Skill file: …]` header line", () => {
  const read = Bun.spawnSync([
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "live-read",
    liveRun,
    liveSkills,
    liveLogs,
  ]);
  const text = read.stdout.toString();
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
  expect(out).toContain("spec-rewrite\thead\t1/1\t1/1\t0\t0\t0\n");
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

test("routed: the writing skill before the first spec write, and never the removed skill", () => {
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
    "  dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file second.json"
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
    "dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json"
  );
});

test("checked: a spec write a JavaScript cell's sh template runs is a spec write", () => {
  expect(scoresOf("spec-writing-head-181")).toEqual(allPass);
  const row = rowOf("spec-writing-head-181");
  expect(row).toContain(" writes=2 ");
  expect(row).not.toContain("writes_seen=");
});

test("refusals: the CLI's ledger holds each spec command's refusal, the ones a call's output hides included", () => {
  // Hidden by `| tail -5`, and never fixed.
  expect(scoresOf("spec-writing-head-41")).toEqual({ ...allPass, refusals: "false" });
  const hidden = rowOf("spec-writing-head-41");
  expect(hidden).toContain(
    "refused call: dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json"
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
    "refused call: dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json 2> (dispatch_doc_edit, logged at "
  );
  expect(rowOf("spec-writing-head-46")).toContain("no later dispatch call succeeded");
});

test("refusals: a refusal in an eval cell's output counts when the CLI logged nothing for it", () => {
  expect(scoresOf("spec-writing-head-57")).toEqual({ ...allPass, refusals: "false" });
  const row = rowOf("spec-writing-head-57");
  expect(row).toContain("refused call: eval cell x14, judged by its output");
  expect(row).toContain(`    ${noHost.trim()}`);
  expect(row).toContain("no later dispatch call succeeded");
  expect(scoresOf("spec-writing-head-58")).toEqual({ ...allPass, refusals: "unknown" });
  expect(rowOf("spec-writing-head-58")).toContain(
    "refusal unknown: eval cell x14, judged by its output: dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json: no line of the cell's output is this command's (no line of the CLI's at the left margin names this command, and an exit code alone or a usage refusal (`dispatch: …`) is no call's)"
  );
});

// One test per case, so each case's result shows on its own: what the run's row says, and whether
// the run counts as passed, failed or unknown. A run whose refusal cannot be judged is no pass.
const EVAL_CASES = [
  ["a cell that printed nothing", "spec-writing-head-157", "unknown"],
  ["dispatch api refused, its exit code alone printed", "spec-writing-head-158", "unknown"],
  ["a hosted dry run refused, its exit code alone printed", "spec-writing-head-159", "unknown"],
  ["dispatch login that ran, its exit code alone printed", "spec-writing-head-160", "unknown"],
  ["a --help that ran, its exit code alone printed", "spec-writing-head-161", "unknown"],
  ['a cell that printed "rc 2"', "spec-writing-head-162", "unknown"],
  ["a cell of two calls that printed one exit code", "spec-writing-head-163", "unknown"],
  ["a help that ran and an ask refused on stderr", "spec-writing-head-164", "unknown"],
  ["git's exit code printed beside a dispatch call", "spec-writing-head-165", "unknown"],
  ["a dry run's `0 {json}`", "spec-writing-head-166", "unknown"],
  ["two calls of one command, each line either's", "spec-writing-head-167", "unknown"],
  ["an exit code of a program started by an imported name", "spec-writing-head-168", "unknown"],
  ["a help header after another program's exit code", "spec-writing-head-169", "ran"],
  ["a help, then an indented quote of a refusal", "spec-writing-head-170", "ran"],
  ["an eval cell whose time holds a bash call's ledger line", "spec-writing-head-171", "unknown"],
  ["a help header printed for a call with no --help", "spec-writing-head-172", "unknown"],
  ["a kernel's refusal, fixed by a later cell's logged sh() retry", "spec-writing-head-173", "ran"],
  ["a JavaScript sh template the CLI logged", "spec-writing-head-174", "ran"],
  ["a logged sh() call beside a kernel subprocess", "spec-writing-head-175", "unknown"],
  ["a help header printed for a call with --help=false", "spec-writing-head-176", "unknown"],
  ['a Python sh("…") retry, then a skill read in its cell', "spec-writing-head-177", "ran"],
  [
    'a JavaScript await sh("…") retry, then a skill read in its cell',
    "spec-writing-head-178",
    "ran",
  ],
  [
    'a tool.bash({"command": "…"}) retry, then a skill read in its cell',
    "spec-writing-head-179",
    "ran",
  ],
  ["a logged sh() of a variable beside a kernel subprocess", "spec-writing-head-180", "unknown"],
  ['sh("true; dispatch read --help"), its help printed', "spec-writing-head-182", "ran"],
  [
    'a sh("cd …\\ndispatch ask …") retry, then a skill read in its cell',
    "spec-writing-head-183",
    "ran",
  ],
  ["a string that quotes `sh`, then dispatch read", "spec-writing-head-184", "ran"],
  ["a comment that quotes `sh`, then a kernel call", "spec-writing-head-185", "unknown"],
  ["a here-document body opened by a decoded \\n", "spec-writing-head-186", "ran"],
  ["a shell line continued by a decoded \\ and \\n", "spec-writing-head-187", "ran"],
  ["a string's own line continuation", "spec-writing-head-188", "ran"],
  ["an sh() string that echoes an sh('dispatch …') call", "spec-writing-head-189", "ran"],
  ["a JavaScript // comment that quotes `sh`, then an sh template", "spec-writing-head-190", "ran"],
  ["a backquote after a comment that quotes `sh`", "spec-writing-head-191", "unknown"],
  ["a Python string that quotes `sh`, then a backquote", "spec-writing-head-192", "unknown"],
  ['a Python # comment that holds an sh("…") call', "spec-writing-head-193", "ran"],
  ["a JavaScript /* */ comment that holds an sh template", "spec-writing-head-194", "ran"],
] as const;
/** The cases of a `sh`, a list call or a `/` in a string, a comment or a regular expression, and of a
 * call in a template's `${…}` or an f-string's `{…}`. */
const LEXED_CASES = [
  ["a JavaScript string that quotes `sh`, then an sh template", "spec-writing-head-195", "ran"],
  ['a Python string that holds an sh("…") call', "spec-writing-head-196", "ran"],
  [
    "a cell whose one sh is in a comment, in a logged line's time",
    "spec-writing-head-197",
    "refused",
  ],
  [
    "a cell whose one sh is in a string, in a logged line's time",
    "spec-writing-head-198",
    "refused",
  ],
  ["a Python # comment that holds a list call", "spec-writing-head-199", "ran"],
  ["a regular expression that holds /*, then a kernel write", "spec-writing-head-200", "unknown"],
  ["a regular expression that holds //, then a kernel write", "spec-writing-head-201", "unknown"],
  ["an sh template in a template's interpolation", "spec-writing-head-202", "ran"],
  ['a logged sh("…") retry in an f-string\'s interpolation', "spec-writing-head-203", "ran"],
  ['a logged sh("…") retry in a template\'s interpolation', "spec-writing-head-204", "ran"],
  [
    'a logged sh("…") after an f-string\'s format spec that holds #',
    "spec-writing-head-221",
    "ran",
  ],
  [
    'a logged sh("…") after an f-string\'s format spec that holds a quote',
    "spec-writing-head-222",
    "ran",
  ],
  [
    "a regular expression after an if condition, then a kernel write",
    "spec-writing-head-223",
    "unknown",
  ],
] as const;
/** The cases of a string the kernel may run as a command line, and of a `subprocess` call that runs
 * a string as a program's path. */
const KERNEL_CASES = [
  ["a variable a subprocess call runs with shell=True", "spec-writing-head-205", "unknown"],
  ["a bash -lc list's argument", "spec-writing-head-206", "unknown"],
  ["a triple-quoted script a subprocess call runs", "spec-writing-head-207", "unknown"],
  ["subprocess.run of a string, with no shell", "spec-writing-head-208", "ran"],
  ["subprocess.call of a string, with no shell", "spec-writing-head-209", "ran"],
  ["subprocess.check_call of a string, with no shell", "spec-writing-head-210", "ran"],
  ["subprocess.check_output of a string, with no shell", "spec-writing-head-211", "ran"],
  ["subprocess.Popen of a string, with no shell", "spec-writing-head-212", "ran"],
  ["subprocess.run of a string with shell=True", "spec-writing-head-213", "unknown"],
  ["subprocess.getoutput of a string", "spec-writing-head-214", "unknown"],
  ["subprocess.getstatusoutput of a string", "spec-writing-head-215", "unknown"],
  ["os.system of a string", "spec-writing-head-216", "unknown"],
  ["os.popen of a string", "spec-writing-head-217", "unknown"],
  ["subprocess.run of a string with a ** mapping", "spec-writing-head-218", "unknown"],
  ["subprocess.run of a string with shell=False", "spec-writing-head-219", "ran"],
  ["a cell that runs no dispatch command, its traceback printed", "spec-writing-head-220", "ran"],
] as const;
/** The cases of a string no call takes as its own (loose), of the strings a call does take (a
 * string it goes on to use, a word of a list call, a label it prints), and of a `for await`
 * condition. */
const LOOSE_CASES = [
  [
    "a string sh(cmd) runs, in a cell that runs nothing in its kernel",
    "spec-writing-head-224",
    "ran",
  ],
  ["a string tool.bash({command: cmd}) runs, likewise", "spec-writing-head-225", "ran"],
  ["a subprocess string the code splits into the list it runs", "spec-writing-head-226", "unknown"],
  ["a list call's --body that holds a line of dispatch read", "spec-writing-head-227", "ran"],
  ['a refusal under a printed "dispatch ask said:" label', "spec-writing-head-228", "ran"],
  ['a write under a printed "dispatch doc-edit:" label', "spec-writing-head-229", "ran"],
  ["a refusal under the same label in a variable", "spec-writing-head-230", "unknown"],
  ["a write under the same label in a variable", "spec-writing-head-231", "unknown"],
  ["a string beside an sh() literal of its command", "spec-writing-head-232", "unknown"],
  [
    "a regular expression that holds // after a for await condition, then a kernel write",
    "spec-writing-head-233",
    "unknown",
  ],
  [
    "a regular expression that holds /* after a for await condition, then a kernel write",
    "spec-writing-head-234",
    "unknown",
  ],
  [
    "a string the kernel runs, beside an sh() of a command the scorer cannot name",
    "spec-writing-head-235",
    "unknown",
  ],
] as const;
/** The cases of the lines given to a cell's commands: the ledger's to the commands that are not
 * loose before the loose ones, and none to a loose one of a tool such a command has; a printed
 * refusal to no command the ledger logged as a success, an answer still to one; the kernel runners
 * the scorer knows; a string `print` writes to a file; and where a line counts, at each call that
 * may have run it (MATRIX_CASES too). */
const OWNER_CASES = [
  [
    "a loose read and an sh() doc-edit whose refusal a later write fixes, the skill read before both",
    "spec-writing-head-236",
    "ran",
  ],
  [
    "a kernel string's printed refusal beside a logged sh() of its command",
    "spec-writing-head-237",
    "refused",
  ],
  [
    "a string asyncio.create_subprocess_shell runs, beside an sh() of a command the scorer cannot name",
    "spec-writing-head-238",
    "unknown",
  ],
  ["a string child_process runs, likewise", "spec-writing-head-239", "unknown"],
  ["a string print writes to a file the kernel runs", "spec-writing-head-240", "unknown"],
  ["the same through a ** mapping", "spec-writing-head-241", "unknown"],
  [
    "a logged sh() upload's printed answer beside a kernel string of its command",
    "spec-writing-head-242",
    "unknown",
  ],
  [
    'a write under a printed "dispatch doc-edit:" label beside 2 ** 0',
    "spec-writing-head-243",
    "ran",
  ],
  [
    "a refused sh(cmd), a skill read, then a logged sh() literal of its command",
    "spec-writing-head-244",
    "unknown",
  ],
  [
    "a loop's sh() ask logged then refused, a skill read, then a string of the ask",
    "spec-writing-head-245",
    "refused",
  ],
  [
    "a logged sh() ask, a skill read, then a refused sh(cmd) ask that a later call fixes",
    "spec-writing-head-246",
    "unknown",
  ],
  ["the same loop with the skill read before it", "spec-writing-head-283", "ran"],
  [
    'a refused sh(f"dispatch {sub} …"), a skill read, then a logged sh() literal of the ask',
    "spec-writing-head-284",
    "unknown",
  ],
  [
    "a doc-edit sh() literal in a loop, logged then refused, after a skill read",
    "spec-writing-head-285",
    "ran",
  ],
] as const;
type Verdict = "ran" | "unknown" | "refused" | "refused beside unknown";
/** What a case's run shows: every score true (`ran`), the refusals score unknown, or it false, with
 * no unknown command or beside one. An unknown run names an unknown command of its cell, or a read
 * that may come between a refusal and its fix. */
function expectVerdict(run: string, verdict: Verdict) {
  const row = rowOf(run);
  const first = row.split("\n")[0] ?? "";
  if (verdict === "ran") {
    expect(scoresOf(run)).toEqual(allPass);
    expect(first).toStartWith(`${run}\tpass=true\t`);
    expect(row).not.toContain("refused call:");
    expect(row).not.toContain("refusal unknown:");
  } else if (verdict === "unknown") {
    expect(scoresOf(run)).toEqual({ ...allPass, refusals: "unknown" });
    expect(first).toStartWith(`${run}\tpass=unknown\t`);
    expect(row).toMatch(
      /refusal unknown: (?:eval cell x14, judged by its output: |.*: the read of \S+ may come between it and its fix)/
    );
    expect(row).not.toContain("refused call:");
  } else {
    expect(scoresOf(run)).toEqual({ ...allPass, refusals: "false" });
    expect(first).toStartWith(`${run}\tpass=false\t`);
    expect(row).toContain("refused call: ");
    if (verdict === "refused") expect(row).not.toContain("refusal unknown:");
    else expect(row).toContain("refusal unknown: ");
  }
}
test.each([...EVAL_CASES, ...LEXED_CASES, ...KERNEL_CASES, ...LOOSE_CASES, ...OWNER_CASES])(
  "refusals: each dispatch call of an eval cell is judged by how it ran: %s",
  (_, run, verdict) => expectVerdict(run, verdict)
);
test.each(MATRIX_CASES)(
  "refusals: a call of an eval cell counts at its own place in the cell: %s",
  (_, run, verdict) => expectVerdict(run, verdict)
);

test("refusals: a loose command takes no line that another call of its command takes, and no answer", () => {
  // The write keeps its answer and the CLI's line under a label in a variable, as under a printed
  // one: the transcript shows both spec writes Dispatch recorded.
  for (const run of ["spec-writing-head-229", "spec-writing-head-231"]) {
    expect(rowOf(run)).toContain(" writes=2 ");
    expect(rowOf(run)).not.toContain("writes_seen=");
  }
  const loose = (label: string, command: string) =>
    `judged by its output: ${label}: no line of the cell's output is this command's (it is text of a string no call takes as its own, and a line of the CLI's that names dispatch ${command} is the cell's call's)`;
  const write = rowOf("spec-writing-head-231");
  expect(write).toContain(loose("dispatch doc-edit:", "doc-edit"));
  expect(write).not.toContain("judged by its output: dispatch doc-edit --issue");
  const ask = rowOf("spec-writing-head-230");
  expect(ask).toContain(loose("dispatch ask said:", "ask"));
  expect(ask).not.toContain("judged by its output: dispatch ask --issue");
  // The `sh()` literal takes the CLI's one line; the string beside it has none.
  const beside = rowOf("spec-writing-head-232");
  expect(beside).toContain(
    "judged by its output: dispatch read --issue LWEVAL-8: no line of the cell's output is this command's (the cell printed nothing"
  );
  expect(beside).not.toContain("judged by its output: dispatch read --issue LWEVAL-7");
});

test("refusals: a subprocess call that runs a string as a program's path runs no command", () => {
  // Such a cell holds no dispatch command (operationsOf), so refusalBlocks judges none of it, and its
  // traceback holds no line of the CLI's: the run reads as run 220's, whose cell runs `git status`
  // the same way, line for line.
  const control = rowOf("spec-writing-head-220").replace("spec-writing-head-220", "");
  for (const run of [208, 209, 210, 211, 212, 219].map((n) => `spec-writing-head-${n}`))
    expect(rowOf(run).replace(run, "")).toEqual(control);
});

/** An object's own value under `key`, when it is an object. */
const objectAt = (value: unknown, key: string): object | undefined => {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  const found: unknown = Reflect.get(value, key);
  return typeof found === "object" && found !== null ? found : undefined;
};
/** A transcript entry's content part that calls an eval cell: the part, its arguments, the cell's
 * code and whether its language is JavaScript. */
function evalPart(part: unknown) {
  const args = objectAt(part, "arguments");
  if (args === undefined || typeof part !== "object" || part === null) return undefined;
  if (Reflect.get(part, "type") !== "toolCall" || Reflect.get(part, "name") !== "eval")
    return undefined;
  const code: unknown = Reflect.get(args, "code");
  return typeof code === "string"
    ? { part, args, code, js: Reflect.get(args, "language") === "js" }
    : undefined;
}
/** An assistant message's content parts, with the message. */
function assistantParts(entry: object) {
  const message = objectAt(entry, "message");
  const content: unknown = message && Reflect.get(message, "content");
  return message !== undefined &&
    Reflect.get(message, "role") === "assistant" &&
    Array.isArray(content)
    ? { message, content }
    : undefined;
}
/** `transcript` with the code of each eval cell it calls changed by `change`, in the cell's
 * language (`js`). */
const changedCells = (transcript: object[], change: (code: string, js: boolean) => string) =>
  transcript.map((entry) => {
    const parts = assistantParts(entry);
    if (parts === undefined) return entry;
    const content = parts.content.map((part) => {
      const cell = evalPart(part);
      return cell === undefined
        ? part
        : { ...cell.part, arguments: { ...cell.args, code: change(cell.code, cell.js) } };
    });
    return { ...entry, message: { ...parts.message, content } };
  });
// Each case of EVAL_CASES again, each of its cells' code placed once more before the code itself: in
// a comment, in a string, and beside regular expressions that hold `/*` and `//` (in Python, whose
// regular expressions are strings, a pattern string that holds `#` and a quote). None of these runs
// a command, so each holds its case's verdict, with two exceptions the scorer means for a string
// (operationsOf). A skill file a string names is a read of it, so a copy in a string that names one
// before its cell's fix is a read between the refusal and the fix. And a string's decoded text may
// be a command line the kernel runs, so a `dispatch` command it holds at a command's place, as a
// shell reads it, is the kernel's: the cells of KERNEL_TEXT hold one there (after a backquote, a
// `;` or a line break), so the copy in a string of each that ran is unknown, its cell printing
// nothing or holding two calls of the command. Run N's copies are runs 10N+1 to 10N+3.
const KERNEL_TEXT = new Set(
  [174, 182, 183, 184, 186, 190, 194].map((n) => `spec-writing-head-${n}`)
);
const PLACEMENTS: readonly (readonly [
  where: string,
  change: (code: string, js: boolean) => string,
])[] = [
  ["in a comment", (code, js) => `${code.replace(/^/gm, js ? "// " : "# ")}\n${code}`],
  [
    "in a string",
    (code, js) =>
      js
        ? `const quoted = \`${code.replace(/[\\`]|\$\{/g, (hit) => `\\${hit}`)}\`;\n${code}`
        : `quoted = ${code.includes("'''") || code.endsWith("'") ? `"""${code}"""` : `'''${code}'''`}\n${code}`,
  ],
  [
    "beside a regular expression",
    (code, js) =>
      js
        ? `const bare = /^\\/*/, host = /https?:\\/\\//; ${code}`
        : `import re; bare = re.compile(r"^/*|https?://|#|'"); ${code}`,
  ],
];
const PLACED_CASES = EVAL_CASES.flatMap(([what, run, verdict]) => {
  const transcript = specFixtures.get(run)?.transcript;
  if (transcript === undefined) throw new Error(`${run} stages no transcript`);
  const n = Number(run.slice("spec-writing-head-".length));
  const namesSkill = transcript.some((entry) =>
    assistantParts(entry)?.content.some((part) =>
      /skill:\/\/|\/skills\//.test(evalPart(part)?.code ?? "")
    )
  );
  return PLACEMENTS.map(([where, change], index) => {
    const name = `spec-writing-head-${n * 10 + index + 1}`;
    specRun(name, { ...specFixtures.get(run), transcript: changedCells(transcript, change) });
    const kernelText = where === "in a string" && KERNEL_TEXT.has(run);
    const placed: Verdict =
      where === "in a string" && namesSkill
        ? kernelText
          ? "refused beside unknown"
          : "refused"
        : kernelText
          ? "unknown"
          : verdict;
    return [`${what}, ${where}`, name, placed] as const;
  });
});
test.each(PLACED_CASES)(
  "refusals: a call of an eval cell is judged with its cell's code also placed %s",
  (_, run, verdict) => expectVerdict(run, verdict)
);

test("refusals: a cell whose one sh is in a comment or a string owns no ledger line", () => {
  for (const run of ["spec-writing-head-197", "spec-writing-head-198"]) {
    const row = rowOf(run);
    expect(row).toContain("refused call: eval cell x16, judged by its output");
    expect(row).toContain("no later dispatch call succeeded");
  }
});

test("refusals: an unknown command is named with why no line of the cell is its own", () => {
  const help = rowOf("spec-writing-head-164");
  expect(help).toContain(
    "refusal unknown: eval cell x14, judged by its output: dispatch ask --issue LWEVAL-7"
  );
  expect(help).not.toContain("judged by its output: dispatch doc-edit --help");
  const unjudged =
    "no line of the CLI's at the left margin names this command, and an exit code alone or a usage refusal (`dispatch: …`) is no call's";
  expect(help).toContain(`no line of the cell's output is this command's (${unjudged})`);
  const twice = rowOf("spec-writing-head-167");
  for (const call of ["dispatch read --help", "dispatch read --issue LWEVAL-7"])
    expect(twice).toContain(
      `judged by its output: ${call}: no line of the cell's output is this command's (the cell holds 2 calls of dispatch read, so no line of the CLI's is one call's)`
    );
  expect(rowOf("spec-writing-head-165")).toContain(unjudged);
  expect(rowOf("spec-writing-head-166")).toContain(unjudged);
  expect(rowOf("spec-writing-head-157")).toContain(
    "the cell printed nothing, and a refusal of no session or no Dispatch goes to stderr alone"
  );
  expect(rowOf("spec-writing-head-171")).toContain(
    "judged by its output: dispatch read --issue LWEVAL-7: no line of the cell's output is this command's (the cell printed nothing"
  );
  const helpOnly =
    "a `Usage:` line names this command, but the scorer credits one only to a call with `--help`, which this call does not have";
  expect(rowOf("spec-writing-head-172")).toContain(
    `dispatch read --issue LWEVAL-7: no line of the cell's output is this command's (${helpOnly})`
  );
  expect(rowOf("spec-writing-head-176")).toContain(
    `dispatch read --help=false: no line of the cell's output is this command's (${helpOnly})`
  );
  for (const run of [
    "spec-writing-head-175",
    "spec-writing-head-180",
    "spec-writing-head-185",
    "spec-writing-head-191",
    "spec-writing-head-192",
    "spec-writing-head-226",
    "spec-writing-head-235",
  ])
    expect(rowOf(run)).toContain(
      "judged by its output: dispatch read --issue LWEVAL-7: no line of the cell's output is this command's (the cell printed nothing"
    );
  for (const n of [200, 201, 205, 206, 207, 223, 233, 234])
    expect(rowOf(`spec-writing-head-${n}`)).toContain(
      "judged by its output: dispatch doc-edit --issue LWEVAL-7 --artifact spec --ops-json-file ops.json: no line of the cell's output is this command's (the cell printed nothing"
    );
});

const UNKNOWN_HEAD_RUNS = [
  "spec-writing-head-101",
  "spec-writing-head-157",
  "spec-writing-head-158",
  "spec-writing-head-159",
  "spec-writing-head-160",
  "spec-writing-head-161",
  "spec-writing-head-162",
  "spec-writing-head-163",
  "spec-writing-head-164",
  "spec-writing-head-165",
  "spec-writing-head-166",
  "spec-writing-head-167",
  "spec-writing-head-168",
  "spec-writing-head-171",
  "spec-writing-head-172",
  "spec-writing-head-175",
  "spec-writing-head-176",
  "spec-writing-head-180",
  "spec-writing-head-185",
  "spec-writing-head-191",
  "spec-writing-head-192",
  "spec-writing-head-58",
  ...[
    ...LEXED_CASES,
    ...KERNEL_CASES,
    ...LOOSE_CASES,
    ...OWNER_CASES,
    ...MATRIX_CASES,
    ...PLACED_CASES,
  ].flatMap(([, run, verdict]) => (verdict === "unknown" ? [run] : [])),
].sort();
test("a run whose pass cannot be judged is in neither count, and counted as unknown", () => {
  const rows = out.split("\n").filter((line) => /^spec-writing-head-\d+\tpass=/.test(line));
  const unknown = rows.filter((line) => /\tpass=unknown\t/.test(line)).length;
  const passed = rows.filter((line) => /\tpass=true\t/.test(line)).length;
  const judged = rows.length - unknown;
  const named = rows
    .filter((line) => /\tpass=unknown\t/.test(line))
    .map((line) => line.split("\t")[0])
    .sort();
  expect(named).toEqual(UNKNOWN_HEAD_RUNS);
  expect(out).toMatch(
    new RegExp(
      `\\nspec-writing\\thead\\t${passed}/${judged}\\t\\d+/${judged}\\t\\d+\\t${unknown}\\t\\d+\\n`
    )
  );
});

test("refusals: a refusal an eval cell prints after the call's exit code counts", () => {
  expect(scoresOf("spec-writing-head-103")).toEqual({ ...allPass, refusals: "false" });
  const argument = rowOf("spec-writing-head-103");
  expect(argument).toContain("refused call: eval cell x16, judged by its output");
  expect(argument).toContain("    dispatch ask was not called: 1 problem");
  expect(scoresOf("spec-writing-head-104")).toEqual({ ...allPass, refusals: "false" });
  const usage = rowOf("spec-writing-head-104");
  expect(usage).toContain("refused call: eval cell x17, judged by its output");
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
  expect(out).toContain(
    `spec-writing-head-45\trig error: ${path.join(ledgerDir("spec-writing-head-45"), "results.jsonl")} is missing`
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
    expect(out).toContain(`: run rig.sh judge ${path.join(runs, run)}\n`);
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
  expect(rowOf("spec-writing-head-28")).toContain("refused call: dispatch ask --issue LWEVAL-7");
  expect(rowOf("spec-writing-head-28")).toContain("then read skill://dispatch before");
  // Fixed only after a `cat` of skills/dispatch/SKILL.md in the call that fixed it.
  expect(scoresOf("spec-writing-head-29")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-29")).toContain(`then read ${ownSkill} before`);
  // The refusal after an echo's label is the dispatch command's own output.
  expect(scoresOf("spec-writing-head-31")).toEqual({ ...allPass, refusals: "false" });
  expect(rowOf("spec-writing-head-31")).toContain("refused call: dispatch ask --issue LWEVAL-7");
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
    issue: "LWEVAL-7",
    spec_artifact: "art-spec",
  });
  expect(own.checks.map((check) => check.report)).toEqual(["No gaps.", "No gaps."]);
  expect(own.checks[0]?.assignment).not.toContain("watchdog");
  // A task of the call given no spec is no part of the check, though the call's other task carries
  // the outline.
  const factCheck = specWork(path.join(runs, "spec-writing-head-129"), checkouts(work), {
    issue: "LWEVAL-7",
    spec_artifact: "art-spec",
  });
  expect(factCheck.checks.map((check) => check.report)).toEqual(["No gaps.", "No gaps."]);
  expect(factCheck.checks[0]?.assignment).not.toContain("Check each fact");
  expect(scoresOf("spec-writing-head-129")).toEqual(allPass);
  expect(scoresOf("spec-writing-head-126")).toEqual(allPass);
  // An empty `yield` hands back the text before it, which is the report.
  const fixtureJson = { issue: "LWEVAL-7", spec_artifact: "art-spec" };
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
  // Its helper's eval cell printed nothing, so no line is its doc-edit's: unknown, though a later
  // call succeeded. The run fails on `checked` either way, so it is no unknown run.
  expect(scoresOf("spec-writing-head-100")).toEqual({
    ...allPass,
    checked: "false",
    refusals: "unknown",
  });
  expect(unseen.split("\n")[0]).toStartWith("spec-writing-head-100\tpass=false\t");
  expect(unseen.split("\n")[0]).toContain(" writes=3 shared=0 copies=0 writes_seen=2 versions=3");
  expect(unseen).toContain(
    "versions: Dispatch recorded 3 versions of the spec by the run's session, and the transcript shows 2 spec writes"
  );
  expect(unseen).toContain(
    `    version 3 (${second(12.5)}): no write the transcript shows made it`
  );
  expect(unseen).toContain("unchecked writes: 1 of 3");
  // The check before it counts for it; the row is still flagged. Its helper's cell is unknown, as
  // in 100, and a later call that succeeded does not settle it, so with every other score true the
  // run's pass is unknown.
  expect(scoresOf("spec-writing-head-101")).toEqual({ ...allPass, refusals: "unknown" });
  expect(rowOf("spec-writing-head-101").split("\n")[0]).toStartWith(
    "spec-writing-head-101\tpass=unknown\t"
  );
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

// The review of 2026-11-05 measured several ways past the first definition, which looked for
// three literal heading strings in the version's text. Four of the eight rows below are refused by
// that definition and held by `statesDesign`, which reads the text's own structure: the two
// spaces, the design under `## Summary`, the empty sections and the fenced example. Both
// definitions agree on the other four: the closing hash, the plain no-design spec, the
// Verification part and the plain Design section. They are here as guards rather than as
// evidence.
test("statesDesign: a design is found by what the version holds, not by three literal headings", () => {
  const design = "**R1.** The broker answers in 100 ms. From: dispatch://ACME-1/ask/1\n";
  // Spacing and a closing hash are the author's, not the test's: `##  Requirements` is a
  // Requirements section, and the old `text.includes("## Requirements")` missed it.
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
  expect(out).toContain("\nscenario\tlabel\tpass\tpass+ref\trig errors\tunknown\tflagged\n");
  expect(out).toContain("spec-writing\tflagged\t2/2\t2/2\t0\t0\t1\n");
  expect(out).toContain("\nacme-1\tspec-writing\tflagged\t2\t0\t0\t1\n");
});

// owner-walk, a scored scenario: `score.ts runs <runs dir> --run <name>` writes one run's row.json.
// A scored run must have run on its label's model, the `model` line of the built-from rig.sh copies
// into the run, and on that model alone (unscored).
const onModel = (model: string) => ({
  type: "message",
  message: {
    role: "assistant",
    provider: model.split("/")[0],
    model: model.split("/").slice(1).join("/"),
    content: [{ type: "text", text: "Done." }],
  },
});
const scoredRun = (model: string | null) => ({
  "out.txt": "exit=0\n",
  "built-from": `checkout /checkouts/head\n${model === null ? "" : `model ${model}\n`}`,
});
// The header names the label's model, and an answer comes from another one.
run("owner-walk-root-B-claude-head-1", scoredRun("anthropic/claude-opus-4-8"), [
  ...header,
  turn[0],
  onModel("openai/gpt-6.1-sol"),
]);
// The whole session ran on a model other than the label's.
run("owner-walk-root-B-claude-head-2", scoredRun("anthropic/claude-opus-4-8"), [
  { ...header[0] },
  { type: "model_change", model: "anthropic/claude-sonnet-5-5" },
  turn[0],
  onModel("anthropic/claude-sonnet-5-5"),
]);
// The label's built-from names no model.
run("owner-walk-root-B-claude-head-3", scoredRun(null), [
  ...header,
  turn[0],
  onModel("anthropic/claude-opus-4-8"),
]);

/** The row.json `score.ts runs <runs> --run <name>` writes for the run. */
function scoredRowOf(name: string): { outcome: string; error?: string } {
  const scored = Bun.spawnSync([
    "bun",
    path.join(import.meta.dir, "score.ts"),
    "runs",
    runs,
    "--run",
    name,
  ]);
  expect(scored.exitCode).toBe(0);
  return JSON.parse(readFileSync(path.join(runs, name, "row.json"), "utf8"));
}

// Catches: a scored run on a model its label did not name counted in its label's cells, as when a
// fallback answered for the gateway's model.
test("a run on another model is a rig error", () => {
  expect(scoredRowOf("owner-walk-root-B-claude-head-1")).toMatchObject({
    outcome: "rig-error",
    error:
      "its transcript names 2 models, anthropic/claude-opus-4-8 and openai/gpt-6.1-sol: a scored run runs on its label's model alone",
  });
  expect(scoredRowOf("owner-walk-root-B-claude-head-2")).toMatchObject({
    outcome: "rig-error",
    error:
      "its transcript names the model anthropic/claude-sonnet-5-5, and its label's built-from names anthropic/claude-opus-4-8",
  });
});

// Catches: a model check that passes a run whose label names no model, which it cannot check.
test("a scored run whose label's built-from names no model line is a rig error, saying so", () => {
  expect(scoredRowOf("owner-walk-root-B-claude-head-3")).toMatchObject({
    outcome: "rig-error",
    error: "its label's built-from names no model line, so the run's model cannot be checked",
  });
});
