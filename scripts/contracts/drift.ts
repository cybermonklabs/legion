// What a check compares after its steps ran into the scratch directory: every output a generator
// can write or the run wrote is named by an entry (inventory), and each committed output equals
// what the run wrote, under the commit rule of docs/contracts.md (drift).
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type Entry,
  isFile,
  SCRIPT_GENERATORS,
} from "../../packages/contracts/scripts/contracts-register";
import { GENERATED } from "../../packages/contracts/scripts/contracts-stamp";
import type { Problem, ProblemKind } from "./problems";
import { coveredBy } from "./sources";
import { command, spawn } from "./spawn";
import type { PlannedStep } from "./steps";

function namedOutputs(entries: Entry[]): Map<string, string> {
  const named = new Map<string, string>();
  for (const entry of entries)
    for (const step of entry.steps)
      for (const output of step.outputs) named.set(output.path, entry.id ?? entry.file);
  return named;
}

function filesUnder(root: string, dir = ""): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(join(root, dir), { withFileTypes: true })) {
    const path = dir === "" ? entry.name : `${dir}/${entry.name}`;
    if (entry.isDirectory()) {
      if (path !== ".contracts") files.push(...filesUnder(root, path));
    } else files.push(path);
  }
  return files;
}

/** Every output a generator can write (`list`) and every file the run wrote, that no entry
 * names. Each in-repository script generator is asked whatever the register holds, so an entry
 * removed leaves its generator's outputs named here rather than unnamed by anything; a step's
 * own list is read where its `run` runs, whatever the register selects from it. A list that
 * fails or prints nothing makes its outputs unknown, which is a problem. */
export function inventory(
  root: string,
  out: string,
  steps: PlannedStep[],
  entries: Entry[]
): Problem[] {
  const named = namedOutputs(entries);
  const problems: Problem[] = [];
  const read = new Set<string>();
  const lists: { list: string; cwd?: string; env?: Record<string, string> }[] = [
    ...SCRIPT_GENERATORS.filter((script) => isFile(root, script)).map((script) => ({
      list: `bun ${script} --list-outputs`,
    })),
    ...steps.flatMap((step) =>
      step.list === undefined ? [] : [{ list: step.list, cwd: step.cwd, env: step.env }]
    ),
  ];
  for (const { list, cwd, env } of lists) {
    const key = JSON.stringify([list, cwd ?? ".", env ?? {}]);
    if (read.has(key)) continue;
    read.add(key);
    const listed = spawn(command(list, out), join(root, cwd ?? "."), env);
    if (listed.exitCode !== 0) {
      problems.push({
        kind: "inventory",
        message: `\`${list}\` exited ${listed.exitCode}, so its outputs are unknown: ${listed.stderr}`,
      });
      continue;
    }
    const paths = listed.stdout
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean);
    if (paths.length === 0) {
      problems.push({
        kind: "inventory",
        message: `\`${list}\` listed no output, so its outputs are unknown`,
      });
    }
    for (const path of paths.filter((path) => !named.has(path))) {
      problems.push({
        kind: "inventory",
        file: path,
        message: `no entry names this output, which \`${list}\` lists`,
      });
    }
  }
  for (const path of filesUnder(out).filter((path) => !named.has(path))) {
    problems.push({
      kind: "inventory",
      file: path,
      message: "no entry names this file, which the run wrote",
    });
  }
  return problems;
}

/** Go's mark of a generated file, which must stand on one line before the package clause. */
const GO_GENERATED = /^\/\/ Code generated .* DO NOT EDIT\.$/;

function hasGoHeader(text: string): boolean {
  for (const line of text.split("\n")) {
    if (GO_GENERATED.test(line)) return true;
    if (line.startsWith("package ")) return false;
  }
  return false;
}

