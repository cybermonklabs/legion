import { afterAll, afterEach, beforeAll } from "bun:test";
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
import { join, resolve } from "node:path";
import { frameLocation } from "./timer-record";

export type TemporaryDirectoriesOptions = {
  root?: string;
};

export type TemporaryDirectoryOptions = {
  real?: boolean;
  root?: string;
};

export type TemporaryDirectoryMaker = (suffix?: string) => string;

const REMOVAL_SCRIPT = join(import.meta.dir, "remove-trees.ts");

export function temporaryDirectories(
  prefix: string,
  options: TemporaryDirectoriesOptions = {}
): TemporaryDirectoryMaker {
  const root = resolve(options.root ?? tmpdir());
  const made: Made[] = [];
  const removed: Made[] = [];
  let rowsEnded = 0;
  afterEach(async () => {
    rowsEnded += 1;
    const removing = made.splice(0);
    await removeEvery(removing.map(({ directory }) => directory));
    removed.push(...removing);
  }, 5_000);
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
  }, 5_000);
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
  const root = resolve(options.root ?? tmpdir());
  const parent = options.real === true ? realpathSync(root) : root;
  const directory = join(
    parent,
    `${nameTemplate(prefix, undefined)}${randomBytes(4).toString("hex")}`
  );
  beforeAll(() => {
    mkdirSync(directory, { mode: 0o700 });
  }, 5_000);
  afterAll(async () => {
    await removeEvery([directory]);
  }, 5_000);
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
  const run = async (command: string[]) => {
    const child = Bun.spawn(command, {
      cwd: import.meta.dir,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    });
    const [exitCode, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    // Bun signals the child when the hook expires.
    if (child.signalCode !== null)
      throw new Error(`${part} was interrupted by ${child.signalCode}`);
    return { exitCode, stderr };
  };
  const first = await run(["/bin/rm", "-rf", "--", ...directories]).catch(notStarted);
  if (first?.exitCode === 0) return;
  const removal = await run([process.execPath, REMOVAL_SCRIPT, ...directories]);
  if (removal.exitCode !== 0) {
    const said = removal.stderr.trim();
    throw new Error(said === "" ? `${part} exited ${removal.exitCode}` : said);
  }
}

function notStarted(error: unknown): undefined {
  const code = (error as NodeJS.ErrnoException).code;
  if (code === "ENOENT" || code === "EACCES") return undefined;
  throw error;
}
