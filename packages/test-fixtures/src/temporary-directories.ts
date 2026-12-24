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
import { join } from "node:path";
import { onHookClock, spawnWithinAsync } from "./row-clock";
import { frameLocation } from "./timer-record";

/** What {@link temporaryDirectories} takes. */
export type TemporaryDirectoriesOptions = {
  /**
   * The directory the temporary ones are made in, `tmpdir()` by default. It is for a test that
   * needs another filesystem, such as a `tmpfs` for a rename that must cross one
   * (`packages/envoy-client/src/__tests__/envoy-config.test.ts` is the caller).
   */
  root?: string;
};

export type TemporaryDirectoryOptions = {
  /**
   * Returns the path under `realpathSync` of its parent, `root` or else `tmpdir()`. A macOS
   * `tmpdir()` is a symlink (`/var` to `/private/var`), so a test that compares a path a child
   * process printed with the path the fixture returned needs the resolved one.
   */
  real?: boolean;
  /** The directory the one directory is made in, `tmpdir()` by default; see `memoryRoot`
   *  (`./memory-root.ts`). */
  root?: string;
};

/**
 * Makes one fresh directory and returns its path. `suffix` goes into the directory's name, so a
 * test that makes several says which is which.
 */
export type TemporaryDirectoryMaker = (suffix?: string) => string;

/**
 * The limit each hook of this fixture gives Bun: `Infinity`, which Bun 1.4.4 reads as none
 * whether a hook waits for a process through `Bun.spawnSync` or awaits the `exited` of a
 * `Bun.spawn`, as these hooks do. A limit of 0 is not the same: under it a hook that awaits a
 * `Bun.spawn`'s `exited` ends at about 5 s with no failure, and Bun kills the process as a
 * dangling one, while a hook that runs `Bun.spawnSync` waits for the process's end (a probe of
 * each form, for an afterEach and an afterAll, with a process of 7 s).
 *
 * What a hook waits for is the removal, and the removal runs as a process of its own
 * (`remove-trees.ts`) through spawnWithinAsync, on a clock of its own at the limit the running
 * file states (`onHookClock` of `row-clock.ts`): a removal that ends passes however slow the disk,
 * and one that never ends is killed within the file's limit and fails its hook naming the
 * directories it was removing. A file that states no limit gives the removal no clock: in CI a
 * removal there that never ends is stopped by the job's own timeout, and its folder is not named.
 * The hook awaits the process, so a removal waiting on a loaded disk holds the hook alone, never
 * the process's event loop.
 *
 * A limit of Bun's own would be the wrong bound. These hooks used to remove in this process, and
 * Bun judges a synchronous hook only after it returns, so a limit stopped no removal that never
 * returned and failed only one that had ended: on the devbox one removal of a row's folder of a
 * few files ran past Bun's 5 s at a 1-minute load of 476, and failed a row whose assertions had
 * all passed; a removal of a copy of the role texts took 36 s at a load of about 690; and the
 * afterAll of `score.test.ts`, removing its staged runs, ran past a limit of 60 s at a load of 570.
 * Now that the removal is a process, a limit of Bun's kills that process at the limit and fails
 * the hook, a removal that would have ended among them.
 *
 * The making stays in this process: it is one `mkdirSync`, no tree to walk, under the same limit
 * of none.
 */
const NO_HOOK_LIMIT = Number.POSITIVE_INFINITY;

/** The script each removal runs, as a process of its own. */
const REMOVAL_SCRIPT = join(import.meta.dir, "remove-trees.ts");

