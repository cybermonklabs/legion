import { expect } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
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
const script = join(import.meta.dir, "../stale-plugin-background-limit-controls.sh");
const functions = scriptFunctions(script);
const judgeArm = functions("judge_arm");
const validLimitWitness = functions("valid_limit_witness");
const limitTellings = functions("limit_tellings");
const helperGuard = nameMissingHelpers(script);
const programs = ["bash", "wc", "jq", "dirname"];
const found = new Map(programs.map((name) => [name, hostTool(name)] as const));
const { describe, test } = hostGate({ programs });
const scratch = temporaryDirectories("stale-plugin-background-limit-verdicts");
// The record the driver's writeLimitWitness writes for L's replacement at the limit.
const record: Record<string, unknown> = {
  check: "limit-child-alive",
  child: "L0",
  pid: 5120,
  startTicks: 731000,
  observedAt: "2026-12-16T09:30:00Z",
  childEnded: true,
  markerAbsent: true,
  fromGeneration: 2,
  toGeneration: 3,
};
const witness = `${JSON.stringify(record)}\n`;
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
  "limit-child-alive",
  "limit-told",
  "limit-told-once",
  "limit-later-task",
  "limit-marker",
];
const want = "limit-child-alive";
const generationOnly = "L was relaunched 19m30s after the fixed boot: generation 3, was 2";
const earlier = (check = want) =>
  order.slice(0, order.indexOf(check)).map((name) => `check ${name}: pass held`);
const failed = (detail = generationOnly) => [...earlier(), `check ${want}: fail ${detail}`];

/** Run judge_arm with only host binaries and a clean child environment: no startup files or shims. */
function judge(
  evidence: string | null,
  {
    lines = failed(),
    status = 1,
    check = want,
    unreadable = false,
    misplaced = false,
    file = "limit-interrupted-work.jsonl",
  }: {
    lines?: string[] | null;
    status?: number;
    check?: string;
    unreadable?: boolean;
    misplaced?: boolean;
    file?: string;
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
  const output = join(misplaced ? dir : main, file);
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
${validLimitWitness}
${limitTellings}
${judgeArm}
order=(${order.join(" ")})
judge_arm "$1" "$2" "$3"
printf '%s\\n%s\\n' "$outcome" "$arm_why"`,
      "judge-arm",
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

describe("the m-limit-kill control", () => {
  test("rejects a bare generation-move failure without an observed interruption", () => {
    expect(judge(null).outcome).toBe("none");
  });

  test("accepts the complete witness of L0's interrupted work", () => {
    expect(judge(witness)).toEqual({ outcome: "bites", why: generationOnly });
  });

  test("rejects the m-wake witness's file in place of its own", () => {
    expect(judge(witness, { file: "interrupted-work.jsonl" }).outcome).toBe("none");
  });

  const witnessOutputs: [string, string][] = [
    ["empty", ""],
    ["whitespace", " \n"],
    ["malformed", "{broken\n"],
    ["null", "null\n"],
    ["array", `[${JSON.stringify(record)}]\n`],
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

  for (const field of Object.keys(record)) {
    test(`rejects a witness missing ${field}`, () => {
      const incomplete = { ...record };
      delete incomplete[field];
      expect(judge(`${JSON.stringify(incomplete)}\n`).outcome).toBe("none");
    });
  }

  const invalid: [string, unknown][] = [
    ["check", "race-child-alive"],
    ["check", true],
    ["child", "R"],
    ["child", "L"],
    ["child", 0],
    ["pid", 0],
    ["pid", -1],
    ["pid", 4.5],
    ["pid", "5120"],
    ["startTicks", 0],
    ["startTicks", -1],
    ["startTicks", 731000.5],
    ["startTicks", "731000"],
    ["fromGeneration", 0],
    ["fromGeneration", -1],
    ["fromGeneration", 2.5],
    ["fromGeneration", "2"],
    ["toGeneration", 2],
    ["toGeneration", 1],
    ["toGeneration", 3.5],
    ["toGeneration", "3"],
    ["observedAt", ""],
    ["observedAt", 1],
    ["childEnded", false],
    ["childEnded", "true"],
    ["markerAbsent", false],
    ["markerAbsent", "true"],
  ];
  for (const [field, value] of invalid) {
    test(`rejects ${field}=${JSON.stringify(value)}`, () => {
      expect(judge(`${JSON.stringify({ ...record, [field]: value })}\n`).outcome).toBe("none");
    });
  }

  test("rejects the generic harness failure without a witness", () => {
    expect(judge(null, { lines: failed("a wait or read inside the check failed") }).outcome).toBe(
      "none"
    );
  });

  test("keeps an earlier failure from biting even with a valid witness", () => {
    const lines = [...earlier("no-refusal"), "check no-refusal: fail early"];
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
    expect(judge(witness, { lines: [...failed(), "check limit-told: pass held"] }).outcome).toBe(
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

  test("keeps a void run void", () => {
    const lines = [...earlier("host-refresh-once"), "check host-refresh-once: void too slow"];
    expect(judge(null, { lines }).outcome).toBe("void");
  });

  test("keeps a preflight refusal refused", () => {
    expect(judge(null, { lines: null, status: 2 }).outcome).toBe("refused");
  });

  test("keeps a run with no checks from biting", () => {
    expect(judge(null, { lines: null }).outcome).toBe("none");
  });
});

// A telling as the driver's followTellings records it in tellings.jsonl.
const telling = (worker: string) =>
  `${JSON.stringify({ topic: `notifications.role.legion-${worker}-architect`, worker, seen: "2026-12-16T09:30:00Z", notice: { kind: "refresh-held" } })}\n`;

describe("the m-limit-silent control", () => {
  const check = "limit-told";
  const lines = [
    ...earlier(check),
    `check ${check}: fail L's owner topic took 0 refresh-held tellings`,
  ];

  test("bites where the driver read no telling and wrote no record", () => {
    expect(judge(null, { check, lines }).outcome).toBe("bites");
  });

  test("bites where the record holds tellings of other roles alone", () => {
    expect(judge(telling("B"), { check, lines, file: "tellings.jsonl" }).outcome).toBe("bites");
  });

  test("does not bite where L was told: the failure is not a missing telling", () => {
    expect(judge(telling("L"), { check, lines, file: "tellings.jsonl" }).outcome).toBe("none");
  });

  test("does not bite on a record it cannot read", () => {
    expect(judge(null, { check, lines, file: "tellings.jsonl", unreadable: true }).outcome).toBe(
      "none"
    );
  });
});

