import { describe, expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  a4,
  answers,
  controlFailure,
  driverTest,
  failed,
  fullPlan,
  off,
  passed,
  plan,
  retired,
  runLine,
  runsOf,
  script,
} from "./approved-version-news-fixture";
import { stopped } from "./live-daemon-proof-fixture";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// approved-version-news.sh's two controls, its plan of part two and its last line, taken from the
// script by name and run over driver output written as each driver prints it. Part one's negative
// control (control_verdict) bites only when A2's one-approval check fails in its own words after
// the step's five setup checks: never on the line the driver prints when its harness fails, never
// on a killed run. Part two's steps, arms and count of runs are the driver's plan, which the script
// reads and keeps no copy of: its plan check holds head_only to the plan of a full run
// (check_plan), and its count of each arm (part_two_step) reads the arms the plan makes a step in.
// That count counts only runs that reached the step's assertion: a run that stopped at its setup
// is named and not counted, so it never makes the control bite, and a head run that stopped there
// is no pass. The last line (finish, the script's EXIT trap, through lib/run-verdict.sh) reads
// PASS, MEASURED or the control's verdict only for a run that reached one of the script's ends: a
// signal ends a shell with its EXIT trap reading status 0, so a killed run must read FAIL. A run
// that picks part two's runs reads MEASURED, never PASS. approved-version-news-runs.test.ts drives
// the script's runs of part one and of both parts whole, so its own end mark is the one under test.

const assignment = scriptAssignments(script);
const fn = scriptFunctions(script);
const lib = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"));
const note = lib("note");
const fail = lib("fail");
const helperGuard = nameMissingHelpers(script);
const dir = temporaryDirectory("approved-version-news-verdicts-test");
const scratch = temporaryDirectories("approved-version-news-verdicts-jj");

let files = 0;
/** A driver output file holding LINES, one a line; null writes no file at all. */
function proofLog(lines: string[] | null): string {
  const path = join(dir, `proof-${++files}.log`);
  if (lines !== null) writeFileSync(path, lines.map((line) => `${line}\n`).join(""));
  return path;
}

/** Runs BODY after the script's control settings, its control, plan and part-two functions and
 * the lib's note and fail, in its plan check, over the driver's plan of a full run at this change
 * (fullPlan) with no pick: BODY sets another plan or a pick. */