/**
 * Registers the removal of every directory the returned maker makes, and returns the maker.
 *
 * Call it at the test file's module scope, or in the body of a `describe`: it registers the
 * `afterEach` that removes the directories where it is called, and `bun:test` takes the scope of
 * a hook from the point of the call. The call itself makes nothing, so a scope whose hooks never
 * run leaves nothing behind.
 *
 * **Call the maker itself from a test body or from a `beforeEach`, never from a `beforeAll` and
 * never at module scope or in a `describe` body.** The maker's only removal is the `afterEach`
 * registered at the call, so a directory made in a `beforeAll` is removed after the first row of
 * the scope and every later row finds it gone; a whole file or `describe` that wants one
 * directory of its own takes {@link temporaryDirectory} instead. The maker makes its directory at
 * the call, and Bun runs a module body and a `describe` body in three cases where it then runs no
 * hook of that scope: a `bun test -t <pattern>` that selects no row of the file, one that selects
 * no row of the `describe`, and `describe.skipIf(true)`. In each of them a maker called there
 * makes its directory and nothing removes it again, and nothing runs at the end of a `bun test`
 * process to catch it.
 * {@link temporaryDirectory} is the form for one directory a whole file or `describe` shares: it
 * reserves the path at the call and makes the directory in a `beforeAll`, so the making and the
 * removal run together or not at all.
 *
 * The fixture's own module body registers nothing, because Bun evaluates an imported module once
 * per process: a hook there would land in the scope of the first file that imported it, and every
 * later file would leave its directories behind.
 *
 * The maker is synchronous, so a test body uses it without `await`.
 *
 * `options.root` is the directory the temporary ones are made in, for a test that needs another
 * filesystem.
 *
 * The `afterEach` attempts every directory even when one of them cannot be removed, since the
 * directories are independent and one refusal must not leave the rest on disk, and reports the
 * refusals together at the end. It removes them in a process of its own that it awaits, so a
 * removal waiting on a loaded disk holds the hook alone, never the process's event loop, under the
 * hook limit and the clock NO_HOOK_LIMIT describes.
 *
 * The maker keeps where each directory was made: the file and line of its call and of each call
 * above it, through the last of the calls in a `.test.` file, so a row that makes a directory
 * through a helper of its own file is named by the helper's line and then by its own. Bun names
 * no running row to a hook. An `afterAll`, registered with the `afterEach`, looks again at the
 * end of the scope: a directory that exists again after its removal, which a write still running
 * after its row ended makes, and one made after its row's `afterEach` that nothing removed, each
 * fail that scope naming where the directory was made and what it holds, and are removed. A write
 * that lands only after the scope has ended still leaves its directory for the command that ran
 * the file to find, with no row named.
 */
