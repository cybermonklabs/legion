import type { ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { constants, tmpdir } from "node:os";
import { join } from "node:path";
import {
  call, check, equal, Failure, readObject, record, records, runCommand, shellQuote, startProcess, Unknown,
  type Environment,
} from "./codex-recovery-io.ts";
import { isFile, type RecoveryCase } from "./codex-recovery-evidence.ts";
import type { SelfTestPart } from "./codex-recovery.ts";

const PARTS = 8;
const FIXTURE = join(import.meta.dir, "codex-recovery-fixture.ts");
type Cleanup = "restored" | "partial" | "refused" | "uncreated";
type Probe = [caseName: RecoveryCase | null, fault: string, status: number, want: string, clean?: Cleanup, omit?: string];
const probes: Probe[] = [
  ["agent", "early-commit", 1, "initial checkpoint is missing from the uncommitted worktree changes"],
  ["agent", "missing-worktree", 2, "missing independent worktree inventory"],
  ["agent", "preexisting-resumed-turn", 1, "resumed native turn started before the interruption"],
  ["agent", "lost-create", 2, "staging-run create exited 9", "partial"],
  ["agent", "earlier-reopen", 2, "reopened after its confirmed stop", "refused"],
  ["agent", "newer-stopped-history", 0, "ok agent EXAMPLE-1"],
  ["agent", "receipt-without-authorization", 2, "receipt does not match its authorized stopped observation"],
  ["agent", "proxy-unavailable", 2, "could not bind a local socket for the staging Dispatch proxy", "uncreated"],
  ["agent", "missing-adapter", 2, "CODEX_RECOVERY_FAULT", "uncreated", "CODEX_RECOVERY_FAULT"],
  ["agent", "adapter", 2, "native receipt preflight lacks", "uncreated"],
  ["agent", "lean-unavailable", 2, "Lean preflight exited 1", "uncreated"],
  ["agent", "wrong-cause", 1, "interruption cause"],
  ["replacement", "wrong-cause", 1, "interruption cause"],
  ["replacement", "concurrent-eviction", 1, "Pod was disrupted outside the planned replacement"],
  ["agent", "late-gate", 1, "first file read was not protected"],
  ["replacement", "loss-and-thread", 1, "conversation changed"],
  ["agent", "stop-duplicate", 1, "duplicate completion at stopped"],
  ["agent", "stop-append", 0, "ok agent EXAMPLE-1"],
  ["agent", "stop-open-slot", 2, "recovery task slots are still open"],
  ["agent", "native-slot-key", 0, "ok agent EXAMPLE-1"],
  [null, "stop-during-cleanup", 2, "interrupted by signal"],
  ["agent", "default-elan", 0, "ok agent EXAMPLE-1"],
  ["agent", "deferred-task-failed", 2, "missing original Dispatch task reply"],
  ["agent", "deferred-task-background", 2, "missing original Dispatch task reply"],
  ["agent", "wrong-disk", 1, "disk changed during an in-place restart"],
  ["agent", "wrong-pod", 1, "Pod changed during an in-place restart"],
  ["launcher", "wrong-disk", 1, "disk changed during an in-place restart"],
  ["launcher", "wrong-pod", 1, "Pod changed during an in-place restart"],
  ["container", "wrong-disk", 1, "disk changed during an in-place restart"],
  ["container", "wrong-pod", 1, "Pod changed during an in-place restart"],
  ["replacement", "wrong-disk", 1, "replacement kept the old disk"],
  ["replacement", "wrong-pod", 1, "replacement kept the old Pod"],
  ["agent", "no-restart", 1, "agent identity did not restart"],
  ["launcher", "no-restart", 1, "launcher identity did not restart"],
  ["container", "no-restart", 1, "container identity did not restart"],
  ["agent", "missing-bytes", 2, "missing file bytes"],
  ["agent", "changed-bytes", 1, "unfinished Lean bytes changed"],
  ["agent", "fresh-conversation", 1, "conversation changed"],
  ["agent", "lost-history", 1, "conversation history changed at resumed"],
  ["agent", "lost-task-content", 1, "conversation history changed at resumed"],
  ["agent", "wrong-task-call", 2, "missing original Dispatch task reply in the native Codex turn"],
  ["agent", "stale-launch", 1, "stale launch in resumed runtime"],
  ["agent", "missing-observation", 2, "missing resumed Codex runtime observation"],
  ["agent", "wrong-disk-owner", 2, "resumed disk is not bound to its owning Pod UID"],
  ["agent", "missing-turn", 2, "missing resumed native Codex turn"],
  ["agent", "early-edit", 1, "first file read was not protected"],
  ["agent", "wrong-phase", 2, "wrong issue, release or phase in resumed"],
  ["agent", "wrong-issue", 2, "wrong issue, release or phase in resumed"],
  ["agent", "stale-completion", 1, "stale launch in completed completion"],
  ["agent", "native-error", 1, "completed native Codex turn has no single successful end"],
  ["agent", "duplicate-completion", 1, "duplicate completion at later"],
  ["agent", "duplicate-recreated-task", 1, "duplicate completion at later"],
  ["agent", "unattributed-run", 2, "unattributed report acceptance in later event history"],
  ["agent", "event-gap", 2, "incomplete or wrong-issue later event history"],
  ["agent", "unfinished-proof", 1, "contains an unfinished proof"],
  ["agent", "lean-failure", 1, "Lean proof verification exited 1"],
  ["agent", "interrupt-failure", 2, "scoped recovery interrupt exited 9"],
  ["agent", "stale-runner-lock", 2, "staging-run capture exited 9"],
  ["agent", "deferred-task-read", 0, "ok agent EXAMPLE-1"],
  ["agent", "partial-create", 2, "staging-run create exited 9", "partial"],
  ["replacement", "missing-origin", 2, "missing origin observation"],
  ["replacement", "dirty-checkpoint", 1, "worktree has unpushed edits before planned replacement"],
  ["replacement", "wrong-head", 1, "pushed commit was not recovered"],
  ["replacement", "scratch-contradictory", 2, "missing file bytes"],
  ["replacement", "scratch-unobserved", 2, "missing file bytes"],
  ["replacement", "scratch-survived", 1, "unpushed scratch edit survived"],
  ["agent", "late-reopen", 2, "reopened after its confirmed stop"],
  ["agent", "late-close", 0, "ok agent EXAMPLE-1"],
  ["agent", "stale-stopped-workflow", 2, "final census read an older workflow revision"],
  ["agent", "conflicting-stop-authorization", 2, "stopped event history changed the observed prefix"],
  ["agent", "conflicting-stopped-workflow", 2, "final census workflow contradicts its stop history"],
  ["agent", "reopen-during-census", 2, "reopened after its confirmed stop"],
  ["agent", "stopped-history-regressed", 2, "final census did not confirm the newest observed issue revision"],
  ["agent", "lost-cleanup-reply-stale", 2, "final census did not confirm the newest observed issue revision"],
  ["agent", "lost-cleanup-reply-latest", 0, "ok agent EXAMPLE-1"],
  ["agent", "lost-cleanup-reply-prefix", 2, "stopped event history changed the observed prefix"],
  ["agent", "cleanup-history-prefix", 2, "stopped event history changed the observed prefix"],
  ["agent", "lost-cleanup-reply-close", 0, "ok agent EXAMPLE-1"],
  [null, "none", 0, "ok replacement EXAMPLE-4"],
  ["agent", "first-stopped-receipt", 2, "stopped workflow contradicts the verified completion"],
  ["agent", "capture-workflow-advance", 0, "ok agent EXAMPLE-1"],
];

export async function testSignalDuringSpawn(): Promise<void> {
  const launched: { child?: ChildProcess } = {};
  try {
    const argv = [process.execPath, "--no-env-file", FIXTURE, "signal-child"];
    await call(argv, "signal control", 2, { scoped: true }, async (command, options) => {
      const child = await startProcess(command, options);
      launched.child = child;
      const arrived = Promise.withResolvers<void>();
      process.once("SIGTERM", arrived.resolve);
      process.kill(process.pid, "SIGTERM");
      await arrived.promise;
      return child;
    }).then(() => { throw new Failure("self-test startup signal allowed the operation to finish"); }, (error: unknown) => {
      if (!(error instanceof Unknown)) throw error;
      check(error.message === `interrupted by signal ${constants.signals.SIGTERM}`, "self-test lost the startup signal");
    });
    check(launched.child?.signalCode === "SIGKILL", "self-test startup interruption left the command running");
  } finally {
    const { child } = launched;
    if (child && child.exitCode === null && child.signalCode === null) {
      const exited = Promise.withResolvers<void>();
      child.once("exit", () => exited.resolve());
      child.kill("SIGKILL");
      const timer = setTimeout(() => exited.reject(new Failure("self-test could not reap its interrupted command")), 5_000);
      try {
        await exited.promise;
      } finally {
        clearTimeout(timer);
      }
    }
  }
  console.log("ok self-test signal during process creation");
}

function fixtureCommands(root: string): Environment {
  const realBun = shellQuote(process.execPath);
  const responder = shellQuote(FIXTURE);
  for (const name of ["bun", "lean", "fault", "controller", "transcript", "stop", "dispatch"]) {
    const delegate = name === "bun" ? `
case "$1" in
  --no-env-file) entry=\${2-} ;;
  *) entry=$1 ;;
esac
case "$entry" in
  */codex-recovery.ts|codex-recovery.ts)
    if [ "\${FIXTURE_FAULT-}" = proxy-unavailable ]; then
      exec ${realBun} --preload ${responder} "$@"
    fi
    exec ${realBun} "$@" ;;
esac
` : "";
    writeFileSync(join(root, name), `#!/bin/sh\n${delegate}exec ${realBun} --no-env-file ${responder} ${name} "$@"\n`, { mode: 0o700 });
  }
  return {
    PATH: `${root}:/bin:/usr/bin`, CODEX_RECOVERY_FAULT: join(root, "fault"), CODEX_RECOVERY_SETTLE_SECONDS: "1",
    STAGING_RUN_TARGET: "staging", STAGING_RUN_PROJECT: "EXAMPLE", STAGING_RUN_REPOSITORY: "example/recovery-staging-sandbox",
    STAGING_RUN_DISPATCH_URL: "https://dispatch.staging.example", STAGING_RUN_BROKER_URL: "https://broker.staging.example",
    STAGING_RUN_CONTROLLER_READER: join(root, "controller"), STAGING_RUN_TRANSCRIPT_READER: join(root, "transcript"),
    STAGING_RUN_STOP_COMMAND: join(root, "stop"), STAGING_RUN_DISPATCH_BIN: join(root, "dispatch"),
    DISPATCH_SESSION_ID: "fixture-proven-session", DISPATCH_TOKEN: "fixture-ambient-token", STAGING_RUN_SCRATCH_TOKEN: "fixture-scratch-token",
  };
}

async function runProbe(script: string, root: string, env: Environment, [caseName, fault, status, want, clean = "restored", omit]: Probe): Promise<string> {
  const fixture = join(root, `fixture-${caseName ?? "all"}-${fault}`);
  mkdirSync(fixture);
  if (fault === "lean-unavailable") writeFileSync(join(fixture, "lean-unavailable"), "");
  if (fault === "default-elan") {
    writeFileSync(join(fixture, "expect-elan"), "");
    mkdirSync(join(fixture, ".elan"));
    writeFileSync(join(fixture, ".elan", "toolchain-ready"), "");
  }
  const childEnv: Environment = { ...env, HOME: fixture, FIXTURE_ROOT: fixture, FIXTURE_FAULT: fault };
  if (omit) delete childEnv[omit];
  const runDir = join(fixture, "run");
  const args = [script, "--release", "example-release", "--run-dir", runDir];
  if (caseName) args.push("--case", caseName);
  const run = await runCommand(args, 30, { env: childEnv }, undefined, null);
  const output = Buffer.concat([run.stdout, run.stderr]).toString();
  const work = caseName ? join(runDir, caseName) : runDir;
  if (fault === "loss-and-thread") check(output.includes("lost unfinished file") && output.includes("lost unpushed scratch"),
    `self-test ${fault}: did not report the file and scratch loss\n${output}`);
  if (fault === "scratch-contradictory" || fault === "scratch-unobserved") {
    check(record(readObject(join(work, "resumed-files.json")).scratch).state === "unavailable" && !output.includes("lost unpushed scratch"),
      `self-test ${fault}: reported unverified scratch loss\n${output}`);
  }
  check(run.code === status && output.includes(want), `self-test ${caseName ?? "all"} ${fault}: expected exit ${status} and '${want}', got ${run.code}\n${output}`);
  if (fault === "interrupt-failure") {
    const logs = readdirSync(work).filter(name => /^fault-.*-interrupt\.log$/.test(name));
    const diagnostic = "private fixture interruption diagnostic";
    check(logs.length === 1 && readFileSync(join(work, logs[0]), "utf8").includes(diagnostic) && !output.includes(diagnostic),
      "self-test interruption diagnostics escaped the private log or were lost");
  }
  if (fault === "lost-create") {
    const proof = readObject(join(work, "reconciled-create.json"));
    check(record(record(proof.event).actor).id === env.DISPATCH_SESSION_ID && record(proof.issue).last_seq === 1,
      "self-test lost-create did not reconcile the untouched issue");
  }
  const lostReply = fault.startsWith("lost-cleanup-reply-");
  if (lostReply || ["late-reopen", "late-close", "stale-stopped-workflow", "conflicting-stop-authorization", "conflicting-stopped-workflow",
    "reopen-during-census", "stopped-history-regressed", "cleanup-history-prefix", "first-stopped-receipt", "capture-workflow-advance"].includes(fault)) {
    const receipt = readObject(join(work, "staging", "cleanup.json"));
    const revision = ["stale-stopped-workflow", "capture-workflow-advance"].includes(fault) ? 5 : 4;
    check(equal([receipt.issue, receipt.status, receipt.last_seq, receipt.pulls, receipt.branches], ["EXAMPLE-1", "backlog", revision, [], []])
      && isFile(join(work, "stop-request.json")) && !readdirSync(work).some(name => /^cleanup-retry-.*\.log$/.test(name)),
      `self-test ${fault}: final census changed the cleanup operation`);
    if (fault === "capture-workflow-advance") check(readObject(join(work, "stop-request.json")).sequence === 4,
      "self-test cleanup did not honor the advanced native revision");
    if (lostReply) check(readObject(join(work, "cleanup-retry-issue-1.json")).last_seq === 5,
      `self-test ${fault}: did not read revision 5 while reconciling cleanup`);
    if (status === 0) check(readObject(join(work, "result.json")).stopped_event_sequence === 5,
      `self-test ${fault}: final census missed native revision 5`);
    if (fault === "conflicting-stop-authorization") {
      const history = readObject(join(work, "cleanup-history.json"));
      const original = records(history.events)[3];
      const changed = records(record(history.refusal).events)[3];
      check(original.seq === changed.seq && changed.seq === receipt.last_seq
        && record(original.payload).status === receipt.status && receipt.status === "backlog"
        && changed.type === "issue.closed" && record(changed.payload).status === "done",
        "self-test conflicting stop did not rewrite the authorized stop event");
    }
  }
  if (fault === "first-stopped-receipt") {
    const stopped = join(work, "stopped");
    const first = readObject(join(stopped, "workflow-before.json"));
    check(first.revision === 4 && record(records(first.attempts)[0].report).id === "receipt-b" && !existsSync(join(stopped, "workflow-after.json")),
      "self-test first stopped receipt did not refuse the contradictory first read");
  }
  if (status && existsSync(runDir)) check(!readdirSync(runDir).some(label => isFile(join(runDir, label, "result.json"))),
    `self-test ${fault}: refusal wrote a passing result`);
  const statePath = join(fixture, "state.json");
  if (clean === "uncreated") check(!existsSync(statePath) && !existsSync(runDir), `self-test ${fault}: preflight allowed a staging side effect`);
  else if (clean === "refused") check(readObject(statePath).restored && !existsSync(join(work, "stop-request.json"))
    && !existsSync(join(work, "staging", "cleanup.json")), "self-test earlier reopen allowed the stop or cleanup receipt");
  else {
    const state = readObject(statePath);
    check(state.state === "cleaned" && (clean === "partial" || state.restored === true), `self-test ${fault}: scoped fault or issue was left in place`);
    if (!caseName && fault === "stop-during-cleanup") check(state.serial === 1 && !existsSync(join(runDir, "launcher")),
      "self-test stop during teardown: started a second case");
    else if (!caseName) {
      for (const label of ["agent", "launcher", "container", "replacement"]) {
        const result = readObject(join(runDir, label, "result.json"));
        check(output.includes(`ok ${label} `) && result.case === label, `self-test all: missing passing ${label} case`);
      }
      check(state.serial === 4, "self-test all: the cases did not use four independent issues");
    }
  }
  return `ok self-test ${caseName ?? "all"} ${fault}`;
}

export async function selfTest(script: string, part?: SelfTestPart): Promise<void> {
  if (part === undefined || part === "stop-during-cleanup") await testSignalDuringSpawn();
  const root = mkdtempSync(join(tmpdir(), "codex-recovery-self-test-"));
  try {
    const env = fixtureCommands(root);
    const selected: Probe[] = [];
    async function reportProbes() {
      const slots = selected.map(() => Promise.withResolvers<{ result: string } | { error: unknown }>());
      let next = 0;
      async function worker() {
        while (next < selected.length) {
          const index = next++;
          try {
            slots[index].resolve({ result: await runProbe(script, root, env, selected[index]) });
          } catch (error) {
            slots[index].resolve({ error });
          }
        }
      }
      const workers = Promise.all([worker(), worker()]);
      try {
        for (const slot of slots) {
          const outcome = await slot.promise;
          if ("error" in outcome) throw outcome.error;
          console.log(outcome.result);
        }
      } finally {
        await workers;
        selected.length = 0;
      }
    }
    let index = 0;
    for (const probe of probes) {
      const [caseName, fault] = probe;
      if (caseName === null) {
        const selectedPart = fault === "none" ? "all-cases" : fault;
        if (part === undefined || part === selectedPart) {
          await reportProbes();
          console.log(await runProbe(script, root, env, probe));
        }
      } else {
        const selectedPart = String(index++ % PARTS + 1);
        if (part === undefined || part === selectedPart) selected.push(probe);
      }
    }
    await reportProbes();
  } finally {
    rmSync(root, { recursive: true });
  }
}
