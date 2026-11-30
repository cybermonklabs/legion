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
 * run's simulator, runs no TLC: the simulator checks each of its invariants with the seed, samples
 * and steps of the manifest's `depths.deep.simulate`.
 * Each counterexample, TLC's or the simulator's, is printed step by step: the paths of the state
 * whose value changed, except `measured`, a function of the rest of the state. TLC runs only with
 * MODELS_JAVA=1, in CI or in a build Job (tests/models/README.md).
 *
 * The script reads the tools from the environment, as `python3 tests/models/models.py tools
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
import { CORPUS_DIR } from "./plans";

const ROOT = join(MODEL_DIR, "..", "..", "..");
const MANIFEST = join(MODEL_DIR, "..", "manifest.json");

export const TEXTS = ["approved", "variant", "variant2"];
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
export interface Property {
  name: string;
  kind: string;
  temporal?: boolean;
}

/** What the scripts read of the manifest entry of the plan-workflow model. */
export interface Entry {
  properties: Property[];
  depths: {
    ci: { exhaustive: { workers: number; heap: string } };
    deep: { simulate: { seed: string; samples: number; steps: number } };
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
  return name.replace(/[^A-Za-z0-9_]/gu, "_");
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

/** The settings of the model tools that `python3 tests/models/models.py tools --java` prints. */
export const TOOL_SETTINGS = [
  "QUINT",
  "QUINT_VERSION",
  "QUINT_HOME",
  "APALACHE_VERSION",
  "JAVA_HOME",
] as const;
export type Tools = Record<(typeof TOOL_SETTINGS)[number], string>;

/** The tool settings that `env` lacks or sets empty. */
export function missingTools(env: Record<string, string | undefined>): string[] {
  return TOOL_SETTINGS.filter((name) => !env[name]);
}

/** The tool settings of `env`, which lacks none of them (`missingTools`). */
export function readTools(env: Record<string, string | undefined>): Tools {
  return Object.fromEntries(TOOL_SETTINGS.map((name) => [name, env[name] ?? ""])) as Tools;
}

/** The line with which `script` refuses to run without the tool settings `missing`. */
export function toolsRefusal(script: string, missing: string[]): string {
  return (
    `${script} reads the model tools from the environment, which lacks ${missing.join(", ")}: ` +
    "export what `python3 tests/models/models.py tools --java` prints " +
    '(tests/models/plan-workflow/README.md, "Run it")'
  );
}

/** What a command printed, its exit code (minus the signal that ended it), and what kept it short. */
interface Output {
  text: string;
  stderr: string;
  code: number | null;
  problem: string;
}

/**
 * Runs `args` in `cwd` in a session of its own, its output in files (Apalache inherits Quint's
 * descriptors; a pipe can stay open after Quint exits). At `timeout` seconds, or at an interrupt,
 * it kills the session's process group, which holds any TLC and Apalache server that Quint started.
 */
async function capture(
  args: string[],
  cwd: string,
  env: Record<string, string | undefined>,
  timeout: number
): Promise<Output> {
  const dir = await mkdtemp(join(tmpdir(), "report-output-"));
  try {
    const paths = [join(dir, "stdout"), join(dir, "stderr")];
    const fds = paths.map((p) => openSync(p, "w"));
    let child: ChildProcess;
    try {
      child = spawn(args[0], args.slice(1), {
        cwd,
        env,
        detached: true,
        stdio: ["inherit", fds[0], fds[1]],
      });
    } catch (err) {
      return { text: "", stderr: "", code: null, problem: String(err) };
    } finally {
      for (const fd of fds) closeSync(fd);
    }
    let problem = "";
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
    const timer =
      timeout * 1000 <= 2 ** 31 - 1
        ? setTimeout(() => {
            problem = `timed out after ${timeout}s`;
            kill();
          }, timeout * 1000)
        : undefined;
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
    if (interrupted) throw new Error(`${args[0]}: interrupted`);
    if (ended.error) return { text: "", stderr: "", code: null, problem: ended.error.message };
    const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
    try {
      const [text, stderr] = await Promise.all(
        paths.map(async (p) => decoder.decode(await readFile(p)))
      );
      return { text, stderr, code: ended.code, problem };
    } catch {
      return { text: "", stderr: "", code: ended.code, problem: "checker output is not UTF-8" };
    }
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

/** Python's `{x:.0f}` of seconds `x`: the nearest integer, a tie to the even one. */
export function wholeSeconds(x: number): string {
  const floor = Math.floor(x);
  const rest = x - floor;
  return `${rest > 0.5 || (rest === 0.5 && floor % 2 !== 0) ? floor + 1 : floor}`;
}

/** models.py `tlc_completed`: whether TLC's output says that it checked every state. */
export function tlcCompleted(text: string): boolean {
  return (
    /^Model checking completed\. No error has been found\./m.test(text) &&
    /\b[1-9][0-9]* distinct states found\b/.test(text)
  );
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
  } else if (tlcCompleted(out)) {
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
  private traces = 0;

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

  /** A runner with the tools `tools`, whose TLC runs have the ci depth's workers and heap. */
  static async create(
    entry: Entry,
    tools: Tools,
    budget: number,
    samples = SAMPLES,
    steps = STEPS
  ): Promise<Runner> {
    const env: Record<string, string | undefined> = { ...process.env, ...tools, NO_COLOR: "1" };
    env.PATH = `${dirname(tools.QUINT)}:${env.PATH ?? "/bin:/usr/bin"}`;
    env.PATH = `${join(tools.JAVA_HOME, "bin")}:${env.PATH}`;
    const bounds = entry.depths.ci.exhaustive;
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

  /** Deletes the TLC configuration and any trace that is left. */
  async close(): Promise<void> {
    await rm(this.dir, { recursive: true, force: true });
  }

  /** Runs Quint in its own session: a timeout kills the TLC and the Apalache server it started too. */
  async quint(args: string[], timeout: number) {
    const start = performance.now();
    const output = await capture([this.tools.QUINT, ...args], MODEL_DIR, this.env, timeout);
    if (output.problem && !output.problem.startsWith("timed out"))
      throw new Error(`quint ${args[0]}: ${output.problem}`);
    const code: number | null | "timeout" = output.problem ? "timeout" : output.code;
    return { out: output.text + output.stderr, code, secs: (performance.now() - start) / 1000 };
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
    this.traces += 1;
    const itf = join(this.dir, `report-trace-${this.traces}.itf.json`);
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

const UNIT: Value = new Map([["tag", "UNIT"]]);

/** Whether `a` and `b` are equal as Python compares them: an integer and a Boolean by value. */
function equal(a: Value, b: Value): boolean {
  if (a instanceof Map || b instanceof Map) {
    if (!(a instanceof Map && b instanceof Map) || a.size !== b.size) return false;
    for (const [key, x] of a) {
      const y = b.get(key);
      if (y === undefined || !equal(x, y)) return false;
    }
    return true;
  }
  if (typeof a === "string" || typeof b === "string" || a === null || b === null) return a === b;
  const x = typeof a === "boolean" ? BigInt(a) : a;
  const y = typeof b === "boolean" ? BigInt(b) : b;
  if (typeof x === typeof y) return x === y;
  const [int, num] = typeof x === "bigint" ? [x, y as number] : [y as bigint, x as number];
  return Number.isInteger(num) && BigInt(num) === int;
}

/** Strings in the order of their code points, as Python sorts them. */
function byCodePoint(a: string, b: string): number {
  // UTF-16 order differs from code point order only between a surrogate and U+E000 to U+FFFF.
  const rank = (c: number) =>
    c >= 0xd800 && c <= 0xdfff ? c + 0x2000 : c >= 0xe000 ? c - 0x800 : c;
  for (let i = 0; i < a.length && i < b.length; i++) {
    const d = rank(a.charCodeAt(i)) - rank(b.charCodeAt(i));
    if (d !== 0) return d;
  }
  return a.length - b.length;
}

/** Python's `repr` of a string. */
function reprString(s: string): string {
  const quote = s.includes("'") && !s.includes('"') ? '"' : "'";
  let out = quote;
  for (const ch of s) {
    const c = ch.codePointAt(0) ?? 0;
    if (ch === quote || ch === "\\") out += `\\${ch}`;
    else if (ch === "\n") out += "\\n";
    else if (ch === "\r") out += "\\r";
    else if (ch === "\t") out += "\\t";
    else if (c >= 0x20 && c < 0x7f) out += ch;
    else if (/[\p{C}\p{Z}]/u.test(ch)) {
      const [prefix, width] = c < 0x100 ? ["x", 2] : c < 0x10000 ? ["u", 4] : ["U", 8];
      out += `\\${prefix}${c.toString(16).padStart(width, "0")}`;
    } else out += ch;
  }
  return out + quote;
}

/** Python's `repr` of a value. */
function repr(v: Value): string {
  if (typeof v === "string") return reprString(v);
  if (typeof v === "boolean") return v ? "True" : "False";
  if (v === null) return "None";
  if (v instanceof Map)
    return `{${[...v].map(([k, x]) => `${reprString(k)}: ${repr(x)}`).join(", ")}}`;
  return `${v}`;
}

/**
 * A value as the report prints it: a variant of no value as its tag, a record or a function as
 * `{key: value, ...}`, a set, a tuple or the empty string as it is, any other value as Python's
 * `repr`.
 */
export function show(v: Value): string {
  if (v instanceof Map) {
    const [first] = v;
    if (v.size === 1 && equal(first[1], UNIT)) return first[0];
    return `{${[...v].map(([k, x]) => `${k}: ${show(x)}`).join(", ")}}`;
  }
  return typeof v === "string" && (v === "" || v[0] === "{" || v[0] === "<") ? v : repr(v);
}

const CLOSE: Record<string, string> = { "[": "]", "(": ")", "{": "}", "<<": ">>" };

/** The value of TLC's tokens `toks` from the `i`th, and the index of the token after it. */
function parseValue(toks: string[], i: number): [Value, number] {
  const tok = toks[i];
  const close = Object.hasOwn(CLOSE, tok) ? CLOSE[tok] : undefined;
  if (close !== undefined) {
    let at = i + 1;
    const rec = new Map<string, Value>();
    const items: string[] = [];
    let value: Value;
    while (toks[at] !== close) {
      if (tok === "[") {
        const name = toks[at];
        [value, at] = parseValue(toks, at + 2);
        rec.set(name, value);
      } else if (tok === "(") {
        let key: Value;
        [key, at] = parseValue(toks, at);
        [value, at] = parseValue(toks, at + 1);
        rec.set(show(key), value);
      } else {
        [value, at] = parseValue(toks, at);
        items.push(show(value));
      }
      if (toks[at] === "," || toks[at] === "@@") at += 1;
    }
    if (tok === "[" || tok === "(") return [rec, at + 1];
    const text =
      tok === "{" ? `{${items.sort(byCodePoint).join(", ")}}` : `<<${items.join(", ")}>>`;
    return [text, at + 1];
  }
  if (tok.startsWith('"')) return [tok.slice(1, -1), i + 1];
  if (/^-?\d+$/.test(tok)) return [BigInt(tok), i + 1];
  return [tok === "TRUE" ? true : tok === "FALSE" ? false : tok, i + 1];
}

/** Appends to `out` each path from `path` down at which `b` differs from `a`, with both values. */
function changes(a: Value, b: Value, path: string[], out: string[]): void {
  if (
    a instanceof Map &&
    b instanceof Map &&
    a.size === b.size &&
    [...a.keys()].every((k) => b.has(k))
  ) {
    for (const [key, x] of a) changes(x, b.get(key) ?? null, [...path, key], out);
  } else if (!equal(a, b)) {
    out.push(`${path.join(".")}: ${show(a)} -> ${show(b)}`);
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
      .sort(byCodePoint)
      .join(", ")}}`;
  if (has("#tup")) return `<<${shown(o["#tup"] as unknown[]).join(", ")}>>`;
  if (has("#map"))
    return new Map(
      (o["#map"] as [unknown, unknown][]).map(([k, x]) => [show(itfValue(k)), itfValue(x)])
    );
  const keys = Object.keys(o);
  if (keys.length === 2 && has("tag") && has("value")) {
    const value = o.value;
    const none =
      value !== null &&
      typeof value === "object" &&
      !Array.isArray(value) &&
      (Object.keys(value).length === 0 ||
        (Object.keys(value).length === 1 &&
          Array.isArray((value as Record<string, unknown>)["#tup"]) &&
          ((value as Record<string, unknown>)["#tup"] as unknown[]).length === 0));
    return none ? (o.tag as Value) : `${o.tag}(${show(itfValue(value))})`;
  }
  return new Map(keys.map((k) => [k, itfValue(o[k])]));
}