export function temporaryDirectories(
  prefix: string,
  options: TemporaryDirectoriesOptions = {}
): TemporaryDirectoryMaker {
  const root = options.root ?? tmpdir();
  const made: Made[] = [];
  const removed: Made[] = [];
  /** How many times the afterEach below has begun. */
  let rowsEnded = 0;
  afterEach(async () => {
    rowsEnded += 1;
    const removing = made.splice(0);
    await removeEvery(removing.map(({ directory }) => directory));
    removed.push(...removing);
  }, NO_HOOK_LIMIT);
  afterAll(async () => {
    const back = removed.splice(0).filter(({ directory }) => present(directory));
    // Every directory still listed was made after the afterEach last began. With none begun yet,
    // as when the maker was made inside a row and Bun runs a hook registered there in its own
    // order, the afterEach still removes them.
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
    // The naming must survive a removal that fails too, so a refusal joins the message.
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

/** A directory a maker made, and where its maker was called (`madeAt`). */
type Made = { readonly directory: string; readonly madeAt: string };

/**
 * Whether anything is at `path`, a symbolic link included, which `existsSync` would follow to a
 * target that may be gone. Only a path that is not there, or under something that is no
 * directory, is absent; any other refusal counts as present, so it is named rather than missed.
 */
function present(path: string): boolean {
  try {
    lstatSync(path);
    return true;
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    return code !== "ENOENT" && code !== "ENOTDIR";
  }
}

/** What is at `path`, which says what wrote there: a link's target, or the names it holds two
 *  levels down. */
function what(path: string): string {
  try {
    if (lstatSync(path).isSymbolicLink()) return `it is a symbolic link to ${readlinkSync(path)}`;
  } catch {
    // Gone since `present` read it: what it holds is then nothing.
  }
  return `it holds ${held(path, 2).join(", ") || "nothing"}`;
}

/** How many frames a maker's call keeps: a row's helpers rarely nest deeper. */
const MADE_AT_FRAMES = 6;

/**
 * Where the maker running now was called: the file and line of each call above it, through the
 * last of the consecutive calls in a `.test.` file (a helper of the file, then its row), at most
 * MADE_AT_FRAMES of them.
 */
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

/** The names `directory` holds, `depth` levels down, each as a path under it. */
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

/**
 * Reserves one directory for the whole suite and returns its path: the one-shot form of
 * {@link temporaryDirectories}, for a test file or a `describe` body that needs a single scratch
 * directory every one of its tests reads.
 *
 * Call it at the test file's module scope, or in the body of a `describe`, never inside a test
 * body: it registers the `beforeAll` that makes the directory and the `afterAll` that removes it
 * where it is called, and `bun:test` takes the scope of a hook from the point of the call. The
 * path is reserved at the call and nothing is made there, so a scope Bun evaluates and then runs
 * no hook of — a `-t` filter that selects no row of the file or of the `describe`, and
 * `describe.skipIf(true)` — makes nothing and leaves nothing behind.
 *
 * Nothing exists at the path until that `beforeAll` has run. A caller writes into the directory
 * from a test body, or from a hook of its own registered below this call: Bun runs the hooks of a
 * scope in the order they were registered.
 *
 * `root` is the directory the one directory is made in, `tmpdir()` unless given; it must exist
 * once the `beforeAll` runs. `real` resolves that parent once, at the call, and joins the
 * reserved name onto the resolved parent: `realpathSync` needs a path that exists, and the
 * directory itself does not yet, so with `real` the parent must exist at the call.
 *
 * The name is the prefix, a dash and eight random hexadecimal characters, two more than
 * `mkdtemp` adds. The directory is made exclusively, so `mode` applies to it and a path that
 * somehow exists already fails the file rather than handing two suites one directory.
 *
 * The `afterAll` waits for the removal, under the hook limit and the clock NO_HOOK_LIMIT
 * describes, so the directory is gone before the next file runs and before the `bun test`
 * process ends. A removal it did not wait for could still be running when the process ends:
 * nothing runs at that end to wait for it, and a Bazel target's runner lists the process's
 * TMPDIR as soon as the process exits and fails the target on what is there
 * (`bazel/bun/runner.sh`, `--tmpdir-left-empty`).
 */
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

/** `-`, the one character the name template trims from a caller's prefix. */
const DASH = 45;

/**
 * The name both forms build on: the prefix, the suffix when the caller named one, and one dash,
 * whether or not the prefix already ends with dashes. `temporaryDirectories` hands it to
 * `mkdtemp`, which adds six random characters to it; `temporaryDirectory` adds eight of its own.
 *
 * The trailing dashes are counted rather than matched: a `/-+$/` on a caller's own string is a
 * polynomial regular expression on library input, which CodeQL refuses as a high-severity alert
 * (a prefix of many dashes would make it slow), and this costs one pass of the string's tail.
 */
function nameTemplate(prefix: string, suffix: string | undefined): string {
  const stem = suffix === undefined || suffix === "" ? prefix : `${prefix}-${suffix}`;
  let end = stem.length;
  while (end > 0 && stem.charCodeAt(end - 1) === DASH) end -= 1;
  return `${stem.slice(0, end)}-`;
}

/**
 * Removes every directory of `directories` in a process of its own (`remove-trees.ts`, which
 * removes them newest first, attempts each one even when another refuses, and reports the
 * refusals together), on the hook's own clock (NO_HOOK_LIMIT says why). Its working directory is
 * this package's, whatever the caller's is: bun reads a `bunfig.toml` from the directory it
 * starts in, and a test's own could preload something into the removal.
 */
async function removeEvery(directories: readonly string[]): Promise<void> {
  if (directories.length === 0) return;
  const removal = await onHookClock(() =>
    spawnWithinAsync(
      {
        part: `the removal of ${directories.join(", ")}`,
        boundMs: Number.POSITIVE_INFINITY,
      },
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
