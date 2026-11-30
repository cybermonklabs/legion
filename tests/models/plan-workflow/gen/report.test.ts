import { expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { MODEL_DIR } from "./faults";
import {
  corpusUnitSource,
  itfTrace,
  MAINS,
  mainUnitSource,
  missingTools,
  parseArgs,
  planEntry,
  REPORT_COMMAND,
  Runner,
  show,
  simVerdict,
  TEXTS,
  TOOL_SETTINGS,
  tlcTrace,
  tlcVerdict,
  toolsRefusal,
  unitSource,
  type Value,
  wholeSeconds,
} from "./report";
import { scratchDirectories } from "./testing";

const scratch = scratchDirectories("plan-report-");

/**
 * Recorded runs. tlc-counterexample.txt and tlc-timeout.txt are the output of two `quint verify
 * --backend=tlc` runs of deep.qnt in the build Job of `models.py run plan-workflow --depth deep` at
 * e4cfeb32: one that broke onlyAllowedStarts, and one that its 235 s timeout ended. The
 * sim-*.txt files are the output of two runs of Quint's Rust simulator in a development pod, with
 * the arguments that report.ts passes, on the module `report_ci_approved` that it writes: one of
 * onlyAllowedStarts (`--max-samples=500 --max-steps=30`, with its ITF trace
 * sim-counterexample.itf.json, which Biome formats) and one of attestedDone
 * (`--max-samples=1 --max-steps=1`).
 */
const recorded = (file: string) => readFile(join(import.meta.dir, "testdata", file), "utf8");

test("a main unit's module is its main module renamed, with one text and that text's setups", async () => {
  for (const [unit, file] of Object.entries(MAINS)) {
    const main = await readFile(join(MODEL_DIR, file), "utf8");
    for (const text of TEXTS) {
      const name = `report_${unit}_${text}`;
      const want = main
        .replace(/^module \w+ \{$/m, `module ${name} {`)
        .replace('TEXTS = Set("approved", "variant", "variant2")', `TEXTS = Set("${text}")`)
        .replace(
          "SETUPS = FIXTURES.concat(WITNESSES),",
          `SETUPS = (FIXTURES.concat(WITNESSES)).select(s => s.text == "${text}"),`
        );
      expect(await unitSource(name, unit, text, [])).toBe(want);
    }
  }
});

test("a main module without each part that the unit replaces exactly once is refused", () => {
  const once = 'module m {\n  TEXTS = Set("approved"), SETUPS = F.concat(W),\n}\n';
  expect(mainUnitSource(once, "m.qnt", "n", "variant")).toBe(
    'module n {\n  TEXTS = Set("variant"), SETUPS = (F.concat(W)).select(s => s.text == "variant"),\n}\n'
  );
  expect(() => mainUnitSource(`${once}module k {}\n`, "m.qnt", "n", "variant")).toThrow(
    "m.qnt: /module \\w+ \\{/g matches 2 times, not once"
  );
  expect(() => mainUnitSource(once.replace("SETUPS", "PLANS"), "m.qnt", "n", "variant")).toThrow(
    "m.qnt: /SETUPS = ([^,]*?\\)),/g matches 0 times, not once"
  );
});

test("a corpus unit's module runs the plan alone, with one text, and defines each property", () => {
  const props = [
    { name: "attestedDone", kind: "hold" },
    { name: "eventuallyDone", kind: "hold", temporal: true },
  ];
  expect(
    corpusUnitSource("report_INFRA_1232_normal_variant", "INFRA-1232-normal", "variant", props)
  ).toBe(
    [
      "module report_INFRA_1232_normal_variant {",
      '  import corpus_INFRA_1232_normal as P from "./corpus/INFRA-1232-normal"',
      '  import plan_form.REDUCE_ALL from "./plan_form"',
      '  import workflow(PLANS = [P::PLAN], TEXTS = Set("variant"), SETUPS = [], DROP = "", FOCUS = "",',
      "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
      '    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"',
      "  action init = wf::init",
      "  action step = wf::step",
      "  val attestedDone = wf::attestedDone",
      "  temporal eventuallyDone = wf::eventuallyDone",
      "}",
      "",
    ].join("\n")
  );
});

test("each corpus plan is a unit whose module imports its file", async () => {
  const plans = (await readdir(join(MODEL_DIR, "corpus"))).filter((f) => /^INFRA-.*\.qnt$/.test(f));
  expect(plans.length).toBeGreaterThan(0);
  for (const file of plans) {
    const unit = file.slice(0, -".qnt".length);
    const plan = await readFile(join(MODEL_DIR, "corpus", file), "utf8");
    const module = /^module (\w+) \{$/m.exec(plan)?.[1];
    for (const text of TEXTS) {
      expect(await unitSource("report_unit", unit, text, [])).toContain(
        `  import ${module} as P from "./corpus/${unit}"\n`
      );
    }
  }
});

test("TLC's verdict, count of states and counterexample, from a recorded run", async () => {
  const out = await recorded("tlc-counterexample.txt");
  expect(tlcVerdict(out, 1)).toEqual({ verdict: "counterexample", states: "619" });
  expect(tlcTrace(out)).toEqual([
    "State 1: the run of 'stale', text 'approved'",
    "State 2:",
    "  state.pos.0: -1 -> 0",
    "  state.phase.0: Wait -> Run",
    "  state.sst.0: Idle -> Ready",
    "State 3:",
    "  state.sst.0: Ready -> Active",
    "State 4:",
    "  state.sst.0: Active -> Reported",
    "  state.rep.0.failed: {} -> {0}",
    "  state.nfail.0: 0 -> 1",
    "State 5:",
    "  viol: {} -> {'onlyAllowedStarts'}",
    "  state.pos.0: 0 -> 1",
    "  state.sst.1: Idle -> Ready",
    "  state.repairing: {} -> {0}",
    "  state.announce: {} -> {0}",
  ]);
});

test("a TLC run that its timeout ended does not fit the budget, with its last count of states", async () => {
  const out = await recorded("tlc-timeout.txt");
  expect(tlcVerdict(out, "timeout")).toEqual({
    verdict: "does not fit the budget",
    states: "253,007",
  });
  expect(tlcVerdict(out, 1)).toEqual({ verdict: "no result (exit 1)", states: "253,007" });
  expect(tlcTrace(out)).toEqual(["(the log holds no trace)"]);
});

test("TLC holds when it says that it completed and found a state", () => {
  const completed = "Model checking completed. No error has been found.\n";
  const count = "2814 states generated, 619 distinct states found, 0 states left on queue.\n";
  expect(tlcVerdict(completed + count, 0)).toEqual({ verdict: "holds", states: "619" });
  expect(tlcVerdict(completed, 0)).toEqual({ verdict: "no result (exit 0)", states: "" });
  expect(tlcVerdict(`${completed}0 distinct states found\n`, 0).verdict).toBe("no result (exit 0)");
});

test("the simulator's verdict and the trace of its ITF file, from recorded runs", async () => {
  expect(simVerdict(await recorded("sim-counterexample.txt"), 1)).toEqual({
    verdict: "counterexample: onlyAllowedStarts",
    violated: true,
  });
  expect(itfTrace(JSON.parse(await recorded("sim-counterexample.itf.json")))).toEqual([
    "State 1: the run of 'stale', text 'approved'",
    "State 2:",
    "  state.phase.0: 'Wait' -> 'Run'",
    "  state.pos.0: -1 -> 0",
    "  state.sst.0: 'Idle' -> 'Ready'",
    "State 3:",
    "  state.sst.0: 'Ready' -> 'Active'",
    "State 4:",
    "  state.nfail.0: 0 -> 1",
    "  state.rep.0.failed: {} -> {0}",
    "  state.sst.0: 'Active' -> 'Reported'",
    "State 5:",
    "  state.announce: {} -> {0}",
    "  state.pos.0: 0 -> 1",
    "  state.repairing: {} -> {0}",
    "  state.sst.1: 'Idle' -> 'Ready'",
    "  viol: {} -> {'onlyAllowedStarts'}",
  ]);
  expect(simVerdict(await recorded("sim-no-violation.txt"), 0)).toEqual({
    verdict: "no violation found",
    violated: false,
  });
  expect(simVerdict("", "timeout")).toEqual({
    verdict: "no result (exit timeout)",
    violated: false,
  });
});

test("a value prints as Python printed it", () => {
  const unit: Value = new Map([["tag", "UNIT"]]);
  expect(show(new Map([["Wait", unit]]))).toBe("Wait");
  expect(
    show(
      new Map<string, Value>([
        ["a", 1n],
        ["b", "{1, 2}"],
        ["c", false],
      ])
    )
  ).toBe("{a: 1, b: {1, 2}, c: False}");
  expect(show("")).toBe("");
  expect(show("<<0, 'x'>>")).toBe("<<0, 'x'>>");
  expect(show("none")).toBe("'none'");
  expect(show("it's")).toBe(`"it's"`);
  expect(show("a\\b\n")).toBe("'a\\\\b\\n'");
  expect(show(-3n)).toBe("-3");
  expect(show(null)).toBe("None");
  expect(["0.5", "1.5", "2.5", "2.51"].map((s) => wholeSeconds(Number(s)))).toEqual([
    "0",
    "2",
    "2",
    "3",
  ]);
});

test("the command line reads as Python's argparse reads it", () => {
  const read = (line: string) => parseArgs(REPORT_COMMAND, line.split(" ").filter(Boolean));
  const values = { budget: 1800, "sim-samples": 500, "sim-steps": 200 };
  expect(read("out.md --budget 5 ci")).toEqual({
    positionals: ["out.md"],
    rest: ["ci"],
    values: { ...values, budget: 5 },
  });
  expect(read("--bud=5 out.md ci deep")).toEqual({
    positionals: ["out.md"],
    rest: ["ci", "deep"],
    values: { ...values, budget: 5 },
  });
  expect(read("out.md --sim-steps 30 -- -x")).toEqual({
    positionals: ["out.md"],
    rest: ["-x"],
    values: { ...values, "sim-steps": 30 },
  });
  expect(read("out.md -h")).toBe("help");
  expect(() => read("out.md ci --budget 5 deep")).toThrow("unrecognized arguments: deep");
  expect(() => read("out.md --sim 5")).toThrow(
    "ambiguous option: --sim could match --sim-samples, --sim-steps"
  );
  expect(() => read("out.md --budget=x")).toThrow("argument --budget: invalid int value: 'x'");
  expect(() => read("out.md --budget")).toThrow("argument --budget: expected one argument");
  expect(() => read("")).toThrow("the following arguments are required: out");
});

/** Runs report.ts with the environment `env` alone, besides PATH and TMPDIR. */
function runReport(args: string[], env: Record<string, string>) {
  const run = Bun.spawnSync([process.execPath, join(import.meta.dir, "report.ts"), ...args], {
    env: { PATH: process.env.PATH ?? "", TMPDIR: process.env.TMPDIR ?? "/tmp", ...env },
  });
  return { code: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
}

test("report.ts refuses to run without MODELS_JAVA=1, and then without each tool setting", async () => {
  const out = join(await scratch(), "out.md");
  const tools = { QUINT: "/nowhere/quint", JAVA_HOME: "/nowhere/java" };
  expect(runReport([out, "INFRA-1232-normal"], tools)).toEqual({
    code: 3,
    stdout:
      "report.ts runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)\n",
    stderr: "",
  });
  const missing = ["QUINT_VERSION", "QUINT_HOME", "APALACHE_VERSION"];
  expect(runReport([out, "INFRA-1232-normal"], { ...tools, MODELS_JAVA: "1" })).toEqual({
    code: 3,
    stdout: "",
    stderr: `${toolsRefusal("report.ts", missing)}\n`,
  });
  expect(await Bun.file(out).exists()).toBe(false);
  expect((await readdir(MODEL_DIR)).filter((f) => f.startsWith("report_"))).toEqual([]);
  expect(missingTools({})).toEqual([...TOOL_SETTINGS]);
  expect(
    missingTools({ ...tools, QUINT_VERSION: "0.35.0", QUINT_HOME: "/h", JAVA_HOME: "" })
  ).toEqual(["APALACHE_VERSION", "JAVA_HOME"]);
  expect(toolsRefusal("report.ts", missing)).toBe(
    "report.ts reads the model tools from the environment, which lacks QUINT_VERSION, QUINT_HOME, " +
      "APALACHE_VERSION: export what `python3 tests/models/models.py tools --java` prints " +
      '(tests/models/plan-workflow/README.md, "Run it")'
  );
});

/** Whether the process `pid` runs: it is there and is no zombie. */
async function running(pid: number): Promise<boolean> {
  try {
    return !/^\d+ \(.*\) Z /s.test(await readFile(`/proc/${pid}/stat`, "utf8"));
  } catch {
    return false;
  }
}

test("a Quint call runs in a group of its own, which its timeout kills, and reads its trace", async () => {
  const dir = await scratch();
  const quint = join(dir, "quint");
  const pid = join(dir, "pid");
  // A stand-in for Quint: `verify` starts a process that outlives the budget, as TLC does; `run`
  // writes the recorded ITF trace where it is told and reports the recorded violation.
  const itf = join(import.meta.dir, "testdata", "sim-counterexample.itf.json");
  await writeFile(
    quint,
    [
      "#!/bin/sh",
      'if [ "$1" = verify ]; then',
      "  echo 'Progress(1): 9 states generated, 3,648 distinct states found, 1 states left on queue.'",
      `  sleep 600 & echo $! > '${pid}'; wait`,
      "fi",
      'for arg in "$@"; do',
      `  case "$arg" in --out-itf=*) cp '${itf}' "\${arg#--out-itf=}";; esac`,
      "done",
      "printf '[violation] Found an issue (1ms).\\n  ❌ onlyAllowedStarts\\n'",
      "exit 1",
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
  const runner = await Runner.create(await planEntry(), tools, 1);
  try {
    const run = await runner.tlc("none", []);
    expect([run.verdict, run.states]).toEqual(["does not fit the budget", "3,648"]);
    // SIGKILL reaches each process of the group at once, but nothing signals the end of the one
    // that Quint's stand-in started: so this waits for it, at most a second.
    const sleeper = Number(await readFile(pid, "utf8"));
    for (let i = 0; i < 50 && (await running(sleeper)); i++) await Bun.sleep(20);
    expect(await running(sleeper)).toBe(false);
    const sim = await runner.simulate("none", ["onlyAllowedStarts"], runner.sim);
    expect(sim.verdict).toBe("counterexample: onlyAllowedStarts");
    expect(sim.lines).toEqual(itfTrace(JSON.parse(await recorded("sim-counterexample.itf.json"))));
  } finally {
    await runner.close();
  }
  const missing = await Runner.create(await planEntry(), { ...tools, QUINT: join(dir, "no") }, 1);
  try {
    await expect(missing.tlc("none", [])).rejects.toThrow(/^quint verify: /);
  } finally {
    await missing.close();
  }
});
