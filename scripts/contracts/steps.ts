// The step graph and its runner: each step of the register once, the problems found before any
// step runs, the order the steps run in, and the run itself.
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type Entry,
  expandGlob,
  GEN_GO_SCRIPT,
  isFile,
  isGlob,
  type Step,
} from "../../packages/contracts/scripts/contracts-register";
import { type GoDirectories, goReadsPath, namedTypeScript, type Resolved } from "./inputs";
import type { Problem } from "./problems";
import { command, spawn, words } from "./spawn";

/** A step, with the register files that name it. */
export type PlannedStep = Step & { entries: string[] };

/** A same-checkout Dispatch binary for writes; checks never substitute it. The guard is
 * consulted only for `go run ./cmd/dispatch` in `packages/envoy` with that exact Go closure,
 * after every other substitution condition holds. */
export interface PrebuiltDispatch {
  binary: string;
  untouched: (step: PlannedStep, written: string[]) => boolean;
}

function invocation(step: Step) {
  const { run, list, cwd, env, inputs, outputs, generator, kind } = step;
  return { run, list, cwd, env, inputs, outputs, generator, kind };
}

/** Each step of every entry, once: one step id is one invocation, and one output has one step. */
export function collectSteps(entries: Entry[]): { steps: PlannedStep[]; problems: Problem[] } {
  const byId = new Map<string, PlannedStep>();
  const producer = new Map<string, string>();
  const problems: Problem[] = [];
  for (const entry of entries) {
    for (const step of entry.steps) {
      const seen = byId.get(step.id);
      if (seen === undefined) {
        byId.set(step.id, { ...step, entries: [entry.file] });
        for (const output of step.outputs) {
          const other = producer.get(output.path);
          if (other === undefined) producer.set(output.path, step.id);
          else {
            problems.push({
              kind: "graph",
              entry: entry.id,
              file: output.path,
              message: `${output.path} is written by two steps, ${other} and ${step.id}: name one`,
            });
          }
        }
      } else if (!isDeepStrictEqual(invocation(seen), invocation(step))) {
        problems.push({
          kind: "graph",
          entry: entry.id,
          message: `step ${step.id} names two different invocations (${[...seen.entries, entry.file].join(", ")})`,
        });
      } else {
        seen.entries.push(entry.file);
      }
    }
  }
  return { steps: [...byId.values()], problems };
}

/** Every tool the steps start, named before any step runs when one is missing. A gen-go.ts step
 * needs `go`: with packages/envoy/go.mod in the tree, as the register's emitter steps require it,
 * the script formats through the gofmt of the toolchain that go.mod selects and refuses rather
 * than use the one on PATH (`packages/contracts/scripts/gen-go.ts#moduleGofmt`). So does a step
 * whose generator is a Go library or a Go tool, whose pin `go mod edit -json` reads (pins.ts). */
export function missingTools(steps: Step[]): string[] {
  const needed = new Set<string>();
  for (const step of steps) {
    for (const text of [step.run, step.list ?? ""]) {
      const tool = words(text)[0];
      if (tool) needed.add(tool);
    }
    if (step.inputs.go_closure) needed.add("go");
    if (step.inputs.ts_closure) needed.add("bun");
    if (step.generator.kind === "script" && step.generator.script === GEN_GO_SCRIPT)
      needed.add("go");
    if (step.generator.kind === "go-library" || step.generator.kind === "go-tool") needed.add("go");
  }
  return [...needed].filter((tool) => Bun.which(tool) === null).sort();
}

/** The go subcommands that compile the Go of the module they run in. */
const GO_COMPILES: Record<string, true> = {
  build: true,
  install: true,
  run: true,
  test: true,
  vet: true,
};

