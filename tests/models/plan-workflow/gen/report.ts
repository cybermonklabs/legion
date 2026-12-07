/**
 * Writes the per-text and per-plan results of the plan-workflow model as Markdown.
 *
 *   MODELS_JAVA=1 bun tests/models/plan-workflow/gen/report.ts <out.md> [<unit>...]
 *       [--budget SECONDS] [--sim-samples N] [--sim-steps N]
 *
 * A unit is the main module of a depth (`ci`: `plan_workflow.qnt`; `deep`: `deep.qnt`; `sim_deep`:
 * `sim_deep.qnt`) or a corpus plan file name without `.qnt` (`INFRA-1232-normal`); with no unit
 * given, `ci` and every corpus plan. Each unit runs once for each text, `approved`, `variant` and
 * `variant2`: a main module with its plans and setups of that text, a corpus plan alone with one
 * failed report for each step and no other act of the environment or the owner. For each run, TLC
 * checks the hold invariants of the manifest entry (`measureDecreases` among them) together (each
 * alone after a violation) and each violate invariant alone, each within the budget (default 1800
 * seconds). A corpus unit skips the `*OnFixtures` properties, which read only the fixture setups
 * marked for them. Once a TLC check does not end within the budget, TLC checks nothing more of
 * that run, and Quint's Rust simulator checks each invariant of the run that TLC neither proved nor
 * broke (the hold invariants together), with seed 0x6542 and `--sim-samples` samples (default 500)
 * of `--sim-steps` steps (default 200), within three times the budget. `sim_deep`, the deeper
 * run's simulator, runs no TLC: the simulator checks each of its invariants with seed 0x6542 and
 * the samples and steps of the manifest's `depths.deep.simulate`, which names no seed.
 * Each counterexample, TLC's or the simulator's, is printed step by step: the paths of the state
 * whose value changed, except `measured`, a function of the rest of the state. TLC runs only with
 * MODELS_JAVA=1, in CI or in a build Job (tests/models/README.md).
 *
 * The script reads the tools from the environment, as `go -C tools run ./models/cmd/models tools
 * --java` prints them (README.md, "Run it"): QUINT, QUINT_VERSION, QUINT_HOME, APALACHE_VERSION
 * and JAVA_HOME. It refuses to run without one of them, in one line that names each one missing.
 * Each Quint call runs in a process group of its own, which its timeout kills, so that a timed-out
 * TLC leaves no Java or Apalache process. The script deletes each module that it writes and its
 * TLC configuration, also on a failure.
 *
 * gen/report.test.ts checks the modules that the script writes, and its readers of TLC's output,
 * the simulator's output and an ITF trace on the runs recorded in gen/testdata/.
 */
import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { closeSync, openSync } from "node:fs";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { constants, tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { MODEL_DIR } from "./faults";
import { at, CORPUS_DIR } from "./plans";

const ROOT = join(MODEL_DIR, "..", "..", "..");
const MANIFEST = join(MODEL_DIR, "..", "manifest.json");

export const TEXTS = ["approved", "variant", "variant2"];
export const DEFAULT_BUDGET = 1800;
const SEED = "--seed=0x6542";
const SAMPLES = 500;
const STEPS = 200;
/** The main module of each depth, a unit of its own. */
export const MAINS: Record<string, string> = {
  ci: "plan_workflow.qnt",
  deep: "deep.qnt",
  sim_deep: "sim_deep.qnt",
};
const DECIDED = ["holds", "counterexample"];
const TOKEN = /\s*(\|->|:>|@@|<<|>>|"(?:[^"\\]|\\.)*"|-?\d+|[A-Za-z_][A-Za-z0-9_]*|[[\](){},])/g;

/** A property of the manifest entry. */
interface Property {
  name: string;
  kind: string;
  temporal?: boolean;
}

/** What the scripts read of the manifest entry of the plan-workflow model. */
interface Entry {
  properties: Property[];
  depths: {
    deep: {
      simulate: { samples: number; steps: number };
      exhaustive: { workers: number; heap: string };
    };
  };
}

/** The manifest entry of the plan-workflow model. */
export async function planEntry(): Promise<Entry> {
  const manifest = JSON.parse(await readFile(MANIFEST, "utf8"));
  const entry = manifest.models.find((m: { id: string }) => m.id === "plan-workflow");
  if (!entry) throw new Error("the manifest has no entry plan-workflow");
  return entry;
}

