import { expect } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// Extract only the real judgment and arm selection; run the script itself only as far as its
// argument check, never far enough to build anything or launch a daemon.
const script = join(import.meta.dir, "../stale-plugin-background-controls.sh");
const functions = scriptFunctions(script);
const judgeArm = functions("judge_arm");
const validInterruptionWitness = functions("valid_interruption_witness");
const helperGuard = nameMissingHelpers(script);
const programs = ["bash", "wc", "jq", "dirname"];
const found = new Map(programs.map((name) => [name, hostTool(name)] as const));
const { describe, test } = hostGate({ programs });
const scratch = temporaryDirectories("stale-plugin-background-verdicts");
const fixture: Record<string, unknown> = JSON.parse(
  readFileSync(join(import.meta.dir, "stale-plugin-interruption.fixture.json"), "utf8")
);
const witness = `${JSON.stringify(fixture)}\n`;
const order: [string, string, ...string[]] = [
  "boot-hold",
  "controller-relaunch",
  "missing-report",
  "paced-take",
  "paced-park",
  "race",
  "race-report",
  "race-child-alive",
  "sweep-hold",
  "w-refresh-once",
  "r-refresh-once",
  "initial-registration",
  "host-register",
  "host-activity",
  "host-fences",
  "host-read-record",
  "host-grant-refused",
  "host-refresh-once",
  "host-old-generation",
  "no-refusal",
];
const want = "race-child-alive";
const generationOnly = "R was relaunched at its wake's turn: generation 8, was 7";
const earlier = (check = want) =>
  order.slice(0, order.indexOf(check)).map((name) => `check ${name}: pass held`);
const failed = (detail = generationOnly) => [...earlier(), `check ${want}: fail ${detail}`];

/** Run judge_arm with only host binaries and a clean child environment: no startup files or shims. */
function judge(
  evidence: string | null,
  {
    lines = failed(),
    status = 1,
    arm = "m-wake",
    check = want,
    unreadable = false,
    misplaced = false,
  }: {
    lines?: string[] | null;
    status?: number;
    arm?: string;
    check?: string;
    unreadable?: boolean;
    misplaced?: boolean;
  } = {}
) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const main = join(dir, "main");
  mkdirSync(bin);
  mkdirSync(main);
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(bin, name));
  }
  const checks = join(main, "checks.txt");
  if (lines !== null) writeFileSync(checks, `${lines.join("\n")}\n`);
  const output = join(misplaced ? dir : main, "interrupted-work.jsonl");
  // A directory fails the read even as root; chmod(000) does not.
  if (unreadable) mkdirSync(output);
  else if (evidence !== null) writeFileSync(output, evidence);
  const run = Bun.spawnSync(
    [
      join(bin, "bash"),
      "--noprofile",
      "--norc",
      "-c",
      `set -euo pipefail
${helperGuard}
${validInterruptionWitness}
${judgeArm}
order=(${order.join(" ")})
judge_arm "$1" "$2" "$3" "$4"
printf '%s\\n%s\\n' "$outcome" "$arm_why"`,
      "judge-arm",
      arm,
      check,
      String(status),
      checks,
    ],
    { cwd: dir, env: { PATH: bin, HOME: dir, TMPDIR: dir, LC_ALL: "C" } }
  );
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  expect(run.exitCode).toBe(0);
  expect(err).toBe("");
  const [outcome, why] = out.trimEnd().split("\n");
  return { outcome, why };
}