/** Whether `run` starts a go subcommand that compiles Go: `go [-C <dir>] <subcommand> ...`. */
function compilesGo(run: string): boolean {
  const [tool, ...rest] = words(run);
  if (tool !== "go") return false;
  const subcommand = rest[0] === "-C" ? rest[2] : rest[0]?.startsWith("-C=") ? rest[1] : rest[0];
  return GO_COMPILES[subcommand ?? ""] === true;
}

/** Whether `path`, read from `root`, leads out of it: an absolute path, or one that climbs above
 * it. */
function leavesRoot(root: string, path: string): boolean {
  const rel = relative(root, resolve(root, path));
  return isAbsolute(path) || rel === ".." || rel.startsWith(`..${sep}`);
}

/** The problems a run would stumble on, found before any step runs: a TypeScript file a step's
 * command names that is neither its `ts_closure`, one of its inputs nor one of its outputs (a
 * script it starts whose imports would then be neither ordered nor stamped); a step input that
 * is a directory, or matches nothing and is no step's output; a Go step, one with a go_closure or
 * whose run compiles Go, without both a go_closure and `{overlay}` in its run, whose compile
 * would read the committed Go in check mode with no error; and an output path or a step directory
 * that leads out of the repository root, and so out of the scratch directory a check writes
 * into, which names the register files of the step. */
export function stepProblems(root: string, steps: PlannedStep[]): Problem[] {
  const produced = new Set(steps.flatMap((step) => step.outputs.map((output) => output.path)));
  const problems: Problem[] = [];
  for (const step of steps) {
    const fail = (message: string, file?: string) =>
      problems.push({ kind: "register", file, message: `step ${step.id}: ${message}` });
    const declared = (path: string) =>
      path === step.inputs.ts_closure ||
      step.outputs.some((output) => output.path === path) ||
      (step.inputs.paths ?? []).some((pattern) =>
        isGlob(pattern) ? expandGlob(root, pattern).includes(path) : pattern === path
      );
    for (const text of [step.run, step.list ?? ""]) {
      for (const { path, forms } of namedTypeScript(text, step.cwd)) {
        if (!forms.some(declared)) {
          fail(
            `it names ${path}, a TypeScript file its ts_closure, inputs and outputs do not name`,
            path
          );
        }
      }
    }
    const entry = step.inputs.ts_closure;
    if (entry !== undefined && !isFile(root, entry))
      fail(`its ts_closure ${entry} is no file`, entry);
    for (const pattern of step.inputs.paths ?? []) {
      if (isGlob(pattern)) {
        if (expandGlob(root, pattern).length === 0)
          fail(`its input ${pattern} matches nothing`, pattern);
      } else if (existsSync(join(root, pattern))) {
        if (!isFile(root, pattern)) {
          fail(`its input ${pattern} is a directory: name its files or a glob`, pattern);
        }
      } else if (!produced.has(pattern)) {
        fail(`its input ${pattern} matches nothing, and no step writes it`, pattern);
      }
    }
    if (step.inputs.go_closure !== undefined || compilesGo(step.run)) {
      if (!step.run.includes("{overlay}")) {
        fail(
          "it compiles Go, and its run has no {overlay}, so in check mode its compile would read the committed Go, not the regenerated"
        );
      }
      if (step.inputs.go_closure === undefined)
        fail("it compiles Go, and it names no go_closure, so what its compile reads is unknown");
    }
    const entries = step.entries.join(", ");
    const outside = (what: string, path: string) =>
      problems.push({
        kind: "register",
        entry: entries,
        file: path,
        message: `step ${step.id} of ${entries}: its ${what} ${path} lies outside the repository root, and so outside the scratch directory a check writes into`,
      });
    for (const { path } of step.outputs) if (leavesRoot(root, path)) outside("output", path);
    if (step.cwd !== undefined && leavesRoot(root, step.cwd)) outside("cwd", step.cwd);
  }
  return problems;
}

/** The steps in dependency order: a step after each step whose output it reads, a step that
 * compiles Go after each step that writes into a directory its compile reads (goDirectories), and
 * within an entry its emitter before its generators. A cycle throws, naming its steps. */
