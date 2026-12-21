import { expect } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

const { test } = hostGate({ programs: ["bash", "git"] });
const lib = join(import.meta.dir, "merge-base.sh");
const scratch = temporaryDirectories("merge-base-test");
// merge_base_with_main runs its fetch through .github/scripts/ci-log-guard.sh's ci_log_guard, which
// writes a stop-commands block on stderr around whatever the fetch says. A quiet fetch that
// succeeds says nothing, so stderr holds the block alone: its open and close, naming one token.
const emptyBlock = /^\n::stop-commands::([0-9a-f]{32})\n\n::\1::\n$/;

/** A git command in HOME's own environment, which throws on failure. */
function git(home: string, args: readonly string[], input?: string): string {
  const result = Bun.spawnSync(["git", ...args], {
    env: {
      PATH: process.env.PATH ?? "",
      ...versionControlEnvironment(home),
      GIT_AUTHOR_NAME: "Legion Test",
      GIT_AUTHOR_EMAIL: "legion-test@example.invalid",
      GIT_COMMITTER_NAME: "Legion Test",
      GIT_COMMITTER_EMAIL: "legion-test@example.invalid",
    },
    stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) {
    throw new Error(`git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  }
  return result.stdout.toString().trim();
}

/**
 * An origin as GitHub serves one (a bare repository that answers partial fetches) whose main runs
 * m1, m2, m3, m4, and whose branch topic leaves main at m2 with one commit of its own; and a
 * one-commit-deep clone of topic from it, as actions/checkout makes. Commits are made with git's
 * plumbing (no `git commit`, which an issue pod's git wrapper hands to Legion).
 */
function fixture() {
  const dir = scratch();
  const home = join(dir, "home");
  mkdirSync(home);
  const source = join(dir, "source");
  git(home, ["init", "--quiet", "--initial-branch=main", source]);
  // Git holds the empty tree whatever the object store has, so the commits name a tree of one file.
  const blob = git(home, ["-C", source, "hash-object", "-w", "--stdin"], "a file\n");
  const tree = git(home, ["-C", source, "mktree"], `100644 blob ${blob}\tREADME\n`);
  const commit = (message: string, parent?: string) =>
    git(home, [
      "-C",
      source,
      "commit-tree",
      ...(parent ? ["-p", parent] : []),
      "-m",
      message,
      tree,
    ]);
  const m1 = commit("m1");
  const m2 = commit("m2", m1);
  const m3 = commit("m3", m2);
  const m4 = commit("m4", m3);
  const topic = commit("t1", m2);
  git(home, ["-C", source, "update-ref", "refs/heads/main", m4]);
  git(home, ["-C", source, "update-ref", "refs/heads/topic", topic]);
  const origin = join(dir, "origin.git");
  git(home, ["clone", "--quiet", "--bare", source, origin]);
  git(home, ["-C", origin, "config", "uploadpack.allowFilter", "true"]);
  const checkout = join(dir, "checkout");
  git(home, [
    "clone",
    "--quiet",
    "--depth",
    "1",
    "--branch",
    "topic",
    `file://${origin}`,
    checkout,
  ]);
  const work = join(dir, "work");
  mkdirSync(work);
  return { home, checkout, work, m2, m4, topic };
}

/** Calls merge_base_with_main the way the proofs do. */
function mergeBase(home: string, root: string, head: string, work: string) {
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      'set -euo pipefail; . "$1"; merge_base_with_main "$2" "$3" "$4"',
      "bash",
      lib,
      root,
      head,
      work,
    ],
    { env: { PATH: process.env.PATH ?? "", ...versionControlEnvironment(home) } }
  );
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

test("prints where a shallow checkout's head leaves main, not main's tip", () => {
  const { home, checkout, work, m2, topic } = fixture();
  expect(git(home, ["-C", checkout, "rev-parse", "--is-shallow-repository"])).toBe("true");
  expect(mergeBase(home, checkout, topic, work)).toEqual({
    code: 0,
    out: `${m2}\n`,
    err: expect.stringMatching(emptyBlock),
  });
  // The checkout is left as it was: still shallow, and still without the merge base.
  expect(git(home, ["-C", checkout, "rev-parse", "--is-shallow-repository"])).toBe("true");
  expect(() => git(home, ["-C", checkout, "cat-file", "-e", `${m2}^{commit}`])).toThrow();
});

test("fetches commits without their trees", () => {
  const { home, checkout, work, topic } = fixture();
  expect(mergeBase(home, checkout, topic, work).code).toBe(0);
  const missing = git(home, [
    "-C",
    join(work, "merge-base.git"),
    "rev-list",
    "--objects",
    "--missing=print",
    topic,
  ])
    .split("\n")
    .filter((line) => line.startsWith("?"));
  expect(missing).toHaveLength(1);
});

test("prints main's own commit as its merge base, which each proof refuses", () => {
  const { home, checkout, work, m4 } = fixture();
  expect(mergeBase(home, checkout, m4, work)).toEqual({
    code: 0,
    out: `${m4}\n`,
    err: expect.stringMatching(emptyBlock),
  });
});

test("refuses a head that origin does not have, with git's words and nothing on stdout", () => {
  const { home, checkout, work } = fixture();
  const result = mergeBase(home, checkout, "0000000000000000000000000000000000000001", work);
  expect(result.code).not.toBe(0);
  expect(result.out).toBe("");
  expect(result.err).toContain("not our ref 0000000000000000000000000000000000000001");
});