/** Each committed output that differs from the scratch run's, and the commit rule
 * (docs/contracts.md): an output its entry marks `tracked` is tracked, with a reason and the
 * child that ends it; every tracked Go output, marked or not, has Go's one-line header before its
 * package clause; a tracked output other than a Go file is marked; every other output lies under
 * GENERATED, which git ignores; git tracks no file under GENERATED that no entry names; and git
 * tracks no file at an entry's baseline_path that no entry names as an output or covers by a
 * source path. */
export function drift(root: string, out: string, entries: Entry[]): Problem[] {
  const named = namedOutputs(entries);
  if (named.size === 0) return [];
  const baselines = entries.flatMap((entry) =>
    typeof entry.baseline_path === "string" ? [{ entry, path: entry.baseline_path }] : []
  );
  const listed = spawn(
    [
      "git",
      "ls-files",
      "-z",
      "--",
      ...named.keys(),
      GENERATED,
      ...baselines.map(({ path }) => path),
    ],
    root
  );
  if (listed.exitCode !== 0) {
    return [
      {
        kind: "drift",
        message: `git ls-files exited ${listed.exitCode}, so which outputs are committed is unknown: ${listed.stderr}`,
      },
    ];
  }
  const tracked = new Set(listed.stdout.split("\0").filter(Boolean));
  const problems: Problem[] = [];
  for (const path of tracked) {
    if (path.startsWith(GENERATED) && !named.has(path)) {
      problems.push({
        kind: "tracking",
        file: path,
        message: `${path}: git tracks it, and no register entry names it: every file under ${GENERATED} is a build output, which git ignores`,
      });
    }
  }
  const sourced = coveredBy(
    root,
    entries.flatMap((entry) => entry.source?.paths ?? [])
  );
  for (const { entry, path } of baselines) {
    if (!tracked.has(path) || named.has(path) || sourced(path)) continue;
    problems.push({
      kind: "tracking",
      entry: entry.id,
      file: path,
      message: `${path}: git tracks it at ${entry.id ?? entry.file}'s baseline_path, and no entry names it as an output or covers it by a source path: the document of a release made before releases attached documents is no file of the tree`,
    });
  }
  for (const entry of entries) {
    const fail = (kind: ProblemKind, file: string, message: string) =>
      problems.push({ kind, entry: entry.id, file, message: `${file}: ${message}` });
    for (const step of entry.steps) {
      for (const { path, tracked: mark } of step.outputs) {
        if (mark !== undefined) {
          if (!tracked.has(path))
            fail(
              "tracking",
              path,
              `${entry.id ?? entry.file} marks it tracked, and git does not track it`
            );
          if (mark.reason.trim() === "" || mark.child.trim() === "") {
            fail(
              "tracking",
              path,
              `${entry.id ?? entry.file} marks it tracked with no reason or no child that ends it`
            );
          }
        }
        if (path.endsWith(".go")) {
          if (tracked.has(path) && !hasGoHeader(readFileSync(join(root, path), "utf8"))) {
            fail(
              "header",
              path,
              "the committed Go file has no line `// Code generated ... DO NOT EDIT.` before its package clause"
            );
          }
        } else if (mark === undefined && tracked.has(path)) {
          fail(
            "tracking",
            path,
            `git tracks it, and ${entry.id ?? entry.file} marks it no tracked file: a generated file other than a Go file is a build output under ${GENERATED}, which git ignores`
          );
        } else if (mark === undefined && !path.startsWith(GENERATED)) {
          fail("tracking", path, `a build output outside ${GENERATED}, which git ignores`);
        }
      }
    }
  }
  for (const path of tracked) {
    if (!named.has(path)) continue;
    const committed = existsSync(join(root, path)) ? readFileSync(join(root, path)) : undefined;
    if (committed === undefined || !committed.equals(readFileSync(join(out, path)))) {
      problems.push({
        kind: "drift",
        entry: named.get(path),
        file: path,
        message:
          "differs from what the command writes: run `bun run contracts` and commit the result",
      });
    }
  }
  return problems;
}
