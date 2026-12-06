#!/usr/bin/env bun
/**
 * Off-pod forward-merge controls. Each mutation changes product code alone.
 * Each control runs its selected Go test cases with `go test -json`: first on the unmodified
 * checkout, then with the mutation. The runner reads the verdict of each run from its test2json
 * events (judge). The unmodified run must run and pass each selected case. The mutated run must
 * fail each selected case at the control's intended assertion, and at no other assertion.
 * Finally the runner restores the file and compares every original byte and SHA-256.
 * Usage: bun scripts/forward-merge-controls.ts --list | --check | --run <name|daemon|all>
 */
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const d = "packages/daemon/internal/";
const workflow = `${d}workflow/forward_merge.go`;
const git = `${d}workspace/forwardmerge.go`;
const outbox = `${d}daemon/forward_merge.go`;
const record = `${d}record/outbox.go`;
const daemonTest = "TestAForwardMergeAfterTheLastStep";
const promptTest = "TestTheReviewerPromptHasItsSubagentReadItsOwnCommit";
// Go names the line of each intended assertion in its package's forward_merge_test.go:
// the rig functions that fail for the daemon test are test helpers, so Go names their caller.
const assertionFile = "forward_merge_test.go";
// spawnSync's bound on each output stream of one run. A run past it is no evidence.
const outputBound = 64 * 1024 * 1024;
// waitForwardDecision's failure when the stored decision of the new head is the wrong one.
const decision = (got: string, want: string) =>
  new RegExp(`^head-specific decision = ${got}, want ${want}$`);
// assertForwardHeld's failure when the new head no longer waits for the reviewer's approval.
const released = /^head [0-9a-f]{40,64} no longer waits for approval: /;

export type Control = {
  name: string;
  /** The subtests of TestAForwardMergeAfterTheLastStep that run. None: the role-text test runs. */
  cases: string[];
  file: string;
  old: string;
  replacement: string;
  /** The message of the intended assertion's failure, after `forward_merge_test.go:<line>: `. */
  failure: RegExp;
};

