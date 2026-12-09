import { beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  linkSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statfsSync,
  statSync,
  symlinkSync,
  watch,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { ROW_MARGIN_MS, spawnWithin } from "./row-clock";
import {
  baseWithout,
  cleanAncestor,
  memoryRoot,
  moduleRoot,
  scratchWithout,
  temporaryDirectories,
  temporaryDirectory,
} from "./temporary-directories";

const makeDirectory = temporaryDirectories("test-fixtures-per-test");

/** The maker of directories a row has Bun load a module from: their paths hold no `?` or
 *  literal backslash `\`. Other temporary paths stay under the caller's root. */
const makeModuleDirectory = temporaryDirectories("test-fixtures-module", { root: moduleRoot() });

/** The path the first test made, which the test after it finds removed. */
let fromTheFirstTest = "";
/** The path the one-shot describe below made, which the test after it finds removed. */
let fromTheOneShot = "";

test("makes a directory under tmpdir(), named after the prefix and the suffix", () => {
  fromTheFirstTest = makeDirectory("first");
  expect(existsSync(fromTheFirstTest)).toBe(true);
  expect(dirname(fromTheFirstTest)).toBe(tmpdir());
  expect(basename(fromTheFirstTest)).toStartWith("test-fixtures-per-test-first-");
});

test("removed the first test's directory after that test", () => {
  expect(fromTheFirstTest).not.toBe("");
  expect(existsSync(fromTheFirstTest)).toBe(false);
});

test("makes a fresh directory on every call", () => {
  const one = makeDirectory("one");
  const other = makeDirectory("other");
  expect(one).not.toBe(other);
  expect(existsSync(one)).toBe(true);
  expect(existsSync(other)).toBe(true);
});

// `temporaryDirectory` resolves `tmpdir()` at the call, in a module body or a `describe` body,
// so this row cannot point the fixture's own `TMPDIR` at a symlink after the call: it runs a
// file of its own in a child whose `TMPDIR` is one, as filtered-run.test.ts runs its lock file.
// Linux's `tmpdir()` is no symlink, so a row that read this process's own would hold with `real`
// ignored.
test("real resolves a TMPDIR that is a symlink", () => {
  const root = makeModuleDirectory("symlinked-tmpdir");
  const target = join(root, "target");
  mkdirSync(target);
  const link = join(root, "link");
  symlinkSync(target, link);
  const fixture = JSON.stringify(join(import.meta.dir, "temporary-directories"));
  const file = join(root, "real.test.ts");
  writeFileSync(
    file,
    `import { expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { dirname } from "node:path";
import { temporaryDirectory } from ${fixture};

const resolved = temporaryDirectory("child-real", { real: true });
const plain = temporaryDirectory("child-plain");

test("prints the parent of each reserved path", () => {
  expect(existsSync(resolved)).toBe(true);
  expect(existsSync(plain)).toBe(true);
  console.log(JSON.stringify({ plain: dirname(plain), resolved: dirname(resolved) }));
});
`
  );
  const run = Bun.spawnSync([process.execPath, "test", file], {
    cwd: root,
    env: { ...process.env, TMPDIR: link },
  });
  const output = `${run.stdout.toString()}${run.stderr.toString()}`;
  // `real` is the whole difference between the two: the plain reservation keeps the symlink the
  // child's `TMPDIR` named, and the resolved one names what the symlink points at.
  expect(output).toContain(JSON.stringify({ plain: link, resolved: realpathSync(target) }));
  expect(run.exitCode).toBe(0);
});

// Catches: a removal at remove-trees.ts's top level, which an import of it runs over the
// importer's own command line, deleting each path the importer was given.
test("an import of remove-trees.ts removes nothing; a run of it removes what it is given", () => {
  const root = makeDirectory("remove-trees-import");
  const kept = join(root, "kept");
  const removed = join(root, "removed");
  mkdirSync(kept);
  mkdirSync(removed);
  const importer = join(makeModuleDirectory("remove-trees-import"), "importer.ts");
  writeFileSync(importer, `import ${JSON.stringify(join(import.meta.dir, "remove-trees.ts"))};\n`);
  const imported = spawnWithin({ part: "bun importer.ts", boundMs: 60_000 }, [
    process.execPath,
    importer,
    kept,
  ]);
  expect({ code: imported.exitCode, kept: existsSync(kept) }).toEqual({ code: 0, kept: true });
  const ran = spawnWithin({ part: "bun remove-trees.ts", boundMs: 60_000 }, [
    process.execPath,
    join(import.meta.dir, "remove-trees.ts"),
    removed,
  ]);
  expect({ code: ran.exitCode, removed: existsSync(removed) }).toEqual({ code: 0, removed: false });
});

describe("a one-shot directory a whole describe shares", () => {
  const one = temporaryDirectory("test-fixtures-one-shot");
  // Read in the describe's body, where the call was: the path is reserved there and the directory
  // is made in the `beforeAll` the call registered, so a run that evaluates this body and runs no
  // hook of it makes nothing.
  const existedAtTheCall = existsSync(one);

  test("makes one directory under tmpdir(), named after the prefix", () => {
    fromTheOneShot = one;
    expect(existedAtTheCall).toBe(false);
    expect(existsSync(one)).toBe(true);
    expect(dirname(one)).toBe(tmpdir());
    expect(basename(one)).toStartWith("test-fixtures-one-shot-");
  });

  test("keeps that directory for the suite's next test", () => {
    expect(existsSync(one)).toBe(true);
  });
});

test("removed the one-shot directory when its suite ended", () => {
  expect(fromTheOneShot).not.toBe("");
  expect(existsSync(fromTheOneShot)).toBe(false);
});

let fromTheGivenRoot = "";

// The root is itself a one-shot directory, made by the outer `beforeAll` before the inner one
// makes the directory under it and removed after the inner `afterAll`, so the row between the two
// reads the inner directory gone from a root that is still there.
describe("a one-shot directory under a root it is given", () => {
  const root = temporaryDirectory("test-fixtures-given-root");

  describe("the directory reserved under that root", () => {
    const under = temporaryDirectory("test-fixtures-under-root", { root });

    test("makes its directory under the root it is given", () => {
      fromTheGivenRoot = under;
      expect(existsSync(under)).toBe(true);
      expect(dirname(under)).toBe(root);
      expect(basename(under)).toStartWith("test-fixtures-under-root-");
    });
  });

  test("removed the directory under the given root when its suite ended", () => {
    expect(fromTheGivenRoot).not.toBe("");
    expect(existsSync(root)).toBe(true);
    expect(existsSync(fromTheGivenRoot)).toBe(false);
  });
});

function mountinfo(...mounts: string[]): string {
  const file = join(makeDirectory("mountinfo"), "mountinfo");
  const lines = ["26 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw", ...mounts];
  writeFileSync(file, lines.map((line) => `${line}\n`).join(""));
  return file;
}

/** A line of `/proc/self/mountinfo` that mounts a filesystem of `type` at `at` with `options`;
 *  `id` orders two mounts at one path. The mount point is written as the kernel writes it: a
 *  space, a tab, a newline and a backslash each as `\` and three octal digits. */
function mountAt(at: string, options: string, type = "tmpfs", id = 32): string {
  const point = at.replace(
    /[ \t\n\\]/g,
    (c) => `\\${c.charCodeAt(0).toString(8).padStart(3, "0")}`
  );
  return `${id} 28 0:26 / ${point} ${options} shared:3 - ${type} ${type} rw`;
}

// Each row stands a directory of its own in for /dev/shm (`at`), so the room and the permissions it
// reads are the row's, whatever the host's /dev/shm holds.

test("names /dev/shm where it is a writable tmpfs that allows exec", () => {
  const at = makeDirectory("mount");
  expect({
    alone: memoryRoot({ mountinfo: mountinfo(mountAt(at, "rw,nosuid,nodev")), at }),
    // The last mount at a path is the one a process sees.
    overNoexec: memoryRoot({
      mountinfo: mountinfo(mountAt(at, "rw,noexec"), mountAt(at, "rw,nosuid,nodev", "tmpfs", 40)),
      at,
    }),
    withRoom: memoryRoot({ need: 1, mountinfo: mountinfo(mountAt(at, "rw")), at }),
    // A mount with no optional fields before the separator.
    noOptionalFields: memoryRoot({
      mountinfo: mountinfo(mountAt(at, "rw,relatime").replace(" shared:3", "")),
      at,
    }),
  }).toEqual({ alone: at, overNoexec: at, withRoom: at, noOptionalFields: at });
});

test("names /dev/shm where its mount point holds a character the kernel escapes", () => {
  for (const character of [" ", "\t", "\n", "\\", "\\040"]) {
    const at = makeDirectory(`mount-${character}`);
    expect(memoryRoot({ mountinfo: mountinfo(mountAt(at, "rw,nosuid,nodev")), at })).toBe(at);
  }
});

test("names tmpdir() where /dev/shm is noexec, read-only, not a tmpfs or not mounted", () => {
  const at = makeDirectory("mount");
  const cases = {
    noexec: mountinfo(mountAt(at, "rw,noexec")),
    readOnly: mountinfo(mountAt(at, "ro,nosuid,nodev")),
    notTmpfs: mountinfo(mountAt(at, "rw,relatime", "ext4")),
    notMounted: mountinfo(),
    noexecOverWritable: mountinfo(mountAt(at, "rw"), mountAt(at, "rw,noexec", "tmpfs", 40)),
    unreadable: join(makeDirectory("no-mountinfo"), "mountinfo"),
  };
  expect(
    Object.fromEntries(
      Object.entries(cases).map(([name, file]) => [name, memoryRoot({ mountinfo: file, at })])
    )
  ).toEqual(Object.fromEntries(Object.keys(cases).map((name) => [name, tmpdir()])));
});

test("names tmpdir() where the tmpfs has less room than the caller needs", () => {
  const at = makeDirectory("mount");
  const { blocks, bsize } = statfsSync(at);
  // More than the whole filesystem holds, so more than it has free whatever else writes there.
  const need = blocks * bsize + 1;
  expect(memoryRoot({ need, mountinfo: mountinfo(mountAt(at, "rw")), at })).toBe(tmpdir());
});

// Root may write in and search any directory whatever its mode, so as root the row proves nothing.
test.skipIf(process.getuid?.() === 0)(
  "names tmpdir() where this process may not write in or search the tmpfs",
  () => {
    const unwritable = makeDirectory("unwritable");
    chmodSync(unwritable, 0o555);
    const unsearchable = makeDirectory("unsearchable");
    chmodSync(unsearchable, 0o666);
    const judged = (at: string) => memoryRoot({ mountinfo: mountinfo(mountAt(at, "rw")), at });
    expect({ unwritable: judged(unwritable), unsearchable: judged(unsearchable) }).toEqual({
      unwritable: tmpdir(),
      unsearchable: tmpdir(),
    });
  }
);

/** The path the skipped describe below reserved, which no hook of that describe ever makes. */
let fromTheSkippedDescribe = "";
/** The path the describe whose rows are all skipped reserved, which its own hooks make and
 *  remove. */
let fromTheSkippedRows = "";
/** Whether the directory of that describe existed once its `beforeAll` had run. */
let madeForTheSkippedRows = false;

// Bun runs the body of a skipped describe and then no hook that body registered, so the fixture
// reserves its path there and makes nothing: the two rows below read both halves of that, and the
// `-t` filter that selects no row has the same shape (filtered-run.test.ts measures it).
describe.skipIf(true)("a describe that is skipped whole", () => {
  fromTheSkippedDescribe = temporaryDirectory("test-fixtures-skipped-describe");
  test("never runs", () => {
    throw new Error("a skipped describe runs no row of its own");
  });
});

describe("a describe whose rows are all skipped", () => {
  fromTheSkippedRows = temporaryDirectory("test-fixtures-skipped-rows");
  beforeAll(() => {
    madeForTheSkippedRows = existsSync(fromTheSkippedRows);
  });
  test.skip("does not run", () => undefined);
});

test("made nothing for a describe that is skipped whole", () => {
  expect(fromTheSkippedDescribe).not.toBe("");
  expect(existsSync(fromTheSkippedDescribe)).toBe(false);
});

test("made and removed the directory of a describe whose rows were all skipped", () => {
  expect(fromTheSkippedRows).not.toBe("");
  expect(madeForTheSkippedRows).toBe(true);
  expect(existsSync(fromTheSkippedRows)).toBe(false);
});

/**
 * The name a caller's prefix builds cannot be made expensive by the prefix: a `/-+$/` on a
 * caller-supplied string is a polynomial regular expression on library input, which CodeQL
 * refuses as a high-severity alert, and the maker now counts the trailing dashes instead.
 *
 * The row asserts the name, not a duration: a row that reads a clock reads the machine it runs
 * on, which is the class this whole change removes. It is **not** a control for the alert, and
 * measurement says no row through the maker can be. The replaced pattern passes this row
 * unchanged at a hundred thousand dashes, because an all-dash prefix matches in one pass: both
 * forms cost well under a millisecond there, and the counted scan is the slower of the two.
 * The input that backtracks is many dashes followed by one other character, and it cannot pass
 * the maker, since such a prefix makes a name longer than `NAME_MAX` that `mkdtemp` refuses
 * with `ENAMETOOLONG`. That refusal comes *after* the work rather than instead of it, though:
 * the template runs on the prefix before `mkdtemp` is ever called, so the cost is real and
 * grows quadratically - measured at 60,000 dashes and one `x`, the pattern takes about 7,200 ms
 * where the counted scan takes 0.04. The control is therefore a comparison of the two
 * implementations directly, not a row; the fix removes the pattern instead of suppressing the
 * rule; and what this row keeps is the behaviour the rewrite had to preserve: the trim, at a
 * length no caller writes.
 */
describe("a pathological prefix", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-dashes");

  test("costs one pass of the prefix's tail and names the directory the same way", () => {
    const dashes = "-".repeat(100_000);
    const directory = makeDirectory();
    expect(basename(directory)).toStartWith("test-fixtures-dashes-");

    // A prefix ending in a hundred thousand dashes: the input the replaced pattern backtracks
    // over, and the one the template trims to a single dash.
    const trimmed = temporaryDirectories(`prefix${dashes}`);
    const made = trimmed();
    expect(basename(made)).toStartWith("prefix-");
    expect(basename(made)).not.toContain("--");
  });
});

