import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { lstat, mkdir, utimes, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import * as path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { staleGitLockNote } from "./git-lock";

const scratchDir = temporaryDirectories("legion-git-lock");

const NOW = Date.parse("2026-10-13T21:53:36Z");

const NOTE_AGE_MS = (31 * 60 + 4) * 1000;
const AGE_WORDS = "31m4s";

async function staleLock(name: string, ageMs: number): Promise<string> {
  const dir = scratchDir();
  const lock = path.join(dir, name);
  await mkdir(path.dirname(lock), { recursive: true });
  await writeFile(lock, "");
  const written = new Date(NOW - ageMs);
  await utimes(lock, written, written);
  return lock;
}

function gitLockFailure(lock: string): string {
  return `error: cannot lock ref 'refs/heads/main': Unable to create '${lock}': File exists.`;
}

function jjLockFailure(lock: string): string {
  return `2: The lock for resource '${lock.slice(0, -5)}' could not be obtained after 1.00s after 16 attempt(s). The lockfile at '${lock}' might need manual deletion.`;
}

// If this test fails because it is brittle, delete it.
test("names each git lock the output reports that is still there, with how long ago it was written", async () => {
  const index = await staleLock("index.lock", NOTE_AGE_MS);
  const ref = await staleLock("main.lock", (2 * 3600 + 5) * 1000);
  const output = [
    "Error: Failed to reset Git HEAD state",
    jjLockFailure(index),
    gitLockFailure(ref),
  ].join("\n");
  expect(await staleGitLockNote(output, NOW)).toBe(
    `${daemonNote(index, AGE_WORDS)}\n${daemonNote(ref, "2h0m5s")}`
  );
});

test("names the path from a double-quoted jj report", async () => {
  const lock = await staleLock('index "quoted"\\path\nnext.lock', NOTE_AGE_MS);
  const output = `The lockfile at "${lock}" might need manual deletion.`;
  expect(await staleGitLockNote(output, NOW)).toBe(daemonNote(lock, AGE_WORDS));
});

test("says nothing of output that names no lock, or names one already gone", async () => {
  const gone = path.join(tmpdir(), "legion-git-lock-never-made", "index.lock");
  expect(await staleGitLockNote('Error: There is no jj repo in "."', NOW)).toBe("");
  expect(await staleGitLockNote(`fatal: Unable to create '${gone}': File exists.`, NOW)).toBe("");
});

type LockPair = { index: string; ref: string };
const quotedCases: [string, (locks: LockPair) => string, (locks: LockPair) => string[]][] = [
  ["git's report", ({ index }) => gitLockFailure(index), ({ index }) => [index]],
  ["jj's report", ({ index }) => jjLockFailure(index), ({ index }) => [index]],
  [
    "both reports of one lock, two lines",
    ({ index }) => `${jjLockFailure(index)}\n${gitLockFailure(index)}`,
    ({ index }) => [index],
  ],
  [
    "two locks git names on one line",
    ({ index, ref }) => `${gitLockFailure(index)} ${gitLockFailure(ref)}`,
    ({ index, ref }) => [index, ref],
  ],
  [
    "two locks jj names on one line",
    ({ index, ref }) => `${jjLockFailure(index)} ${jjLockFailure(ref)}`,
    ({ index, ref }) => [index, ref],
  ],
  [
    "a cut-off git opening before git's report",
    ({ index }) => `fatal: Unable to create '/cut off\n${gitLockFailure(index)}`,
    ({ index }) => [index],
  ],
  [
    "a cut-off jj opening before jj's report",
    ({ index }) => `Error: The lockfile at '/cut off\n${jjLockFailure(index)}`,
    ({ index }) => [index],
  ],
];
for (const [name, output, named] of quotedCases) {
  // If this test fails because it is brittle, delete it.
  test(`names a lock whose path holds a single quote: ${name}`, async () => {
    const locks = {
      index: await staleLock("tmp-sq'x/it's here/index.lock", NOTE_AGE_MS),
      ref: await staleLock("tmp-sq'x/it's here/main.lock", NOTE_AGE_MS),
    };
    expect(await staleGitLockNote(output(locks), NOW)).toBe(
      named(locks)
        .map((lock) => daemonNote(lock, AGE_WORDS))
        .join("\n")
    );
  });
}

const reportCases: [string, string, (lock: string) => string][] = [
  ["git's report", "Unable to create '", gitLockFailure],
  ["jj's report", "The lockfile at '", jjLockFailure],
];
for (const [name, opening, report] of reportCases) {
  // If this test fails because it is brittle, delete it.
  test(`names a lock whose path holds a line break: ${name}`, async () => {
    const lock = await staleLock("tmp-line\nbreak/index.lock", NOTE_AGE_MS);
    expect(await staleGitLockNote(report(lock), NOW)).toBe(daemonNote(lock, AGE_WORDS));
  });

  // If this test fails because it is brittle, delete it.
  test(`names a lock whose path holds the report's opening: ${name}`, async () => {
    const suffixDir = scratchDir();
    const suffix = path.join(suffixDir, "index.lock");
    const lock = await staleLock(`checkout ${opening}${suffix}`, NOTE_AGE_MS);
    await expect(lstat(suffix)).rejects.toMatchObject({ code: "ENOENT" });
    expect(await staleGitLockNote(report(lock), NOW)).toBe(daemonNote(lock, AGE_WORDS));
  });

  // If this test fails because it is brittle, delete it.
  test(`names the longer lock when the suffix after its nested opening is a lock too: ${name}`, async () => {
    const suffix = await staleLock("index.lock", NOTE_AGE_MS);
    const lock = await staleLock(`checkout ${opening}${suffix}`, NOTE_AGE_MS);
    expect(await staleGitLockNote(report(lock), NOW)).toBe(daemonNote(lock, AGE_WORDS));
  });
}

// If this test fails because it is brittle, delete it.
test("names the lock after a report of another errno", async () => {
  const lock = await staleLock("index.lock", NOTE_AGE_MS);
  const denied = path.join(path.dirname(lock), "denied.lock");
  const output = `fatal: Unable to create '${denied}': Permission denied\n${gitLockFailure(lock)}`;
  expect(await staleGitLockNote(output, NOW)).toBe(daemonNote(lock, AGE_WORDS));
});

function daemonNote(lock: string, age: string): string {
  const repoRoot = path.resolve(import.meta.dir, "../../..");
  const file = path.join(repoRoot, "packages/daemon/internal/workspace/stale-git-lock-note.txt");
  const text = readFileSync(file, "utf8").replace(/\n$/u, "");
  const parts = text.split("%s");
  if (parts.length !== 3) {
    throw new Error(
      `${file} takes ${parts.length - 1} arguments, want the lock's path and its age`
    );
  }
  return `${parts[0]}${lock}${parts[1]}${age}${parts[2]}`;
}