export const controls: Control[] = [
  {
    name: "01-clean-needs-review",
    cases: ["01_clean"],
    file: workflow,
    old: "if !fact.Clean {",
    replacement: "if true {",
    failure: decision("review", "clean"),
  },
  {
    name: "02-report-is-approval",
    cases: [
      "02_conflict_preserves_change",
      "03_conflict_changes_check_input",
      "04_behavioral_resolution_without_check_input",
    ],
    file: workflow,
    old: '!strings.EqualFold(review.State, "approved")',
    replacement:
      '!(strings.EqualFold(review.State, "approved") || strings.EqualFold(review.State, "commented"))',
    failure: released,
  },
  {
    name: "03-only-requested-heads",
    cases: ["05_unsolicited_conflict"],
    file: outbox,
    old: "if failed != nil {",
    replacement: 'if pr.MergeForward.Why == "" { clean, failed = true, nil }\n\tif failed != nil {',
    failure: decision("clean", "review"),
  },
  {
    name: "04-omit-behavior",
    cases: ["04_behavioral_resolution_without_check_input"],
    file: record,
    old: "for both behavior and the inputs of each check",
    replacement: "for the inputs of each check",
    failure: /^read request omits "for both behavior and the inputs of each check": /,
  },
  {
    name: "05-any-session",
    cases: ["06_approval_identity"],
    file: workflow,
    old: "!e.byReviewer(review, session)",
    replacement: "!e.byReviewApp(review.Author)",
    failure: released,
  },
  {
    name: "06-refuse-merger-return",
    cases: ["07_fault_returns_through_merger"],
    file: `${d}workflow/engine.go`,
    old: "func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {",
    replacement:
      "func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {\n" +
      '\tif fact.Requester == claim.RoleMerger { return intake.Result{Refusal: &intake.Refusal{Status: 409, Code: "BACKWARD_REFUSED", Message: "the forward read still waits"}}, nil }',
    failure:
      /^return with the fault = 409 \{"code":"BACKWARD_REFUSED","error":"the forward read still waits"\}$/,
  },
  {
    name: "07-return-single-parent",
    cases: ["08_single_parent_comment"],
    file: workflow,
    old: "step := record.MergeForwardLanded",
    replacement:
      'if !fact.Clean { return e.backward(ctx, tx, intake.BackwardMove{Issue: issue.Key, Requester: claim.RoleMerger, To: phase.Implementing, Reason: "single-parent head returned without a read"}) }\n\tstep := record.MergeForwardLanded',
    failure: /^head-specific decision left the task in implementing$/,
  },
  {
    name: "08-approve-single-parent",
    cases: ["09_single_parent_behavior_returns"],
    file: git,
    old: "if len(parts) != 3 {",
    replacement: "if len(parts) == 2 { return true, nil }\n\tif len(parts) != 3 {",
    failure: decision("clean", "review"),
  },
  {
    name: "09-trust-github-mergeable",
    cases: ["10_cached_github_verdict"],
    file: outbox,
    old: "if failed != nil {",
    replacement:
      "_, pull, readErr := r.readPullRequest(ctx, *pr)\n\tclean = readErr == nil && pull.Mergeable != nil && *pull.Mergeable\n\tfailed = nil\n\tif failed != nil {",
    failure: decision("clean", "review"),
  },
  {
    name: "10-ignore-merge-tree-equality",
    cases: ["11_edit_inside_clean_merge"],
    file: git,
    old: "return strings.TrimSpace(result.Stdout) == parts[0], nil",
    replacement: "return true, nil",
    failure: decision("clean", "review"),
  },
  {
    name: "11-skip-affected-check",
    cases: ["12_single_parent_check_input"],
    file: record,
    old: "Ask the agent that decides each affected check to run only that check again at the new head and record it. Keep the other passes.",
    replacement: "Keep the other passes. Approve without another run of the affected check.",
    failure: /^approval stands before the affected check ran$/,
  },
  {
    // r.worker(claim.RoleReviewer) waits stepRecordsWait for the reviewer's launch (awaitLaunch).
    // The -timeout alarm is a panic, never this assertion.
    name: "12-no-absent-reviewer-start",
    cases: ["13_no_review_step"],
    file: workflow,
    old: 'session == "" || held == nil || supervise.FailedOrRetired(held.State)',
    replacement:
      'session == "not-a-session" && (held == nil || supervise.FailedOrRetired(held.State))',
    failure: /^timed out waiting for the daemon's launch of legion-[a-z0-9-]+-reviewer$/,
  },
  {
    name: "prompt-own-subagent",
    cases: [],
    file: `${d}prompts/roles/reviewer.md`,
    old: "Before you approve that head, have your own subagent read your own commit.\n",
    replacement: "",
    failure:
      /^reviewer\.md omits the obligation: Before you approve that head, have your own subagent read your own commit\.$/,
  },
];

/**
 * The go test command of control. It passes -json and no -v: go test then runs the test binary
 * with -test.v=test2json, whose framing lines a test's own output cannot forge.
 */
export function command(control: Control): string[] {
  const daemon = control.cases.length !== 0;
  return [
    "go",
    "test",
    "-json",
    "-p",
    "1",
    "-count=1",
    "-timeout=6m",
    "-gcflags=github.com/sjawhar/legion/daemon/internal/daemon=-l",
    "-run",
    daemon ? `^${daemonTest}$/^(${control.cases.join("|")})$` : `^${promptTest}$`,
    `./packages/daemon/internal/${daemon ? "daemon" : "prompts"}/`,
  ];
}

/** What one go test run printed and how it ended, as spawnSync answers it. */
export type Run = {
  status: number | null;
  signal: string | null;
  error?: Error;
  stdout: string;
  stderr: string;
};

