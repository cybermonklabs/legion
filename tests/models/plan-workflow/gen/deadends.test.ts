import { expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { processRunning } from "@legion/test-fixtures/process-end";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import {
  CONFIGS,
  deadendsModule,
  deadendsModuleName,
  MODES,
  parseArgs,
  Runner,
  tlcVerdict,
} from "./deadends";
import { TEXTS } from "./families";
import { MODEL_DIR } from "./faults";
import { CORPUS_DIR } from "./plans";

const scratch = temporaryDirectories("plan-deadends-");

/**
 * Recorded runs: tlc-counterexample.txt and tlc-timeout.txt are the output of two `quint verify
 * --backend=tlc` runs of deep.qnt in a build Job at e4cfeb32: one that broke onlyAllowedStarts,
 * and one that a timeout of 235 s ended.
 */
const recorded = (file: string) => readFile(join(import.meta.dir, "testdata", file), "utf8");

test("the module with the move to a marked state, R1 and R2 on, INFRA-1232 normal", () => {
  const name = deadendsModuleName("INFRA-1232-normal", "approved", "R1 and R2 on", true);
  expect(name).toBe("deadends_INFRA_1232_normal_approved_R1_and_R2_on_1");
  expect(deadendsModule(name, "INFRA-1232-normal", "approved", "R1 and R2 on", true)).toBe(
    [
      "module deadends_INFRA_1232_normal_approved_R1_and_R2_on_1 {",
      '  import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"',
      '  import plan_form.REDUCE_ALL from "./plan_form"',
      '  import workflow(PLANS = [C::PLAN], TEXTS = Set("approved"), SETUPS = [], DROP = "", FOCUS = Set(),',
      "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
      '    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"',
      "  var marked: bool",
      "  action init = all { wf::init, marked' = false }",
      "  action step = if (wf::workEnabled(wf::state)) all { wf::step, marked' = false }",
      "    else all { wf::state' = {",
      '      val forgot = wf::state.with("ci", wf::state.info.tasks.mapBy(t =>',
      '        if (wf::started(wf::state, t)) wf::state.ci.get(t) else "none"))',
      '        .with("tookHead", false).with("joinedReturn", false).with("nextChanged", false)',
      '      forgot.with("measured", wf::measure(forgot)) },',
      "      wf::viol' = wf::viol, marked' = true }",
      "}",
      "",
    ].join("\n")
  );
});

test("the module without the move, R1 and R2 off, the sample of INFRA-1232 normal's shape", () => {
  const name = deadendsModuleName("ci_shape_1232_sample", "approved", "R1 and R2 off", false);
  expect(name).toBe("deadends_ci_shape_1232_sample_approved_R1_and_R2_off_0");
  expect(deadendsModule(name, "ci_shape_1232_sample", "approved", "R1 and R2 off", false)).toBe(
    [
      "module deadends_ci_shape_1232_sample_approved_R1_and_R2_off_0 {",
      '  import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"',
      '  import plan_form.REDUCE_ALL from "./plan_form"',
      '  import workflow(PLANS = F::PLANS, TEXTS = Set("approved"), SETUPS = [], DROP = "reduction-r1", FOCUS = Set(),',
      "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
      '    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as wf from "./workflow"',
      "  var marked: bool",
      "  action init = all { wf::init, marked' = false }",
      "  action step = all { wf::step, marked' = false }",
      "}",
      "",
    ].join("\n")
  );
});

test("each of the 8 modules has its own name, its text and its mode's DROP and WITNESS_FLAGS", async () => {
  const names = new Set<string>();
  for (const [config, [imp]] of Object.entries(CONFIGS)) {
    for (const text of TEXTS) {
      for (const [mode, [drop, flags]] of Object.entries(MODES)) {
        for (const marked of [true, false]) {
          const name = deadendsModuleName(config, text, mode, marked);
          names.add(name);
          const source = deadendsModule(name, config, text, mode, marked);
          expect(source.startsWith(`module ${name} {\n  ${imp}\n`)).toBe(true);
          expect(source).toContain(`TEXTS = Set("${text}"), SETUPS = [], DROP = "${drop}",`);
          expect(source).toContain(`WITNESS_FLAGS = ${flags}) as wf`);
          expect(source.includes("marked' = true")).toBe(marked);
        }
      }
    }
  }
  expect(names.size).toBe(8);
  // Each plans module that a set of plans imports is a committed file.
  expect(await readdir(join(MODEL_DIR, "plans"))).toContain("ci_shape_1232_sample.qnt");
  expect(await readdir(CORPUS_DIR)).toContain("INFRA-1232-normal.qnt");
});

test("the command line accepts --budget and refuses anything else", () => {
  expect(parseArgs(["--budget", "60"])).toBe(60);
  expect(parseArgs(["--budget", "0"])).toBe(0);
  expect(() => parseArgs(["--budget", "9".repeat(309)])).toThrow(
    "usage: deadends.ts [--budget SECONDS]"
  );
  for (const bad of [["x"], ["--budget"], ["--budget", "x"], ["--budget=60"]]) {
    expect(() => parseArgs(bad)).toThrow();
  }
});

test("deadends.ts refuses to run without MODELS_JAVA=1, and then without each tool setting", () => {
  const run = (env: Record<string, string>) => {
    const done = Bun.spawnSync([process.execPath, join(import.meta.dir, "deadends.ts")], {
      env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? "/tmp", ...env },
    });
    return { code: done.exitCode, stdout: done.stdout.toString(), stderr: done.stderr.toString() };
  };
  const noJava = run({});
  expect(noJava.code).toBe(3);
  expect(noJava.stdout).toContain("MODELS_JAVA=1");
  expect(noJava.stderr).toBe("");

  const noTools = run({ MODELS_JAVA: "1", QUINT: "/nowhere/quint", QUINT_VERSION: "0.35.0" });
  expect(noTools.code).toBe(3);
  expect(noTools.stdout).toBe("");
  expect(noTools.stderr.trim().split("\n")).toHaveLength(1);
  for (const name of ["QUINT_HOME", "APALACHE_VERSION", "JAVA_HOME"]) {
    expect(noTools.stderr).toContain(name);
  }
});