/**
 * The two behaviours this fixture took from `packages/envoy-client/test/temp-dir.ts` when that
 * package's tests moved onto it (cybermonklabs/legion#2911). Each is read by the row after the
 * one that makes it, because what removes the directory is the maker's own `afterEach`: this is
 * the fixture's real removal, not a copy of it called by hand.
 */
describe("the removal", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-removal");
  const outside = temporaryDirectory("test-fixtures-outside");
  let readOnlyTree = "";
  /**
   * The tree holding a symlink out of itself, the file that symlink points into, and a read-only
   * directory beside it: a chmod walk that followed the link would make that directory writable,
   * which is the fault this pair of rows exists to catch, since `rmSync` follows no symlink of
   * its own and so deletes nothing out there whatever the walk does.
   */
  let treeWithLink = "";
  let fileOutside = "";
  let readOnlyOutside = "";
  /**
   * The tree holding a hard link to a file outside it, and that file: a mode the removal wrote
   * on the link would be that file's own, since the two names are one inode.
   */
  let treeWithHardLink = "";
  let linkedFile = "";

  test("a tree whose directories and files are read-only is made", () => {
    readOnlyTree = makeDirectory("read-only");
    const inner = join(readOnlyTree, "cache", "download");
    mkdirSync(inner, { recursive: true });
    writeFileSync(join(inner, "module.zip"), "x", { mode: 0o444 });
    chmodSync(inner, 0o555);
    chmodSync(dirname(inner), 0o555);
    expect(existsSync(inner)).toBe(true);
  });

  test("and is removed all the same, where rmSync alone fails on it", () => {
    expect(readOnlyTree).not.toBe("");
    expect(existsSync(readOnlyTree)).toBe(false);
  });

  test("a tree holding a symlink to a tree the test does not own is made", () => {
    treeWithLink = makeDirectory("symlink");
    fileOutside = join(outside, "kept.txt");
    writeFileSync(fileOutside, "kept");
    readOnlyOutside = join(outside, "sealed");
    mkdirSync(readOnlyOutside);
    chmodSync(readOnlyOutside, 0o555);
    symlinkSync(outside, join(treeWithLink, "link"));
    expect(existsSync(join(treeWithLink, "link", "kept.txt"))).toBe(true);
    expect(statSync(readOnlyOutside).mode & 0o777).toBe(0o555);
  });

  test("and the removal neither deletes through that symlink nor chmods through it", () => {
    expect(treeWithLink).not.toBe("");
    expect(existsSync(treeWithLink)).toBe(false);
    expect(existsSync(fileOutside)).toBe(true);
    expect(statSync(readOnlyOutside).mode & 0o777).toBe(0o555);
  });

  test("a tree holding a hard link to a file outside it is made", () => {
    treeWithHardLink = makeDirectory("hard-link");
    linkedFile = join(outside, "fixture.txt");
    writeFileSync(linkedFile, "fixture", { mode: 0o444 });
    linkSync(linkedFile, join(treeWithHardLink, "same-inode.txt"));
    expect(statSync(linkedFile).nlink).toBe(2);
  });

  test("and the removal leaves that file's own mode alone", () => {
    expect(treeWithHardLink).not.toBe("");
    expect(existsSync(treeWithHardLink)).toBe(false);
    expect(statSync(linkedFile).mode & 0o777).toBe(0o444);
  });
});