/** States, each a map of variable to value, as the state-by-state changes that the report prints. */
export function steps(states: Map<string, Value>[]): string[] {
  const lines: string[] = [];
  let prev: Map<string, Value> | undefined;
  states.forEach((cur, n) => {
    const state = cur.get("state");
    // A function of the rest of the state (README.md) that changes at nearly every step.
    if (state instanceof Map) state.delete("measured");
    if (prev === undefined) {
      const info = state instanceof Map ? state.get("info") : undefined;
      const [name, text] = ["name", "text"].map((key) =>
        repr(info instanceof Map ? (info.get(key) ?? null) : null)
      );
      lines.push(`State ${n + 1}: the run of ${name}, text ${text}`);
    } else {
      const out: string[] = [];
      for (const [key, value] of cur) changes(prev.get(key) ?? null, value, [key], out);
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
    const body = parts[i + 1].split(/^(?:Back to state|Stuttering)/m)[0];
    const cur = new Map<string, Value>();
    for (const part of body.trim().split(/^\/\\ /m)) {
      const assignment = part.trim();
      const at = assignment.indexOf(" = ");
      const name = at < 0 ? assignment : assignment.slice(0, at);
      const rest = at < 0 ? "" : assignment.slice(at + 3);
      if (name) {
        const toks = [...rest.matchAll(TOKEN)].map((m) => m[1]);
        cur.set(name.replace(/^.*_wf_/, ""), parseValue(toks, 0)[0]);
      }
    }
    states.push(cur);
  }
  const lines = steps(states);
  const loop = /^(Back to state: ?\d+|Stuttering)/m.exec(chunk);
  if (loop) lines.push(loop[1]);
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
        md.push(`| \`${name}\` | TLC | ${verdict} | ${states} | ${wholeSeconds(secs)} s |`);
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
            `| \`${label}\` | Quint simulator, ${sim.join(" ")} | ${verdict} | | ${wholeSeconds(secs)} s |`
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

/** A command line that the script's parser refuses, with the reason. */
class UsageError extends Error {}

/** The command line of a script, as argparse reads it. */
export interface Command {
  /** The script's name. */
  prog: string;
  /** Its usage, after `usage: `. */
  usage: string;
  /** What it does: the first paragraph of its doc comment. */
  description: string;
  /** The names of its positionals, each one value. */
  required: string[];
  /** Whether a last positional takes any number of values. */
  rest: boolean;
  /** Its integer options, by name without `--`, with their defaults. */
  options: Record<string, number>;
}

const NEGATIVE_NUMBER = /^-\d+$|^-\d*\.\d+$/;
const INTEGER = /^\s*[+-]?\d+(?:_\d+)*\s*$/;

/** A command line as `parseArgs` reads it: the values of its positionals and of its options. */
export interface Args {
  /** The value of each positional that `Command.required` names, in order. */
  positionals: string[];
  /** The values of the last positional, when `Command.rest` is set. */
  rest: string[];
  /** The value of each option, by name without `--`. */
  values: Record<string, number>;
}

/**
 * What argparse reads from `args` for `command`: the positionals, the last one's values once the
 * others are given, in one run of positionals; each option of `command` as `--name N`, `--name=N`
 * or a prefix of one option's name; `--` ends the options. "help" for `-h` or `--help`.
 */
export function parseArgs(command: Command, args: string[]): "help" | Args {
  const values = { ...command.options };
  const names = [...Object.keys(command.options), "help"];
  const positionals: string[] = [];
  const rest: string[] = [];
  const unrecognized: string[] = [];
  let restOpen = command.rest;
  let options = true;
  const isOption = (arg: string) =>
    options && arg.startsWith("-") && arg !== "-" && !NEGATIVE_NUMBER.test(arg);
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (options && arg === "--") {
      options = false;
      continue;
    }
    if (!isOption(arg)) {
      if (positionals.length < command.required.length) positionals.push(arg);
      else if (restOpen) rest.push(arg);
      else unrecognized.push(arg);
      continue;
    }
    // argparse takes the last positional's values from the first run of positionals that has any.
    if (rest.length > 0) restOpen = false;
    if (arg === "-h") return "help";
    if (!arg.startsWith("--")) {
      unrecognized.push(arg);
      continue;
    }
    const eq = arg.indexOf("=");
    const given = arg.slice(2, eq < 0 ? undefined : eq);
    const matches = names.includes(given) ? [given] : names.filter((n) => n.startsWith(given));
    if (matches.length > 1) {
      const could = matches.map((n) => `--${n}`).join(", ");
      throw new UsageError(`ambiguous option: --${given} could match ${could}`);
    }
    const [name] = matches;
    if (name === undefined) {
      unrecognized.push(arg);
      continue;
    }
    if (name === "help") return "help";
    let value = arg.slice(eq + 1);
    if (eq < 0) {
      if (i + 1 >= args.length || isOption(args[i + 1]))
        throw new UsageError(`argument --${name}: expected one argument`);
      i += 1;
      value = args[i];
    }
    if (!INTEGER.test(value))
      throw new UsageError(`argument --${name}: invalid int value: ${reprString(value)}`);
    values[name] = Number(value.trim().replaceAll("_", ""));
  }
  const missing = command.required.slice(positionals.length);
  if (missing.length > 0)
    throw new UsageError(`the following arguments are required: ${missing.join(", ")}`);
  if (unrecognized.length > 0)
    throw new UsageError(`unrecognized arguments: ${unrecognized.join(" ")}`);
  return { positionals, rest, values };
}

/**
 * Runs `run` with what `parseArgs` reads from `args`, and returns its exit status; prints the help
 * (status 0) or the usage and the reason that the command line is refused (status 2) in its place.
 */
export async function runCommand(
  command: Command,
  args: string[],
  run: (args: Args) => Promise<number>
): Promise<number> {
  let parsed: "help" | Args;
  try {
    parsed = parseArgs(command, args);
  } catch (err) {
    if (!(err instanceof UsageError)) throw err;
    console.error(`usage: ${command.usage}\n${command.prog}: error: ${err.message}`);
    return 2;
  }
  if (parsed === "help") {
    console.log(`usage: ${command.usage}\n\n${command.description}`);
    return 0;
  }
  return run(parsed);
}

/** The command line of report.ts. */
export const REPORT_COMMAND: Command = {
  prog: "report.ts",
  usage:
    "report.ts [-h] [--budget BUDGET] [--sim-samples SIM_SAMPLES] [--sim-steps SIM_STEPS] out [units ...]",
  description: "Writes the per-text and per-plan results of the plan-workflow model as Markdown.",
  required: ["out"],
  rest: true,
  options: { budget: 1800, "sim-samples": SAMPLES, "sim-steps": STEPS },
};

/** The corpus plans, by file name without `.qnt`, in order. */
async function corpusUnits(): Promise<string[]> {
  return (await readdir(CORPUS_DIR))
    .filter((f) => /^INFRA-.*\.qnt$/s.test(f))
    .map((f) => f.slice(0, -".qnt".length))
    .sort(byCodePoint);
}

async function report({ positionals: [out], rest: units, values }: Args): Promise<number> {
  const budget = values.budget;
  if (process.env.MODELS_JAVA !== "1") {
    console.log(
      "report.ts runs TLC: set MODELS_JAVA=1 only in CI or in a build Job (tests/models/README.md)"
    );
    return 3;
  }
  const entry = await planEntry();
  const props = entry.properties.filter((p) => p.kind !== "witness");
  const selected = units.length > 0 ? units : ["ci", ...(await corpusUnits())];
  const deep = entry.depths.deep.simulate;
  const missing = missingTools(process.env);
  if (missing.length > 0) {
    console.error(toolsRefusal("report.ts", missing));
    return 3;
  }
  const tools = readTools(process.env);
  const runner = await Runner.create(
    entry,
    tools,
    budget,
    values["sim-samples"],
    values["sim-steps"]
  );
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
          : [`--max-samples=${deep.samples}`, `--max-steps=${deep.steps}`, `--seed=${deep.seed}`];
      await reportUnit(runner, unit, unitProps, md, sim);
      await writeFile(out, `${md.join("\n")}\n`);
    }
  } finally {
    await runner.close();
  }
  return 0;
}

if (import.meta.main)
  process.exitCode = await runCommand(REPORT_COMMAND, process.argv.slice(2), report);
