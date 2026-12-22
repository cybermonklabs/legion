import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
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
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// The verdict checks read output in the driver's format. A run that never reaches its assertion
// cannot make the base control bite or satisfy a required head run.

const assignment = scriptAssignments(script);
const fn = scriptFunctions(script);
const lib = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"));
const note = lib("note");
const fail = lib("fail");
const helperGuard = nameMissingHelpers(script);
const dir = temporaryDirectory("approved-version-news-verdicts-test");

let files = 0;
/** A driver output file holding LINES, one a line; null writes no file at all. */
function proofLog(lines: string[] | null): string {
  const path = join(dir, `proof-${++files}.log`);
  if (lines !== null) writeFileSync(path, lines.map((line) => `${line}\n`).join(""));
  return path;
}

/** Runs BODY with the script's control and plan helpers, starting with a full run's plan. */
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
// The output of the run with the planted fault up to A2's check that the news names the changed
// section: the driver's notes, then the six checks the fault leaves standing, each printed as it
// held.
const setup = (checks = 6) => [
  `=== RUN   ${driverTest}`,
  "   Dispatch http://127.0.0.1:41871 built from /tmp/control, its events on nats://127.0.0.1:40111",
  `== ${a2}`,
  ...[
    "the setup approval opened the gate of AVQ1-1 at version 1 of spec",
    "the setup approval opened the gate of AVQ1-2 at version 1 of spec",
    "version 2 of AVQ1-1's spec, changing its Design section, closed the gate",
    "the reviewer of AVQ1-1 is in a turn",
    "the person's approval of version 2 opened the gate again",
    "the news task (delivery outbox:41) reached the reviewer of AVQ1-1's session while its turn ran, its card taken in that turn, and the turn still runs",
  ]
    .slice(0, checks)
    .map((check) => `   assert ${a2}: ${check}`),
];
const goFailure = [
  `    approved_version_news_part_one_steps_live_test.go:170: ${a2}: the reviewer of AVQ1-1's task names The approved design of AVQ1-1 changed., want the changed section "Design"`,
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
  test("bites on the check that the news names the changed section, in its own words, after the six checks the fault leaves standing", () => {
    const control = controlVerdict(
      proofLog([...setup(), controlFailure(a2), ...goFailure.slice(1)]),
      1
    );
    expect(control).toEqual({ verdict: "bites", counted: "counted=6", said: controlFailure(a2) });
  });

  test("does not bite on the line the driver prints when its harness fails at that check", () => {
    // The daemon died during the wait: the harness's read of the claim failed the test, and the
    // driver's run named the step in words of no check.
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
    expect(control.counted).toBe("counted=6");
    expect(control.said).toStartWith(
      `no control: the run with the planted fault stopped at ${a2}'s check that the news names the changed section, but not on that check's own failure`
    );
    expect(control.said).toEndWith(harness);
  });

  test("does not bite on a killed run that printed no FAIL line", () => {
    const control = controlVerdict(proofLog(setup()), 137);
    expect(control.verdict).toBe("no control");
    expect(control.said).toBe(
      "no control: the driver of the run with the planted fault ended (status 137) with no FAIL line naming a step, a killed or timed-out run"
    );
  });

  test("does not bite on a run whose driver never ran", () => {
    const control = controlVerdict(proofLog(null), 1);
    expect(control).toEqual({
      verdict: "no control",
      counted: "counted=0",
      said: "no control: the run with the planted fault failed (status 1) before its driver ran",
    });
  });

  test("does not bite on a pass", () => {
    const control = controlVerdict(
      proofLog([...setup(), `ok ${a2} (40s)`, `--- PASS: ${driverTest} (300.00s)`]),
      0
    );
    expect(control.verdict).toBe("no control");
    expect(control.said).toBe("no control: part one passed with the planted fault");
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
      `no control: the run with the planted fault failed somewhere other than ${a2}: ${setupFailure}`
    );
  });

  test("does not bite on a failure inside the checks the fault leaves standing", () => {
    const early = `FAIL ${a2}: waited 2m0s for the reviewer of AVQ1-1 in a turn; last seen: state ready`;
    const control = controlVerdict(proofLog([...setup(3), early, ...goFailure.slice(1)]), 1);
    expect(control.verdict).toBe("no control");
    expect(control.counted).toBe("counted=3");
    expect(control.said).toStartWith(
      `no control: the run with the planted fault failed at ${a2} after 3 of its checks`
    );
  });

  test("does not bite on the old carrier's failure, a task queued behind the open turn", () => {
    // The words the control bit on while the daemon held a reviewer's news behind its turn: a run
    // that stops there is the daemon's hold back, not the planted fault.
    const queued = `FAIL ${a2}: waited 2m0s for a task queued for the reviewer of AVQ1-1 behind its open turn; last seen: its claim holds no task`;
    const control = controlVerdict(proofLog([...setup(5), queued, ...goFailure.slice(1)]), 1);
    expect(control.verdict).toBe("no control");
    expect(control.counted).toBe("counted=5");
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
  }
});

/** check_plan over the driver's plan of a full run PLAN: its exit status and what it printed on
 * stderr. */
function checkPlan(text: string) {
  const run = controls(`full_plan=${quoted(text)}
check_plan`);
  return { code: run.code, err: run.err };
}

describe("the plan check", () => {
  test("fails naming off, which a plan makes in the head arm alone with no measurement", () => {
    expect(checkPlan(headPlan)).toEqual({
      code: 1,
      err: "FAIL plan: the driver's plan of a full run makes off in the head arm alone (head), and head_only holds no measurement that retired its base arm\n",
    });
  });

  test("fails naming answers, a step of head_only the plan does not make", () => {
    const text = plan(
      [
        ["a4", a4, "head"],
        ["off", off, "head base"],
      ],
      3
    );
    expect(checkPlan(text)).toEqual({
      code: 1,
      err: "FAIL plan: head_only holds a measurement that retired the base arm of answers, which the driver's plan of a full run does not make\n",
    });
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