/**
 * One directory the removal cannot remove must not keep the rest on disk. The hook is what
 * removes, and a hook that throws fails the file it runs in, so this reads a `bun test` of its
 * own: a file whose maker made three directories under a root made read-only before the hook
 * ran, where every unlink fails for want of write permission on that root. The run must name all
 * three rather than the first, which is what tells "attempted every one, reported together" from
 * "stopped at the first and left the others".
 */
describe("a removal that cannot finish", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-batch", { root: moduleRoot() });

  /**
   * Whether this process removes a directory from one with no write permission for it. Root does,
   * and so does any process holding CAP_DAC_OVERRIDE, so the refusal the row below rests on never
   * happens there and the row would fail on a fact about the process rather than about the
   * fixture (`unshare -r`, a docker run as root, a CI image that runs as root). Probed rather
   * than read off the uid, which names only one of the two. The probe is called where the row
   * runs, since its own directory comes from the maker.
   */
  function removesFromAReadOnlyDirectory(): boolean {
    const holder = join(makeDirectory("probe"), "holder");
    mkdirSync(join(holder, "inner"), { recursive: true });
    chmodSync(holder, 0o555);
    try {
      rmSync(join(holder, "inner"), { recursive: true });
      return true;
    } catch {
      return false;
    } finally {
      chmodSync(holder, 0o700);
    }
  }

  test("names every directory it could not remove, not only the first", () => {
    if (removesFromAReadOnlyDirectory()) {
      console.warn(
        "skipped: this process removes from a read-only directory, as root and CAP_DAC_OVERRIDE do"
      );
      return;
    }
    const work = makeDirectory("run");
    const root = join(work, "root");
    mkdirSync(root);
    writeFileSync(
      join(work, "batch.test.ts"),
      `import { test } from "bun:test";
import { chmodSync } from "node:fs";
import { temporaryDirectories } from ${JSON.stringify(join(import.meta.dir, "temporary-directories"))};

const make = temporaryDirectories("left", { root: ${JSON.stringify(root)} });

test("makes three and seals the root", () => {
  make("one");
  make("two");
  make("three");
  // Sealed after the directories are made and before the fixture's afterEach runs: unlinking a
  // directory needs write permission on the directory holding it, so all three now refuse.
  chmodSync(${JSON.stringify(root)}, 0o555);
});
`
    );
    const run = Bun.spawnSync([process.execPath, "test", "./batch.test.ts"], {
      cwd: work,
      env: { ...process.env },
    });
    const output = `${run.stdout.toString()}${run.stderr.toString()}`;

    expect(output).toContain("temporary directories left behind:");
    for (const name of ["left-one-", "left-two-", "left-three-"]) {
      expect(output).toContain(name);
    }
    expect(run.exitCode).not.toBe(0);
  });
});

