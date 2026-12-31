import { type ChildProcess, spawn } from "node:child_process";
import { afterEach, expect, test } from "bun:test";
import { closeSync, existsSync, mkdirSync, mkdtempSync, openSync, readFileSync, readdirSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { cleanupOwned, type StagingTarget } from "./codex-recovery-cleanup.ts";
import { fileBytes, gateHold, nativeIssue, readTaskInTurn, type Runtime } from "./codex-recovery-evidence.ts";
import { errno, json, now, numberValue, parseJSON, readObject, record, shellQuote, Unknown } from "./codex-recovery-io.ts";

const STAGING_RUNNER = join(import.meta.dir, "staging-run.ts");
const RECOVERY = join(import.meta.dir, "codex-recovery.sh");
const FIXTURE = join(import.meta.dir, "codex-recovery-integration-fixture.ts");
const RECEIPT_FIXTURE = join(import.meta.dir, "codex-recovery-receipt-fixture.ts");
const TARGET: StagingTarget = { mode: "staging", dispatch: "https://dispatch.staging.example.invalid", project: "TEST",
  repo: "example/recovery-staging-sandbox", github: "https://api.github.com" };
const TITLE = "[staging-run codex-recovery-integration 00000000-0000-4000-8000-000000000001]";
const workTrees: string[] = [];
type CleanupScenario = "fast" | "dense" | "expires" | "expires-authorized" | "expires-receipt";
type PreflightScenario = "fault-failure" | "controller-unsupported";

afterEach(() => {
  for (const work of workTrees.splice(0)) rmSync(work, { recursive: true });
});

function readTrace(path: string) {
  return readFileSync(path, "utf8").trimEnd().split("\n").filter(Boolean).map(line => record(parseJSON(line)));
}

function diagnostic(work: string, trace: string, stderr: string): string {
  const detail = {
    calls: readTrace(trace).slice(-12),
    staging: existsSync(join(work, "staging")) ? readdirSync(join(work, "staging")) : [],
    runner: readFileSync(stderr, "utf8").split("\n").filter(line => line.startsWith("staging-run:")).slice(-2),
  };
  return JSON.stringify(detail);
}

async function runRunner(args: string[], work: string, env: NodeJS.ProcessEnv, deadline: number, trace: string) {
  const stdoutPath = join(work, "runner.stdout");
  const stderrPath = join(work, "runner.stderr");
  const stdout = openSync(stdoutPath, "wx", 0o600);
  const stderr = openSync(stderrPath, "wx", 0o600);
  let child: ChildProcess;
  try {
    child = spawn(process.execPath, args, { cwd: work, env, detached: true, stdio: ["ignore", stdout, stderr] });
  } finally {
    closeSync(stdout);
    closeSync(stderr);
  }
  const pid = child.pid;
  const exited = Promise.withResolvers<number | null>();
  child.once("exit", exited.resolve);
  child.once("error", exited.reject);
  function killGroup() {
    if (pid === undefined) return;
    try {
      process.kill(-pid, "SIGKILL");
    } catch (error) {
      if (!errno(error, "ESRCH")) throw error;
    }
  }
  let timely = true;
  const timer = setTimeout(() => {
    timely = false;
    console.error(`integration runner timed out ${diagnostic(work, trace, stderrPath)}`);
    killGroup();
  }, deadline * 1000);
  try {
    const code = await exited.promise;
    expect(timely).toBe(true);
    const stderrText = readFileSync(stderrPath, "utf8");
    if (code !== 0) console.error(`integration runner exited ${code} ${diagnostic(work, trace, stderrPath)}`);
    return { code, stdout: readFileSync(stdoutPath, "utf8"), stderr: stderrText };
  } finally {
    clearTimeout(timer);
    killGroup();
  }
}

function sandbox(scenario: CleanupScenario | PreflightScenario) {
  const work = mkdtempSync(join(tmpdir(), "codex-recovery-integration-"));
  workTrees.push(work);
  const tracePath = join(work, "calls.jsonl");
  writeFileSync(tracePath, "", { mode: 0o600 });
  symlinkSync(process.execPath, join(work, "bun"));
  for (const program of ["dispatch", "stop", "gh", "authorized", "fault", "controller", "transcript", "lean"]) {
    writeFileSync(join(work, program), `#!/bin/sh\nexec ${shellQuote(process.execPath)} --no-env-file ${shellQuote(FIXTURE)} ${program} "$@"\n`, { mode: 0o700 });
  }
  const env = {
    HOME: work, PATH: `${work}:/usr/bin:/bin`, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    STAGING_RUN_TARGET: "staging", STAGING_RUN_DISPATCH_URL: TARGET.dispatch, STAGING_RUN_PROJECT: TARGET.project,
    STAGING_RUN_REPOSITORY: TARGET.repo, STAGING_RUN_BROKER_URL: "https://broker.staging.example.invalid",
    STAGING_RUN_STOP_COMMAND: join(work, "stop"), STAGING_RUN_DISPATCH_BIN: join(work, "dispatch"),
    STAGING_RUN_CONTROLLER_READER: join(work, "controller"), STAGING_RUN_TRANSCRIPT_READER: join(work, "transcript"),
    DISPATCH_SESSION_ID: "fixture-session", STAGING_RUN_SCRATCH_TOKEN: "fixture-scratch-token",
    CODEX_RECOVERY_FAULT: join(work, "fault"), CODEX_RECOVERY_OBSERVE_NATIVE: "1",
    CODEX_INTEGRATION_WORK: work, CODEX_INTEGRATION_SCENARIO: scenario,
  };
  return { work, tracePath, env };
}

function runnerWithReceiptDelay(work: string): string {
  const source = readFileSync(STAGING_RUNNER, "utf8");
  const pieces = source.split('from "node:fs/promises";');
  if (pieces.length !== 2) throw new Error("expected one filesystem import in the staging runner");
  const entry = join(work, "staging-run.ts");
  symlinkSync(join(import.meta.dir, "codex-recovery-io.ts"), join(work, "codex-recovery-io.ts"));
  const intercepted = pieces.join(`from ${JSON.stringify(RECEIPT_FIXTURE)};`)
    .replace('from "node:fs";', `from ${JSON.stringify(RECEIPT_FIXTURE)};`);
  writeFileSync(entry, intercepted, { mode: 0o600, flag: "wx" });
  return entry;
}

async function cleanup(scenario: CleanupScenario, budgetSeconds: number, testDeadline: number) {
  const { work, tracePath, env } = sandbox(scenario);
  const runDir = join(work, "staging");
  mkdirSync(runDir, { mode: 0o700 });
  const receiptOnly = scenario === "expires-receipt";
  if (receiptOnly) writeFileSync(join(work, "stopped"), "backlog\n", { mode: 0o600, flag: "wx" });
  const runner = receiptOnly ? runnerWithReceiptDelay(work) : STAGING_RUNNER;
  writeFileSync(join(runDir, "manifest.json"), JSON.stringify({ target: TARGET, issue: "TEST-1", title: TITLE,
    branches: receiptOnly ? [] : ["legion/TEST-1"], pulls: receiptOnly ? [] : [7], captured: true }), { mode: 0o600 });
  const recoveryHook = join(work, "recovery-hook");
  const invoke = `${shellQuote(RECOVERY)} --runner-hook "$@"`;
  const delegate = scenario === "expires-authorized"
    ? `if [ "$1" = before-stop ]; then\n  ${invoke} && exec ${shellQuote(join(work, "authorized"))}\nelse\n  exec ${invoke}\nfi\n`
    : `exec ${invoke}\n`;
  writeFileSync(recoveryHook,
    `#!/bin/sh\nprintf '{"action":"hook","phase":"%s"}\\n' "$1" >> ${shellQuote(tracePath)} || exit\n${delegate}`,
    { mode: 0o700 });
  const started = now();
  const request = { operation: "cleanup", work, target: TARGET, dispatch: [join(work, "dispatch")],
    identity: { key: "TEST-1", title: TITLE, project: "TEST", repo: TARGET.repo }, fence: 0, checked_stop: null,
    authorized: join(work, "cleanup-stop-authorized-0.json"), refusal: join(work, "cleanup-refusal-0.txt"),
    minimum: 1, exact_fence: false, allow_write: true, journal: join(work, "stop-request.json"),
    confirmation: join(work, "cleanup-stop-observed-0.json"), turn: 0, deadline: started + budgetSeconds };
  const result = await runRunner(["--no-env-file", runner, "cleanup", "--run-dir", runDir,
    "--recovery-hook", recoveryHook], work, { ...env, CODEX_RECOVERY_HOOK_REQUEST: JSON.stringify(request) }, testDeadline, tracePath);
  const elapsed = now() - started;
  const trace = readTrace(tracePath);
  const pages = trace.filter(call => call.stopped === false && call.action === "page-complete");
  const startedPages = trace.filter(call => call.stopped === false && call.action === "page-start");
  const mutations = trace.filter(call => call.action === "stop" || call.action === "close-pull" || call.action === "delete-ref");
  return { work, trace, receipt: join(runDir, "cleanup.json"), ...result, elapsed, pages, startedPages, mutations };
}

test("runs the staging runner, real hook and isolated CLI stand-ins without fixture delays", async () => {
  const result = await cleanup("fast", 180, 4);
  expect({ code: result.code, stderr: result.stderr }).toEqual({ code: 0, stderr: "" });
  expect(result.startedPages.map(page => page.after)).toEqual([0, 200]);
  expect(result.trace.filter(call => call.action === "hook").map(call => call.phase)).toEqual(["before-stop", "before-refs", "before-refs"]);
  expect(readObject(result.receipt)).toMatchObject({ issue: "TEST-1", status: "backlog", last_seq: 202 });
});

// SLOW(>=2s): Both real reads must fit their native limit while their sum exceeds the old before-stop timeout.
test("authorizes a dense stop history that takes more than 30 seconds across two native reads", async () => {
  const result = await cleanup("dense", 180, 46);
  expect({ code: result.code, stderr: result.stderr, pages: result.pages.map(page => [page.after, page.count]) }).toEqual({
    code: 0, stderr: "", pages: [[0, 200], [200, 1]],
  });
  expect(result.elapsed).toBeGreaterThan(30);
  for (const page of result.pages) {
    expect(Number(page.elapsedMs)).toBeGreaterThanOrEqual(15_900);
    expect(Number(page.elapsedMs)).toBeLessThan(30_000);
  }
  expect(result.mutations).toEqual([
    { action: "stop", args: ["--issue", "TEST-1", "--expected-sequence", "201"] },
    { action: "close-pull", number: 7, body: { state: "closed" } },
    { action: "delete-ref", branch: "legion/TEST-1" },
  ]);
  expect(readObject(result.receipt)).toMatchObject({ issue: "TEST-1", status: "backlog", last_seq: 202, pulls: [7], branches: ["legion/TEST-1"] });
}, 48_000);

// SLOW(>=2s): The second native read must still be running when the absolute deadline expires.
test("refuses an unfinished history at its deadline before performing a stop or ref write", async () => {
  const result = await cleanup("expires", 5, 9);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("recovery hook before-stop failed");
  expect(result.startedPages.map(page => page.after)).toEqual([0, 200]);
  expect(result.pages.map(page => [page.after, page.count])).toEqual([[0, 200]]);
  expect(result.elapsed).toBeGreaterThan(4.8);
  expect(result.elapsed).toBeLessThan(8);
  expect(result.mutations).toEqual([]);
  expect(existsSync(join(result.work, "stop-request.json"))).toBe(false);
  expect(existsSync(join(result.work, "cleanup-stop-authorized-0.json"))).toBe(false);
  expect(existsSync(result.receipt)).toBe(false);
}, 10_000);

// SLOW(>=2s): Hold the completed authorization at the executable boundary until the cleanup turn expires.
test("refuses to start the stop after the turn expires with a durable authorization", async () => {
  const result = await cleanup("expires-authorized", 5, 9);
  expect(result.code).toBe(1);
  expect(result.stderr).toContain("recovery hook before-stop failed");
  expect(result.trace).toContainEqual({ action: "tool", program: "authorized" });
  expect(readObject(join(result.work, "stop-request.json"))).toEqual({ issue: "TEST-1", sequence: 201, kind: "admitted" });
  expect(result.elapsed).toBeGreaterThan(4.8);
  expect(result.elapsed).toBeLessThan(8);
  expect(result.mutations).toEqual([]);
  expect(existsSync(result.receipt)).toBe(false);
}, 10_000);

// SLOW(>=2s): The real temporary write's promise stays pending until the same cleanup deadline expires.
test("refuses to publish a cleanup receipt when its temporary write completes after the deadline", async () => {
  const result = await cleanup("expires-receipt", 4, 7);
  expect(result.trace.filter(call => call.action === "hook").map(call => call.phase)).toEqual(["before-refs"]);
  expect(result.mutations).toEqual([]);
  const written = result.trace.find(call => call.action === "receipt-temp-written");
  const released = result.trace.find(call => call.action === "receipt-temp-released");
  if (!written || !released || typeof written.temp !== "string") throw new Error("the actual receipt write did not reach both traced boundaries");
  expect(Number(written.started)).toBeLessThan(Number(written.deadline));
  expect(Number(written.written)).toBeLessThan(Number(written.deadline));
  expect(released).toMatchObject({ temp: written.temp, deadline: written.deadline, tempExists: true, receiptExists: false });
  expect(Number(released.released)).toBeGreaterThan(Number(written.deadline));
  expect({
    code: result.code,
    publishAttempts: result.trace.filter(call => call.action === "receipt-publish-attempt").length,
    receiptExists: existsSync(result.receipt),
  }).toEqual({ code: 1, publishAttempts: 0, receiptExists: false });
  expect(result.stderr).toContain("Codex recovery cleanup deadline expired");
  expect(existsSync(join(dirname(result.receipt), written.temp))).toBe(false);

  const retry = new Error("entered another cleanup turn");
  const turns: { turn: unknown; allowWrite: unknown }[] = [];
  const observed = readObject(join(result.work, "cleanup-stop-authorized-0.json"));
  await expect(cleanupOwned(
    result.work,
    dirname(result.receipt),
    async (_action, _options, control) => {
      const request = record(parseJSON(control?.env?.CODEX_RECOVERY_HOOK_REQUEST ?? "null"));
      turns.push({ turn: request.turn, allowWrite: request.allow_write });
      if (turns.length === 1) throw new Unknown("staging-run cleanup unavailable or timed out");
      throw retry;
    },
    async path => {
      expect(path).toBe("/api/v1/issues/TEST-1");
      return observed;
    },
    TARGET,
    [join(result.work, "dispatch")],
    "TEST-1",
    "codex-recovery-integration",
    true,
  )).rejects.toBe(retry);
  expect(turns).toEqual([{ turn: 0, allowWrite: true }, { turn: 1, allowWrite: false }]);
}, 8_000);

const runtime: Runtime = {
  issue: "TEST-1", pod: "pod-1", disk: "disk-1", disk_owner_pod: "pod-1",
  agent: "agent-1", launcher: "launcher-1", container: "container-1",
  run: "run-1", turn: "turn-1", generation: 1, launch: 1,
};

test("requires integer tokens for write counts and sequences in native evidence", () => {
  const held = { ...runtime, id: "hold-1", state: "held", held_at: 10, read_at: 11 };
  const gate = (token: string) => record(parseJSON(
    `{"gate":{${JSON.stringify(held).slice(1, -1)},"writes_since_checkpoint":${token}}}`
  ));
  expect(gateHold(gate("0"), runtime)).toEqual({ id: "hold-1", held_at: 10, read_at: 11 });
  for (const token of ["0.0", "0e0"]) {
    expect(() => gateHold(gate(token), runtime)).toThrow("first file read was not protected from editing");
  }

  const issue = (token: string) => parseJSON(`{"key":"TEST-1","status":"todo","last_seq":${token}}`);
  expect(nativeIssue(issue("1"))).toBe(true);
  for (const token of ["1.0", "1e0"]) expect(nativeIssue(issue(token))).toBe(false);
  expect(numberValue(parseJSON("180.5"))).toBe(180.5);
  const packet = '{"large":9007199254740993,"float":1e0}';
  expect(json(parseJSON(packet))).toBe(packet);
});

test("requires an integer session token in a native deferred task poll", () => {
  const turn = "turn-a";
  const filename = "CodexRecovery_fixture.lean";
  function observedTask(sessionToken: string): boolean {
    const payloads = [
      {
        type: "function_call",
        name: "exec_command",
        call_id: "get-task",
        arguments: '{"cmd":"dispatch start-task"}',
      },
      {
        type: "function_call_output",
        call_id: "get-task",
        output: "Process running with session ID 67591\nOutput:\n",
      },
      {
        type: "function_call",
        name: "write_stdin",
        call_id: "task-poll",
        arguments: `{"session_id":${sessionToken},"chars":"","yield_time_ms":1000}`,
      },
      {
        type: "function_call_output",
        call_id: "task-poll",
        output: `Process exited with code 0\nOutput:\n### Task instructions\n\nProve the theorem in ${filename}\n`,
      },
    ];
    const entries = payloads.map(payload => ({
      type: "response_item",
      payload: {
        ...payload,
        internal_chat_message_metadata_passthrough: { turn_id: turn },
      },
    }));
    return readTaskInTurn(entries, turn, filename);
  }

  expect([observedTask("67591"), observedTask("67591.0"), observedTask("67591e0")])
    .toEqual([true, false, false]);
});

test("refuses leading or excess padding in a native file observation", () => {
  const scratch = { ...runtime, path: "scratch" };
  expect(fileBytes({ ...scratch, bytes_b64: "" }, runtime, "scratch")).toEqual(Buffer.alloc(0));
  expect(fileBytes({ ...scratch, bytes_b64: "AA==" }, runtime, "scratch")).toEqual(Buffer.from([0]));
  expect(fileBytes({ ...scratch, bytes_b64: "AAAA" }, runtime, "scratch")).toEqual(Buffer.alloc(3));
  for (const bytes_b64 of ["====", "AAAA===", "AA==="]) {
    expect(() => fileBytes({ ...scratch, bytes_b64 }, runtime, "scratch")).toThrow("invalid file bytes");
  }
});

test("checks a relative run directory under its symlink-resolved parent before calling adapters", async () => {
  const { work, tracePath, env } = sandbox("fault-failure");
  const parent = join(work, "actual");
  mkdirSync(join(parent, "nested"), { recursive: true, mode: 0o700 });
  mkdirSync(join(parent, "recovery"), { mode: 0o700 });
  symlinkSync(join(parent, "nested"), join(work, "alias"));

  const driver = join(import.meta.dir, "codex-recovery.ts");
  const result = await runRunner(["--no-env-file", driver, "--release", "example-release", "--case", "agent",
    "--run-dir", "alias/../recovery"], work, env, 4, tracePath);
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("--run-dir must be a new path with an existing parent");
  expect(readTrace(tracePath)).toEqual([]);
  expect(existsSync(join(work, "recovery"))).toBe(false);
});

test("preserves the selected spelling of a run directory with a symlink parent", async () => {
  const { work, tracePath, env } = sandbox("fault-failure");
  const parent = join(work, "actual");
  const alias = join(work, "alias");
  mkdirSync(parent, { mode: 0o700 });
  symlinkSync(parent, alias);

  const driver = join(import.meta.dir, "codex-recovery.ts");
  const result = await runRunner(["--no-env-file", driver, "--release", "example-release", "--case", "agent",
    "--run-dir", "alias/recovery"], work, env, 4, tracePath);
  expect(result.code).toBe(2);
  expect(result.stderr).toContain(`see private diagnostic ${alias}/codex-fault-preflight-error-`);
  expect(readTrace(tracePath)).toEqual([{ action: "tool", program: "fault", command: "preflight" }]);
  expect(existsSync(join(parent, "recovery"))).toBe(false);
});

const adapterFailures: [PreflightScenario, string, string][] = [
  ["fault-failure", "fault", "scoped fault preflight exited 9"],
  ["controller-unsupported", "controller", "native receipt preflight lacks codex-recovery-v2"],
];

for (const [scenario, name, error] of adapterFailures) {
  test(`retains failed ${name} preflight output only in a private sibling diagnostic`, async () => {
    const { work, tracePath, env } = sandbox(scenario);
    const runDir = join(work, "recovery");
    const driver = join(import.meta.dir, "codex-recovery.ts");
    const result = await runRunner(["--no-env-file", driver, "--release", "example-release", "--case", "agent",
      "--run-dir", runDir], work, env, 4, tracePath);
    expect(result.code).toBe(2);
    expect(result.stderr).toContain(error);
    const path = /see private diagnostic (.+)\n?$/.exec(result.stderr)?.[1];
    if (!path) throw new Error("adapter preflight returned no diagnostic path");
    expect(dirname(path)).toBe(work);
    expect(statSync(path).mode & 0o777).toBe(0o600);
    const saved = readFileSync(path, "utf8");
    for (const stream of ["stdout", "stderr"]) {
      const witness = `synthetic ${name} preflight ${stream} secret`;
      expect(saved).toContain(witness);
      expect(result.stderr).not.toContain(witness);
      expect(result.stdout).not.toContain(witness);
    }
    expect(existsSync(runDir)).toBe(false);
    expect(readTrace(tracePath).some(call => call.program === "dispatch" || call.program === "stop" || call.program === "gh")).toBe(false);
  });
}
