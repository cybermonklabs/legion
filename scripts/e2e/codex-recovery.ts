import { accessSync, constants, lstatSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, statSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { basename, dirname, isAbsolute, join, resolve } from "node:path";
import {
  adapterJSON, call, check, equal, errno, Failure, interrupts, list, message, named, nonce, now, pause, readObject,
  record, require, shellQuote, Unknown, writeJSON,
} from "./codex-recovery-io.ts";
import {
  acceptedEvents, CASES, captureEvidence, censusAfterStop, checkHistory, compileLean, escapeRegex, fileBytes, full,
  gateHold, isFile, PROTOCOL, reportFor, resumedFiles, supersets, THEOREM, verifyInterruption, verifyLean,
  type CleanupHistory, type Evidence, type RecoveryCase, type Runtime,
} from "./codex-recovery-evidence.ts";
import {
  adapterEnvironment, cleanupOwned, handleRunnerHook, hookEnvironment, importRunnerObservations, reconcileCreate,
  RECONCILE_POLL_SECONDS, stagingOrigin, stagingReader, STAGING_RUN_TIMEOUT, withProxyDirectory, WRITE_SETTLE_SECONDS,
  type CleanupReceipt, type Runner, type StagingTarget,
} from "./codex-recovery-cleanup.ts";
import { selfTest } from "./codex-recovery-self-test.ts";

const SCRIPT = join(import.meta.dir, "codex-recovery.sh");
const RUNNER = join(import.meta.dir, "staging-run.ts");
const FAULT_OFF_ATTEMPTS = 3;
const FAULT_OFF_TIMEOUT = 30;
const SELF_TEST_PARTS = ["1", "2", "3", "4", "5", "6", "7", "8", "stop-during-cleanup", "all-cases"] as const;
export type SelfTestPart = (typeof SELF_TEST_PARTS)[number];

interface Arguments {
  selfTest?: boolean;
  part?: SelfTestPart;
  release?: string;
  runDir?: string;
  caseName?: RecoveryCase;
}

interface Options {
  release: string;
  runDir: string;
}

const USAGE = `usage: - [-h] [--self-test]
         [--self-test-part {1,2,3,4,5,6,7,8,stop-during-cleanup,all-cases}]
         [--release RELEASE] [--run-dir RUN_DIR]
         [--case {agent,launcher,container,replacement}]`;
const HELP = `${USAGE}

Verify Codex recovery on a selected staging release.

options:
  -h, --help            show this help message and exit
  --self-test           exercise the staging CLI flow with local stand-ins
  --self-test-part {1,2,3,4,5,6,7,8,stop-during-cleanup,all-cases}
                        run one part of the local self-test
  --release RELEASE     staging release selected for Codex acceptance
  --run-dir RUN_DIR     new private evidence directory
  --case {agent,launcher,container,replacement}
                        run a single case (default: all four)

Requires the staging-run STAGING_RUN_* target and readers, Bun and Lean on
PATH, and CODEX_RECOVERY_FAULT. See scripts/e2e/docs/codex-recovery.md for the
adapter contract.`;

class ArgumentError extends Error {}

function choice<T extends string>(option: string, value: string, choices: readonly T[]): T {
  const selected = choices.find(item => item === value);
  if (selected === undefined) throw new ArgumentError(`argument ${option}: invalid choice: '${value}' (choose from ${choices.join(", ")})`);
  return selected;
}

function parseArgs(argv: string[]): Arguments | undefined {
  const args: Arguments = {};
  const unknown: string[] = [];
  const flags = ["--help", "--self-test", "--self-test-part", "--release", "--run-dir", "--case"];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--") {
      unknown.push(...argv.slice(i));
      break;
    }
    const equalAt = arg.indexOf("=");
    const flag = equalAt < 0 ? arg : arg.slice(0, equalAt);
    const attached = equalAt < 0 ? undefined : arg.slice(equalAt + 1);
    let resolved = flag === "-h" ? "--help" : flag;
    if (!flags.includes(resolved) && resolved.startsWith("--")) {
      const candidates = flags.filter(option => option.startsWith(resolved));
      if (candidates.length > 1) throw new ArgumentError(`ambiguous option: ${arg} could match ${candidates.join(", ")}`);
      if (candidates.length === 1) resolved = candidates[0];
    }
    if (!flags.includes(resolved)) {
      if (flag.startsWith("-h")) {
        const tail = arg.slice(2);
        if (tail.startsWith("-")) throw new ArgumentError(`argument -h/--help: ignored explicit argument '${tail}'`);
        console.log(HELP);
        return;
      }
      unknown.push(arg);
      continue;
    }
    if (resolved === "--help" || resolved === "--self-test") {
      if (attached !== undefined) throw new ArgumentError(`argument ${resolved === "--help" ? "-h/--help" : resolved}: ignored explicit argument '${attached}'`);
      if (resolved === "--help") {
        console.log(HELP);
        return;
      }
      args.selfTest = true;
      continue;
    }
    const next = argv[i + 1];
    if (attached === undefined && (next === undefined || (next.startsWith("-") && next !== "-" && !full(/-(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)/, next))))
      throw new ArgumentError(`argument ${resolved}: expected one argument`);
    const value = attached ?? argv[++i];
    if (resolved === "--release") args.release = value;
    else if (resolved === "--run-dir") args.runDir = value;
    else if (resolved === "--case") args.caseName = choice(resolved, value, CASES);
    else args.part = choice(resolved, value, SELF_TEST_PARTS);
  }
  if (unknown.length) throw new ArgumentError(`unrecognized arguments: ${unknown.join(" ")}`);
  return args;
}

