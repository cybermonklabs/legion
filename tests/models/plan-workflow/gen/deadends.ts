/**
 * Counts the states where no work can happen, with the reductions R1 and R2 and without them.
 *
 *   MODELS_JAVA=1 bun tests/models/plan-workflow/gen/deadends.ts [--budget SECONDS]
 *
 * R1 (a CI pass that no CI failure can follow lands at the task's last step) and R2 (the
 * witness-only flags behind `WITNESS_FLAGS`) are sound only if they keep every state where no work
 * can happen: each property that the model checks fails at such a state or carries into one
 * (README.md, "Reductions"). A run with R1 and R2 on is a run of the model with both off, so its
 * states where no work can happen are a subset of that model's; equal counts mean equal sets. For
 * INFRA-1232 normal and for the plans of `plans/ci_shape_1232_sample.qnt`, each text, with one
 * failed report for each step and every other bound 0, TLC counts the distinct states of a module
 * whose step, where no work can happen, moves to one marked copy of the state (forgetting the CI
 * result of each task that is not running, at its last step or merging, and the witness-only
 * flags), and of the same module without that move. The difference is the count of such states.
 * Prints one line for each count and exits 1 when a count with the reductions differs from the
 * count without them or a TLC run gives no count. TLC runs only with MODELS_JAVA=1, in CI or in a
 * build Job, on 4 workers with a heap of 12 GB, each run within the budget (default 1800 seconds).
 *
 * The script reads the tools from the environment, as `.github/actions/install-model-tools/install.sh
 * --java <tools dir>` prints them (README.md, "Run it"): QUINT, QUINT_VERSION, QUINT_HOME,
 * APALACHE_VERSION and JAVA_HOME. It refuses to run without one of them, in one line that names each
 * one missing. Each Quint call runs in a process group of its own, which its timeout kills, so that
 * a timed-out TLC leaves no Java or Apalache process. The script deletes each module that it writes
 * and its TLC configuration, also on a failure.
 *
 * gen/deadends.test.ts checks the modules that the script writes, its reader of TLC's output on the
 * runs recorded in gen/testdata/, and the timeout of a Quint call.
 */
