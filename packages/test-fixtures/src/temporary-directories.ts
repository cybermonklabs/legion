import { afterAll, afterEach, beforeAll, jest } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdirSync, mkdtempSync, realpathSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { budgetBound } from "./deadline";
import { onHookClock, spawnWithinAsync } from "./row-clock";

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
  const made: string[] = [];
  afterEach(async () => {
    await removeEvery(made.splice(0));
  }, NO_HOOK_LIMIT);
  return (suffix) => {
    const directory = mkdtempSync(join(root, nameTemplate(prefix, suffix)));
    made.push(directory);
    return directory;
  };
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
  jest.useRealTimers();
  const bound = budgetBound();
  const part = `the removal of ${directories.join(", ")}`;
  if (bound !== undefined && bound.leftMs <= 0) {
    throw new Error(`${part} did not run: ${bound.end}, passed before it started`);
  }
  const removal = await onHookClock(() =>
    spawnWithinAsync(
      bound === undefined
        ? { part, boundMs: Number.POSITIVE_INFINITY }
        : { part: `${part}, ${bound.source},`, boundMs: bound.leftMs },
      [process.execPath, REMOVAL_SCRIPT, ...directories],
      { cwd: import.meta.dir }
    )
  );
  if (removal.exitCode !== 0) {
    const said = removal.stderr.trim();
    throw new Error(
      said === "" ? `the removal of ${directories.join(", ")} exited ${removal.exitCode}` : said
    );
  }
}