/** One test2json event (`go doc cmd/test2json`). */
type TestEvent = {
  Action: string;
  Package?: string;
  Test?: string;
  Output?: string;
  OutputType?: string;
  FailedBuild?: string;
};

export type Verdict = {
  /** Each reason why the run is no evidence. A run with no problem is evidence. */
  problems: string[];
  /** For a failed run: each test's failure lines of the intended assertion. */
  failures: Map<string, string[]>;
};

function testEvent(line: string): TestEvent | null {
  try {
    const event: unknown = JSON.parse(line);
    if (typeof event !== "object" || event === null) return null;
    const action = Reflect.get(event, "Action");
    if (
      ![
        "start",
        "run",
        "pause",
        "cont",
        "pass",
        "fail",
        "skip",
        "output",
        "build-output",
        "build-fail",
      ].includes(action)
    )
      return null;
    for (const key of ["Package", "Test", "Output", "OutputType", "FailedBuild"]) {
      const value = Reflect.get(event, key);
      if (value !== undefined && typeof value !== "string") return null;
    }
    if (
      (action === "output" || action === "build-output") &&
      typeof Reflect.get(event, "Output") !== "string"
    )
      return null;
    if (!["", "frame", "error", "error-continue"].includes(Reflect.get(event, "OutputType") ?? ""))
      return null;
    return event as TestEvent;
  } catch {
    return null;
  }
}

/**
 * judge reads run, one go test -json run of control, as evidence of want: "pass" for the
 * unmodified checkout, "fail" for the mutation. It reads only the test2json events on stdout.
 * Each of these makes the run no evidence: a line that is no event, a build failure, a signal, a
 * panic (the -timeout alarm is one), a stream with no package result, a test that the control
 * does not select, a selected test that did not run, did not end or skipped, and a result other
 * than want. A failed run is evidence only when each selected case failed with at least one
 * failure line (OutputType "error": t.Error or t.Fatal) of the intended assertion, and no test
 * wrote another failure line. A log line is no failure, so its text decides nothing.
 */