import { type ChildProcess, spawn } from "node:child_process";
import { closeSync, openSync } from "node:fs";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { constants, tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { type ModelText, TEXTS } from "./families";
import { MODEL_DIR } from "./faults";
import { at, get } from "./plans";

const DEFAULT_BUDGET = 1800;
/** TLC's workers and heap. */
const TLC_CONFIG = { workers: 4, maxHeap: "-Xmx12G" };

/** The import of each set of plans, and the plans that `workflow` runs. */
export const CONFIGS: Record<string, [string, string]> = {
  "INFRA-1232-normal": [
    'import corpus_INFRA_1232_normal as C from "./corpus/INFRA-1232-normal"',
    "[C::PLAN]",
  ],
  ci_shape_1232_sample: [
    'import plans_ci_shape_1232_sample as F from "./plans/ci_shape_1232_sample"',
    "F::PLANS",
  ],
};
/** DROP and WITNESS_FLAGS: "reduction-r1" turns R1 off, true turns R2 off. */
export const MODES: Record<string, [string, string]> = {
  "R1 and R2 on": ["", "false"],
  "R1 and R2 off": ["reduction-r1", "true"],
};

/** A name as a part of a Quint module's name: each character but a letter, a digit and `_` is `_`. */
function moduleName(name: string): string {
  return name.replace(/[^A-Za-z0-9_]/g, "_");
}

/** The name of the module of one set of plans, one text and one mode, with the move or without. */
export function deadendsModuleName(
  config: string,
  text: ModelText,
  mode: string,
  marked: boolean
): string {
  return `deadends_${moduleName(config)}_${text}_${moduleName(mode)}_${marked ? 1 : 0}`;
}

/**
 * The module `name` of one set of plans, one text and one mode: its step moves, where no work can
 * happen, to one marked copy of the state when `marked`, and is `workflow`'s step when not.
 */
export function deadendsModule(
  name: string,
  config: string,
  text: ModelText,
  mode: string,
  marked: boolean
): string {
  const [imp, plans] = get(CONFIGS, config);
  const [drop, flags] = get(MODES, mode);
  const lines = [
    `module ${name} {`,
    `  ${imp}`,
    '  import plan_form.REDUCE_ALL from "./plan_form"',
    `  import workflow(PLANS = ${plans}, TEXTS = Set("${text}"), SETUPS = [], DROP = "${drop}", FOCUS = Set(),`,
    "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
    `    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = ${flags}) as wf from "./workflow"`,
    "  var marked: bool",
    "  action init = all { wf::init, marked' = false }",
  ];
  if (marked) {
    lines.push(
      "  action step = if (wf::workEnabled(wf::state)) all { wf::step, marked' = false }",
      "    else all { wf::state' = {",
      '      val forgot = wf::state.with("ci", wf::state.info.tasks.mapBy(t =>',
      '        if (wf::started(wf::state, t)) wf::state.ci.get(t) else "none"))',
      '        .with("tookHead", false).with("joinedReturn", false).with("nextChanged", false)',
      '      forgot.with("measured", wf::measure(forgot)) },',
      "      wf::viol' = wf::viol, marked' = true }"
    );
  } else {
    lines.push("  action step = all { wf::step, marked' = false }");
  }
  return [...lines, "}", ""].join("\n");
}

/** The settings of the model tools that `install-model-tools/install.sh --java` prints. */
const TOOL_SETTINGS = [
  "QUINT",
  "QUINT_VERSION",
  "QUINT_HOME",
  "APALACHE_VERSION",
  "JAVA_HOME",
] as const;
type Tools = Record<(typeof TOOL_SETTINGS)[number], string>;

/**
 * Checks MODELS_JAVA=1 and every required tool setting in the environment. Prints the refusal and
 * returns undefined when a prerequisite is missing.
 */
function requireTools(): Tools | undefined {
  const env = process.env;
  if (env.MODELS_JAVA !== "1") {
    console.log(
      "deadends.ts runs TLC: set MODELS_JAVA=1 only in CI or in a build Job, never in a development pod"
    );
    return undefined;
  }
  const missing = TOOL_SETTINGS.filter((name) => !env[name]);
  if (missing.length > 0) {
    console.error(
      `deadends.ts reads the model tools from the environment, which lacks ${missing.join(", ")}: ` +
        "export what `.github/actions/install-model-tools/install.sh --java <tools dir>` prints " +
        '(tests/models/plan-workflow/README.md, "Run it")'
    );
    return undefined;
  }
  return Object.fromEntries(TOOL_SETTINGS.map((name) => [name, env[name] ?? ""])) as Tools;
}

/**
 * The verdict of a TLC run of Quint from its output `out` and its exit `code` ("timeout" when it
 * did not end in time), and the count of distinct states that the output gives last.
 */
export function tlcVerdict(out: string, code: number | null | "timeout") {
  let counts = [...out.matchAll(/^([\d,]+) distinct states found/gm)];
  if (counts.length === 0) counts = [...out.matchAll(/([\d,]+) distinct states found/g)];
  const states = counts.at(-1)?.[1] ?? "";
  let verdict: string;
  if (
    /^Error: (?:Invariant \S+ is violated|Temporal propert(?:y \S+ was|ies were) violated)/m.test(
      out
    )
  ) {
    verdict = "counterexample";
  } else if (
    code === 0 &&
    /^Model checking completed\. No error has been found\./m.test(out) &&
    Number(states.replaceAll(",", "")) > 0
  ) {
    verdict = "holds";
  } else {
    verdict = code === "timeout" ? "does not fit the budget" : `no result (exit ${code})`;
  }
  return { verdict, states };
}

/** The result of one TLC run: its verdict, its time in seconds, its count of states and output. */
interface TlcRun {
  verdict: string;
  secs: number;
  states: string;
  out: string;
}

/** Runs Quint's TLC on the modules of the model's directory. */
export class Runner {
  private runs = 0;

  private constructor(
    private readonly tools: Tools,
    private readonly env: Record<string, string | undefined>,
    private readonly budget: number,
    private readonly dir: string,
    private readonly config: string
  ) {}

  /** A runner with the tools `tools`, each of whose TLC runs ends at `budget` seconds. */
  static async create(tools: Tools, budget: number): Promise<Runner> {
    const env: Record<string, string | undefined> = { ...process.env, ...tools, NO_COLOR: "1" };
    env.PATH = `${join(tools.JAVA_HOME, "bin")}:${dirname(tools.QUINT)}:${env.PATH ?? "/bin:/usr/bin"}`;
    const dir = await mkdtemp(join(tmpdir(), "deadends-tlc-"));
    const config = join(dir, "tlc.json");
    try {
      await writeFile(config, JSON.stringify(TLC_CONFIG));
    } catch (err) {
      await rm(dir, { recursive: true, force: true });
      throw err;
    }
    return new Runner(tools, env, budget, dir, config);
  }

  /** Deletes the TLC configuration and any temporary file that is left. */
  async close(): Promise<void> {
    await rm(this.dir, { recursive: true, force: true });
  }

  /**
   * Runs Quint in a session of its own, its output in files (Apalache inherits Quint's
   * descriptors; a pipe can stay open after Quint exits). At `timeout` seconds, or at an
   * interrupt, it kills the session's process group, which holds any TLC and Apalache server.
   */
  async quint(args: string[], timeout: number) {
    const start = performance.now();
    const id = ++this.runs;
    const paths = [join(this.dir, `out-${id}`), join(this.dir, `err-${id}`)];
    const fds = paths.map((p) => openSync(p, "w"));
    try {
      let child: ChildProcess;
      try {
        child = spawn(this.tools.QUINT, args, {
          cwd: MODEL_DIR,
          env: this.env,
          detached: true,
          stdio: ["inherit", fds[0], fds[1]],
        });
      } finally {
        for (const fd of fds) closeSync(fd);
      }
      let timedOut = false;
      let interrupted = false;
      const kill = () => {
        // A child that did not start has no pid; process.kill(-0) would signal this process's group.
        if (child.pid === undefined) return;
        try {
          process.kill(-child.pid, "SIGKILL");
        } catch {
          // The group has ended.
        }
      };
      const onInterrupt = () => {
        interrupted = true;
        kill();
      };
      const { promise, resolve } = Promise.withResolvers<{ code: number | null; error?: Error }>();
      const timer = setTimeout(() => {
        timedOut = true;
        kill();
      }, timeout * 1000);
      const done = (result: { code: number | null; error?: Error }) => {
        clearTimeout(timer);
        process.off("SIGINT", onInterrupt);
        resolve(result);
      };
      process.on("SIGINT", onInterrupt);
      child.once("error", (error) => done({ code: null, error }));
      child.once("exit", (code, signal) =>
        done({ code: code ?? -(signal ? constants.signals[signal] : 0) })
      );
      const ended = await promise;
      if (interrupted) throw new Error(`quint ${args[0]}: interrupted`);
      if (ended.error) throw new Error(`quint ${args[0]}: ${ended.error.message}`);
      // Quint's stdout, then its stderr.
      const out = (await Promise.all(paths.map((p) => readFile(p, "utf8")))).join("");
      const code: number | null | "timeout" = timedOut ? "timeout" : ended.code;
      return { out, code, secs: (performance.now() - start) / 1000 };
    } finally {
      await Promise.all(paths.map((p) => rm(p, { force: true })));
    }
  }

  /** TLC's run of the module `module` with the flags `flags`, within the budget. */
  async tlc(module: string, flags: string[]): Promise<TlcRun> {
    const { out, code, secs } = await this.quint(
      [
        "verify",
        `${module}.qnt`,
        "--main",
        module,
        "--backend=tlc",
        "--apalache-version",
        this.tools.APALACHE_VERSION,
        "--tlc-config",
        this.config,
        "--verbosity=3",
        ...flags,
      ],
      this.budget
    );
    return { ...tlcVerdict(out, code), secs, out };
  }
}

/** Parses the documented command line of deadends.ts, or throws a one-line refusal. */
export function parseArgs(args: string[]): number {
  if (args.length === 0) return DEFAULT_BUDGET;
  const [flag, value, ...more] = args;
  if (
    flag === "--budget" &&
    value !== undefined &&
    more.length === 0 &&
    /^\d+$/.test(value) &&
    Number.isInteger(Number(value))
  ) {
    return Number(value);
  }
  throw new Error("usage: deadends.ts [--budget SECONDS]");
}

async function main(args: string[]): Promise<number> {
  let budget: number;
  try {
    budget = parseArgs(args);
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err));
    return 2;
  }
  const tools = requireTools();
  if (!tools) return 3;
  const runner = await Runner.create(tools, budget);
  let differ = false;
  try {
    for (const config of Object.keys(CONFIGS)) {
      for (const text of TEXTS) {
        const counts: (number | null)[] = [];
        for (const mode of Object.keys(MODES)) {
          const sizes: (number | null)[] = [];
          for (const marked of [true, false]) {
            const name = deadendsModuleName(config, text, mode, marked);
            const path = join(MODEL_DIR, `${name}.qnt`);
            let run: TlcRun;
            try {
              await writeFile(path, deadendsModule(name, config, text, mode, marked));
              run = await runner.tlc(name, ["--no-invariant"]);
            } finally {
              await rm(path, { force: true });
            }
            const { verdict, secs, states } = run;
            sizes.push(verdict === "holds" && states ? Number(states.replaceAll(",", "")) : null);
            console.log(
              `${config} ${text} ${mode} marked=${marked ? "True" : "False"}: ${verdict}, ` +
                `${states} distinct states, ${Math.round(secs)} s`
            );
          }
          const withMove = at(sizes, 0);
          const without = at(sizes, 1);
          const count = withMove !== null && without !== null ? withMove - without : null;
          counts.push(count);
          console.log(
            `${config} ${text} ${mode}: ${count ?? "None"} states where no work can happen`
          );
        }
        const [on, off] = counts;
        const same = on !== null && on === off;
        differ = differ || !same;
        console.log(`${config} ${text}: ${same ? "equal" : "NOT EQUAL"}`);
      }
    }
  } finally {
    await runner.close();
  }
  return differ ? 1 : 0;
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
