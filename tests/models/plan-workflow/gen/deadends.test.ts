import { expect, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { CONFIGS, deadendsModule, deadendsModuleName, MODES, parseArgs } from "./deadends";
import { MODEL_DIR } from "./faults";
import { CORPUS_DIR } from "./plans";
import { TEXTS } from "./report";

test("the module with the move to a marked state, R1 and R2 on, INFRA-1232 normal", () => {
  const name = deadendsModuleName("INFRA-1232-normal", "approved", "R1 and R2 on", true);
  expect(name).toBe("deadends_INFRA_1232_normal_approved_R1_and_R2_on_1");
  expect(deadendsModule(name, "INFRA-1232-normal", "approved", "R1 and R2 on", true)).toBe(
    [
      "module deadends_INFRA_1232_normal_approved_R1_and_R2_on_1 {",
      '  import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"',
      '  import plan_form.REDUCE_ALL from "./plan_form"',
      '  import workflow(PLANS = [C::PLAN], TEXTS = Set("approved"), SETUPS = [], DROP = "", FOCUS = "",',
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
  const name = deadendsModuleName("ci_shape_1232_sample", "variant2", "R1 and R2 off", false);
  expect(name).toBe("deadends_ci_shape_1232_sample_variant2_R1_and_R2_off_0");
  expect(deadendsModule(name, "ci_shape_1232_sample", "variant2", "R1 and R2 off", false)).toBe(
    [
      "module deadends_ci_shape_1232_sample_variant2_R1_and_R2_off_0 {",
      '  import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"',
      '  import plan_form.REDUCE_ALL from "./plan_form"',
      '  import workflow(PLANS = F::PLANS, TEXTS = Set("variant2"), SETUPS = [], DROP = "reduction-r1", FOCUS = "",',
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

test("each of the 24 modules has its own name, its text and its mode's DROP and WITNESS_FLAGS", async () => {
  const names = new Set<string>();
  for (const config of Object.keys(CONFIGS)) {
    for (const text of TEXTS) {
      for (const [mode, [drop, flags]] of Object.entries(MODES)) {
        for (const marked of [true, false]) {
          const name = deadendsModuleName(config, text, mode, marked);
          names.add(name);
          const source = deadendsModule(name, config, text, mode, marked);
          expect(source.startsWith(`module ${name} {\n  ${CONFIGS[config][0]}\n`)).toBe(true);
          expect(source).toContain(`TEXTS = Set("${text}"), SETUPS = [], DROP = "${drop}",`);
          expect(source).toContain(`WITNESS_FLAGS = ${flags}) as wf`);
          expect(source.includes("marked' = true")).toBe(marked);
        }
      }
    }
  }
  expect(names.size).toBe(24);
  // Each plans module that a set of plans imports is a committed file.
  expect(await readdir(join(MODEL_DIR, "plans"))).toContain("ci_shape_1232_sample.qnt");
  expect(await readdir(CORPUS_DIR)).toContain("INFRA-1232-normal.qnt");
});

test("the command line accepts --budget and refuses anything else", () => {
  expect(parseArgs(["--budget", "60"])).toBe(60);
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