describe("the final-wake interruption control", () => {
  test("rejects a bare generation-move failure without observed interruption", () => {
    expect(judge(null).outcome).toBe("none");
  });

  test("accepts the complete shared pre-teardown interruption witness", () => {
    expect(judge(witness)).toEqual({ outcome: "bites", why: generationOnly });
  });

  const witnessOutputs: [string, string][] = [
    ["empty", ""],
    ["whitespace", " \n"],
    ["malformed", "{broken\n"],
    ["null", "null\n"],
    ["array", `[${JSON.stringify(fixture)}]\n`],
    ["multiple records", witness + witness],
    ["trailing invalid JSON", `${witness}broken\n`],
    ["empty object", "{}\n"],
  ];
  for (const [name, evidence] of witnessOutputs) {
    test(`rejects ${name} witness output`, () => {
      expect(judge(evidence).outcome).toBe("none");
    });
  }

  test("rejects unreadable witness output", () => {
    expect(judge(null, { unreadable: true }).outcome).toBe("none");
  });

  test("rejects a witness outside the checks' main evidence directory", () => {
    expect(judge(witness, { misplaced: true }).outcome).toBe("none");
  });

  for (const field of Object.keys(fixture)) {
    test(`rejects a witness missing ${field}`, () => {
      const incomplete = { ...fixture };
      delete incomplete[field];
      expect(judge(`${JSON.stringify(incomplete)}\n`).outcome).toBe("none");
    });
  }

  const invalid: [string, unknown][] = [
    ["check", "race-report"],
    ["check", "boot-hold"],
    ["check", true],
    ["child", "R0"],
    ["child", 1],
    ["pid", 0],
    ["pid", -1],
    ["pid", 4.5],
    ["pid", "4211"],
    ["startTicks", 0],
    ["startTicks", -1],
    ["startTicks", 924000.5],
    ["startTicks", "924000"],
    ["fromGeneration", 0],
    ["fromGeneration", -1],
    ["fromGeneration", 7.5],
    ["fromGeneration", "7"],
    ["toGeneration", 7],
    ["toGeneration", 6],
    ["toGeneration", 8.5],
    ["toGeneration", "8"],
    ["observedAt", ""],
    ["observedAt", 1],
    ["childEnded", false],
    ["childEnded", "true"],
    ["markerAbsent", false],
    ["markerAbsent", "true"],
  ];
  for (const [field, value] of invalid) {
    test(`rejects ${field}=${JSON.stringify(value)}`, () => {
      expect(judge(`${JSON.stringify({ ...fixture, [field]: value })}\n`).outcome).toBe("none");
    });
  }

  test("rejects the generic harness failure without a witness", () => {
    expect(judge(null, { lines: failed("a wait or read inside the check failed") }).outcome).toBe(
      "none"
    );
  });

  test("keeps an earlier failure from biting even with a valid witness", () => {
    const lines = [...earlier("race-report"), "check race-report: fail early"];
    expect(judge(witness, { lines }).outcome).toBe("none");
  });

  test("rejects checks out of order even with a valid witness", () => {
    const firstTwo: [string, string] = [
      `check ${order[0]}: pass held`,
      `check ${order[1]}: pass held`,
    ];
    const lines = [firstTwo[1], firstTwo[0], ...failed().slice(2)];
    expect(judge(witness, { lines }).outcome).toBe("none");
  });

  test("rejects further checks after the named failure even with a valid witness", () => {
    expect(judge(witness, { lines: [...failed(), "check sweep-hold: pass held"] }).outcome).toBe(
      "none"
    );
  });

  test("keeps a passing run from biting even with a valid witness", () => {
    expect(judge(witness, { status: 0 }).outcome).toBe("none");
  });

  test("keeps a passing expected check from biting", () => {
    const lines = [...earlier(), `check ${want}: pass held`];
    expect(judge(witness, { lines }).outcome).toBe("none");
  });

  test("keeps a void race void", () => {
    expect(judge(null, { lines: [...earlier(), `check ${want}: void too late`] }).outcome).toBe(
      "void"
    );
  });

  test("keeps a preflight refusal refused", () => {
    expect(judge(null, { lines: null, status: 2 }).outcome).toBe("refused");
  });

  test("keeps a run with no checks from biting", () => {
    expect(judge(null, { lines: null }).outcome).toBe("none");
  });
});

describe("the unfixed arm's boot-hold interruption control", () => {
  const relaunched =
    "no hold line with trigger=boot for [W R D H M]; legion-p-p-1-implementer was relaunched while boot-hold waited for the boot's hold lines: generation 3, was 2; " +
    'original child B0 4211/924000 ended=true markerAbsent=true observed=true readError=""';
  const lines = [`check boot-hold: fail ${relaunched}`];
  // TestInterruptionWitnessMatchesShellFixture holds the Go writer's boot-hold witness to this record.
  const bootRecord = { ...fixture, check: "boot-hold", child: "B0" };
  const unfixed = (evidence: string | null) =>
    judge(evidence, { arm: "unfixed", check: "boot-hold", lines });

  test("accepts boot-hold's failure with its interruption witness", () => {
    expect(unfixed(`${JSON.stringify(bootRecord)}\n`)).toEqual({
      outcome: "bites",
      why: relaunched,
    });
  });

  test("rejects boot-hold's failure without a witness", () => {
    expect(unfixed(null).outcome).toBe("none");
  });

  test("rejects a witness of another check", () => {
    expect(unfixed(witness).outcome).toBe("none");
  });

  const invalid: [string, Record<string, unknown>][] = [
    ["a live child", { childEnded: false }],
    ["a present marker", { markerAbsent: false }],
    ["no child named", { child: "" }],
    ["a child that is no name", { child: 1 }],
  ];
  for (const [name, fields] of invalid) {
    test(`rejects a witness with ${name}`, () => {
      expect(unfixed(`${JSON.stringify({ ...bootRecord, ...fields })}\n`).outcome).toBe("none");
    });
  }

  test("keeps m-sweep's boot-hold biting without a witness", () => {
    expect(judge(null, { arm: "m-sweep", check: "boot-hold", lines }).outcome).toBe("bites");
  });
});

