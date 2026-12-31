import { afterEach, expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const runner = join(import.meta.dir, "staging-run.ts");
const target = {
  mode: "staging",
  dispatch: "https://dispatch.staging.example.invalid",
  project: "TEST",
  repo: "example/runner-staging-sandbox",
  github: "https://api.github.com",
};
const session = "recovery-test-session";
const initialIssue = {
  key: "TEST-1",
  title: "[staging-run recovery fixture]",
  project: target.project,
  repo: target.repo,
  status: "triage",
  last_seq: 10,
  labels: ["recovery"],
};
const firstStoppedIssue = { ...initialIssue, status: "backlog", last_seq: 11 };
const finalStoppedIssue = { ...firstStoppedIssue, last_seq: 12 };
const controllerWorkflow = {
  issue: initialIssue.key,
  project: target.project,
  repository: target.repo,
  revision: initialIssue.last_seq,
  status: "backlog",
};
const branch = "legion/TEST-1";
const pull = {
  number: 7,
  state: "open",
  head: { ref: branch, repo: { full_name: target.repo } },
  base: { repo: { full_name: target.repo } },
};
const dispatchIssuePath = `/api/v1/issues/${initialIssue.key}`;
const githubRepoPath = `repos/${target.repo}`;
const scratchToken = "fixture-scratch-token";

type Call = { name: string; [key: string]: unknown };
const directories: string[] = [];

afterEach(() => {
  for (const dir of directories.splice(0)) rmSync(dir, { recursive: true, force: true });
});

function fixture({
  issues = [initialIssue, firstStoppedIssue, finalStoppedIssue, finalStoppedIssue],
  hasPull = true,
  hasBranch = true,
  refuseSequence = 0,
  reopenDuringRefRead = false,
  observeNative = false,
  supportsObservation = true,
  beforeUpdate = initialIssue,
  writeExit = 0,
  hookReply = null as { sequence: number; issue: typeof initialIssue } | null,
} = {}) {
  const dir = mkdtempSync(join(tmpdir(), "staging-run-recovery-"));
  directories.push(dir);
  const runDir = join(dir, "run");
  const manifest = join(runDir, "manifest.json");
  const receipt = join(runDir, "cleanup.json");
  const pendingObservation = join(runDir, "recovery-observation.pending");
  const observationLog = join(runDir, "recovery-observations.jsonl");
  const log = join(dir, "calls.jsonl");
  const spec = join(dir, "spec.md");
  writeFileSync(log, "");
  writeFileSync(spec, "# Recovery test\n");
  symlinkSync(process.execPath, join(dir, "bun"));
  const calls = (): Call[] =>
    readFileSync(log, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line));
  function executable(name: string, source: string) {
    const path = join(dir, name);
    writeFileSync(
      path,
      `#!/usr/bin/env bun
import { appendFileSync, readFileSync, readSync, writeFileSync } from "node:fs";
let [action, ...args] = process.argv.slice(2);
const option = (name) => args[args.indexOf(name) + 1];
const log = ${JSON.stringify(log)};
const record = (name, details) => appendFileSync(log, JSON.stringify({name, ...details}) + "\\n");
const json = (data) => console.log(JSON.stringify(data));
${source}
`,
      { mode: 0o700 }
    );
    return path;
  }
  const dispatch = executable(
    "dispatch",
    `
const issuePath = ${JSON.stringify(dispatchIssuePath)};
const observe = action === "--staging-observe-issue-update-v1";
if (observe) {
  if (!${supportsObservation}) process.exit(2);
  if (args.length === 0) {
    console.log(action);
    process.exit(0);
  }
  action = args.shift();
}
const path = option("--path");
if (action === "issue") {
  record("dispatch:create", {title: option("--title"), session: process.env.DISPATCH_SESSION_ID});
  process.exit(17);
}
if (action === "issue-update") {
  if (observe) {
    const snapshot = ${JSON.stringify(beforeUpdate)};
    writeFileSync(3, JSON.stringify(snapshot) + "\\n");
    const response = Buffer.alloc(1);
    if (readSync(3, response) !== 1 || response.toString() !== "1") process.exit(17);
    const rows = readFileSync(${JSON.stringify(observationLog)}, "utf8").trimEnd().split("\\n");
    if (JSON.parse(rows.at(-1)).issue.last_seq !== snapshot.last_seq) process.exit(18);
  }
  record("dispatch:stop", {
    issue: option("--issue"),
    seq: option("--expected-sequence"),
    status: option("--status"),
  });
  process.exit(${writeExit});
}
if (action === "api" && path === issuePath) {
  const calls = readFileSync(log, "utf8").split("\\n");
  const position = calls.filter((line) => line.startsWith('{"name":"dispatch:issue"')).length;
  const reopened = calls.some((line) => line.startsWith('{"name":"fixture:reopened"'));
  const issue = reopened
    ? {...${JSON.stringify(finalStoppedIssue)}, status: "todo", last_seq: 13}
    : ${JSON.stringify(issues)}[position];
  if (!issue) throw new Error("unexpected extra issue read");
  record("dispatch:issue");
  json(issue);
} else if (action === "api" && path === issuePath + "/steps") {
  record("dispatch:steps");
  json({issue: ${JSON.stringify(initialIssue.key)}, tasks: []});
} else if (action === "api" && path.startsWith(issuePath + "/events?")) {
  json([]);
} else throw new Error("unexpected Dispatch command");
`
  );
  executable(
    "gh",
    `
const repo = ${JSON.stringify(githubRepoPath)};
const branch = ${JSON.stringify(branch)};
const suffix = "heads/" + encodeURIComponent(branch);
const pull = ${JSON.stringify(pull)};
const path = args[4];
const method = option("--method");
if (action !== "api" || option("--hostname") !== "github.com") throw new Error("unexpected GitHub command");
if (method === "GET" && path === repo + "/git/matching-refs/" + suffix) {
  record("github:list-refs");
  json(${hasBranch ? '[{ref: "refs/heads/" + branch}]' : "[]"});
} else if (method === "GET" && path.startsWith(repo + "/pulls?")) {
  record("github:list-pulls");
  json(${hasPull ? "[pull]" : "[]"});
} else if (method === "GET" && path === repo + "/pulls/7") {
  record("github:read-pull");
  json(pull);
} else if (method === "PATCH" && path === repo + "/pulls/7") {
  const body = await Bun.stdin.json();
  record("github:close-pull", {body});
  json({...pull, state: body.state});
} else if (method === "GET" && path === repo) {
  record("github:repository");
  if (${reopenDuringRefRead} && readFileSync(log, "utf8").includes('"github:close-pull"'))
    record("fixture:reopened");
  json({default_branch: "main"});
} else if (method === "GET" && path === repo + "/git/ref/" + suffix) {
  record("github:read-ref");
  json({ref: "refs/heads/" + branch});
} else if (method === "DELETE" && path === repo + "/git/refs/" + suffix) {
  record("github:delete-ref");
} else throw new Error("unexpected GitHub operation");
`
  );
  const stop = executable(
    "stop",
    `
if (action !== "--issue" || args.length !== 3) throw new Error("unexpected stop command");
record("stop-command", {issue: args[0], seq: option("--expected-sequence")});
`
  );
  const hook = executable(
    "recovery-hook",
    `
if (args.length !== 0) throw new Error("unexpected hook arguments");
const payload = await Bun.stdin.json();
record(action, {payload, scratchToken: process.env.STAGING_RUN_SCRATCH_TOKEN ?? null});
if (action === "before-refs" && payload.issue.last_seq === ${refuseSequence}) {
  console.log("raw hook stdout", JSON.stringify(payload));
  console.error("HTTP 403 raw hook stderr", JSON.stringify(payload));
  process.exit(19);
}
if (action === "before-refs") {
  const reply = ${JSON.stringify(hookReply)};
  json(reply?.sequence === payload.issue.last_seq ? reply.issue : payload.issue);
}
`
  );
  const controller = executable(
    "controller",
    `json({ workflow: ${JSON.stringify(controllerWorkflow)} });`
  );
  const env = {
    HOME: dir,
    PATH: dir,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    STAGING_RUN_TARGET: target.mode,
    STAGING_RUN_DISPATCH_URL: target.dispatch,
    STAGING_RUN_BROKER_URL: "https://broker.staging.example.invalid",
    STAGING_RUN_DISPATCH_BIN: dispatch,
    STAGING_RUN_PROJECT: target.project,
    STAGING_RUN_REPOSITORY: target.repo,
    STAGING_RUN_STOP_COMMAND: stop,
    STAGING_RUN_CONTROLLER_READER: controller,
    STAGING_RUN_SCRATCH_TOKEN: scratchToken,
    DISPATCH_SESSION_ID: session,
    CODEX_RECOVERY_OBSERVE_NATIVE: observeNative ? "1" : "0",
  };
  function run(action: string, ...args: string[]) {
    const result = Bun.spawnSync([process.execPath, runner, action, "--run-dir", runDir, ...args], {
      cwd: dir,
      env,
      timeout: 4_000,
      stderr: "pipe",
    });
    return {
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    };
  }
  function seedManifest() {
    mkdirSync(runDir);
    writeFileSync(
      manifest,
      JSON.stringify({
        target,
        issue: initialIssue.key,
        title: initialIssue.title,
        captured: true,
        pulls: [],
        branches: [],
      })
    );
  }
  function cleanup(...args: string[]) {
    seedManifest();
    return run("cleanup", ...args);
  }
  function capture(...args: string[]) {
    seedManifest();
    return run("capture", "--label", "later", ...args);
  }
  return { calls, capture, cleanup, hook, manifest, observationLog, pendingObservation, receipt, run, spec };
}