test("TLC's verdict and count of states, from a recorded run that broke an invariant", async () => {
  expect(tlcVerdict(await recorded("tlc-counterexample.txt"), 1)).toEqual({
    verdict: "counterexample",
    states: "619",
  });
});

test("a TLC run that its timeout ended does not fit the budget, with its last count of states", async () => {
  const out = await recorded("tlc-timeout.txt");
  expect(tlcVerdict(out, "timeout")).toEqual({
    verdict: "does not fit the budget",
    states: "253,007",
  });
  expect(tlcVerdict(out, 1)).toEqual({ verdict: "no result (exit 1)", states: "253,007" });
});

test("TLC holds when it says that it completed and found a state", () => {
  const completed = "Model checking completed. No error has been found.\n";
  const count = "2814 states generated, 619 distinct states found, 0 states left on queue.\n";
  expect(tlcVerdict(completed + count, 0)).toEqual({ verdict: "holds", states: "619" });
  // TLC groups the digits of a count of a thousand or more.
  expect(tlcVerdict(`${completed}1,000 distinct states found\n`, 0)).toEqual({
    verdict: "holds",
    states: "1,000",
  });
  expect(tlcVerdict(completed, 0)).toEqual({ verdict: "no result (exit 0)", states: "" });
  expect(tlcVerdict(`${completed}0 distinct states found\n`, 0).verdict).toBe("no result (exit 0)");
});

test("TLC completion text cannot pass a failed, interrupted or timed-out process", () => {
  const out = "Model checking completed. No error has been found.\n619 distinct states found\n";
  for (const code of [1, -9, null, "timeout"] as const) {
    expect(tlcVerdict(out, code)).toEqual({
      verdict: code === "timeout" ? "does not fit the budget" : `no result (exit ${code})`,
      states: "619",
    });
  }
  expect(tlcVerdict("619 distinct states found\n", 0)).toEqual({
    verdict: "no result (exit 0)",
    states: "619",
  });
});

test("TLC retains a reported counterexample even when its process does not complete", () => {
  for (const error of [
    "Error: Invariant noLostWork is violated.",
    "Error: Temporal property completion was violated.",
    "Error: Temporal properties were violated.",
  ]) {
    for (const code of [1, null, "timeout"] as const) {
      expect(tlcVerdict(`${error}\n619 distinct states found\n`, code)).toEqual({
        verdict: "counterexample",
        states: "619",
      });
    }
  }
});

test("a Quint call runs in a group of its own, which its timeout kills", async () => {
  const dir = scratch();
  const quint = join(dir, "quint");
  const pid = join(dir, "pid");
  // A stand-in for Quint: `verify` starts a process that outlives the budget, as TLC does.
  await writeFile(
    quint,
    [
      "#!/bin/sh",
      "echo 'Progress(1): 9 states generated, 3,648 distinct states found, 1 states left on queue.'",
      `sleep 600 & echo $! > '${pid}'; wait`,
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  const tools = {
    QUINT: quint,
    QUINT_VERSION: "0",
    QUINT_HOME: dir,
    APALACHE_VERSION: "0",
    JAVA_HOME: dir,
  };
  // The budget is real time: what is checked is that the real timeout kills a real process group.
  const runner = await Runner.create(tools, 1);
  try {
    const run = await runner.tlc("none", []);
    expect([run.verdict, run.states]).toEqual(["does not fit the budget", "3,648"]);
    // SIGKILL reaches the whole group, but its child can remain a zombie until its adopter reaps it.
    const sleeper = Number(await readFile(pid, "utf8"));
    await until(`Quint's child ${sleeper} has ended`, () => !processRunning(sleeper));
    expect(processRunning(sleeper)).toBe(false);
  } finally {
    await runner.close();
  }
  const missing = await Runner.create({ ...tools, QUINT: join(dir, "no") }, 1);
  try {
    await expect(missing.tlc("none", [])).rejects.toThrow(/^quint verify: /);
  } finally {
    await missing.close();
  }
});