describe("the d-generation row control", () => {
  const answered = "the old generation's turn-end report was answered 204 <nil>; want 403";
  const read = (fields: string) =>
    `${answered}; row-after-old-report answered=204 ${fields} reportAt=2026-12-10T12:00:00Z kinds=""`;
  const generation = (detail: string) =>
    judge(null, {
      arm: "d-generation",
      check: "host-old-generation",
      lines: [...earlier("host-old-generation"), `check host-old-generation: fail ${detail}`],
    });

  test("accepts the 204 beside H's row with no running work at its current generation", () => {
    const detail = read("current=3 generation=3 state=idle running=false");
    expect(generation(detail)).toEqual({ outcome: "bites", why: detail });
  });

  test("rejects a failure that names only the 204", () => {
    expect(generation(answered).outcome).toBe("none");
  });

  test("rejects a row that still reads running", () => {
    expect(generation(read("current=3 generation=3 state=idle running=true")).outcome).toBe("none");
  });

  test("rejects a row of another generation", () => {
    expect(generation(read("current=3 generation=2 state=idle running=false")).outcome).toBe(
      "none"
    );
  });
});

describe("the other arms' judgment", () => {
  for (const [arm, check] of [
    ["m-sweep", "boot-hold"],
    ["m-controller", "controller-relaunch"],
    ["m-resume", "paced-take"],
    ["m-register", "host-register"],
    ["d-activity", "host-activity"],
    ["d-bypass", "host-grant-refused"],
  ]) {
    test(`${arm} still bites at ${check} without an interruption witness`, () => {
      const lines = [...earlier(check), `check ${check}: fail the arm's expected failure`];
      expect(judge(null, { arm, check, lines }).outcome).toBe("bites");
    });
  }
});

/** A scratch PATH of links to the host's own programs alone. */
function hostPath() {
  const bin = join(scratch(), "bin");
  mkdirSync(bin);
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(bin, name));
  }
  return bin;
}

describe("the arms a run makes (--arm)", () => {
  const arms = scriptAssignments(script)("arms");
  const selectArms = functions("select_arms");
  const every = [...arms.matchAll(/^\s+([a-z0-9-]+):/gm)].map((found) => found[1]);

  /** Runs the script's own select_arms over its own arms with NAMES as the --arm values. */
  function select(...names: string[]) {
    const bin = hostPath();
    const run = Bun.spawnSync(
      [
        join(bin, "bash"),
        "--noprofile",
        "--norc",
        "-c",
        `set -euo pipefail
${arms}
${selectArms}
status=0
select_arms "$@" || status=$?
printf '%s\\n%s\\n%s\\n' "$status" "\${arm_refusal:-}" "\${run_arms[*]%%:*}"`,
        "select-arms",
        ...names,
      ],
      { env: { PATH: bin, HOME: bin, LC_ALL: "C" } }
    );
    expect({ code: run.exitCode, err: run.stderr.toString() }).toEqual({ code: 0, err: "" });
    const [status, why, selected] = run.stdout.toString().split("\n");
    return { status: Number(status), why, selected: selected ? selected.split(" ") : [] };
  }

  test("with no --arm every arm runs, in the script's order", () => {
    expect(every.length).toBeGreaterThan(2);
    expect(select()).toEqual({ status: 0, why: "", selected: every });
  });

  test("the arms named run alone, in the script's order, not the order they are named in", () => {
    expect(select("d-bypass", "m-wake")).toEqual({
      status: 0,
      why: "",
      selected: ["m-wake", "d-bypass"],
    });
  });

  test("a name that is no arm of the script, or one named twice, is refused", () => {
    expect(select("m-wake", "m-nope")).toMatchObject({
      status: 2,
      why: `--arm m-nope names no arm of this script, whose arms are ${every.join(" ")}`,
    });
    expect(select("m-wake", "d-bypass", "m-wake")).toMatchObject({
      status: 2,
      why: "--arm m-wake is named twice",
    });
  });

  test("the script refuses a bad --arm with exit 2 at its argument check", () => {
    for (const [args, why] of [
      [["--arm", "m-nope"], "FAIL setup: --arm m-nope names no arm of this script"],
      [["--arm", "m-wake", "--arm", "m-wake"], "FAIL setup: --arm m-wake is named twice"],
      [["--arm"], "FAIL setup: --arm takes a value"],
      [["--arm", ""], "FAIL setup: --arm takes a value"],
      [["--arms", "m-wake"], "FAIL setup: unknown argument '--arms'"],
    ] as const) {
      const bin = hostPath();
      const run = Bun.spawnSync([join(bin, "bash"), "--noprofile", "--norc", script, ...args], {
        env: { PATH: bin, HOME: bin, LC_ALL: "C" },
      });
      expect({ args, code: run.exitCode, out: run.stdout.toString() }).toEqual({
        args,
        code: 2,
        out: "",
      });
      expect(run.stderr.toString()).toContain(why);
    }
  });
});