function controls(body: string) {
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
${note}
${fail}
${assignment("control_step")}
${assignment("control_setup_checks")}
${assignment("control_failure")}
${assignment("part_two_minutes")}
${assignment("part_two_setup_minutes")}
${assignment("head_only")}
${fn("head_only_why")}
${fn("control_verdict")}
${fn("plan_words")}
${fn("plan_step")}
${fn("plan_runs")}
${fn("check_plan")}
${fn("part_two_deadline")}
${fn("pick_said")}
${fn("part_two_step")}
check=plan full_plan=${quoted(fullPlan)} part_two_plan=${quoted(fullPlan)} pick_step='' pick_arm='' pick_runs=''
${body}`,
  ]);
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { code: result.exitCode, out, err };
}

const a2 = "a2-the-reviewer-is-told-the-changed-sections";
// The base run's output up to A2's one-approval check: the driver's notes, then the step's five
// setup checks, each printed as it held.
const setup = (checks = 5) => [
  `=== RUN   ${driverTest}`,
  "   Dispatch http://127.0.0.1:41871 built from /tmp/base, its events on nats://127.0.0.1:40111",
  `== ${a2}`,
  ...[
    "the setup approval approved version 1 of AVQ1-1's spec",
    "the setup approval approved version 1 of AVQ1-2's spec",
    "version 2 of AVQ1-1's spec, changing its Design section, left version 1 approved",
    "the reviewer of AVQ1-1 is in a turn",
    "the person's approval of version 2 approved it",
  ]
    .slice(0, checks)
    .map((check) => `   assert ${a2}: ${check}`),
];
// The one-approval check's own failure on a daemon from before the change, as awaitQueued writes it.
const ownFailure = controlFailure(a2);
const goFailure = [
  `    approved_version_news_part_one_steps_live_test.go:147: ${a2}: waited 2m0s for a task queued for the reviewer of AVQ1-1 behind its open turn`,
  `--- FAIL: ${driverTest} (191.40s)`,
  "FAIL",
];

/** control_verdict over PROOF and STATUS: whether it bit, what it counted and what it said. */
function controlVerdict(proof: string, status: number) {
  const run =
    controls(`if control_verdict ${JSON.stringify(proof)} ${status}; then echo bites; else echo "no control"; fi
printf 'counted=%s\\nsaid=%s\\n' "$counted" "$control_said"`);
  expect(run.err).toBe("");
  const [verdict, counted, said] = run.out.trimEnd().split("\n");
  return { verdict, counted, said: said.replace(/^said=/, "") };
}

describe("part one's negative control", () => {
  test("bites on the one-approval check's own failure after the five setup checks", () => {
    const control = controlVerdict(proofLog([...setup(), ownFailure, ...goFailure]), 1);
    expect(control).toEqual({ verdict: "bites", counted: "counted=5", said: ownFailure });
  });

  test("does not bite on the line the driver prints when its harness fails at that check", () => {
    // The base daemon died during the wait: the harness's read of the claim failed the test, and
    // the driver's run named the step in words of no check.
    const harness = `FAIL ${a2}: the step stopped on the failure the test log above names`;
    const control = controlVerdict(
      proofLog([
        ...setup(),
        "    daemon_test.go:961: GET /legion/v1/operator/claims: dial tcp 127.0.0.1:41234: connect: connection refused",
        harness,
        `--- FAIL: ${driverTest} (12.20s)`,
        "FAIL",
      ]),
      1
    );
    expect(control.verdict).toBe("no control");
    expect(control.counted).toBe("counted=5");
    expect(control.said).toStartWith(
      `no control: the base run stopped at ${a2}'s first one-approval check, but not on that check's own failure`
    );
    expect(control.said).toEndWith(harness);
  });

  test("does not bite on a killed run that printed no FAIL line", () => {
    const control = controlVerdict(proofLog(setup()), 137);
    expect(control.verdict).toBe("no control");
    expect(control.said).toBe(
      "no control: the base run's driver ended (status 137) with no FAIL line naming a step, a killed or timed-out run"
    );
  });

  test("does not bite on a run whose driver never ran", () => {
    const control = controlVerdict(proofLog(null), 1);
    expect(control).toEqual({
      verdict: "no control",
      counted: "counted=0",
      said: "no control: the base run failed (status 1) before its driver ran",
    });
  });

  test("does not bite on a pass", () => {
    const control = controlVerdict(
      proofLog([...setup(), `ok ${a2} (40s)`, `--- PASS: ${driverTest} (300.00s)`]),
      0
    );
    expect(control.verdict).toBe("no control");
    expect(control.said).toBe("no control: part one passed against the base");
  });

  test("does not bite on a failure before the step", () => {
    const setupFailure =
      'FAIL setup: Dispatch created Approved version news a2, member 0 with key "" and spec ""';
    const control = controlVerdict(
      proofLog([`=== RUN   ${driverTest}`, setupFailure, ...goFailure.slice(1)]),
      1
    );
    expect(control.verdict).toBe("no control");
    expect(control.said).toBe(
      `no control: the base run failed somewhere other than ${a2}: ${setupFailure}`
    );
  });

  test("does not bite on a failure inside the step's setup checks", () => {
    const early = `FAIL ${a2}: waited 2m0s for the reviewer of AVQ1-1 in a turn; last seen: state ready`;
    const control = controlVerdict(proofLog([...setup(3), early, ...goFailure.slice(1)]), 1);
    expect(control.verdict).toBe("no control");
    expect(control.counted).toBe("counted=3");
    expect(control.said).toStartWith(
      `no control: the base run failed at ${a2} after 3 of its checks`
    );
  });
});

/** TEXT as one single-quoted word of bash. */
const quoted = (text: string) => `'${text.replaceAll("'", `'\\''`)}'`;
// The driver's plan of a pick of the head arm.
const headPlan = plan(
  [
    ["a4", a4, "head"],
    ["off", off, "head"],
    ["answers", answers, "head"],
  ],
  3
);
const setupFailed =
  "SETUP: the reviewer of AS1-2 did not end its start turn within the run's bound";
const harnessFailed = "HARNESS: the harness failed; its log is above";

/** part_two_step over the lines LINES of the step named WORD on the last line, after PICK, the
 * plan and the pick the script's plan check and arguments check leave ("" for a full run's): the
 * step's part of the last line, the head runs that missed, and the notes it printed. */
function partTwoStep(word: string, lines: string[], pick = "") {
  const proof = proofLog([`=== RUN   TestRealSessionsTellAndAnswerANewVersionLive`, ...lines]);
  const run = controls(`${pick}
part_two_step ${JSON.stringify(proof)} ${word}
printf 'said=%s\\nmissed=%s\\n' "$step_said" "$head_missed"`);
  expect(run.err).toBe("");
  const said = /^said=(.*)$/m.exec(run.out)?.[1];
  const missed = /^missed=(.*)$/m.exec(run.out)?.[1];
  return { said, missed, notes: run.out };
}

describe("part two's count of each arm", () => {
  test("does not count a base run that stopped at its setup, and does not bite on it", () => {
    const step = partTwoStep("off", [
      ...runsOf(off, "head", passed, passed, passed),
      runLine(off, "base", 1, passed),
      runLine(off, "base", 2, passed),
      runLine(off, "base", 3, setupFailed),
    ]);
    expect(step.said).toBe(
      "off head 3/3, base 2/2 with 1 not counted (no control: the base arm passed every run that reached its assertion)"
    );
    expect(step.missed).toBe("");
    expect(step.notes).toContain(`   not counted: ${runLine(off, "base", 3, setupFailed)}\n`);
  });

  test("bites on a base run that failed at its assertion, beside one not counted", () => {
    const step = partTwoStep("off", [
      ...runsOf(off, "head", passed, passed, passed),
      runLine(off, "base", 1, passed),
      runLine(off, "base", 2, failed),
      runLine(off, "base", 3, setupFailed),
    ]);
    expect(step.said).toBe("off head 3/3, base 1/2 with 1 not counted (control bites)");
    expect(step.missed).toBe("");
  });

  test("is no control when every base run stopped before its assertion", () => {
    const step = partTwoStep("off", [
      ...runsOf(off, "head", passed, passed, passed),
      runLine(off, "base", 1, setupFailed),
      runLine(off, "base", 2, setupFailed),
      runLine(off, "base", 3, harnessFailed),
    ]);
    expect(step.said).toBe(
      "off head 3/3, base 0/0 with 3 not counted (no control: no base run reached its assertion)"
    );
  });

  test("names a head run that stopped at its setup, which is no pass", () => {
    // The driver stops at the first head run that does not pass, so the base arm never runs.
    const step = partTwoStep("off", [
      runLine(off, "head", 1, passed),
      runLine(off, "head", 2, setupFailed),
    ]);
    expect(step.said).toBe("off head 1/1 with 1 not counted, base 0/0 (base did not run)");
    expect(step.missed).toBe(
      `; off: 2 of 3 head runs ran; ${runLine(off, "head", 2, setupFailed)}`
    );
  });

  for (const { step: retiredStep, word, headOnly } of retired) {
    // A run with no arm picked makes the step in the head arm alone: the last line names the
    // measurement that retired its base arm, and a base line the driver printed for it is not
    // counted, so a base FAIL there would not make a control bite that the full run no longer has.
    test(`counts the head arm of ${word} alone in a full run, and names why its base arm is retired`, () => {
      const step = partTwoStep(word, [
        ...runsOf(retiredStep, "head", passed, passed, passed),
        runLine(retiredStep, "base", 1, failed),
      ]);
      expect(step.said).toBe(`${word} head 3/3 ${headOnly}`);
      expect(step.missed).toBe("");
      expect(step.notes).not.toContain(`${retiredStep} base:`);
    });

    test(`still owes every head run of ${word} in a full run`, () => {
      const step = partTwoStep(word, [
        runLine(retiredStep, "head", 1, passed),
        runLine(retiredStep, "head", 2, setupFailed),
      ]);
      expect(step.said).toBe(`${word} head 1/1 with 1 not counted ${headOnly}`);
      expect(step.missed).toBe(
        `; ${word}: 2 of 3 head runs ran; ${runLine(retiredStep, "head", 2, setupFailed)}`
      );
    });

    test(`counts a pick of the base arm of ${word} alone against its own count of runs`, () => {
      const outcomes = [passed, failed, failed, setupFailed, passed];
      const runs = [...outcomes, failed, failed, passed, failed, failed];
      const step = partTwoStep(
        word,
        runsOf(retiredStep, "base", ...runs),
        `pick_arm=base part_two_plan=${quoted(plan([[word, retiredStep, "base"]], 10))}`
      );
      expect(step.said).toBe(`${word} base 3/9 with 1 not counted (control bites)`);
      expect(step.missed).toBe("");
      expect(step.notes).toContain(
        `   ${retiredStep} base: 3 of 9 runs that reached the assertion passed; 1 not counted (SETUP or HARNESS)\n`
      );
    });

    // "head only" is the step in a run that picks no arm, where its base arm's retirement is the
    // reason no base ran. A pick of the head arm leaves out its base arm as it does every step's,
    // and says so in the same words.
    test(`is no control for ${word} too when the pick names the head arm`, () => {
      const step = partTwoStep(
        word,
        runsOf(retiredStep, "head", passed, passed, passed),
        `pick_arm=head part_two_plan=${quoted(headPlan)}`
      );
      expect(step.said).toBe(`${word} head 3/3 (no control: the pick leaves the base arm out)`);
      expect(step.missed).toBe("");
    });
  }

  test("is no control when the pick leaves the base arm out", () => {
    const step = partTwoStep(
      "off",
      runsOf(off, "head", passed, passed, passed),
      `pick_arm=head part_two_plan=${quoted(headPlan)}`
    );
    expect(step.said).toBe("off head 3/3 (no control: the pick leaves the base arm out)");
    expect(step.missed).toBe("");
  });

  // The arms come from the driver's plan, not from head_only: a plan that makes answers in both
  // arms has the script read its base lines and the control bite, though head_only still holds
  // the measurement that retired its base arm, which the plan check (below) refuses first.
  test("reads the arms of each step from the driver's plan", () => {
    const step = partTwoStep(
      "answers",
      [
        ...runsOf(answers, "head", passed, passed, passed),
        runLine(answers, "base", 1, passed),
        runLine(answers, "base", 2, failed),
        runLine(answers, "base", 3, passed),
      ],
      `part_two_plan=${quoted(plan([["answers", answers, "head base"]], 3))}`
    );
    expect(step.said).toBe("answers head 3/3, base 2/3 (control bites)");
    expect(step.missed).toBe("");
  });
});

/** check_plan over the driver's plan of a full run PLAN: its exit status and what it printed on
 * stderr. */
function checkPlan(text: string) {
  const run = controls(`full_plan=${quoted(text)}
check_plan`);
  return { code: run.code, err: run.err };
}

// head_only holds the one fact of part two's steps the driver does not know, the measurement that
// retired a base arm, and the plan check holds it to the driver's plan of a full run: a step the
// plan makes in the head arm alone needs a measurement, and a measurement needs a step the plan
// makes in the head arm alone. Each failure names the step.
describe("the plan check", () => {
  test("takes the driver's plan of a full run at this change", () => {
    expect(checkPlan(fullPlan)).toEqual({ code: 0, err: "" });
  });

  test("fails naming off, which a plan makes in the head arm alone with no measurement", () => {
    expect(checkPlan(headPlan)).toEqual({
      code: 1,
      err: "FAIL plan: the driver's plan of a full run makes off in the head arm alone (head), and head_only holds no measurement that retired its base arm\n",
    });
  });

  test("fails naming a4, whose base arm a plan gives back while head_only holds its measurement", () => {
    const text = plan(
      [
        ["a4", a4, "head base"],
        ["off", off, "head base"],
        ["answers", answers, "head base"],
      ],
      3
    );
    expect(checkPlan(text)).toEqual({
      code: 1,
      err: "FAIL plan: the driver's plan of a full run makes a4 in both arms (head base), and head_only holds a measurement that retired its base arm\n",
    });
  });

  test("fails naming a4, a step of head_only the plan does not make", () => {
    const text = plan(
      [
        ["off", off, "head base"],
        ["answers", answers, "head base"],
      ],
      3
    );
    expect(checkPlan(text)).toEqual({
      code: 1,
      err: "FAIL plan: head_only holds a measurement that retired the base arm of a4, which the driver's plan of a full run does not make\n",
    });
  });
});

/** part_two_deadline after PICK, the plan of a pick ("" for a full run's). */
function partTwoDeadline(pick = "") {
  const run = controls(`${pick}
part_two_deadline`);
  expect(run.err).toBe("");
  return run.out.trim();
}

// The driver's deadline counts the runs its plan makes: nine minutes a run and twenty more. A full
// run makes a4 three times in the head arm and off and answers three times in each arm, 15 runs;
// one that counted a4's retired base arm too would allow 18. A pick of a base arm counts that arm
// alone.
describe("part two's deadline", () => {
  test("counts no base run of a4 in a full run", () => {
    expect(partTwoDeadline()).toBe(`${15 * 9 + 20}m`);
  });

  for (const [step, word] of [
    [a4, "a4"],
    [answers, "answers"],
  ] as const) {
    test(`counts the runs of a pick of the base arm of ${word}`, () => {
      expect(partTwoDeadline(`part_two_plan=${quoted(plan([[word, step, "base"]], 10))}`)).toBe(
        `${10 * 9 + 20}m`
      );
    });
  }
});

function fakeJJ(said: string) {
  const bin = scratch();
  writeFileSync(join(bin, "jj"), `#!/bin/sh\nprintf '%s\\n' ${JSON.stringify(said)}\n`);
  chmodSync(join(bin, "jj"), 0o755);
  return bin;
}

/** The lib's check_jj, which the script's arguments check calls, with PATH holding a jj that prints
 * SAID for `jj --version`, or no jj at all for null, and LEGION_JJ_PATH naming a jj that prints
 * OVERRIDE where it is given: its exit status and what it printed on stderr. */
function checkJJ(said: string | null, override?: string) {
  const bin = said === null ? scratch() : fakeJJ(said);
  const env: Record<string, string> = { PATH: `${bin}:/usr/bin:/bin` };
  if (override !== undefined) {
    env.LEGION_JJ_PATH = join(fakeJJ(override), "jj");
  }
  const result = Bun.spawnSync(
    [
      Bun.which("bash") ?? "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
check=arguments
${fail}
${lib("check_jj")}
check_jj`,
    ],
    { env }
  );
  const err = result.stderr.toString();
  expectNoMissingHelpers(result.stdout.toString(), err);
  return { code: result.exitCode, err };
}

// Both parts boot the whole daemon, whose boot refuses a jj below 0.38, so the arguments check
// fails the run before it builds anything on a jj below that, on one whose version it cannot read
// and on none, and takes 0.38 and every later release, a build's suffix included. It reads the jj
// the daemon runs: LEGION_JJ_PATH where it is set, and the jj on PATH otherwise.
describe("the arguments check's jj", () => {
  for (const said of ["jj 0.38.0", "jj 0.45.1-sami.2026-11-09-abc123", "jj 1.0.0"]) {
    test(`takes ${said}`, () => {
      expect(checkJJ(said)).toEqual({ code: 0, err: "" });
    });
  }

  test("fails on jj 0.37", () => {
    expect(checkJJ("jj 0.37.9")).toEqual({
      code: 1,
      err: "FAIL arguments: jj is jj 0.37, below 0.38, the oldest jj the daemon's boot starts with\n",
    });
  });

  test("takes the jj LEGION_JJ_PATH names where PATH holds none", () => {
    expect(checkJJ(null, "jj 0.38.0")).toEqual({ code: 0, err: "" });
  });

  test("fails on the jj LEGION_JJ_PATH names, whatever the jj on PATH", () => {
    const run = checkJJ("jj 0.45.1", "jj 0.37.9");
    expect(run.code).toBe(1);
    expect(run.err).toContain("is jj 0.37, below 0.38");
  });

  test("fails on a version it cannot read", () => {
    const run = checkJJ("jujutsu, a build of no release");
    expect(run.code).toBe(1);
    expect(run.err).toContain("names no release");
  });

  test("fails where PATH holds no jj", () => {
    const run = checkJJ(null);
    expect(run.code).toBe(1);
    expect(run.err).toContain("FAIL arguments: jj --version failed");
  });
});

const keyScratch = temporaryDirectories("approved-version-news-verdicts-key");

/** The lib's key_leaks, which the script's key-leak check calls, over a key file holding KEY, or
 * no key file for null, and an evidence directory whose daemon.log holds EVIDENCE: its exit status
 * and what it printed. */
function keyLeaks(key: string | null, evidence: string) {
  const run = keyScratch();
  const keyFile = join(run, "key");
  if (key !== null) writeFileSync(keyFile, `${key}\n`);
  mkdirSync(join(run, "evidence"));
  writeFileSync(join(run, "evidence", "daemon.log"), evidence);
  const result = Bun.spawnSync([
    Bun.which("bash") ?? "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
${lib("key_leaks")}
key_leaks "$1" "$2"`,
    "key-leaks",
    keyFile,
    join(run, "evidence"),
  ]);
  const out = result.stdout.toString();
  expectNoMissingHelpers(out, result.stderr.toString());
  return { code: result.exitCode, out: out.trim() };
}

// The key-leak check counts a key file's key in the evidence directory: a key that is no JWT by
// its first 8 characters, and a JWT by its header, since every JWT whose header names its
// algorithm first opens with the same 8 characters, which would count any token the evidence
// holds. A key file it cannot read, or one that holds nothing, fails it with no count.
describe("the key-leak check's count", () => {
  const jwt = (kid: string) =>
    [{ alg: "RS256", kid, typ: "JWT" }, { aud: "model-gateway.example.com" }]
      .map((part) => Buffer.from(JSON.stringify(part)).toString("base64url"))
      .concat("fixtureSignature")
      .join(".");
  const key = jwt("model-gateway-signing-key");
  const other = jwt("another-signing-key");

  test("counts a key that is no JWT by its first 8 characters", () => {
    expect(
      keyLeaks("Kq81mvXz-a-model-key", "Kq81mvXz once\nand Kq81mvXz-a-model-key again\n")
    ).toEqual({
      code: 0,
      out: "2",
    });
  });

  test("counts a key that is a JWT by its header, not by the 8 characters every such JWT opens with", () => {
    expect(other.slice(0, 8)).toBe(key.slice(0, 8));
    expect(keyLeaks(key, `a token of another key: ${other}\n`)).toEqual({ code: 0, out: "0" });
    expect(keyLeaks(key, `its header: ${key.split(".")[0]}\nthe key: ${key}\n`)).toEqual({
      code: 0,
      out: "2",
    });
  });

  test.each([
    ["cannot be read", null],
    ["holds nothing", ""],
  ])("fails with no count where the key file %s", (_, held) => {
    expect(keyLeaks(held, `${key}\n`)).toEqual({ code: 1, out: "" });
  });
});

const transactSeam =
  "packages/daemon/internal/daemon/approved_version_news_control_transact_live_test.go";
const taskSeam = "packages/daemon/internal/daemon/approved_version_news_control_task_live_test.go";
const contractSeam =
  "packages/daemon/internal/daemon/approved_version_news_control_contract_live_test.go";
const seedSeam = "packages/daemon/internal/daemon/approved_version_news_control_seed_live_test.go";
const planSeam = "packages/daemon/internal/daemon/approved_version_news_control_plan_live_test.go";
const approvedSeam =
  "packages/daemon/internal/daemon/approved_version_news_control_approved_live_test.go";
const approvalsSeam =
  "packages/daemon/internal/daemon/approved_version_news_control_approvals_live_test.go";
const registerSeam =
  "packages/daemon/internal/daemon/approved_version_news_control_register_live_test.go";
// Each seam of package daemon the control writes where the base defines none, by its path in the
// base tree and the function it defines. The first four are a base's own files below; the rest are
// this release's, which every base lacks.
const daemonSeams = [
  [transactSeam, "seedTransact"],
  [taskSeam, "recordTaskAt"],
  [contractSeam, "versionNewsPluginContract"],
  [seedSeam, "seedIssueAt"],
  [planSeam, "seedPlan"],
  [approvedSeam, "seedApproved"],
  [approvalsSeam, "versionNewsApprovals"],
  [registerSeam, "versionNewsRegisterForApproval"],
];
// The checkout the script's own root names, whose scripts/e2e/lib holds the Go of each seam that
// control_compat copies.
const checkout = join(import.meta.dir, "../../..");
// Part one's three driver files, which the control copies from the checkout into the base tree,
// each at the path the script names it by.
const partOneDriverFiles = ["driver_file", "steps_file", "seed_file"].map((name) =>
  assignment(name).slice(`${name}=`.length)
);
// The head's definition of each seam of another package that control_compat reads the base tree
// for, by its path in the tree: recordtest.LineRole, phase.Verifying, workflow.Engine's
// PromotedScope, OpenFact and StartArchitect, the test shim's serve and
// api.HandoffCompleteRequest's PlanRating. A tree that holds them all needs no adaptation of the
// copied part-one files.
const headSeams: Record<string, string> = {
  "packages/daemon/internal/record/recordtest/recordtest.go":
    "package recordtest\n\nfunc LineRole() {}\n",
  "packages/daemon/internal/phase/phase.go":
    'package phase\n\nconst (\n\tVerifying Phase = "verifying"\n)\n',
  "packages/daemon/internal/workflow/engine.go":
    "package workflow\n\nfunc (e *Engine) PromotedScope() {}\n\nfunc (e *Engine) OpenFact() {}\n\nfunc (e *Engine) StartArchitect() {}\n",
  "packages/daemon/internal/daemon/shim_test.go": "package daemon\n\nfunc (s *shim) serve() {}\n",
  "packages/daemon/internal/api/handoff.go":
    "package api\n\ntype HandoffCompleteRequest struct {\n\tPlanRating *int\n}\n",
};

/** Writes FILES, each a path under TREE and its text, into TREE. */
function writeTree(tree: string, files: Record<string, string>) {
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(join(tree, dirname(path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
}

/** Runs control_compat, with control_adapt beside it, over the scratch base tree TREE, and answers
 * the tree, the run's output and its exit. */
function runControlCompat(tree: string) {
  const result = Bun.spawnSync([
    Bun.which("bash") ?? "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
check=base-tree root=${JSON.stringify(checkout)}
${assignment("driver_file")}
${assignment("steps_file")}
${assignment("seed_file")}
${note}
${fail}
${fn("control_compat")}
${fn("control_adapt")}
control_compat ${JSON.stringify(tree)}`,
  ]);
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { tree, out, err, code: result.exitCode };
}

/** The file of package daemon each seam of daemonSeams is defined in, by the seam's place: a file
 * of the base's own, named for what it holds. */
const seamFiles = [
  "store_test.go",
  "seed_test.go",
  "claims_test.go",
  "seed_at_test.go",
  "plan_test.go",
  "approvals_test.go",
  "state_test.go",
  "architect_test.go",
].map((name) => join("packages", "daemon", "internal", "daemon", name));

/** Runs control_compat over a scratch base tree that holds the head's seams of other packages
 * (headSeams), the checkout's part-one files and one Go file of package daemon for each seam of
 * daemonSeams (seamFiles). DEFINES says, by the seam's place, which of those files defines the
 * seam; a file that does not defines a function of another name. Answers the tree, its original
 * daemon files, the run's output and its exit. */
function controlCompat(defines: (place: number) => boolean) {
  const tree = scratch();
  writeTree(tree, headSeams);
  const originals = Object.fromEntries(
    seamFiles.map((path, place) => [
      path,
      `package daemon\n\nfunc ${defines(place) ? daemonSeams[place][1] : `other${place}`}() {}\n`,
    ])
  );
  writeTree(tree, originals);
  writeTree(
    tree,
    Object.fromEntries(
      partOneDriverFiles.map((path) => [path, readFileSync(join(checkout, path), "utf8")])
    )
  );
  return { ...runControlCompat(tree), originals };
}

// Part one's control builds this checkout's part-one driver in a scratch copy of the base. Its
// seed calls seedTransact, recordTaskAt and seedIssueAt; its claims register their contract through
// versionNewsPluginContract. The control writes each seam an older base lacks as an e2e test file
// of package daemon, without changing a seam the base already defines.
describe("the control's seam files", () => {
  test("are written where the base defines no seam", () => {
    const run = controlCompat(() => false);
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    for (const [path, name] of daemonSeams) {
      const written = readFileSync(join(run.tree, path), "utf8");
      expect(written.startsWith("//go:build e2e\n")).toBe(true);
      expect(written).toContain("\npackage daemon\n");
      expect(written).toMatch(new RegExp(`^func ${name}\\(`, "m"));
    }
  });

  test("are not written where the base defines every seam", () => {
    const run = controlCompat(() => true);
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    for (const [path] of daemonSeams) expect(existsSync(join(run.tree, path))).toBe(false);
    for (const [path, original] of Object.entries(run.originals)) {
      expect(readFileSync(join(run.tree, path), "utf8")).toBe(original);
    }
  });

  test("are written for the one seam the base lacks", () => {
    for (const lacking of daemonSeams.keys()) {
      const run = controlCompat((place) => place !== lacking);
      expect(run.code).toBe(0);
      expect(run.err).toBe("");
      for (const [place, [seam]] of daemonSeams.entries()) {
        expect(existsSync(join(run.tree, seam))).toBe(place === lacking);
      }
      for (const [path, original] of Object.entries(run.originals)) {
        expect(readFileSync(join(run.tree, path), "utf8")).toBe(original);
      }
    }
  });
});

/** Runs control_compat over a scratch base tree that defines every seam of package daemon
 * (daemonSeams, in seamFiles) and none of the head's seams of other packages, and that holds part
 * one's driver files as COPIED gives each by its path. DEFINED overrides the base's files to
 * isolate an adaptation family. Answers the tree, the run's output and its exit. */
function controlAdapt(copied: (path: string) => string, defined: Record<string, string> = {}) {
  const tree = scratch();
  writeTree(tree, {
    ...Object.fromEntries(
      seamFiles.map((path, place) => [path, `package daemon\n\nfunc ${daemonSeams[place][1]}() {}\n`])
    ),
    ...defined,
  });
  writeTree(tree, Object.fromEntries(partOneDriverFiles.map((path) => [path, copied(path)])));
  return runControlCompat(tree);
}

// The copied part-one files call seams of other packages, and of the base's own test shim, that
// an older base lacks and no file of package daemon can add to. Where the base tree lacks one, the
// control writes a function of its own for it, from its .go.txt file under scripts/e2e/lib, and
// points every call of the copied files at that function (control_adapt), naming each in its
// transcript. recordtest.LineRole needs no file: its calls use the base's phase.RoleFor. A call the
// copied files no longer make fails the run, naming it, since the head then calls that seam in a
// way the control does not adapt.
describe("the control's adaptations", () => {
  const withoutLineRole = {
    ...headSeams,
    "packages/daemon/internal/record/recordtest/recordtest.go": "package recordtest\n",
  };

  test("point the checkout's part-one files at the control's own functions where the base lacks each seam", () => {
    const run = controlAdapt((path) => readFileSync(join(checkout, path), "utf8"));
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    for (const seam of ["verifying", "promoted", "fact", "architect", "serve"]) {
      const written = join(
        run.tree,
        `packages/daemon/internal/daemon/approved_version_news_control_${seam}_live_test.go`
      );
      const source = readFileSync(written, "utf8");
      expect(source.startsWith("//go:build e2e\n")).toBe(true);
      expect(source).toContain("\npackage daemon\n");
    }
    const adapted = partOneDriverFiles
      .map((path) => readFileSync(join(run.tree, path), "utf8"))
      .join("\n");
    expect(adapted).not.toMatch(
      /recordtest\.LineRole\(|phase\.Verifying\b|engine\.(PromotedScope|StartPromotedWorker|OpenFact|SettleFact|StartArchitect)\(|c\.sh\.serve\(|c\.sh\.serving\.|PlanRating: /
    );
    for (const call of [
      "phase.RoleFor(",
      "versionNewsVerifying",
      "versionNewsPromotedScope(engine, ",
      "versionNewsStartPromotedWorker(engine, ",
      "versionNewsOpenFact(engine, ",
      "versionNewsSettleFact(engine, ",
      "versionNewsStartArchitect(engine, ",
      "versionNewsServe(c.sh, ",
      "versionNewsServing(c.sh).",
    ]) {
      expect(adapted).toContain(call);
    }
  });

  test("use the base's role reader where LineRole alone is absent", () => {
    const run = controlAdapt(
      (path) => readFileSync(join(checkout, path), "utf8"),
      withoutLineRole
    );
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    for (const path of partOneDriverFiles) {
      const original = readFileSync(join(checkout, path), "utf8");
      expect(readFileSync(join(run.tree, path), "utf8")).toBe(
        original.replaceAll("recordtest.LineRole(", "phase.RoleFor(")
      );
    }
    for (const [path] of daemonSeams) expect(existsSync(join(run.tree, path))).toBe(false);
  });

  test("leave the copied files as they are where the base holds every seam", () => {
    const run = controlCompat(true, true, true, true);
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    const copied = partOneDriverFiles.map((path) => readFileSync(join(run.tree, path), "utf8"));
    expect(copied.join("\n")).toContain("recordtest.LineRole(");
    for (const [place, path] of partOneDriverFiles.entries()) {
      expect(copied[place]).toBe(readFileSync(join(checkout, path), "utf8"));
    }
  });

  test("fail the run, naming the call, where the copied files make none the control adapts", () => {
    // Only LineRole is absent, so the refusal names that call regardless of adapter order.
    const run = controlAdapt(() => "package daemon\n", withoutLineRole);
    expect(run.code).toBe(1);
    expect(run.err).toMatch(/^FAIL base-tree:/);
    expect(run.err).toContain("recordtest\\.LineRole\\(");
  });
});

/** Runs BODY in a bash whose EXIT trap is the script's finish, with the real lib/run-verdict.sh,
 * over the state finish reads as a run of part one alone leaves it standing in its `driver` check
 * with 3 of its 52 checks counted; VERDICT is the control's, "" for none. BODY calls run_end where
 * the script reaches one of its ends; the rows of "the script's run of part one" below drive the
 * script's own run_end. */
function finishRun(body: string, verdict = "") {
  const result = Bun.spawnSync([
    "bash",
    "-c",
    `set -euo pipefail
${helperGuard}
. ${JSON.stringify(join(import.meta.dir, "run-verdict.sh"))}
${fn("finish")}
parts=one base_tree='' prompts_tree='' plan_tree='' gateway_tree='' gateway_refresher='' counted=3 expected=52 part_two_said=''
verdict=${JSON.stringify(verdict)} version_news_evidence=/evidence version_news_started=$SECONDS check=driver
trap finish EXIT
${body}`,
  ]);
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { code: result.exitCode, signal: result.signalCode, out, err };
}

// What finish prints for a run that ended before either of the script's ends with status 0:
// lib/run-verdict.sh's line that says so (stopped), then the FAIL line.
const interrupted = new RegExp(
  `^${stopped}\\napproved version news e2e: FAIL at driver after \\d+s \\(assertions: 3/52; part one alone, part two did not run, evidence: /evidence\\)\\n$`
);

describe("the last line", () => {
  test("prints no control verdict for a control run a SIGTERM ended before its exit", () => {
    const run = finishRun(
      "kill -TERM $$\nsleep 5\nrun_end",
      "control bites at a2 against a97cd593"
    );
    expect(run.out).toBe("");
    expect(run.err).toMatch(interrupted);
    expect(run.code === 143 || run.signal === "SIGTERM").toBe(true);
  });

  test("prints the control's verdict for a control run that reached its end", () => {
    const run = finishRun("run_end\nexit 0", "control bites at a2 against a97cd593");
    expect(run.code).toBe(0);
    expect(run.err).toBe("");
    expect(run.out).toMatch(
      /^approved version news e2e: control bites at a2 against a97cd593 in \d+s \(assertions: 3\/52; part one alone, part two did not run, evidence: \/evidence\)\n$/
    );
  });

  test("reads FAIL, and exits 1, for an exit 0 the script makes before either of its ends", () => {
    const run = finishRun("exit 0");
    expect(run.code).toBe(1);
    expect(run.out).toBe("");
    expect(run.err).toMatch(interrupted);
  });
});