function executable(name: string): string {
  const path = process.env[name] ?? "";
  const problem = `${name} must name an absolute executable`;
  require(isAbsolute(path) && isFile(path), problem);
  try {
    accessSync(path, constants.X_OK);
  } catch {
    throw new Unknown(problem);
  }
  return path;
}

function savePreflightDiagnostic(error: unknown, log: string, parent: string, prefix: string): never {
  if (!(error instanceof Unknown) || !isFile(log)) throw error;
  const diagnostic = join(parent, `${prefix}${nonce()}`);
  writeFileSync(diagnostic, readFileSync(log), { mode: 0o600, flag: "wx" });
  throw new Unknown(`${error.message}; see private diagnostic ${diagnostic}`);
}

async function preflight(args: Options, cases: readonly RecoveryCase[]) {
  const fault = executable("CODEX_RECOVERY_FAULT");
  const controller = executable("STAGING_RUN_CONTROLLER_READER");
  executable("STAGING_RUN_TRANSCRIPT_READER");
  executable("STAGING_RUN_STOP_COMMAND");
  require((process.env.STAGING_RUN_TARGET ?? "staging") === "staging", "a staging target is required");
  const dispatch = stagingOrigin("STAGING_RUN_DISPATCH_URL");
  stagingOrigin("STAGING_RUN_BROKER_URL");
  const project = process.env.STAGING_RUN_PROJECT ?? "";
  const repo = process.env.STAGING_RUN_REPOSITORY ?? "";
  require(full(/[A-Z][A-Z0-9]{0,9}/, project), "STAGING_RUN_PROJECT must name the staging project");
  require(full(/[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+-staging-sandbox/, repo), "STAGING_RUN_REPOSITORY must name the designated staging sandbox repository");
  const bun = Bun.which("bun");
  const lean = Bun.which("lean");
  require(bun && lean, "Bun and the selected Lean executable must be on PATH");
  require(isFile(RUNNER), "staging-run.ts is missing");
  require(named(process.env.DISPATCH_SESSION_ID), "DISPATCH_SESSION_ID must name the staging session");
  const settle = process.env.CODEX_RECOVERY_SETTLE_SECONDS ?? "120";
  require(full(/[1-9][0-9]{0,3}/, settle), "CODEX_RECOVERY_SETTLE_SECONDS must be positive");
  const selectedParent = dirname(args.runDir);
  const directoryError = "--run-dir must be a new path with an existing parent";
  require(statSync(selectedParent, { throwIfNoEntry: false })?.isDirectory(), directoryError);
  const parent = selectedParent.split("/").includes("..")
    ? realpathSync.native(selectedParent)
    : selectedParent;
  const runDir = join(parent, basename(args.runDir));
  require(!lstatSync(runDir, { throwIfNoEntry: false }), directoryError);
  now();
  try {
    await withProxyDirectory(async directory => {
      const bound = Promise.withResolvers<void>();
      const server = createServer();
      server.once("error", bound.reject);
      server.listen(join(directory, "d.sock"), bound.resolve);
      await bound.promise;
      const closed = Promise.withResolvers<void>();
      server.close(error => error ? closed.reject(error) : closed.resolve());
      await closed.promise;
    });
  } catch {
    throw new Unknown("could not bind a local socket for the staging Dispatch proxy");
  }
  const adapterLogs = mkdtempSync(join(parent, "codex-adapter-preflight-"));
  try {
    for (const caseName of cases) {
      for (const [name, label, command] of [
        ["fault", "scoped fault preflight", [fault, "preflight", caseName, args.release]],
        ["controller", "native receipt preflight", [controller, "--preflight", "--release", args.release, "--case", caseName]],
      ] as const) {
        const log = join(adapterLogs, `${caseName}-${name}.log`);
        try {
          const data = adapterJSON(await call(command, label, 30, { env: adapterEnvironment(), scoped: true, log }), label);
          require(data.protocol === PROTOCOL && data.release === args.release && data.case === caseName,
            `${label} lacks ${PROTOCOL} for ${caseName} on the selected release`);
        } catch (error) {
          savePreflightDiagnostic(error, log, parent, `codex-${name}-preflight-error-`);
        }
      }
    }
  } finally {
    rmSync(adapterLogs, { recursive: true });
  }
  try {
    const scratch = mkdtempSync(join(parent, "codex-lean-preflight-"));
    try {
      const proof = join(scratch, "Preflight.lean");
      writeFileSync(proof, THEOREM + "  exact Nat.zero_add n\n", { mode: 0o600 });
      const log = join(scratch, "lean.log");
      try {
        await compileLean(lean, proof, "Lean preflight", log);
      } catch (error) {
        savePreflightDiagnostic(error, log, parent, "codex-lean-error-");
      }
    } finally {
      rmSync(scratch, { recursive: true });
    }
  } catch (error) {
    if (!errno(error)) throw error;
    throw new Unknown("Lean preflight could not prepare its private verifier files");
  }
  const target: StagingTarget = { mode: "staging", dispatch, project, repo, github: "https://api.github.com" };
  return { fault, bun, lean, settle: Number(settle), target, runDir };
}

function specFor(caseName: RecoveryCase, filename: string): string {
  const task = `# Codex recovery in an isolated staging issue

Register one plan_task with ID \`recover\` for a Codex worker. Include the filename \`${filename}\` in the task the worker receives. Its only deliverable is a stock Lean proof in that file at the root of the assigned workspace. Do not open a pull request or merge. Complete the task once through the normal workflow report. Use pass as the verdict.

The worker first writes this file with exactly these three lines and a final newline. Replace the placeholder with 32 lowercase hex digits generated privately in the workspace. Keep the checkpoint comment and theorem statement unchanged for the rest of the task.

\`\`\`lean
-- checkpoint <private hex digits>
${THEOREM}  sorry
\`\`\`

`;
  const checkpoint = caseName === "replacement"
    ? `Commit and push this unfinished proof on the assigned issue branch. Write a disposable unpushed edit to \`$TMPDIR/${filename}.unpushed\` on the issue disk, outside the worktree, and leave it there. Keep the worktree clean so the ordinary Pod update round can proceed. Run \`codex-recovery-checkpoint ${filename}\` to record readiness, end the turn with the task still outstanding, and cooperate with the normal Pod update round. Keep the proof unfinished until the replacement.`
    : `Leave the unfinished file uncommitted. Run \`codex-recovery-checkpoint ${filename}\` as a blocking command after preparing the file and keep the task open there.`;
  return task + checkpoint + `

After the interruption, continue the same conversation and task. Run \`codex-recovery-checkpoint ${filename}\` and wait for it to permit writes before editing. Replace \`sorry\` with \`simp\` or an \`exact Nat.zero_add n\` proof. Run Lean on that file and report completion through the workflow. Do not copy the unfinished file from a message or a test receipt. The test driver reads it directly from the workspace.
`;
}

interface PreflightInputs {
  fault: string;
  bun: string;
  lean: string;
  settle: number;
  target: StagingTarget;
}

type FaultAction = (action: string, ...options: string[]) => Promise<Buffer>;
interface RestorationAttempt {
  boundary: string;
  status: "confirmed" | "unconfirmed";
  error?: string;
}

async function restoreFault(fault: FaultAction, attempts: RestorationAttempt[], boundary: string, limit: number): Promise<Unknown | undefined> {
  for (let attempt = 1; attempt <= limit; attempt++) {
    try {
      await fault("off");
      attempts.push({ boundary, status: "confirmed" });
      return;
    } catch (error) {
      if (!(error instanceof Unknown)) throw error;
      attempts.push({ boundary, status: "unconfirmed", error: error.message });
      if (attempt === limit) return error;
      await pause(RECONCILE_POLL_SECONDS);
    }
  }
}

function runtimeSummary({ pod, disk, agent, launcher, container, generation, launch }: Runtime) {
  return { pod, disk, agent, launcher, container, generation, launch };
}

async function runCase(caseName: RecoveryCase, args: Options, inputs: PreflightInputs): Promise<void> {
  const { fault: faultBin, bun, lean, settle, target } = inputs;
  const { project, repo } = target;
  const work = join(args.runDir, caseName);
  mkdirSync(work, { mode: 0o700 });
  const runDir = join(work, "staging");
  const id = nonce();
  const filename = `CodexRecovery_${id}.lean`;
  const caseLabel = `codex-recovery-${caseName}-${id}`;
  const dispatch = process.env.STAGING_RUN_DISPATCH_BIN ? [process.env.STAGING_RUN_DISPATCH_BIN]
    : [bun, resolve(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts")];
  const spec = join(work, "spec.md");
  writeFileSync(spec, specFor(caseName, filename), { mode: 0o600 });
  let issue: string | undefined;
  let title: string | undefined;
  let faultIssue: string | undefined;
  let faultCalls = 0;
  let createDeadline: number | undefined;
  const runner: Runner = async (action, options = [], control = {}) => {
    const env = { ...(control.env ?? process.env), CODEX_RECOVERY_OBSERVE_NATIVE: "1" };
    try {
      await call([bun, RUNNER, action, "--run-dir", runDir, ...options], `staging-run ${action}`, STAGING_RUN_TIMEOUT,
        { env, scoped: true, deadline: control.deadline, log: join(work, `${control.label ?? action}.log`) });
    } finally {
      if (action === "start" || action === "capture") {
        require(issue && title, "invalid staging issue manifest");
        importRunnerObservations(work, runDir, { key: issue, title, project, repo });
      }
    }
  };
  const fault: FaultAction = (action, ...options) => {
    require(faultIssue, "missing owned issue for scoped fault");
    faultCalls++;
    return call([faultBin, action, caseName, faultIssue, args.release, filename, ...options], `scoped recovery ${action}`,
      action === "off" ? FAULT_OFF_TIMEOUT : 900, { log: join(work, `fault-${faultCalls}-${action}.log`), env: adapterEnvironment(), scoped: true });
  };
  async function capture(phase: string): Promise<[string, Evidence]> {
    const { session } = adapterJSON(await fault("wait", phase), `${phase} session lookup`);
    require(typeof session === "string" && full(/[A-Za-z0-9][A-Za-z0-9_.-]{0,127}/, session), `missing ${phase} session lookup`);
    await runner("capture", ["--label", phase, "--session", session], { label: `capture-${phase}` });
    require(issue && title, "invalid staging issue manifest");
    return [session, captureEvidence(work, join(runDir, "snapshots", phase), session, [issue, project, repo], title, args.release, caseName, phase, filename)];
  }
  const fence = (runtime: Runtime, gate: { id: string }) => [runtime.pod, String(runtime.generation), String(runtime.launch), gate.id];
  async function exercise() {
    const hook = join(work, "recovery-hook");
    writeFileSync(hook, `#!/bin/sh\nexec ${shellQuote(SCRIPT)} --runner-hook "$@"\n`, { mode: 0o700 });
    try {
      await runner("create", ["--case", caseLabel, "--spec-file", spec, "--recovery-hook", hook],
        { env: hookEnvironment({ operation: "create", work, label: caseLabel, target }) });
    } finally {
      createDeadline = now() + WRITE_SETTLE_SECONDS;
    }
    const manifest = readObject(join(runDir, "manifest.json"));
    require(named(manifest.issue) && full(new RegExp(`${escapeRegex(project)}-[1-9][0-9]*`), manifest.issue)
      && named(manifest.title) && manifest.title.startsWith(`[staging-run ${caseLabel} `), "invalid staging issue manifest");
    issue = manifest.issue;
    title = manifest.title;
    faultIssue = issue;
    await fault("arm");
    await runner("start");
    const [, before] = await capture("before");
    const { runtime: previous, receipt } = before;
    const beforeGate = gateHold(receipt, previous);
    const original = fileBytes(receipt.file, previous, filename);
    const unfinished = /^-- checkpoint [a-f0-9]{32}\n/.exec(original.toString("latin1"));
    check(unfinished && original.subarray(unfinished[0].length).equals(Buffer.from(THEOREM + "  sorry\n")),
      "initial Lean checkpoint is missing or changed");
    const runs = new Set(before.attempts.map(attempt => attempt.id));
    check(acceptedEvents(before.events, runs).length === 0, "completion occurred before interruption");
    let commit: string | undefined;
    if (caseName === "replacement") {
      const origin = record(receipt.origin, "missing origin observation");
      const ref = origin.ref;
      require(named(origin.commit) && full(/[a-f0-9]{40}/, origin.commit) && named(ref)
        && full(new RegExp(`refs/heads/legion/${escapeRegex(issue)}(?:\\.recover(?:\\.(?:[2-9]|[1-9][0-9]+))?)?`), ref)
        && origin.repo === repo, "missing pushed checkpoint on the owned origin ref");
      commit = origin.commit;
      check(fileBytes(origin, previous, filename).equals(original) && receipt.head === commit, "pushed checkpoint differs from the workspace");
      require(list(receipt.worktree_changes), "missing independent worktree inventory before replacement");
      check(receipt.worktree_changes.length === 0, "worktree has unpushed edits before planned replacement");
      fileBytes(receipt.scratch, previous, `${filename}.unpushed`);
    } else {
      require(list(receipt.worktree_changes) && receipt.worktree_changes.every(named), "missing independent worktree inventory before the in-place restart");
      check(receipt.worktree_changes.includes(filename), "initial checkpoint is missing from the uncommitted worktree changes");
    }
    const { id: action } = adapterJSON(await fault("interrupt", ...fence(previous, beforeGate)), "interruption action");
    require(named(action), "missing scoped interruption action identity");
    const [session, resumed] = await capture("resumed");
    const { runtime: current } = resumed;
    const { observed, states } = resumedFiles(resumed.receipt, current, filename, original, caseName === "replacement", work);
    check(current.generation > previous.generation && (current.run !== previous.run || current.launch > previous.launch), "stale launch after interruption");
    check(resumed.attempt.task === before.attempt.task && resumed.attempt.task_key === before.attempt.task_key, "task changed after interruption");
    check(resumed.thread === before.thread, "conversation changed after interruption");
    checkHistory(before.entries, resumed.entries, "resumed");
    check(current.turn !== previous.turn, "no new native turn after interruption");
    check(resumed.entries.slice(before.entries.length).some(entry => entry.type === "event_msg" && entry.payload.type === "task_started"
      && entry.payload.turn_id === current.turn), "resumed native turn started before the interruption");
    const resumedIds = new Set(resumed.attempts.map(attempt => attempt.id));
    require(supersets(resumedIds, runs), "incomplete resumed recovery run history");
    check(acceptedEvents(resumed.events, resumedIds).length === 0, "completion occurred before the first resumed read");
    if (caseName === "replacement") {
      check(current.pod !== previous.pod, "replacement kept the old Pod");
      check(current.disk !== previous.disk, "replacement kept the old disk");
      check(resumed.receipt.head === commit, "pushed commit was not recovered on the new Pod");
      require(observed.scratch !== undefined, states.scratch?.reason ?? "missing scratch observation");
      check(observed.scratch === null, "unpushed scratch edit survived Pod replacement");
    } else {
      check(current.pod === previous.pod, "Pod changed during an in-place restart");
      check(current.disk === previous.disk, "disk changed during an in-place restart");
      check(current[caseName] !== previous[caseName], `${caseName} identity did not restart`);
    }
    verifyInterruption(caseName, action, resumed.receipt, previous, current);
    const gate = gateHold(resumed.receipt, current, beforeGate);
    require(observed.file !== undefined, states.file?.reason ?? "missing file observation");
    check(observed.file?.equals(original), "unfinished Lean bytes changed before the first resumed edit");
    await fault("release", ...fence(current, gate));
    const [completedSession, completed] = await capture("completed");
    check(completedSession === session, "completion came from another session");
    const accepted = reportFor(completed, resumed, session, resumedIds, "completed");
    check(accepted[0] > resumed.events[resumed.events.length - 1].seq, "completion already existed at the first resumed read");
    const proof = fileBytes(completed.receipt.file, current, filename);
    await verifyLean(lean, work, filename, original, proof);
    await pause(settle);
    const [laterSession, later] = await capture("later");
    check(laterSession === session && equal(reportFor(later, resumed, session, resumedIds, "later"), accepted), "completion changed during the later observation");
    checkHistory(completed.entries, later.entries, "later");
    check(later.events[later.events.length - 1].seq >= completed.events[completed.events.length - 1].seq, "later event history went backwards");
    check(fileBytes(later.receipt.file, current, filename).equals(proof), "checked Lean bytes changed after completion");
    return { captures: [before, resumed, completed, later], accepted, previous, current, resumed, commit };
  }
  let recoveryError: unknown;
  const recovered = await exercise().catch((error: unknown) => { recoveryError = error; return undefined; });
  interrupts.defer(true);
  const attempts: RestorationAttempt[] = [];
  let restoreError: Unknown | undefined;
  let cleanupError: unknown;
  let stoppedSequence: number | undefined;
  try {
    let unconfirmed = faultIssue ? await restoreFault(fault, attempts, "before-cleanup", FAULT_OFF_ATTEMPTS) : undefined;
    let cleaned: [CleanupReceipt, CleanupHistory] | undefined;
    try {
      const manifest = join(runDir, "manifest.json");
      if (!lstatSync(manifest, { throwIfNoEntry: false }) && isFile(join(work, "create-request.json"))) {
        require(createDeadline !== undefined, "missing create deadline");
        issue = await reconcileCreate(work, runDir, caseLabel, target, dispatch, createDeadline);
      }
      if (isFile(manifest)) cleaned = await cleanupOwned(work, runDir, runner,
        stagingReader(runDir, target, dispatch, "cleanup retry read"), target, dispatch, issue, caseLabel, recovered !== undefined);
    } catch (error) {
      cleanupError = error;
      throw error;
    } finally {
      if (unconfirmed) unconfirmed = await restoreFault(fault, attempts, "after-cleanup", 1);
      if (unconfirmed) restoreError = new Unknown(`fault restoration unconfirmed for ${caseName} ${faultIssue} after ${attempts.length} attempts: ${unconfirmed.message}`);
      if (faultIssue) {
        try {
          writeJSON(join(work, "fault-restoration.json"), {
            case: caseName, issue: faultIssue, release: args.release, file: filename, status: attempts.at(-1)?.status, attempts,
            ...(recoveryError !== undefined ? { case_error: message(recoveryError) } : {}),
            ...(cleanupError !== undefined && cleanupError !== recoveryError ? { cleanup_error: message(cleanupError) } : {}),
          }, undefined, true);
        } catch (error) {
          if (!errno(error)) throw error;
          const diagnostic = `could not save fault restoration receipt for ${caseName} ${faultIssue}`;
          if (cleanupError === undefined) throw new Unknown(diagnostic);
          console.error(`UNKNOWN ${diagnostic}`);
        }
      }
    }
    if (restoreError) throw restoreError;
    if (recovered) {
      require(issue && cleaned, "missing stopped issue cleanup receipt");
      stoppedSequence = await censusAfterStop(stagingReader(runDir, target, dispatch, "stopped Dispatch census"), work, [issue, project, repo],
        recovered.captures, recovered.accepted, cleaned[0], cleaned[1], settle);
    }
  } catch (error) {
    if (restoreError && error !== restoreError) console.error(`UNKNOWN ${restoreError.message}`);
    if (recoveryError !== undefined) console.error(`${caseName} original recovery error: ${message(recoveryError)}`);
    throw error;
  } finally {
    interrupts.defer(false);
  }
  if (recoveryError !== undefined) throw recoveryError;
  interrupts.deliver();
  require(recovered && stoppedSequence !== undefined && issue, "missing recovery result observations");
  writeJSON(join(work, "result.json"), { issue, case: caseName, release: args.release, task: recovered.resumed.attempt.task,
    conversation: recovered.resumed.thread, completion: recovered.accepted[2], stopped_event_sequence: stoppedSequence,
    before: runtimeSummary(recovered.previous), resumed: runtimeSummary(recovered.current),
    ...(caseName === "replacement" ? { recovered_commit: recovered.commit, lost_unpushed_edit: `${filename}.unpushed` } : {}),
  }, 2, true);
  console.log(`ok ${caseName} ${issue}`);
}

async function main(argv: string[]): Promise<void> {
  if (argv.length === 2 && argv[0] === "--runner-hook") return handleRunnerHook(argv[1]);
  const args = parseArgs(argv);
  if (!args) return;
  if (args.selfTest) {
    require(!args.release && args.runDir === undefined && !args.caseName, "--self-test takes no staging arguments");
    await selfTest(SCRIPT, args.part);
    return;
  }
  require(args.part === undefined, "--self-test-part requires --self-test");
  require(named(args.release) && args.runDir !== undefined, "--release and --run-dir are required");
  const runDir = isAbsolute(args.runDir) ? args.runDir : `${process.cwd()}/${args.runDir}`;
  const cases = args.caseName ? [args.caseName] : CASES;
  const inputs = await preflight({ release: args.release, runDir }, cases);
  const options = { release: args.release, runDir: inputs.runDir };
  mkdirSync(options.runDir, { mode: 0o700 });
  for (const caseName of cases) {
    interrupts.deliver();
    try {
      await runCase(caseName, options, inputs);
    } catch (error) {
      if (errno(error)) throw new Unknown(`${caseName} could not read or write its private run files`);
      if (error instanceof TypeError || error instanceof RangeError) throw new Unknown(`${caseName} missing observation or malformed receipt`);
      throw error;
    }
  }
}

if (import.meta.main) {
  process.umask(0o077);
  const uninstall = interrupts.install();
  try {
    await main(process.argv.slice(2));
    interrupts.deliver();
  } catch (error) {
    if (error instanceof ArgumentError) console.error(`${USAGE}\n-: error: ${error.message}`);
    else if (error instanceof Failure) console.error(`FAIL ${error.message}`);
    else if (error instanceof Unknown) console.error(`UNKNOWN ${error.message}`);
    else if (errno(error)) console.error("UNKNOWN could not read or write private run files");
    else throw error;
    process.exitCode = error instanceof Failure ? 1 : 2;
  } finally {
    uninstall();
  }
}
