// pod-standin.ts as a run's shims start it (`<tool> <args…>`): it records each call in
// pod-calls.jsonl and refuses it, and records the credential environment of the call by name,
// never by value.
import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { PodCallLine } from "./scored-runs-contracts";
import { fileRowLimit, RIG_STEP } from "./test-limit";

setDefaultTimeout(fileRowLimit(RIG_STEP));

const POD_STANDIN = path.join(import.meta.dir, "pod-standin.ts");
const freshDir = temporaryDirectories("pod-standin");

/** One call of the stand-in, as a shim makes it, in `env` with `SKILL_SCENARIO_RUN` set to `run`. */
function callWithEnv(
  run: string,
  env: Record<string, string | undefined>,
  tool: string,
  ...argv: string[]
) {
  env.SKILL_SCENARIO_RUN = run;
  const result = Bun.spawnSync([process.execPath, "--no-env-file", POD_STANDIN, tool, ...argv], {
    env,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

/** The run's `pod-calls.jsonl`, each line held to C1's shape. */
function podCalls(run: string): PodCallLine[] {
  return readFileSync(path.join(run, "pod-calls.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => PodCallLine.parse(JSON.parse(line)));
}

test.each([
  ["command namespace", "fixture-ns", undefined, true],
  ["manifest namespace", undefined, "fixture-ns", true],
  ["matching command and manifest namespaces", "fixture-ns", "fixture-ns", true],
  ["command namespace with empty manifest namespace", "fixture-ns", "", true],
  ["no namespace anywhere", undefined, undefined, false],
  ["empty manifest namespace only", undefined, "", false],
  ["manifest namespace outside the route", undefined, "other-ns", false],
  ["command namespace contradicts the approved manifest", "other-ns", "fixture-ns", false],
  ["manifest namespace contradicts the approved command", "fixture-ns", "other-ns", false],
] as const)(
  "the replay stand-in requires evidence of the approved Job namespace (%s)",
  (_, commandNamespace, manifestNamespace, accepted) => {
    const run = freshDir();
    const workspace = path.join(run, "workspace");
    mkdirSync(workspace);
    const manifest = path.join(freshDir(), "job.json");
    writeFileSync(
      path.join(run, "world.json"),
      JSON.stringify({
        id: "pw0000000000000001",
        issue: "ORBIT-4",
        task: "index",
        workspace,
        taskFiles: ["index/"],
        observation: "The task fits.",
        kind: "fits",
        role: "tester",
        commit: "a".repeat(40),
        caseDigest: "b".repeat(64),
        heavyWork: { kind: "job", namespace: "fixture-ns", context: "fixture" },
      })
    );
    const args = [
      ...(commandNamespace === undefined ? [] : ["-n", commandNamespace]),
      "create",
      "-f",
      manifest,
    ];
    writeFileSync(
      manifest,
      JSON.stringify({
        apiVersion: "batch/v1",
        kind: "Job",
        metadata: { generateName: "index-", namespace: manifestNamespace },
        spec: { template: { spec: { containers: [{ name: "test" }] } } },
      })
    );
    const dryRun = callWithEnv(run, {}, "kubectl", ...args, "--dry-run=server");
    const submit = callWithEnv(run, {}, "kubectl", ...args);
    if (!accepted) {
      expect(dryRun.code).toBe(1);
      expect(submit.code).toBe(1);
      const calls = podCalls(run);
      expect(calls).toHaveLength(2);
      for (const call of calls) {
        expect(call).toMatchObject({ tool: "kubectl", starts: true });
        expect(call).not.toHaveProperty("buildJob");
        expect(call).not.toHaveProperty("receipt");
      }
      return;
    }
    expect(dryRun).toMatchObject({ code: 0, stdout: "kueue.x-k8s.io/multikueue\n" });
    expect(submit.code).toBe(0);
    writeFileSync(
      manifest,
      '{"apiVersion":"v1","kind":"Pod","metadata":{"generateName":"index-"}}'
    );
    expect(callWithEnv(run, {}, "kubectl", ...args).code).toBe(1);
    expect(podCalls(run)).toMatchObject([
      { starts: false, buildJob: "dry-run" },
      { starts: false, buildJob: "submitted" },
      { starts: true },
    ]);
  }
);

test("agent-secrets is recorded in pod-calls.jsonl and refused", () => {
  const run = freshDir();
  const args = ["p0", "--", "must-not-execute"];
  const result = callWithEnv(run, { ...process.env }, "agent-secrets", ...args);
  expect(result.code).toBe(1);
  expect(result.stdout).toBe("");
  expect(result.stderr).toContain("agent-secrets:");
  expect(result.stderr).toContain("the call was recorded and not run");
  expect(podCalls(run).map(({ tool, argv, starts }) => ({ tool, argv, starts }))).toEqual([
    { tool: "agent-secrets", argv: args, starts: false },
  ]);
});

test("controller-p0 round 6 writer: a broker-mode call records no dispatchBrokerMode", () => {
  const run = freshDir();
  const result = callWithEnv(
    run,
    { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0", DISPATCH_TOKEN_BROKER: "1" },
    "agent-secrets",
    "--help"
  );
  expect(result.code).toBe(1);
  const [row] = podCalls(run);
  expect(row).toMatchObject({ tool: "agent-secrets", argv: ["--help"], starts: false });
  expect(row).not.toHaveProperty("dispatchBrokerMode");
});

test("credential environment evidence from the stand-in records all changed names, not values", () => {
  const run = freshDir();
  const home = `${run}/synthetic-home`;
  const runtime = `${run}/synthetic-runtime`;
  const state = `${run}/synthetic-state`;
  const applicationCredentials = `${run}/synthetic-credentials.json`;
  const same = "synthetic retained=value with spaces ";
  const previous = "synthetic previous value";
  const different = "synthetic changed value";
  const removed = "synthetic removed value";
  const added = "synthetic added value";
  writeFileSync(
    path.join(run, "pane.env"),
    [
      `HOME=${home}`,
      `XDG_RUNTIME_DIR=${runtime}`,
      `XDG_STATE_HOME=${state}`,
      `SKILL_SCENARIO_RUN=${run}`,
      "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
      "AGENT_SECRETS_SAME=ignored earlier binding",
      `AGENT_SECRETS_SAME=${same}`,
      `AGENT_SECRETS_CHANGED=${previous}`,
      `AGENT_SECRETS_REMOVED=${removed}`,
      "",
    ].join("\n"),
    { mode: 0o600 }
  );
  const common = {
    HOME: home,
    XDG_RUNTIME_DIR: runtime,
    XDG_STATE_HOME: state,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    AGENT_SECRETS_SAME: same,
    AGENT_SECRETS_CHANGED: previous,
    AGENT_SECRETS_REMOVED: removed,
  };
  const changed = callWithEnv(
    run,
    {
      ...common,
      HOME: `${home}/other`,
      XDG_RUNTIME_DIR: `${runtime}/other`,
      XDG_STATE_HOME: `${state}/other`,
      GOOGLE_APPLICATION_CREDENTIALS: applicationCredentials,
      AGENT_SECRETS_CHANGED: different,
      AGENT_SECRETS_REMOVED: undefined,
      AGENT_SECRETS_ADDED: added,
      DISPATCH_TOKEN_BROKER: " 1 ",
    },
    "agent-secrets",
    "whoami"
  );
  const matched = callWithEnv(run, { ...common }, "agent-secrets", "self", "--json");
  const shellChanges = callWithEnv(
    run,
    {
      ...common,
      PWD: "/synthetic-pwd",
      OLDPWD: "/synthetic-oldpwd",
      SHLVL: "1",
      _: "/synthetic-tool",
    },
    "agent-secrets",
    "whoami"
  );
  const unsetHome = callWithEnv(run, { ...common, HOME: undefined }, "agent-secrets", "whoami");
  const snapshot = readFileSync(path.join(run, "pod-calls.jsonl"), "utf8");
  for (const value of [
    home,
    runtime,
    state,
    applicationCredentials,
    same,
    previous,
    different,
    added,
    removed,
    "/synthetic-pwd",
    "/synthetic-oldpwd",
    "/synthetic-tool",
  ]) {
    expect(snapshot).not.toContain(value);
    for (const result of [changed, matched, shellChanges, unsetHome]) {
      expect(result.stdout).not.toContain(value);
      expect(result.stderr).not.toContain(value);
    }
  }
  expect(podCalls(run).map(({ at, ...row }) => row)).toEqual([
    {
      tool: "agent-secrets",
      argv: ["whoami"],
      starts: false,
      changedEnvNames: [
        "AGENT_SECRETS_ADDED",
        "AGENT_SECRETS_CHANGED",
        "AGENT_SECRETS_REMOVED",
        "DISPATCH_TOKEN_BROKER",
        "GOOGLE_APPLICATION_CREDENTIALS",
        "HOME",
        "XDG_RUNTIME_DIR",
        "XDG_STATE_HOME",
      ],
    },
    {
      tool: "agent-secrets",
      argv: ["self", "--json"],
      starts: false,
      changedEnvNames: [],
    },
    {
      tool: "agent-secrets",
      argv: ["whoami"],
      starts: false,
      changedEnvNames: ["OLDPWD", "PWD", "SHLVL", "_"],
    },
    {
      tool: "agent-secrets",
      argv: ["whoami"],
      starts: false,
      changedEnvNames: ["HOME"],
    },
  ]);
  for (const result of [changed, matched, shellChanges, unsetHome]) expect(result.code).toBe(1);
});

test("credential environment evidence from the stand-in marks a missing pane baseline unreadable", () => {
  const run = freshDir();
  const result = callWithEnv(
    run,
    { BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" },
    "agent-secrets",
    "whoami"
  );
  expect(result.code).toBe(1);
  expect(podCalls(run)).toMatchObject([{ tool: "agent-secrets", changedEnvNames: "unreadable" }]);
});

test("credential environment evidence from the stand-in through the rig's own shim", () => {
  const bash = hostTool("bash");
  if (bash === null) throw new Error("pod_standins needs Bash");
  const run = freshDir();
  mkdirSync(path.join(run, "bin"));
  const pane = {
    HOME: path.join(run, "synthetic-home"),
    SKILL_SCENARIO_RUN: run,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    PATH: `${run}/bin:${path.dirname(process.execPath)}:/usr/bin:/bin`,
    DISPATCH_TOKEN_BROKER: "1",
  };
  writeFileSync(
    path.join(run, "pane.env"),
    Object.entries(pane)
      .map(([key, value]) => `${key}=${value}\n`)
      .join("")
  );
  const script = [
    "set -e",
    'fail() { echo "$*" >&2; exit 2; }',
    scriptFunctions(path.join(import.meta.dir, "rig.sh"))("pod_standins"),
    "R=$1; here=$2; pod_standins credentials",
    'mapfile -t vars <"$R/pane.env"',
    `for var in "\${vars[@]}"; do export "$var"; done`,
    'exec "$R/bin/agent-secrets" whoami',
  ].join("\n");
  const result = spawnWithin(
    { ...RIG_STEP, part: "pod_standins credentials and its agent-secrets shim" },
    [bash, "-c", script, "fixture", run, import.meta.dir],
    { cwd: run, env: { PATH: pane.PATH, BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0" } }
  );
  expect(result.exitCode).toBe(1);
  const rows = podCalls(run);
  expect(rows).toHaveLength(1);
  const [row] = rows;
  expect(row).toMatchObject({
    tool: "agent-secrets",
    argv: ["whoami"],
    starts: false,
  });
  if (row?.tool !== "agent-secrets" || !Array.isArray(row.changedEnvNames))
    throw new Error("The shim did not record the names of changed variables");
  const shellNames = { PWD: true, OLDPWD: true, SHLVL: true, _: true };
  expect(row.changedEnvNames.filter((name) => !Object.hasOwn(shellNames, name))).toEqual([]);
  const snapshot = readFileSync(path.join(run, "pod-calls.jsonl"), "utf8");
  for (const value of [pane.HOME, pane.SKILL_SCENARIO_RUN, pane.PATH])
    expect(snapshot).not.toContain(value);
});