/** The path of the row clock, which the child files below mock before they import the fixture. */
const clockModule = JSON.stringify(join(import.meta.dir, "row-clock"));
/** The path of the fixture, which those child files import after their mocks. */
const fixtureModule = JSON.stringify(join(import.meta.dir, "temporary-directories"));

/** How long each disk call of the fixture's three hooks takes in the held child below. */
const HOLD_MS = 5_500;

/**
 * A busy disk can hold a hook's disk work past Bun's 5 s hook limit, and the row whose directory
 * it is must not fail for it: the fixture's hooks take no limit of Bun's. This reads a `bun test`
 * of its own, in which every disk call of the fixture's three hooks takes HOLD_MS: the child slows
 * `node:fs`'s `mkdirSync` of the one-shot directory, which the beforeAll makes in the process, and
 * starts each removal's process HOLD_MS late through a `spawnWithin` of the row clock that waits
 * first, both with `mock.module` before it imports the fixture. The hold is a wait on the real
 * clock, since what the row reads is Bun's own hook timer, which no fake clock drives. With Bun's
 * 5 s each hook fails its row: "a beforeEach/afterEach hook timed out for this test".
 *
 * The child's bound is its three holds and 5 s for the start of each of its three bun processes
 * (the child and its two removals): the child of this row's first form, with its removals in its
 * own process, ended within 0.4 s of its holds at 1-minute loads of up to 563. Past the bound the
 * child is killed and the row fails naming it. The row's limit is that bound and 5 s for the row's
 * reads.
 */
