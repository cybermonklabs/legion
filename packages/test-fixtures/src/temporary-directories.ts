import { afterAll, afterEach, beforeAll, jest } from "bun:test";
import { randomBytes } from "node:crypto";
import {
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readlinkSync,
  realpathSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { budget } from "./deadline";
import { onHookClock, spawnWithinAsync } from "./row-clock";
import { frameLocation } from "./timer-record";

export type TemporaryDirectoriesOptions = {
  root?: string;
};

export type TemporaryDirectoryOptions = {
  real?: boolean;
  root?: string;
};

export type TemporaryDirectoryMaker = (suffix?: string) => string;

const NO_HOOK_LIMIT = Number.POSITIVE_INFINITY;

const REMOVAL_SCRIPT = join(import.meta.dir, "remove-trees.ts");

export function temporaryDirectories(
  prefix: string,
  options: TemporaryDirectoriesOptions = {}
): TemporaryDirectoryMaker {
  const root = options.root ?? tmpdir();
  const made: Made[] = [];
  const removed: Made[] = [];
  let rowsEnded = 0;
  afterEach(async () => {
    rowsEnded += 1;
    const removing = made.splice(0);
    await removeEvery(removing.map(({ directory }) => directory));
    removed.push(...removing);
  }, NO_HOOK_LIMIT);
  afterAll(async () => {
    const back = removed.splice(0).filter(({ directory }) => present(directory));
    const unremoved =
      rowsEnded === 0 ? [] : made.splice(0).filter(({ directory }) => present(directory));
    if (back.length === 0 && unremoved.length === 0) return;
    const found = [
      ...back.map((entry) => ({ entry, how: "exists again after its row's afterEach removed it" })),
      ...unremoved.map((entry) => ({
        entry,
        how: "was made after its row's afterEach, so nothing removed it",
      })),
    ].map(
      ({ entry, how }) =>
        `${entry.directory} ${how}; made at ${entry.madeAt}; ${what(entry.directory)}`
    );
    const refused = await removeEvery(
      [...back, ...unremoved].map(({ directory }) => directory)
    ).then(
      () => "",
      (error: unknown) => `\n${error instanceof Error ? error.message : String(error)}`
    );
    throw new Error(
      `temporaryDirectories("${prefix}") found what a row left behind:\n  ${found.join("\n  ")}${refused}`
    );
  }, NO_HOOK_LIMIT);
  return (suffix) => {
    const directory = mkdtempSync(join(root, nameTemplate(prefix, suffix)));
    made.push({ directory, madeAt: madeAt() });
    return directory;
  };
}

type Made = { readonly directory: string; readonly madeAt: string };

function present(path: string): boolean {
  try {
    lstatSync(path);
    return true;
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    return code !== "ENOENT" && code !== "ENOTDIR";
  }
}

function what(path: string): string {
  try {
    if (lstatSync(path).isSymbolicLink()) return `it is a symbolic link to ${readlinkSync(path)}`;
  } catch {}
  return `it holds ${held(path, 2).join(", ") || "nothing"}`;
}

const MADE_AT_FRAMES = 6;

function madeAt(): string {
  const limit = Error.stackTraceLimit;
  Error.stackTraceLimit = 32;
  let stack: string;
  try {
    stack = new Error().stack ?? "";
  } finally {
    Error.stackTraceLimit = limit;
  }
  const calls: string[] = [];
  let inTestFile = false;
  for (const frame of stack.split("\n").slice(1)) {
    const location = frameLocation(frame);
    if (location === undefined || location.file === import.meta.path) continue;
    const testFrame = /\.test\.[cm]?[jt]sx?$/.test(location.file);
    if (inTestFile && !testFrame) break;
    inTestFile ||= testFrame;
    calls.push(location.at);
    if (calls.length === MADE_AT_FRAMES) break;
  }
  return calls.length === 0 ? "a call whose stack names no file" : calls.join(", called from ");
}

function held(directory: string, depth: number): string[] {
  let names: string[];
  try {
    names = readdirSync(directory);
  } catch {
    return [];
  }
  return names.flatMap((name) => [
    name,
    ...(depth > 1 ? held(join(directory, name), depth - 1).map((inner) => `${name}/${inner}`) : []),
  ]);
}

export function temporaryDirectory(
  prefix: string,
  options: TemporaryDirectoryOptions = {}
): string {
  const root = options.root ?? tmpdir();
  const parent = options.real === true ? realpathSync(root) : root;
  const directory = join(
    parent,
    `${nameTemplate(prefix, undefined)}${randomBytes(4).toString("hex")}`
  );
  beforeAll(() => {
    mkdirSync(directory, { mode: 0o700 });
  }, NO_HOOK_LIMIT);
  afterAll(async () => {
    await removeEvery([directory]);
  }, NO_HOOK_LIMIT);
  return directory;
}

const DASH = 45;

function nameTemplate(prefix: string, suffix: string | undefined): string {
  const stem = suffix === undefined || suffix === "" ? prefix : `${prefix}-${suffix}`;
  let end = stem.length;
  while (end > 0 && stem.charCodeAt(end - 1) === DASH) end -= 1;
  return `${stem.slice(0, end)}-`;
}

async function removeEvery(directories: readonly string[]): Promise<void> {
  if (directories.length === 0) return;
  const part = `the removal of ${directories.join(", ")}`;
  if (
    budget !== undefined &&
    (budget.signal.aborted || (!jest.isFakeTimers() && performance.now() >= budget.at))
  ) {
    throw new Error(`${part} did not run: ${budget.end}, passed before it started`);
  }
  const removal = await onHookClock(() =>
    spawnWithinAsync(
      { part, boundMs: Number.POSITIVE_INFINITY },
      [process.execPath, REMOVAL_SCRIPT, ...directories],
      { cwd: import.meta.dir, ...(budget === undefined ? {} : { signal: budget.signal }) }
    )
  );
  if (removal.exitCode === 0) return;
  const said = removal.stderr.trim();
  if (budget?.signal.aborted === true) {
    const written = said === "" ? "" : `; its standard error before the kill:\n${said}`;
    throw new Error(`${part} did not end by ${budget.end}, so it was killed${written}`);
  }
  throw new Error(said === "" ? `${part} exited ${removal.exitCode}` : said);
}