export function orderSteps(
  entries: Entry[],
  steps: PlannedStep[],
  resolved: Map<string, Resolved>,
  go: Map<string, GoDirectories>
): PlannedStep[] {
  const producer = new Map<string, string>();
  for (const step of steps) for (const output of step.outputs) producer.set(output.path, step.id);
  const before = new Map<string, Set<string>>(steps.map((step) => [step.id, new Set<string>()]));
  for (const step of steps) {
    for (const file of resolved.get(step.id)?.files ?? []) {
      const from = producer.get(file);
      if (from !== undefined && from !== step.id) before.get(step.id)?.add(from);
    }
    const dirs = go.get(step.id);
    if (dirs === undefined) continue;
    for (const [path, from] of producer) {
      const read = goReadsPath(dirs, path);
      if (from !== step.id && read) before.get(step.id)?.add(from);
    }
  }
  for (const entry of entries) {
    const emitters = entry.steps.filter((step) => step.kind === "emitter").map((step) => step.id);
    for (const step of entry.steps.filter((step) => step.kind === "generator")) {
      for (const emitter of emitters) before.get(step.id)?.add(emitter);
    }
  }
  const ordered: PlannedStep[] = [];
  const done = new Set<string>();
  let remaining = [...steps];
  while (remaining.length > 0) {
    const ready = remaining.filter((step) =>
      [...(before.get(step.id) ?? [])].every((id) => done.has(id))
    );
    if (ready.length === 0) {
      throw new Error(
        `a cycle between steps ${remaining.map((step) => step.id).join(", ")}: each reads an output another writes`
      );
    }
    for (const step of ready) {
      ordered.push(step);
      done.add(step.id);
    }
    remaining = remaining.filter((step) => !done.has(step.id));
  }
  return ordered;
}

/** Runs each step in order with `{out}` the output root and `{overlay}` the Go overlay flag, and
 * answers every output path written. With `overlay`, which a check sets and turns off only to show
 * what the overlay changes, each Go compile after the first step reads the regenerated files
 * through `-overlay`, which maps each over the tree's. */
export function runSteps(
  steps: PlannedStep[],
  root: string,
  out: string,
  options: {
    overlay: boolean;
    prebuiltDispatch?: PrebuiltDispatch;
  }
): string[] {
  const written: string[] = [];
  for (const step of steps) {
    for (const output of step.outputs)
      mkdirSync(dirname(join(out, output.path)), { recursive: true });
    let overlay = "";
    if (options.overlay && written.length > 0) {
      const replace = Object.fromEntries(
        written.map((path) => [join(root, path), join(out, path)])
      );
      const file = join(out, ".contracts/overlay.json");
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, JSON.stringify({ Replace: replace }));
      overlay = `-overlay=${file}`;
    }
    let cmd = command(step.run, out, overlay);
    if (
      options.overlay === false &&
      options.prebuiltDispatch !== undefined &&
      step.cwd === "packages/envoy" &&
      step.inputs.go_closure === "./cmd/dispatch" &&
      cmd[0] === "go" &&
      cmd[1] === "run" &&
      cmd[2] === "./cmd/dispatch" &&
      options.prebuiltDispatch.untouched(step, written)
    ) {
      cmd = [options.prebuiltDispatch.binary, ...cmd.slice(3)];
    }
    const done = spawn(cmd, join(root, step.cwd ?? "."), step.env);
    if (done.exitCode !== 0) {
      throw new Error(
        `step ${step.id} (${cmd.join(" ")}) exited ${done.exitCode}:\n${done.stderr}${done.stdout}`
      );
    }
    for (const output of step.outputs) {
      if (!existsSync(join(out, output.path)))
        throw new Error(`step ${step.id} wrote no ${output.path}`);
      written.push(output.path);
    }
  }
  return written;
}