const HELD_CHILD_BOUND_MS = 3 * HOLD_MS + 3 * 5_000;
describe("a removal a busy disk holds", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-held", { root: moduleRoot() });

  test(
    "past 5 s fails no row, in the afterEach, the beforeAll or the afterAll",
    () => {
      const work = makeDirectory("run");
      writeFileSync(
        join(work, "held.test.ts"),
        `import { describe, expect, mock, test } from "bun:test";
import * as fs from "node:fs";
import { basename } from "node:path";

const { mkdirSync } = fs;
mock.module("node:fs", () => ({
  ...fs,
  mkdirSync: (...args: Parameters<typeof mkdirSync>) => {
    if (basename(String(args[0])).startsWith("held-one-shot-")) Bun.sleepSync(${HOLD_MS});
    return mkdirSync(...args);
  },
}));
// Each removal's process waits HOLD_MS, then runs the removal: \`sh\` execs it, so the process the
// clock would kill is the removal itself.
const clock = await import(${clockModule});
const { spawnWithin } = clock;
mock.module(${clockModule}, () => ({
  ...clock,
  spawnWithin: (wait: unknown, command: string[], options: unknown) =>
    spawnWithin(wait, ["sh", "-c", 'sleep ${HOLD_MS / 1000} && exec "$0" "$@"', ...command], options),
}));
// Imported after the mocks: a static import runs before this file's body, so the fixture would
// bind the real modules.
const { temporaryDirectories, temporaryDirectory } = await import(${fixtureModule});
const make = temporaryDirectories("held-per-test");

test("a row whose directory the afterEach removes", () => {
  console.log(\`made \${make()}\`);
});

describe("a describe whose directory the beforeAll makes and the afterAll removes", () => {
  const one = temporaryDirectory("held-one-shot");
  test("reads it", () => {
    expect(fs.existsSync(one)).toBe(true);
    console.log(\`made \${one}\`);
  });
});
`
      );
      const child = spawnWithin(
        { part: "the child bun test", boundMs: HELD_CHILD_BOUND_MS },
        [process.execPath, "test", "./held.test.ts"],
        { cwd: work }
      );
      const code = child.exitCode;
      const stdout = child.stdout.toString();
      const stderr = child.stderr.toString();
      const output = `${stdout}${stderr}`;
      const made = [...stdout.matchAll(/^made (.+)$/gm)].map((line) => line[1] ?? "");

      expect(output).not.toContain("timed out");
      expect(output).toMatch(/^ 2 pass$/m);
      expect(made.map((path) => basename(path).replace(/-[^-]+$/, ""))).toEqual([
        "held-per-test",
        "held-one-shot",
      ]);
      expect(made.filter((path) => existsSync(path))).toEqual([]);
      expect(code).toBe(0);
    },
    HELD_CHILD_BOUND_MS + ROW_MARGIN_MS
  );
});