describe("the m-limit-repeat control", () => {
  const check = "limit-told-once";
  const lines = [...earlier(check), `check ${check}: fail L's owner was told 20 times`];

  test("bites where the record holds two tellings of L", () => {
    expect(
      judge(telling("L") + telling("L"), { check, lines, file: "tellings.jsonl" }).outcome
    ).toBe("bites");
  });

  for (const [what, record] of [
    ["no record", null],
    ["one telling of L", telling("L")],
    ["two tellings of B alone", telling("B") + telling("B")],
  ] as const) {
    test(`does not bite with ${what}: the failure is not a repeated telling`, () => {
      expect(judge(record, { check, lines, file: "tellings.jsonl" }).outcome).toBe("none");
    });
  }

  test("does not bite on a record it cannot read", () => {
    expect(judge(null, { check, lines, file: "tellings.jsonl", unreadable: true }).outcome).toBe(
      "none"
    );
  });
});

describe("the other limit arms' judgment", () => {
  for (const check of ["limit-told", "limit-told-once"]) {
    test(`does not bite at ${check} where limit-child-alive failed first`, () => {
      expect(judge(witness, { check }).outcome).toBe("none");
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
    expect(select("m-limit-repeat", "m-limit-silent")).toEqual({
      status: 0,
      why: "",
      selected: ["m-limit-silent", "m-limit-repeat"],
    });
  });

  test("a name that is no arm of the script, or one named twice, is refused", () => {
    expect(select("m-limit-kill", "m-wake")).toMatchObject({
      status: 2,
      why: `--arm m-wake names no arm of this script, whose arms are ${every.join(" ")}`,
    });
    expect(select("m-limit-kill", "m-limit-kill")).toMatchObject({
      status: 2,
      why: "--arm m-limit-kill is named twice",
    });
  });

  test("the script refuses a bad --arm with exit 2 at its argument check", () => {
    for (const [args, why] of [
      [["--arm", "m-wake"], "FAIL setup: --arm m-wake names no arm of this script"],
      [
        ["--arm", "m-limit-kill", "--arm", "m-limit-kill"],
        "FAIL setup: --arm m-limit-kill is named twice",
      ],
      [["--arm"], "FAIL setup: --arm takes a value"],
      [["--arm", ""], "FAIL setup: --arm takes a value"],
      [["--arms", "m-limit-kill"], "FAIL setup: unknown argument '--arms'"],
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