/** A name as a part of a Quint module's name: each character but a letter, a digit and `_` is `_`. */
export function moduleName(name: string): string {
  return name.replace(/[^A-Za-z0-9_]/g, "_");
}

/** The lines of a generated module that import `workflow` for one text, with no setup. */
export function workflowImport(
  plans: string,
  text: string,
  drop = "",
  witnessFlags = "false"
): string[] {
  return [
    '  import plan_form.REDUCE_ALL from "./plan_form"',
    `  import workflow(PLANS = ${plans}, TEXTS = Set("${text}"), SETUPS = [], DROP = "${drop}", FOCUS = "",`,
    "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
    `    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = ${witnessFlags}) as wf from "./workflow"`,
  ];
}

/**
 * The module `name` of a main unit for one text: the main module `source` of the file `file`
 * renamed, with `text` alone of its texts and only the setups of that text. Throws when a part
 * that it replaces is not in `source` exactly once.
 */
export function mainUnitSource(source: string, file: string, name: string, text: string): string {
  const substitutions: [RegExp, (match: string, ...groups: string[]) => string][] = [
    [/module \w+ \{/g, () => `module ${name} {`],
    [/TEXTS = Set\([^)]*\)/g, () => `TEXTS = Set("${text}")`],
    [
      /SETUPS = ([^,]*?\)),/g,
      (_, setups) => `SETUPS = (${setups}).select(s => s.text == "${text}"),`,
    ],
  ];
  let src = source;
  for (const [pattern, replace] of substitutions) {
    const count = src.match(pattern)?.length ?? 0;
    if (count !== 1) throw new Error(`${file}: ${pattern} matches ${count} times, not once`);
    src = src.replace(pattern, replace);
  }
  return src;
}

/**
 * The module `name` of a corpus unit for one text: the corpus plan `unit` alone, with one failed
 * report for each step and no other act, and a definition for each property of `props`.
 */
export function corpusUnitSource(
  name: string,
  unit: string,
  text: string,
  props: Property[]
): string {
  return [
    `module ${name} {`,
    `  import corpus_${moduleName(unit)} as P from "./corpus/${unit}"`,
    ...workflowImport("[P::PLAN]", text),
    "  action init = wf::init",
    "  action step = wf::step",
    ...props.map((p) => `  ${p.temporal ? "temporal" : "val"} ${p.name} = wf::${p.name}`),
    "}",
    "",
  ].join("\n");
}

/** The Quint module `name` of one unit and one text. */
export async function unitSource(
  name: string,
  unit: string,
  text: string,
  props: Property[]
): Promise<string> {
  const main = Object.hasOwn(MAINS, unit) ? MAINS[unit] : undefined;
  if (main === undefined) return corpusUnitSource(name, unit, text, props);
  return mainUnitSource(await readFile(join(MODEL_DIR, main), "utf8"), main, name, text);
}

/**
 * The settings of the model tools that `go -C tools run ./models/cmd/models tools --java`
 * prints.
 */
const TOOL_SETTINGS = [
  "QUINT",
  "QUINT_VERSION",
  "QUINT_HOME",
  "APALACHE_VERSION",
  "JAVA_HOME",
] as const;
type Tools = Record<(typeof TOOL_SETTINGS)[number], string>;

/**
 * Checks MODELS_JAVA=1 and every required tool setting in `env`. Prints the refusal and returns
 * undefined when a prerequisite is missing.
 */