/** The limit the hung child below states through the row clock. */
const HUNG_LIMIT_MS = 10_000;

/**
 * A removal that never ends fails its hook within the file's limit, naming the directory it was
 * removing. This reads a `bun test` of its own that states HUNG_LIMIT_MS through the row clock's
 * `fileLimit` and whose removals never end: its `spawnWithin` starts `sleep 3600` in place of each
 * removal. Each is killed where the file's limit, on a clock of the hook's own, leaves it, and its
 * hook fails naming the directory; Bun's own timer, which the fixture's hooks do not set, never
 * fires. The directories the child made are under its own TMPDIR, inside this row's folder, so
 * this row's removal takes them.
 *
 * The child's bound is the file's limit for each of its two hooks that remove and 5 s for its
 * start; the row's limit is that bound and 5 s for the row's reads.
 */
const HUNG_CHILD_BOUND_MS = 2 * HUNG_LIMIT_MS + 5_000;
describe("a removal that never ends", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-hung", { root: moduleRoot() });

  test(
    "fails its hook within the file's limit, naming the directory, in the afterEach and the afterAll",
    () => {
      const work = makeDirectory("run");
      const childTmp = join(work, "tmp");
      mkdirSync(childTmp);
      writeFileSync(
        join(work, "hung.test.ts"),
        `import { describe, mock, setDefaultTimeout, test } from "bun:test";

const clock = await import(${clockModule});
const { spawnWithinAsync } = clock;
mock.module(${clockModule}, () => ({
  ...clock,
  spawnWithinAsync: (wait: unknown, _command: string[], options: unknown) =>
    spawnWithinAsync(wait, ["sleep", "3600"], options),
}));
setDefaultTimeout(clock.fileLimit(${HUNG_LIMIT_MS}));
// Imported after the mock: a static import runs before this file's body, so the fixture would
// bind the real row clock.
const { temporaryDirectories, temporaryDirectory } = await import(${fixtureModule});
const make = temporaryDirectories("hung-per-test");

test("a row whose directory the afterEach removes", () => {
  console.log(\`made \${make()}\`);
});

describe("a describe whose directory the afterAll removes", () => {
  const one = temporaryDirectory("hung-one-shot");
  test("reads it", () => {
    console.log(\`made \${one}\`);
  });
});
`
      );
      // Under GITHUB_ACTIONS, bun prints each failure a second time as a GitHub annotation, so
      // the child runs without it and names each failed hook once, as it does on a machine.
      const { GITHUB_ACTIONS: _annotations, ...environment } = process.env;
      const child = spawnWithin(
        { part: "the child bun test", boundMs: HUNG_CHILD_BOUND_MS },
        [process.execPath, "test", "./hung.test.ts"],
        { cwd: work, env: { ...environment, TMPDIR: childTmp } }
      );
      const stdout = child.stdout.toString();
      const output = `${stdout}${child.stderr.toString()}`;
      const made = [...stdout.matchAll(/^made (.+)$/gm)].map((line) => line[1] ?? "");

      expect(made.map((path) => basename(path).replace(/-[^-]+$/, ""))).toEqual([
        "hung-per-test",
        "hung-one-shot",
      ]);
      for (const path of made) {
        expect(output).toContain(`the removal of ${path} did not end within the `);
      }
      const killed = output.match(
        new RegExp(`within the \\d+ ms the file's limit of ${HUNG_LIMIT_MS} ms left it`, "g")
      );
      expect(killed?.length).toBe(2);
      expect(output).not.toContain("timed out");
      expect(child.exitCode).not.toBe(0);
    },
    HUNG_CHILD_BOUND_MS + ROW_MARGIN_MS
  );
});

/**
 * `removeInBackground` hands the removal to a process of its own that the `afterAll` starts and
 * does not wait for: the run passes, and the directory is gone soon after, removed by that process
 * even when the `bun test` process has already exited. Read from a `bun test` of its own, since the
 * removal may finish after the last line a test file can run. That no hook waits for it is shown
 * by a removal made slow on purpose (round 5's evidence of the pull request that added it), which a
 * test here cannot plant without a seam in the code under test.
 */
