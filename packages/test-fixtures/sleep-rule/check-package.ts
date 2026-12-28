import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { isAbsolute, join, posix, relative } from "node:path";
import type TypeScript from "typescript";
import {
  inScope,
  isObject,
  type Json,
  LEFT_OUT,
  LIST,
  message,
  readPaths,
  SUFFIXES,
  Unreadable,
} from "./list";

const ROOT = join(import.meta.dir, "..", "..", "..");
const CONFIG = "packages/test-fixtures/sleep-rule/plugin.json";
const BIOME = "node_modules/.bin/biome";
const SUPPRESSION =
  /\bbiome-ignore(?:-all|-start)?(?:\s+[^\s:(]+(?:\([^)]*\))?)*?\s+lint(?:\/plugin(?:\/no-test-sleep)?)?(?=[\s:(]|$)/;
const ARGUMENT_BYTES = 100_000;
const CANARY = [
  'import { test } from "bun:test";',
  "",
  'test("canary", async () => {',
  "  await Bun.sleep(1);",
  "});",
  "",
].join("\n");
const RULE_MESSAGE = "no-test-sleep: ";

const SLEEP_NEEDLES = ["sleep", "setTimeout", "realTime", "waitForTimeout", "fake-clock", "timers/promises"];

const problems: string[] = [];

function problem(where: string, what: string): void {
  problems.push(`${where}: ${what}`);
}

type Run = { readonly exitCode: number; readonly stdout: string; readonly stderr: string };

function run(argv: readonly string[]): Run {
  const done = Bun.spawnSync([...argv], {
    cwd: ROOT,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    exitCode: done.exitCode,
    stdout: done.stdout.toString(),
    stderr: done.stderr.toString(),
  };
}

function said(done: Run): string {
  const text = done.stderr.trim() || done.stdout.trim() || `exit ${done.exitCode}`;
  return text.replace(/\s*\n\s*/g, " ");
}

function batches(paths: readonly string[]): string[][] {
  const all: string[][] = [];
  let batch: string[] = [];
  let bytes = 0;
  for (const path of paths) {
    if (batch.length > 0 && bytes + path.length + 1 > ARGUMENT_BYTES) {
      all.push(batch);
      batch = [];
      bytes = 0;
    }
    batch.push(path);
    bytes += path.length + 1;
  }
  if (batch.length > 0) all.push(batch);
  return all;
}

function checkNoConfiguration(files: readonly string[]): void {
  const dirs = new Set<string>();
  for (const file of files) {
    for (let dir = posix.dirname(file); !dirs.has(dir); dir = posix.dirname(dir)) {
      dirs.add(dir);
      if (dir === ".") break;
    }
  }
  for (const dir of dirs) {
    for (const name of ["biome.json", "biome.jsonc"]) {
      const path = posix.join(dir, name);
      if (existsSync(join(ROOT, path))) {
        throw new Unreadable(
          `${path} is in this test's copy, and Biome would read it in place of ${CONFIG} for the files under it: the test's data holds no Biome configuration of the tree`
        );
      }
    }
  }
}

function checkDiscovery(files: readonly string[]): void {
  const processed = new Set<string>();
  for (const batch of batches(files)) {
    const done = run([
      BIOME,
      "lint",
      `--config-path=${CONFIG}`,
      "--verbose",
      "--colors=off",
      "--max-diagnostics=none",
      "--only=suspicious/noDebugger",
      ...batch,
    ]);
    const lines = `${done.stdout}\n${done.stderr}`.split("\n");
    const header = lines.findIndex((line) => line.trimEnd().endsWith("Files processed:"));
    if (header < 0) {
      throw new Unreadable(
        `Biome's verbose run printed no "Files processed:" list (it exited ${done.exitCode}), so this check cannot tell which test files Biome reads`
      );
    }
    for (const line of lines.slice(header + 1)) {
      const item = /^\s*- (.+)$/.exec(line);
      if (item?.[1] !== undefined) {
        processed.add(item[1].trimEnd());
      } else if (line.trim() !== "" && !line.includes("The list is empty.")) {
        break;
      }
    }
  }
  for (const file of files) {
    if (!processed.has(file)) {
      problem(
        file,
        "Biome does not read this test file: a files.includes entry, a .gitignore or a linter turned off leaves it out, so the rule never runs on it"
      );
    }
  }
}

function needsPlugin(file: string): boolean {
  const text = readFileSync(join(ROOT, file), "utf8");
  for (const needle of SLEEP_NEEDLES) {
    if (text.includes(needle)) return true;
  }
  return false;
}

function diagnosticFile(diagnostic: Json): string {
  const location = diagnostic["location"];
  const path = isObject(location) ? location["path"] : undefined;
  const named = isObject(path) ? path["file"] : path;
  if (typeof named !== "string" || named === "") return "";
  return posix.normalize(isAbsolute(named) ? relative(ROOT, named) : named);
}

function diagnosticLine(diagnostic: Json): number {
  const location = diagnostic["location"];
  const start = isObject(location) ? location["start"] : undefined;
  const line = isObject(start) ? start["line"] : undefined;
  return typeof line === "number" ? line : 0;
}

function reportOf(done: Run, what: string): unknown[] {
  if (done.exitCode !== 0 && done.stdout.trim() === "") {
    throw new Unreadable(`${what} exited ${done.exitCode} and printed no report (${said(done)})`);
  }
  let report: unknown;
  try {
    report = JSON.parse(done.stdout);
  } catch (error) {
    throw new Unreadable(`${what} printed a report that is not JSON (${message(error)})`);
  }
  const diagnostics = isObject(report) ? report["diagnostics"] : undefined;
  if (!Array.isArray(diagnostics)) {
    throw new Unreadable(`${what} printed a report with no diagnostics list`);
  }
  return diagnostics;
}

type Sleep = { readonly line: number; readonly text: string };

function lint(files: readonly string[]): Map<string, Sleep[]> {
  const first = files[0];
  if (first === undefined) return new Map();
  const canary = posix.join(
    posix.dirname(first),
    `check-biome-sleeps-canary-${randomUUID()}.test.ts`
  );
  const sleeps = new Map<string, Sleep[]>();
  const pluginSet = new Set<string>();
  for (const f of files) {
    if (needsPlugin(f)) pluginSet.add(f);
  }
  const pluginFiles = files.filter((f) => pluginSet.has(f));
  const cleanFiles = files.filter((f) => !pluginSet.has(f));
  writeFileSync(join(ROOT, canary), CANARY, { flag: "wx" });
  try {
    const pluginBatches = pluginFiles.length > 0 ? batches(pluginFiles) : [[] as string[]];
    for (const batch of pluginBatches) {
      const what = "Biome's run of the plugin";
      const done = run([
        BIOME,
        "lint",
        `--config-path=${CONFIG}`,
        "--reporter=json",
        "--max-diagnostics=none",
        ...batch,
        canary,
      ]);
      let canaryReported = false;
      const diagnostics = reportOf(done, what);
      for (const diagnostic of diagnostics) {
        if (!isObject(diagnostic)) continue;
        const file = diagnosticFile(diagnostic);
        const text = typeof diagnostic["message"] === "string" ? diagnostic["message"] : "";
        const category = diagnostic["category"];
        const severity = diagnostic["severity"];
        if (category === "plugin" && severity === "error" && text.startsWith(RULE_MESSAGE)) {
          if (file === "")
            throw new Unreadable(`${what} printed a plugin diagnostic that names no file`);
          if (file === canary) {
            canaryReported = true;
            continue;
          }
          const found = sleeps.get(file) ?? [];
          found.push({ line: diagnosticLine(diagnostic), text });
          sleeps.set(file, found);
        } else if (severity === "error" || category === "plugin") {
          problem(
            file === "" ? CONFIG : file,
            `Biome reported ${String(category)}: ${text.replace(/\s*\n\s*/g, " ")}`
          );
        }
      }
      if (!canaryReported) {
        problem(
          CONFIG,
          `the plugin did not report its canary, ${canary}, a test file of this run that holds one Bun.sleep call, so Biome skipped the plugin or the plugin failed to run, and the rule may not run on this test's files`
        );
      }
    }
    for (const batch of batches(cleanFiles)) {
      const what = "Biome's check of files the plugin does not need to scan";
      const done = run([
        BIOME,
        "lint",
        `--config-path=${CONFIG}`,
        "--reporter=json",
        "--max-diagnostics=none",
        "--skip=plugin",
        ...batch,
      ]);
      const diagnostics = reportOf(done, what);
      for (const diagnostic of diagnostics) {
        if (!isObject(diagnostic)) continue;
        const file = diagnosticFile(diagnostic);
        const text = typeof diagnostic["message"] === "string" ? diagnostic["message"] : "";
        const severity = diagnostic["severity"];
        const category = diagnostic["category"];
        if (severity === "error" || category === "plugin") {
          problem(
            file === "" ? CONFIG : file,
            `Biome reported ${String(category)}: ${text.replace(/\s*\n\s*/g, " ")}`
          );
        }
      }
    }
  } finally {
    rmSync(join(ROOT, canary), { force: true });
  }
  return sleeps;
}

function commentRanges(ts: typeof TypeScript, file: TypeScript.SourceFile): [number, number][] {
  const text = file.text;
  const comments = new Map<number, number>();
  const visit = (node: TypeScript.Node): void => {
    if (node.kind >= ts.SyntaxKind.FirstJSDocNode && node.kind <= ts.SyntaxKind.LastJSDocNode) {
      return;
    }
    const children = node.getChildren(file);
    if (children.length > 0) {
      for (const child of children) visit(child);
      return;
    }
    const start = node.getStart(file);
    for (const range of [
      ...(ts.getTrailingCommentRanges(text, node.pos) ?? []),
      ...(ts.getLeadingCommentRanges(text, node.pos) ?? []),
    ]) {
      if (range.end <= start) comments.set(range.pos, range.end);
    }
  };
  visit(file);
  return [...comments].sort((a, b) => a[0] - b[0]);
}

function checkSuppressions(files: readonly string[], ts: typeof TypeScript): void {
  for (const path of files) {
    const text = readFileSync(join(ROOT, path), "utf8");
    if (!text.includes("biome-ignore")) continue;
    const kind = path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS;
    const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, kind);
    for (const [pos, end] of commentRanges(ts, file)) {
      const found = SUPPRESSION.exec(text.slice(pos, end));
      if (found === null) continue;
      const line = file.getLineAndCharacterOfPosition(pos + found.index).line + 1;
      problem(
        `${path}:${line}`,
        `a comment that suppresses the rule no-test-sleep ("${found[0]}"); convert the wait, or list the file with its reason`
      );
    }
  }
}

function printProblems(): void {
  for (const found of problems) {
    console.log(`check-biome-sleeps: ${found}`);
  }
}

function main(ts: typeof TypeScript): number {
  if (!existsSync(join(ROOT, CONFIG))) throw new Unreadable(`${CONFIG} is missing`);
  const files = readPaths("SLEEP_RULE_FILES").filter(inScope).sort();
  if (files.length === 0) {
    throw new Unreadable(
      "SLEEP_RULE_FILES names no test file in scope, so this check has nothing to call clean"
    );
  }
  const keys = new Set(readPaths("SLEEP_RULE_LISTED"));
  const held = new Set(files);
  for (const key of keys) {
    if (held.has(key)) continue;
    if (!SUFFIXES.some((suffix) => key.endsWith(suffix))) {
      problem(LIST, `${key}: no test file of a suffix the rule reads (${SUFFIXES.join(", ")})`);
    } else if (LEFT_OUT.some((dir) => key.startsWith(`${dir}/`))) {
      problem(LIST, `${key}: under ${LEFT_OUT.join(" or ")}, which this rule leaves out`);
    } else {
      problem(LIST, `${key}: no tracked file`);
    }
  }
  checkNoConfiguration(files);
  checkDiscovery(files);
  const sleeps = lint(files);
  let unlisted = 0;
  let listed = 0;
  for (const file of files) {
    const found = sleeps.get(file) ?? [];
    if (keys.has(file)) {
      listed++;
      if (found.length === 0) {
        problem(file, `listed, but the rule reports no sleep in it; take it off ${LIST}`);
      }
      continue;
    }
    for (const sleep of found) {
      unlisted++;
      problem(`${file}:${sleep.line}`, sleep.text);
    }
  }
  checkSuppressions(files, ts);
  printProblems();
  if (unlisted > 0) {
    console.log(
      "check-biome-sleeps: Biome reported a real-clock sleep in a test file the Bun list does not name; wait for the fact or move the time on a fake clock (docs/testing/a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)"
    );
  }
  if (problems.length > 0) {
    console.log(`check-biome-sleeps: the sleep rule found ${problems.length} problem(s)`);
    return 1;
  }
  console.log(
    `check-biome-sleeps: sleep rule clean: ${files.length} test file(s) in scope, ${listed} listed, and the plugin reported its canary`
  );
  return 0;
}

async function loadTypeScript(): Promise<typeof TypeScript> {
  try {
    return (await import("typescript")).default;
  } catch (error) {
    throw new Unreadable(
      `could not load typescript, which this check parses comments with (${message(error)})`
    );
  }
}

try {
  process.exitCode = main(await loadTypeScript());
} catch (error) {
  printProblems();
  const what =
    error instanceof Unreadable
      ? message(error)
      : `${error instanceof Error ? error.stack : error}`;
  console.error(`check-biome-sleeps: the sleep rule cannot be read: ${what}`);
  process.exitCode = 2;
}