export function judge(control: Control, run: Run, want: "pass" | "fail"): Verdict {
  const problems: string[] = [];
  const failures = new Map<string, string[]>();
  const status = want === "pass" ? 0 : 1;
  if (run.error) problems.push(`go test did not complete: ${run.error.message}`);
  if (run.signal !== null) problems.push(`go test ended on the signal ${run.signal}`);
  else if (run.status !== status) problems.push(`go test exited ${run.status}, want ${status}`);
  if (run.stdout !== "" && !run.stdout.endsWith("\n")) {
    problems.push("the test2json stream ends in a partial line");
  }
  const daemon = control.cases.length !== 0;
  const pkg = `github.com/sjawhar/legion/daemon/internal/${daemon ? "daemon" : "prompts"}`;
  const top = daemon ? daemonTest : promptTest;
  const units = daemon ? control.cases.map((name) => `${top}/${name}`) : [top];
  const selected = daemon ? [top, ...units] : units;
  const ran = new Set<string>();
  const ended = new Map<string, string[]>();
  const output = new Map<string, string>();
  const errors = new Map<string, string>();
  const lastOutputType = new Map<string, string>();
  const results: string[] = [];
  const others = new Set<string>();
  let built = true;
  let build = "";
  let starts = 0;
  for (const [at, line] of run.stdout.split("\n").entries()) {
    if (line === "") continue;
    const event = testEvent(line);
    if (event === null) {
      problems.push(`stdout line ${at + 1} is no test2json event: ${line.slice(0, 200)}`);
      return { problems, failures };
    }
    if (event.Action === "build-output") {
      const said = (event.Output ?? "").split("\n").find((l) => l.trim() && !l.startsWith("#"));
      build ||= said ?? "";
      continue;
    }
    if (event.Action === "build-fail") {
      built = false;
      continue;
    }
    if (event.Package !== pkg) {
      problems.push(
        `an event of ${event.Package ?? "no package"}, which this control does not test`
      );
      continue;
    }
    const test = event.Test ?? "";
    if (results.length !== 0) problems.push("the stream continues after the package result");
    if (event.Action === "start") {
      starts++;
      if (test !== "" || ran.size !== 0) problems.push("the package start event is out of order");
    } else if (starts !== 1) {
      problems.push("the stream has no single package start before its test events");
    }
    if (test !== "" && event.Action !== "run" && (!ran.has(test) || ended.has(test))) {
      problems.push(`${test} has an event before its run or after its result`);
    }
    if (test !== "" && !selected.includes(test)) others.add(test);
    if (event.Action === "output") {
      output.set(test, (output.get(test) ?? "") + (event.Output ?? ""));
      if (event.OutputType === "error") {
        errors.set(test, (errors.get(test) ?? "") + (event.Output ?? ""));
      } else if (
        event.OutputType === "error-continue" &&
        !["error", "error-continue"].includes(lastOutputType.get(test) ?? "")
      ) {
        problems.push(`${test || "the package"} has an error continuation without an error`);
      }
      lastOutputType.set(test, event.OutputType ?? "");
    } else if (event.Action === "run") {
      if (test === "" || ran.has(test))
        problems.push(`${test || "the package"} has an invalid run event`);
      ran.add(test);
    } else if (event.Action === "pass" || event.Action === "fail" || event.Action === "skip") {
      if (test !== "") ended.set(test, [...(ended.get(test) ?? []), event.Action]);
      else {
        results.push(event.Action);
        if (event.FailedBuild) built = false;
      }
    }
  }
  if (starts !== 1) problems.push(`the stream has ${starts} package start events, want one`);
  if (!built) problems.push(`the test build failed${build ? `: ${build}` : ""}`);
  for (const test of others) problems.push(`${test} ran, which this control does not select`);
  if (results.length === 0)
    problems.push("the stream has no package result: the run is incomplete");
  else if (results.length !== 1 || results[0] !== want) {
    problems.push(`the package result is ${results.join(", ")}, want ${want}`);
  }
  for (const [test, text] of output) {
    for (const line of text.split("\n")) {
      if (/^(panic:|fatal error:|SIG[A-Z0-9]+:|signal:)/.test(line)) {
        problems.push(`${test || "the test binary"}: ${line}`);
      }
    }
  }
  for (const test of selected) {
    const ends = ended.get(test) ?? [];
    if (!ran.has(test)) problems.push(`${test} did not run`);
    else if (ends.length === 0) problems.push(`${test} started and did not end`);
    else if (ends.length !== 1 || ends[0] !== want) {
      problems.push(`${test} ended ${ends.join(", ")}, want ${want}`);
    }
  }
  for (const [test, text] of errors) {
    const intended: string[] = [];
    for (const line of text.split("\n")) {
      if (line === "") continue;
      const site = /^\s*(\S+):\d+: (.*)$/.exec(line);
      if (
        want === "fail" &&
        units.includes(test) &&
        site?.[1] === assertionFile &&
        control.failure.test(site[2])
      ) {
        intended.push(line.trim());
      } else {
        problems.push(
          `${test || "the package"} failed at ${line.trim()}, not the intended assertion`
        );
      }
    }
    failures.set(test, intended);
  }
  if (want === "fail") {
    for (const test of units) {
      if (!failures.get(test)?.length) {
        problems.push(`${test} has no failure at ${assertionFile} that matches ${control.failure}`);
      }
    }
  }
  return { problems, failures };
}

/** Keep child output and control markers ordered when stdout is a pipe. */
function writeOutput(text: string): void {
  writeFileSync(1, text);
}