describe("a directory removed in the background", () => {
  const makeDirectory = temporaryDirectories("test-fixtures-background", { root: moduleRoot() });

  test("is made for its scope and gone soon after the run that reserved it", async () => {
    const work = makeDirectory("run");
    const root = join(work, "root");
    mkdirSync(root);
    const recorded = join(work, "reserved.txt");
    writeFileSync(
      join(work, "background.test.ts"),
      `import { describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from ${JSON.stringify(join(import.meta.dir, "temporary-directories"))};

describe("the scope that reserves it", () => {
  const at = temporaryDirectory("background", { root: ${JSON.stringify(root)}, removeInBackground: true });
  test("makes it", () => {
    mkdirSync(join(at, "cache", "download"), { recursive: true });
    writeFileSync(join(at, "cache", "download", "kept.txt"), "kept");
    expect(existsSync(at)).toBe(true);
    writeFileSync(${JSON.stringify(recorded)}, at);
  });
});
`
    );
    const run = Bun.spawnSync([process.execPath, "test", "./background.test.ts"], {
      cwd: work,
      env: { ...process.env },
    });
    const output = `${run.stdout.toString()}${run.stderr.toString()}`;
    expect({ exitCode: run.exitCode, recorded: existsSync(recorded) }, output).toEqual({
      exitCode: 0,
      recorded: true,
    });
    const reserved = readFileSync(recorded, "utf8");
    expect(dirname(reserved)).toBe(root);
    expect(basename(reserved)).toStartWith("background-");
    // The removal is another process's, which hands this test nothing to await but the entry
    // leaving its root: watch the root first (fs.watch starts at the call), then read the path,
    // and again on each change, so a removal that ends between the two is not missed. The test's
    // own limit ends a removal that never comes.
    const { promise: gone, resolve } = Promise.withResolvers<void>();
    const watcher = watch(root, () => {
      if (!existsSync(reserved)) resolve();
    });
    if (!existsSync(reserved)) resolve();
    await gone;
    watcher.close();
    expect(existsSync(reserved)).toBe(false);
  }, 60_000);
});