export function requireTools(
  script: string,
  env: Record<string, string | undefined> = process.env
): Tools | undefined {
  if (env.MODELS_JAVA !== "1") {
    console.log(
      `${script} runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)`
    );
    return undefined;
  }
  const missing = TOOL_SETTINGS.filter((name) => !env[name]);
  if (missing.length > 0) {
    console.error(
      `${script} reads the model tools from the environment, which lacks ${missing.join(", ")}: ` +
        "export what `go -C tools run ./models/cmd/models tools --java` prints " +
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
  let verdict: string;
  if (
    /^Error: (?:Invariant \S+ is violated|Temporal propert(?:y \S+ was|ies were) violated)/m.test(
      out
    )
  ) {
    verdict = "counterexample";
  } else if (
    /^Model checking completed\. No error has been found\./m.test(out) &&
    /\b[1-9][0-9]* distinct states found\b/.test(out)
  ) {
    verdict = "holds";
  } else {
    verdict = code === "timeout" ? "does not fit the budget" : `no result (exit ${code})`;
  }
  let states = [...out.matchAll(/^([\d,]+) distinct states found/gm)];
  if (states.length === 0) states = [...out.matchAll(/([\d,]+) distinct states found/g)];
  return { verdict, states: states.at(-1)?.[1] ?? "" };
}

/**
 * The verdict of a run of Quint's simulator from its output `out` and its exit `code`, and
 * whether it found a violation, whose trace is then in the ITF file of the run.
 */
export function simVerdict(out: string, code: number | null | "timeout") {
  const found = [...out.matchAll(/^\s*❌\s+(\S+)\s*$/gm)].map((m) => m[1]);
  if (found.length > 0) return { verdict: `counterexample: ${found.join(", ")}`, violated: true };
  if (/^\[(?:ok|warning)\] No violation found/m.test(out))
    return { verdict: "no violation found", violated: false };
  return { verdict: `no result (exit ${code})`, violated: false };
}

/** The result of one TLC run: its verdict, its time in seconds, its count of states and output. */
export interface TlcRun {
  verdict: string;
  secs: number;
  states: string;
  out: string;
}

/** Runs Quint's TLC and simulator on the modules of the model's directory. */
export class Runner {
  readonly sim: string[];
  private runs = 0;

  private constructor(
    private readonly tools: Tools,
    private readonly env: Record<string, string | undefined>,
    private readonly budget: number,
    private readonly dir: string,
    private readonly config: string,
    samples: number,
    steps: number
  ) {
    this.sim = [`--max-samples=${samples}`, `--max-steps=${steps}`, SEED];
  }

  /** A runner with the tools `tools`, whose TLC runs have the deep depth's workers and heap. */
  static async create(
    entry: Entry,
    tools: Tools,
    budget: number,
    samples = SAMPLES,
    steps = STEPS
  ): Promise<Runner> {
    const env: Record<string, string | undefined> = { ...process.env, ...tools, NO_COLOR: "1" };
    env.PATH = `${join(tools.JAVA_HOME, "bin")}:${dirname(tools.QUINT)}:${env.PATH ?? "/bin:/usr/bin"}`;
    const bounds = entry.depths.deep.exhaustive;
    const dir = await mkdtemp(join(tmpdir(), "report-tlc-"));
    const config = join(dir, "tlc.json");
    try {
      await writeFile(
        config,
        JSON.stringify({ workers: bounds.workers, maxHeap: `-Xmx${bounds.heap}` })
      );
    } catch (err) {
      await rm(dir, { recursive: true, force: true });
      throw err;
    }
    return new Runner(tools, env, budget, dir, config, samples, steps);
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

  /** The simulator's verdict on `names`, its time, and the trace of a violation (or undefined). */
  async simulate(module: string, names: string[], sim: string[]) {
    const itf = join(this.dir, `report-trace-${++this.runs}.itf.json`);
    try {
      const { out, code, secs } = await this.quint(
        [
          "run",
          `${module}.qnt`,
          "--main",
          module,
          "--backend=rust",
          "--n-threads=1",
          ...sim,
          "--verbosity=3",
          "--invariants",
          ...names,
          `--out-itf=${itf}`,
        ],
        3 * this.budget
      );
      const { verdict, violated } = simVerdict(out, code);
      const lines = violated ? itfTrace(JSON.parse(await readFile(itf, "utf8"))) : undefined;
      return { verdict, secs, lines };
    } finally {
      await rm(itf, { force: true });
    }
  }
}

/**
 * A value of a trace as the report prints it: a record or a function as a map from field or key
 * (as `show` prints the key) to value, a set or a tuple as its text, or a string, an integer or a
 * Boolean; null where a state lacks the variable.
 */
export type Value = string | bigint | number | boolean | null | Map<string, Value>;

function equal(a: Value, b: Value): boolean {
  if (a instanceof Map && b instanceof Map) {
    if (a.size !== b.size) return false;
    for (const [key, x] of a) {
      const y = b.get(key);
      if (y === undefined || !equal(x, y)) return false;
    }
    return true;
  }
  return a === b;
}

/**
 * A value as the report prints it: a variant of no value as its tag, a record or a function as
 * `{key: value, ...}`, a set, a tuple or the empty string as it is, a string single-quoted,
 * a Boolean as `True`/`False`, null as `None`.
 */
export function show(v: Value): string {
  if (v instanceof Map) {
    const [first] = v;
    if (
      first !== undefined &&
      v.size === 1 &&
      first[1] instanceof Map &&
      first[1].size === 1 &&
      first[1].get("tag") === "UNIT"
    ) {
      return first[0];
    }
    return `{${[...v].map(([k, x]) => `${k}: ${show(x)}`).join(", ")}}`;
  }
  if (typeof v === "string") return v === "" || v[0] === "{" || v[0] === "<" ? v : `'${v}'`;
  if (typeof v === "boolean") return v ? "True" : "False";
  return v === null ? "None" : `${v}`;
}

const CLOSE: Record<string, string> = { "[": "]", "(": ")", "{": "}", "<<": ">>" };

/** The value of TLC's tokens `toks` from the `i`th, and the index of the token after it. */
function parseValue(toks: string[], i: number): [Value, number] {
  const tok = at(toks, i);
  const close = Object.hasOwn(CLOSE, tok) ? CLOSE[tok] : undefined;
  if (close !== undefined) {
    let j = i + 1;
    const rec = new Map<string, Value>();
    const items: string[] = [];
    let value: Value;
    while (toks[j] !== close) {
      if (tok === "[") {
        const name = at(toks, j);
        [value, j] = parseValue(toks, j + 2);
        rec.set(name, value);
      } else if (tok === "(") {
        let key: Value;
        [key, j] = parseValue(toks, j);
        [value, j] = parseValue(toks, j + 1);
        rec.set(show(key), value);
      } else {
        [value, j] = parseValue(toks, j);
        items.push(show(value));
      }
      if (toks[j] === "," || toks[j] === "@@") j += 1;
    }
    if (tok === "[" || tok === "(") return [rec, j + 1];
    return [tok === "{" ? `{${items.sort().join(", ")}}` : `<<${items.join(", ")}>>`, j + 1];
  }
  if (tok.startsWith('"')) return [tok.slice(1, -1), i + 1];
  if (/^-?\d+$/.test(tok)) return [BigInt(tok), i + 1];
  return [tok === "TRUE" ? true : tok === "FALSE" ? false : tok, i + 1];
}

/** Appends to `out` each path from `path` down at which `b` differs from `a`, with both values. */
function changes(a: Value, b: Value, path: string, out: string[]): void {
  if (
    a instanceof Map &&
    b instanceof Map &&
    a.size === b.size &&
    [...a.keys()].every((k) => b.has(k))
  ) {
    for (const [key, x] of a) changes(x, b.get(key) ?? null, `${path}.${key}`, out);
  } else if (!equal(a, b)) {
    out.push(`${path}: ${show(a)} -> ${show(b)}`);
  }
}

/** A value of an ITF trace as the TLC trace's parser gives it. */
function itfValue(v: unknown): Value {
  const shown = (xs: unknown[]) => xs.map((x) => show(itfValue(x)));
  if (Array.isArray(v)) return `<<${shown(v).join(", ")}>>`;
  if (v === null || typeof v !== "object") return v as Value;
  const o = v as Record<string, unknown>;
  const has = (key: string) => Object.hasOwn(o, key);
  if (has("#bigint")) return BigInt(o["#bigint"] as string);
  if (has("#set"))
    return `{${shown(o["#set"] as unknown[])
      .sort()
      .join(", ")}}`;
  if (has("#tup")) return `<<${shown(o["#tup"] as unknown[]).join(", ")}>>`;
  if (has("#map"))
    return new Map(
      (o["#map"] as [unknown, unknown][]).map(([k, x]) => [show(itfValue(k)), itfValue(x)])
    );
  const keys = Object.keys(o);
  if (keys.length === 2 && has("tag") && has("value")) {
    const empty = JSON.stringify(o.value);
    return empty === "{}" || empty === '{"#tup":[]}'
      ? (o.tag as Value)
      : `${o.tag}(${show(itfValue(o.value))})`;
  }
  return new Map(keys.map((k) => [k, itfValue(o[k])]));
}

/** States, each a map of variable to value, as the state-by-state changes that the report prints. */
function steps(states: Map<string, Value>[]): string[] {
  const lines: string[] = [];
  let prev: Map<string, Value> | undefined;
  states.forEach((cur, n) => {
    const state = cur.get("state");
    // A function of the rest of the state (README.md) that changes at nearly every step.
    if (state instanceof Map) state.delete("measured");
    if (prev === undefined) {
      const info = state instanceof Map ? state.get("info") : undefined;
      const field = (key: string) => {
        const v = info instanceof Map ? (info.get(key) ?? null) : null;
        return typeof v === "string" ? `'${v}'` : show(v);
      };
      lines.push(`State ${n + 1}: the run of ${field("name")}, text ${field("text")}`);
    } else {
      const out: string[] = [];
      for (const [key, value] of cur) changes(prev.get(key) ?? null, value, key, out);
      lines.push(`State ${n + 1}:`);
      lines.push(...(out.length > 0 ? out.map((line) => `  ${line}`) : ["  (no change)"]));
    }
    prev = cur;
  });
  return lines;
}

/** The simulator's trace (an ITF document), step by step. */
export function itfTrace(itf: { states: Record<string, unknown>[] }): string[] {
  return steps(
    itf.states.map(
      (s) =>
        new Map(
          Object.keys(s)
            .filter((k) => !k.startsWith("#"))
            .map((k) => [k.replace(/^.*::/, ""), itfValue(s[k])])
        )
    )
  );
}

/** The first TLC counterexample of a log, step by step. */
export function tlcTrace(text: string): string[] {
  const start = /^Error: The behavior up to this point is:/m.exec(text);
  if (!start) return ["(the log holds no trace)"];
  let chunk = text.slice(start.index + start[0].length);
  const end = /^[\d,]+ states generated/m.exec(chunk);
  if (end) chunk = chunk.slice(0, end.index);
  const parts = chunk.split(/^State (\d+):[^\n]*$/m);
  const states: Map<string, Value>[] = [];
  for (let i = 1; i < parts.length; i += 2) {
    const state = at(parts, i + 1);
    const body = at(state.split(/^(?:Back to state|Stuttering)/m), 0);
    const cur = new Map<string, Value>();
    for (const part of body.trim().split(/^\/\\ /m)) {
      const assignment = part.trim();
      const eq = assignment.indexOf(" = ");
      const name = eq < 0 ? assignment : assignment.slice(0, eq);
      const rest = eq < 0 ? "" : assignment.slice(eq + 3);
      if (name) {
        const toks = [...rest.matchAll(TOKEN)].map((m) => at(m, 1));
        cur.set(name.replace(/^.*_wf_/, ""), parseValue(toks, 0)[0]);
      }
    }
    states.push(cur);
  }
  const lines = steps(states);
  const loop = /^(Back to state: ?\d+|Stuttering)/m.exec(chunk);
  if (loop) lines.push(at(loop, 1));
  return lines;
}

async function reportUnit(
  runner: Runner,
  unit: string,
  props: Property[],
  md: string[],
  sim: string[]
): Promise<void> {
  const holds = props.filter((p) => p.kind === "hold" && !p.temporal).map((p) => p.name);
  const others = props.filter((p) => p.kind !== "hold" || p.temporal);
  for (const text of TEXTS) {
    const module = `report_${moduleName(unit)}_${text}`;
    const path = join(MODEL_DIR, `${module}.qnt`);
    try {
      await writeFile(path, await unitSource(module, unit, text, props));
      md.push(`### ${unit}, ${text}\n`);
      md.push("| Property | Checker | Result | Distinct states | Time |");
      md.push("| --- | --- | --- | --- | --- |");
      const traces: [string, string[]][] = [];

      const row = (name: string, { verdict, secs, states, out }: TlcRun) => {
        md.push(`| \`${name}\` | TLC | ${verdict} | ${states} | ${Math.round(secs)} s |`);
        if (verdict === "counterexample") traces.push([`\`${name}\` (TLC)`, tlcTrace(out)]);
      };

      let undecided = [holds];
      let fits = unit !== "sim_deep";
      if (fits) {
        const run = await runner.tlc(module, ["--invariants", ...holds]);
        row(`the ${holds.length} hold invariants together`, run);
        undecided = DECIDED.includes(run.verdict) ? [] : [holds];
        fits = run.verdict !== "does not fit the budget";
        if (run.verdict === "counterexample") {
          for (const name of holds) row(name, await runner.tlc(module, [`--invariant=${name}`]));
        }
      }
      for (const p of others) {
        let verdict: string | undefined;
        if (fits) {
          const flag = p.temporal ? "temporal" : "invariant";
          const run = await runner.tlc(module, [`--${flag}=${p.name}`]);
          row(p.name, run);
          verdict = run.verdict;
          fits = verdict !== "does not fit the budget" || Boolean(p.temporal);
        }
        if (!DECIDED.includes(verdict ?? "") && !p.temporal) undecided.push([p.name]);
      }
      if (!fits) {
        for (const names of undecided) {
          const { verdict, secs, lines } = await runner.simulate(module, names, sim);
          const label =
            names.length === 1 ? names[0] : `the ${names.length} hold invariants together`;
          md.push(
            `| \`${label}\` | Quint simulator, ${sim.join(" ")} | ${verdict} | | ${Math.round(secs)} s |`
          );
          if (lines && lines.length > 0) traces.push([`\`${label}\` (the simulator)`, lines]);
        }
      }
      md.push("");
      for (const [name, lines] of traces) {
        md.push(`Counterexample of ${name}:\n`, "```");
        for (const line of lines) md.push(line);
        md.push("```\n");
      }
    } finally {
      await rm(path, { force: true });
    }
  }
}

const USAGE =
  "usage: report.ts <out.md> [<unit>...] [--budget SECONDS] [--sim-samples N] [--sim-steps N]";

export interface ReportArgs {
  out: string;
  units: string[];
  budget: number;
  samples: number;
  steps: number;
}

/** Parses the documented command line of report.ts, or throws a one-line refusal. */
export function parseArgs(args: string[]): ReportArgs {
  let budget = DEFAULT_BUDGET;
  let samples = SAMPLES;
  let steps = STEPS;
  const positionals: string[] = [];
  for (let i = 0; i < args.length; i++) {
    const arg = at(args, i);
    if (arg === "--budget" || arg === "--sim-samples" || arg === "--sim-steps") {
      const value = args[++i];
      if (value === undefined || !/^\d+$/.test(value)) {
        throw new Error(`report.ts: ${arg} expects a non-negative integer`);
      }
      const n = Number(value);
      if (arg === "--budget") budget = n;
      else if (arg === "--sim-samples") samples = n;
      else steps = n;
    } else if (arg.startsWith("-")) {
      throw new Error(`report.ts: unknown option ${arg}`);
    } else {
      positionals.push(arg);
    }
  }
  const [out, ...units] = positionals;
  if (out === undefined) throw new Error(USAGE);
  return { out, units, budget, samples, steps };
}

/** The corpus plans, by file name without `.qnt`, in order. */
async function corpusUnits(): Promise<string[]> {
  return (await readdir(CORPUS_DIR))
    .filter((f) => /^INFRA-.*\.qnt$/.test(f))
    .map((f) => f.slice(0, -".qnt".length))
    .sort();
}

async function main(args: string[]): Promise<number> {
  let parsed: ReportArgs;
  try {
    parsed = parseArgs(args);
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err));
    return 2;
  }
  const tools = requireTools("report.ts");
  if (!tools) return 3;
  const { out, units, budget, samples, steps: simSteps } = parsed;
  const entry = await planEntry();
  const props = entry.properties.filter((p) => p.kind !== "witness");
  const selected = units.length > 0 ? units : ["ci", ...(await corpusUnits())];
  const deep = entry.depths.deep.simulate;
  const runner = await Runner.create(entry, tools, budget, samples, simSteps);
  try {
    const git = spawnSync("git", ["rev-parse", "HEAD"], { cwd: ROOT, encoding: "utf8" });
    if (git.error) throw git.error;
    const head = git.stdout.trim();
    const md = [
      `Made by \`gen/report.ts\` at commit ${head || "(not a git checkout)"}, budget ${budget} s for each ` +
        `TLC run, Quint ${tools.QUINT_VERSION}, Apalache ${tools.APALACHE_VERSION}.\n`,
    ];
    for (const unit of selected) {
      const unitProps = Object.hasOwn(MAINS, unit)
        ? props
        : props.filter((p) => !p.name.endsWith("OnFixtures"));
      const sim =
        unit !== "sim_deep"
          ? runner.sim
          : [`--max-samples=${deep.samples}`, `--max-steps=${deep.steps}`, SEED];
      await reportUnit(runner, unit, unitProps, md, sim);
      await writeFile(out, `${md.join("\n")}\n`);
    }
  } finally {
    await runner.close();
  }
  return 0;
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