test("keeps the workflow status read when a staging capture fails", () => {
  const rig = fixture({ observeNative: true });
  const result = rig.capture("--session", session);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("staging capture incomplete");
  const observations = readFileSync(rig.observationLog, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(observations).toContainEqual({ workflow: { ...controllerWorkflow, phase: "later" } });
  expect(existsSync(rig.pendingObservation)).toBe(false);
});

test("keeps the named update's newer issue read when the write refuses", () => {
  const beforeUpdate = { ...initialIssue, status: "done", last_seq: 13 };
  const rig = fixture({ observeNative: true, beforeUpdate, writeExit: 17 });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  const observations = readFileSync(rig.observationLog, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(observations).toEqual([{ issue: initialIssue }, { issue: beforeUpdate }]);
  expect(rig.calls()).toContainEqual({
    name: "dispatch:stop",
    issue: initialIssue.key,
    seq: "10",
    status: "backlog",
  });
  expect(result.stderr).toContain("dispatch issue-update exited 17");
  expect(existsSync(rig.pendingObservation)).toBe(false);
  expect(existsSync(rig.receipt)).toBe(false);
});

test.each([
  ["same-revision status contradiction", { ...initialIssue, status: "todo" }, "status contradicts"],
  [
    "older revision",
    { ...initialIssue, status: "todo", last_seq: 9 },
    "older than the update fence",
  ],
  ["unknown status", { ...initialIssue, status: "unknown", last_seq: 11 }, "unknown issue status"],
] as const)(
  "stores an update read with a %s and withholds the write",
  (_case, beforeUpdate, diagnostic) => {
    const rig = fixture({ observeNative: true, beforeUpdate, writeExit: 17 });
    const result = rig.cleanup("--recovery-hook", rig.hook);
    const observations = readFileSync(rig.observationLog, "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(observations).toEqual([{ issue: initialIssue }, { issue: beforeUpdate }]);
    expect(rig.calls().map(({ name }) => name)).toEqual(["dispatch:issue", "before-stop"]);
    expect(result.stderr).toContain(diagnostic);
    expect(existsSync(rig.pendingObservation)).toBe(false);
    expect(existsSync(rig.receipt)).toBe(false);
  }
);

test("refuses the write and keeps the issue observation pending if the child reads a foreign issue", () => {
  const rig = fixture({
    observeNative: true,
    beforeUpdate: { ...initialIssue, key: "TEST-2" },
  });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect(result.stderr).toContain("issue no longer matches the run's identity");
  const calls = rig.calls().map(({ name }) => name);
  expect(calls).toEqual(["dispatch:issue", "before-stop"]);
  expect(existsSync(rig.pendingObservation)).toBe(true);
  expect(existsSync(rig.receipt)).toBe(false);
});

test("an old Dispatch client refuses recovery before creation or the initial cleanup read", () => {
  const rig = fixture({ observeNative: true, supportsObservation: false });
  const create = rig.run(
    "create",
    "--case",
    "recovery",
    "--spec-file",
    rig.spec,
    "--recovery-hook",
    rig.hook
  );
  const cleanup = rig.cleanup("--recovery-hook", rig.hook);
  for (const result of [create, cleanup]) {
    expect(result.code).toBe(2);
    expect(result.stderr).toContain("requires a Dispatch client");
  }
  expect(rig.calls()).toEqual([]);
  expect(existsSync(rig.pendingObservation)).toBe(false);
});

const discoverOpenPull = [
  "dispatch:steps",
  "github:list-refs",
  "github:list-pulls",
  "github:read-pull",
  "github:read-pull",
];
const removeOpenPullAndBranch = [
  "github:close-pull",
  "github:repository",
  "github:read-ref",
  "github:delete-ref",
];
const authorizeTriage = [
  "dispatch:issue",
  "before-stop",
  "dispatch:stop",
  "dispatch:issue",
  "before-refs",
  "dispatch:issue",
  ...discoverOpenPull,
  "dispatch:issue",
  "before-refs",
];

function expectReceipt(
  path: string,
  status: string,
  pulls: number[],
  lastSeq?: number,
  branches = [branch]
) {
  const { at, ...receipt } = JSON.parse(readFileSync(path, "utf8"));
  expect(typeof at).toBe("string");
  expect(receipt).toEqual({
    issue: initialIssue.key,
    status,
    pulls,
    branches,
    ...(lastSeq === undefined ? {} : { last_seq: lastSeq }),
  });
}

test("records the exact title and session before Dispatch loses the create reply", () => {
  const rig = fixture();
  const result = rig.run(
    "create",
    "--case",
    "recovery",
    "--spec-file",
    rig.spec,
    "--recovery-hook",
    rig.hook
  );
  expect(result).toEqual({
    code: 1,
    stdout: "",
    stderr: "staging-run: dispatch issue exited 17\n",
  });
  const calls = rig.calls();
  expect(calls.map(({ name }) => name)).toEqual(["before-create", "dispatch:create"]);
  const title = calls[1]?.title;
  expect(title).toMatch(/^\[staging-run recovery [0-9a-f-]{36}\]$/);
  expect(calls[0]).toEqual({
    name: "before-create",
    payload: { label: "recovery", title, target, session },
    scratchToken: null,
  });
  expect(calls[1]?.session).toBe(session);
  expect(existsSync(rig.manifest)).toBe(false);
});

test("a final hook refusal blocks GitHub writes and the receipt and hides hook output", () => {
  const rig = fixture({ refuseSequence: finalStoppedIssue.last_seq });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect(result).toEqual({
    code: 1,
    stdout: "",
    stderr: "staging-run: recovery hook before-refs failed\n",
  });
  const calls = rig.calls();
  expect(calls.map(({ name }) => name)).toEqual(authorizeTriage);
  expect(calls.at(-1)).toEqual({
    name: "before-refs",
    payload: { issue: finalStoppedIssue },
    scratchToken: null,
  });
  expect(existsSync(rig.receipt)).toBe(false);
});

test("triage cleanup checks the intermediate stop and authorizes each GitHub mutation", () => {
  const branchObservation = { ...finalStoppedIssue, last_seq: 13 };
  const verifiedByHook = { ...branchObservation, status: "done", last_seq: 14 };
  const rig = fixture({
    issues: [
      initialIssue,
      firstStoppedIssue,
      finalStoppedIssue,
      finalStoppedIssue,
      branchObservation,
    ],
    hookReply: { sequence: branchObservation.last_seq, issue: verifiedByHook },
  });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  const calls = rig.calls();
  expect(calls.map(({ name }) => name)).toEqual([
    ...authorizeTriage,
    "github:close-pull",
    "github:repository",
    "github:read-ref",
    "dispatch:issue",
    "before-refs",
    "github:delete-ref",
  ]);
  expect(calls[1]).toEqual({
    name: "before-stop",
    payload: { issue: initialIssue, kind: "triage" },
    scratchToken: null,
  });
  expect(calls[2]).toEqual({
    name: "dispatch:stop",
    issue: "TEST-1",
    seq: "10",
    status: "backlog",
  });
  expect(calls.filter(({ name }) => name === "before-refs")).toEqual([
    { name: "before-refs", payload: { issue: firstStoppedIssue }, scratchToken: null },
    { name: "before-refs", payload: { issue: finalStoppedIssue }, scratchToken: null },
    { name: "before-refs", payload: { issue: branchObservation }, scratchToken: null },
  ]);
  expect(calls.find(({ name }) => name === "github:close-pull")?.body).toEqual({ state: "closed" });
  expectReceipt(rig.receipt, "done", [7], 14);
});

test("admitted cleanup with only a branch authorizes after the last GitHub read", () => {
  const admitted = { ...initialIssue, status: "in_progress" };
  const stopped = { ...finalStoppedIssue, status: "done" };
  const rig = fixture({ issues: [admitted, stopped, stopped], hasPull: false });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  const calls = rig.calls();
  expect(calls.map(({ name }) => name)).toEqual([
    "dispatch:issue",
    "before-stop",
    "stop-command",
    "dispatch:issue",
    "dispatch:steps",
    "github:list-refs",
    "github:list-pulls",
    "github:repository",
    "github:read-ref",
    "dispatch:issue",
    "before-refs",
    "github:delete-ref",
  ]);
  expect(calls[1]?.payload).toEqual({ issue: admitted, kind: "admitted" });
  expect(calls[2]).toEqual({ name: "stop-command", issue: "TEST-1", seq: "10" });
  expect(calls.at(-2)?.payload).toEqual({ issue: stopped });
  expectReceipt(rig.receipt, "done", [], 12);
});

test("an already stopped issue still needs authorization immediately before branch deletion", () => {
  const rig = fixture({
    issues: [finalStoppedIssue, finalStoppedIssue],
    hasPull: false,
    refuseSequence: finalStoppedIssue.last_seq,
  });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect(result.code).toBe(1);
  const calls = rig.calls();
  expect(calls.map(({ name }) => name)).toEqual([
    "dispatch:issue",
    "dispatch:steps",
    "github:list-refs",
    "github:list-pulls",
    "github:repository",
    "github:read-ref",
    "dispatch:issue",
    "before-refs",
  ]);
  expect(calls.at(-1)?.payload).toEqual({ issue: finalStoppedIssue });
  expect(existsSync(rig.receipt)).toBe(false);
});

test.each([
  ["first", [initialIssue, { ...firstStoppedIssue, title: "another run" }], 0],
  ["final", [initialIssue, firstStoppedIssue, { ...finalStoppedIssue, last_seq: 1.5 }], 1],
] as const)(
  "rejects an invalid %s stopped read before sending it to a hook",
  (_read, issues, checks) => {
    const rig = fixture({ issues: [...issues] });
    const result = rig.cleanup("--recovery-hook", rig.hook);
    expect(result.code).toBe(2);
    const names = rig.calls().map(({ name }) => name);
    expect(names.filter((name) => name === "before-refs")).toHaveLength(checks);
    expect(names.some((name) => name.startsWith("github:"))).toBe(false);
    expect(existsSync(rig.receipt)).toBe(false);
  }
);

test("cleanup without a hook keeps the original stop, read, and write sequence", () => {
  const rig = fixture({ observeNative: true });
  const result = rig.cleanup();
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  expect(rig.calls().map(({ name }) => name)).toEqual([
    "dispatch:issue",
    "dispatch:stop",
    "dispatch:issue",
    "dispatch:issue",
    ...discoverOpenPull,
    ...removeOpenPullAndBranch,
  ]);
  expectReceipt(rig.receipt, "backlog", [7]);
  expect(existsSync(rig.observationLog)).toBe(false);
});

test("gives the hook an owned reopen after closing the pull request and leaves the branch", () => {
  const rig = fixture({ reopenDuringRefRead: true, observeNative: true });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  const observations = rig.calls();
  const calls = observations.map(({ name }) => name);
  expect(calls.filter((name) => name === "github:close-pull")).toHaveLength(1);
  expect(calls.slice(calls.indexOf("github:close-pull"))).toEqual([
    "github:close-pull",
    "github:repository",
    "fixture:reopened",
    "github:read-ref",
    "dispatch:issue",
    "before-refs",
  ]);
  expect(observations.at(-1)?.payload).toEqual({
    issue: { ...finalStoppedIssue, status: "todo", last_seq: 13 },
  });
  const recorded = readFileSync(rig.observationLog, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(recorded.at(-1)).toEqual(observations.at(-1)?.payload);
  expect(existsSync(rig.pendingObservation)).toBe(false);
  expect(existsSync(rig.receipt)).toBe(false);
  expect(result.code).toBe(2);
});

test("cleanup of an already stopped issue with no refs still authorizes the receipt", () => {
  const rig = fixture({ issues: [firstStoppedIssue, finalStoppedIssue], hasBranch: false });
  const result = rig.cleanup("--recovery-hook", rig.hook);
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  expect(rig.calls().map(({ name }) => name)).toEqual([
    "dispatch:issue",
    "dispatch:steps",
    "github:list-refs",
    "dispatch:issue",
    "before-refs",
  ]);
  expectReceipt(rig.receipt, "backlog", [], 12, []);
});