describe("a directory under a base whose path holds no refused character", () => {
  // Each row plants its bases under a root whose path holds none of the characters a row plants.
  const makeRoot = temporaryDirectories("test-fixtures-without", {
    root: baseWithout(/[^A-Za-z0-9/._-]/g, [tmpdir(), "/tmp"]),
  });

  test("passes over a base holding a refused character for the next, whatever the pattern's flags", () => {
    const top = makeRoot("held");
    const plain = join(top, "plain");
    for (const name of ["tmp with space", "tmp-q?x", "tmp-sq'x"]) {
      const held = join(top, name);
      mkdirSync(held);
      // A sticky pattern matches only where it starts, so read as given it would find nothing.
      for (const refuses of [/[ '?]/g, /[ '?]/y, /[ '?]/gy, /[ '?]/]) {
        expect(dirname(scratchWithout(refuses, [held, plain], "row-"))).toBe(plain);
      }
      expect(readdirSync(held)).toEqual([]);
    }
  });

  test("keeps a refused character the caller's own prefix holds", () => {
    const plain = join(makeRoot("prefix"), "plain");
    const made = scratchWithout(/\?/g, [plain], "row-?-");
    expect(dirname(made)).toBe(plain);
    expect(basename(made)).toStartWith("row-?-");
  });

  test("hands the accept check the directory it made, and returns the one it accepted", () => {
    const top = makeRoot("accept-argument");
    const first = join(top, "first");
    const second = join(top, "second");
    const seen: { directory: string; existed: boolean }[] = [];
    const made = scratchWithout(/\?/g, [first, second], "row-", {
      accept: (directory) => {
        seen.push({ directory, existed: statSync(directory).isDirectory() });
        return directory.startsWith(`${first}/`) ? "not here" : undefined;
      },
    });
    expect(seen.map(({ directory }) => dirname(directory))).toEqual([first, second]);
    expect(seen.every(({ existed }) => existed)).toBe(true);
    expect([made]).toEqual(seen.slice(1).map(({ directory }) => directory));
    expect(readdirSync(first)).toEqual([]);
  });

  test("removes what a refused or throwing accept check left, and names why each base would not do", () => {
    const top = makeRoot("accept");
    const refused = join(top, "refused");
    const throwing = join(top, "throwing");
    const plain = join(top, "plain");
    const accept = (directory: string) => {
      writeFileSync(join(directory, "left-behind"), "");
      if (directory.startsWith(`${throwing}/`)) throw new Error("the cache is gone");
      return directory.startsWith(`${refused}/`) ? "no link lands here" : undefined;
    };
    expect(dirname(scratchWithout(/\?/g, [refused, throwing, plain], "row-", { accept }))).toBe(
      plain
    );
    expect({ refused: readdirSync(refused), throwing: readdirSync(throwing) }).toEqual({
      refused: [],
      throwing: [],
    });
    expect(() => scratchWithout(/\?/g, [refused, throwing], "row-", { accept })).toThrow(
      `${refused} made a directory that will not do (no link lands here); ${throwing} made a directory that will not do (its check threw: the cache is gone)`
    );
  });

  test("passes over a base that makes no directory, and fails naming each when none will", () => {
    const top = makeRoot("unmade");
    const file = join(top, "a-file");
    writeFileSync(file, "");
    const plain = join(top, "plain");
    expect(dirname(scratchWithout(/\?/g, [join(file, "under"), plain], "row-"))).toBe(plain);
    expect(() => scratchWithout(/\?/g, [join(file, "under"), join(file, "other")], "row-")).toThrow(
      new RegExp(
        `${join(file, "under")} made no directory .*; ${join(file, "other")} made no directory`
      )
    );
  });

  test("takes a socket path of 107 bytes and passes over one of 108, counted in bytes", () => {
    // /tmp is the short base: a socket path of either length fits under it whatever TMPDIR is.
    const prefix = `tf-sock-${process.pid}-`;
    // mkdtemp adds six characters to the prefix.
    const room = 107 - Buffer.byteLength(join("/tmp", `${prefix}XXXXXX`)) - 1;
    const made = scratchWithout(/\?/g, ["/tmp"], prefix, { socket: "s".repeat(room) });
    try {
      expect(Buffer.byteLength(join(made, "s".repeat(room)))).toBe(107);
    } finally {
      rmSync(made, { recursive: true });
    }
    // One byte over; and, counted in characters, a path that would fit, one byte over in UTF-8.
    const multibyte = `é${"s".repeat(room - 1)}`;
    expect(multibyte.length).toBe(room);
    for (const socket of ["s".repeat(room + 1), multibyte]) {
      expect(() => scratchWithout(/\?/g, ["/tmp"], prefix, { socket })).toThrow(
        `/tmp gives ${socket} a path of 108 bytes`
      );
    }
    expect(readdirSync("/tmp").filter((name) => name.startsWith(prefix))).toEqual([]);
    expect(() => scratchWithout(/\?/g, ["/a/tmp-q?x", "/b/c?d"], "row-")).toThrow(
      '/a/tmp-q?x holds "?"; /b/c?d holds "?"'
    );
  });

  test("makes a base that is missing", () => {
    const missing = join(makeRoot("missing"), "missing", "deeper");
    expect(dirname(scratchWithout(/\?/g, [missing], "row-"))).toBe(missing);
  });

  test("baseWithout names the base it would use, through its accept check, and leaves nothing in it", () => {
    const top = makeRoot("base");
    const held = join(top, "tmp-q?x");
    const refused = join(top, "refused");
    const plain = join(top, "plain");
    mkdirSync(held);
    const accept = (directory: string) =>
      directory.startsWith(`${refused}/`) ? "not here" : undefined;
    const base = baseWithout(/\?/g, [held, refused, plain], accept);
    expect(base).toBe(plain);
    expect({
      base: readdirSync(base),
      held: readdirSync(held),
      refused: readdirSync(refused),
    }).toEqual({ base: [], held: [], refused: [] });
  });

  test("names the closest ancestor that holds no refused character", () => {
    expect(cleanAncestor("/mnt/scratch/run/tmp-q?x", /\?/g)).toEqual(["/mnt/scratch/run"]);
    expect(cleanAncestor("/mnt/a b/tmp-q?x/deeper", /[ '?]/g)).toEqual(["/mnt"]);
    expect(cleanAncestor("/mnt/a b/tmp-q?x/deeper", /[ '?]/y)).toEqual(["/mnt"]);
    expect(cleanAncestor("/mnt/scratch/run/plain", /\?/g)).toEqual([]);
    expect(cleanAncestor("/tmp-q?x", /\?/g)).toEqual([]);
    expect(cleanAncestor("/mnt/scratch/run/tmp-back\\slash", /[?\\]/g)).toEqual([
      "/mnt/scratch/run",
    ]);
    expect(cleanAncestor("/mnt/tmp-back\\slash/tmp-q?x/deeper", /[?\\]/g)).toEqual(["/mnt"]);
    expect(cleanAncestor("/tmp-back\\slash", /[?\\]/g)).toEqual([]);
  });

  test.each(["tmp-q?x", "tmp-back\\slash"])(
    "moduleRoot refuses %s at the root or in an ancestor, keeping a clean root",
    (name) => {
      const top = makeRoot("module-root");
      const plain = join(top, "plain");
      mkdirSync(plain);
      const held = join(top, name);
      const deeper = join(held, "t");
      mkdirSync(deeper, { recursive: true });
      expect({
        plain: moduleRoot(plain),
        held: moduleRoot(held),
        deeper: moduleRoot(deeper),
      }).toEqual({ plain, held: top, deeper: top });
      expect({ plain: readdirSync(plain), top: readdirSync(top).sort() }).toEqual({
        plain: [],
        top: ["plain", name],
      });
    }
  );
});