function runTest(control: Control): Run {
  const [program, ...args] = command(control);
  const result = spawnSync(program, args, {
    cwd: root,
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    maxBuffer: outputBound,
  });
  const run: Run = {
    status: result.status,
    signal: result.signal,
    error: result.error,
    stdout: result.stdout ?? "",
    stderr: result.stderr ?? "",
  };
  writeOutput(run.stdout);
  writeOutput(run.stderr);
  return run;
}

function runControls(name: string): void {
  if (process.env.LEGION_FORWARD_CONTROLS_OFF_POD !== "1" || !process.env.LEGION_TEST_PG_DSN) {
    throw new Error(
      "Run off-pod with LEGION_FORWARD_CONTROLS_OFF_POD=1 and an isolated LEGION_TEST_PG_DSN."
    );
  }
  const selected = controls.filter(
    (control) =>
      name === "all" || (name === "daemon" && control.cases.length !== 0) || name === control.name
  );
  if (selected.length === 0) throw new Error("Unknown control name. Use --list.");
  for (const control of selected) {
    const path = resolve(root, control.file);
    const original = readFileSync(path);
    const source = original.toString("utf8");
    if (source.split(control.old).length !== 2)
      throw new Error(`${control.name}: mutation anchor is not unique`);
    const before = createHash("sha256").update(original).digest("hex");
    writeOutput(`BASELINE ${control.name}: ${command(control).join(" ")}\n`);
    const baseline = judge(control, runTest(control), "pass");
    if (baseline.problems.length !== 0) {
      throw new Error(
        `${control.name}: the unmodified selected test did not pass: ${baseline.problems.join("; ")}`
      );
    }
    writeOutput(`BASELINE PASS ${control.name}: each selected test ran and passed\n`);
    const failures: unknown[] = [];
    try {
      writeFileSync(
        path,
        source.replace(control.old, () => control.replacement)
      );
      writeOutput(
        `MUTATION ${control.name}: ${control.file}\n- ${control.old}\n+ ${control.replacement}\n`
      );
      const mutated = judge(control, runTest(control), "fail");
      if (mutated.problems.length !== 0) {
        throw new Error(
          `${control.name}: the mutation did not fail at the intended assertion: ${mutated.problems.join("; ")}`
        );
      }
      for (const [test, lines] of mutated.failures) {
        for (const line of lines) writeOutput(`ASSERTION ${control.name}: ${test}: ${line}\n`);
      }
      writeOutput(`CONTROL PASS ${control.name}: selected assertion rejected the mutation\n`);
    } catch (error) {
      failures.push(error);
    } finally {
      try {
        writeFileSync(path, original);
        const restored = readFileSync(path);
        const after = createHash("sha256").update(restored).digest("hex");
        if (!restored.equals(original) || after !== before) {
          failures.push(new Error(`${control.name}: byte-for-byte restore failed`));
        } else {
          writeOutput(`RESTORED ${control.name}: SHA256 ${before} = ${after}; bytes equal\n`);
        }
      } catch (error) {
        failures.push(error);
      }
    }
    if (failures.length !== 0)
      throw new AggregateError(failures, `${control.name}: control failed`);
  }
}

function main(args: string[]): void {
  if (args.length === 1 && (args[0] === "--list" || args[0] === "--check")) {
    for (const control of controls) {
      if (args[0] === "--list") {
        const tests = control.cases.join(",") || "reviewer role text";
        writeOutput(`${control.name}: ${tests}; ${control.file}; ${control.failure}\n`);
      } else if (
        readFileSync(resolve(root, control.file), "utf8").split(control.old).length !== 2
      ) {
        throw new Error(`${control.name}: mutation anchor is not unique in ${control.file}`);
      }
    }
  } else if (args.length === 2 && args[0] === "--run") {
    runControls(args[1]);
  } else {
    throw new Error("Use --list, --check, or --run <name|daemon|all>.");
  }
}

// Only when run: a check that imports judge must not run a command.
if (import.meta.main) main(Bun.argv.slice(2));
