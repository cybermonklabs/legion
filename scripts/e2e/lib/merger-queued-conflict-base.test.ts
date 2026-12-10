import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// merger-queued-conflict.sh's base for its base arm (queued_base), taken from the script by name
// and run in scratch histories of its own. The base is the first parent of the first commit in
// HEAD's history that adds the driver's queuedMark to the prompts, so its merger prompt has no rule
// for a queued UNMERGEABLE entry, where the merge base of a branch merged forward past that commit
// holds the rule and is no control.

const script = join(import.meta.dir, "..", "merger-queued-conflict.sh");
const fn = scriptFunctions(script);
const assignment = scriptAssignments(script);
const lib = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"));
const helperGuard = nameMissingHelpers(script);
const scratch = temporaryDirectories("merger-queued-conflict-base-test");
// Read once, at module scope: a host without git skips these rows naming it, and under
// GITHUB_ACTIONS fails each by its own name (hostGate).
const gitHost = hostGate({ programs: ["git"] });
const gitProgram = hostTool("git");

const repoRoot = join(import.meta.dir, "..", "..", "..");
// The driver the script reads the rule's mark from, and the prompts it finds the base by, each at
// the path the script assigns it, to the end of its line.
const driverFile = assignment("driver_file").slice("driver_file=".length);
const promptsDir = assignment("prompts_dir").slice("prompts_dir=".length);
// The rule's mark: the text of this checkout's queuedMark, which the scratch checkout's copy of the
// driver holds as it is here; "" where the driver writes it in no form this read takes.
const mark =
  /^const queuedMark = "(.*)"$/m.exec(readFileSync(join(repoRoot, driverFile), "utf8"))?.[1] ?? "";
const mergerPrompt = join(promptsDir, "roles", "merger.md");
const unmarked = "a merger prompt\n";
const marked = `${unmarked}Post a comment that starts \`${mark} <head>:\`.\n`;

function scratchEnvironment(checkout: string): Record<string, string> {
  if (gitProgram === null) throw new Error("This host has no git.");
  return {
    PATH: `${dirname(gitProgram)}:${process.env.PATH ?? ""}`,
    ...versionControlEnvironment(join(dirname(checkout), "home")),
  };
}

function git(checkout: string, ...args: string[]): string {
  const run = Bun.spawnSync(
    [
      gitProgram!,
      "-C",
      checkout,
      "-c",
      "user.name=fixture",
      "-c",
      "user.email=fixture@example.invalid",
      ...args,
    ],
    { env: scratchEnvironment(checkout) }
  );
  if (run.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
  return run.stdout.toString().trim();
}

/** What a History builds with: git in the scratch checkout, and `commit`, which writes FILES (each
 * a path under the checkout and its text), commits every change as MESSAGE and answers the commit. */
type Scratch = {
  checkout: string;
  git: (...args: string[]) => string;
  commit: (message: string, files?: Record<string, string>) => string;
};

/** Builds the history of a scratch checkout on its first commit, C0, leaves HEAD where the run
 * starts, and answers each commit a test names, by name. */
type History = (scratch: Scratch, c0: string) => Record<string, string>;

/**
 * Lays out a scratch checkout whose first commit holds this checkout's driver (driver_file) and a
 * merger prompt with no mark, each at the path it has here. HISTORY builds the rest on that commit.
 */
function scratchCheckout(history: History) {
  const checkout = join(scratch(), "checkout");
  const write = (files: Record<string, string>) => {
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(dirname(join(checkout, path)), { recursive: true });
      writeFileSync(join(checkout, path), text);
    }
  };
  mkdirSync(dirname(join(checkout, driverFile)), { recursive: true });
  copyFileSync(join(repoRoot, driverFile), join(checkout, driverFile));
  write({ [mergerPrompt]: unmarked });
  const s: Scratch = {
    checkout,
    git: (...args) => git(checkout, ...args),
    commit: (message, files = {}) => {
      write(files);
      git(checkout, "add", "-A");
      git(checkout, "commit", "-q", "--no-gpg-sign", "-m", message);
      return git(checkout, "rev-parse", "HEAD");
    },
  };
  git(checkout, "init", "-q");
  const c0 = s.commit("the base");
  return { checkout, commits: history(s, c0) };
}

/** Runs the script's queued_base over CHECKOUT, in its arguments check, with the lib's note, fail
 * and refuse: its status, what it printed, and the base it set. */
function queuedBase(checkout: string) {
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
${lib("note")}
${lib("fail")}
${lib("refuse")}
${assignment("driver_file")}
${assignment("prompts_dir")}
${fn("queued_base")}
root=$SCRATCH_ROOT check=arguments
queued_base
echo "base_sha=$base_sha"`,
    ],
    { env: { ...scratchEnvironment(checkout), SCRATCH_ROOT: checkout } }
  );
  const out = run.stdout.toString();
  const err = run.stderr.toString();
  expectNoMissingHelpers(out, err);
  return { code: run.exitCode, out, err, base: /^base_sha=(.*)$/m.exec(out)?.[1] };
}

/** A branch merged forward: main adds the rule after c0 (c1) and moves on (c2), which origin/main
 * names; the branch forks at c0, makes a commit of its own, and merges c2 forward, and HEAD is that
 * merge. */
const mergedForward: History = ({ git, commit }, c0) => {
  const c1 = commit("main adds the rule", { [mergerPrompt]: marked });
  const c2 = commit("main moves on", { [mergerPrompt]: `${marked}a later sentence of main's\n` });
  git("update-ref", "refs/remotes/origin/main", c2);
  git("checkout", "-q", "-b", "branch", c0);
  commit("the branch's own change", { "branch-change": "the branch's own change\n" });
  git("merge", "-q", "--no-ff", "--no-edit", "--no-gpg-sign", c2);
  return { c0, c1, c2 };
};

/** The rule added (c1), taken out (c2) and added again (c3), which is HEAD. */
const addedAgain: History = ({ commit }, c0) => {
  const c1 = commit("the rule comes in", { [mergerPrompt]: marked });
  const c2 = commit("the rule goes", { [mergerPrompt]: unmarked });
  const c3 = commit("the rule comes in again", { [mergerPrompt]: marked });
  return { c0, c1, c2, c3 };
};

/** The rule added after c0 (c1), which is HEAD. */
const markAdded: History = ({ commit }, c0) => ({
  c0,
  c1: commit("the rule comes in", { [mergerPrompt]: marked }),
});

/** The line queued_base notes for BASE, the parent of FIRST, the first commit that adds the mark. */
const theBase = (base: string, first: string) =>
  `   the base: ${base}, the parent of ${first}, the first commit that adds the rule's mark '${mark}'`;

gitHost.describe("the merger proof's base", () => {
  test("reads the rule's mark from the driver's queuedMark", () => {
    expect(mark).not.toBe("");
  });

  test("is the parent of the first commit that adds the rule's mark, in a branch merged forward past it", () => {
    const { checkout, commits } = scratchCheckout(mergedForward);
    const { c0, c1, c2 } = commits;
    // The test's own control: the merge base of HEAD and origin/main is c2, whose merger prompt
    // holds the rule, so a base read as that merge base fails every check below.
    expect(git(checkout, "merge-base", "HEAD", "origin/main")).toBe(c2);
    expect(git(checkout, "show", `${c2}:${mergerPrompt}`)).toContain(mark);
    const run = queuedBase(checkout);
    expect(run.err).toBe("");
    expect(run.code).toBe(0);
    expect(run.base).toBe(c0);
    expect(run.out.split("\n")).toContain(theBase(c0, c1));
    expect(git(checkout, "show", `${c0}:${mergerPrompt}`)).not.toContain(mark);
  }, 60_000);

  test("is the parent of the first commit that adds the mark, where a later commit adds it again", () => {
    const { checkout, commits } = scratchCheckout(addedAgain);
    const { c0, c1, c2, c3 } = commits;
    // The test's own control: git log names all three, newest first, and the parent of the newest
    // adder, c3, is c2, whose prompt lacks the mark too, so a base read from the newest adder is c2.
    expect(git(checkout, "log", "--format=%H", `-S${mark}`, "HEAD", "--", promptsDir)).toBe(
      [c3, c2, c1].join("\n")
    );
    const run = queuedBase(checkout);
    expect(run.err).toBe("");
    expect(run.code).toBe(0);
    expect(run.base).toBe(c0);
    expect(run.out.split("\n")).toContain(theBase(c0, c1));
  }, 60_000);

  test("is refused with exit 2 where no commit in HEAD's history adds the rule's mark", () => {
    const { checkout } = scratchCheckout(() => ({}));
    const run = queuedBase(checkout);
    expect(run.code).toBe(2);
    expect(run.err).toContain(
      `FAIL arguments: no commit in HEAD's history adds the rule's mark '${mark}' to ${promptsDir}, so the base arm has no base: a shallow clone lacks that history (git fetch --unshallow)\n`
    );
    expect(run.base).toBeUndefined();
  }, 60_000);

  test("is refused with exit 2 where the clone lacks the parent of the first commit that adds the mark", () => {
    const { checkout, commits } = scratchCheckout((s, c0) => {
      const added = markAdded(s, c0);
      // git takes each commit .git/shallow names as one whose parents the clone lacks.
      writeFileSync(join(s.checkout, ".git", "shallow"), `${added.c1}\n`);
      return added;
    });
    expect(git(checkout, "rev-parse", "--is-shallow-repository")).toBe("true");
    const run = queuedBase(checkout);
    expect(run.code).toBe(2);
    expect(run.err).toContain(
      `FAIL arguments: ${commits.c1}, the first commit in HEAD's history that adds the rule's mark to ${promptsDir}, has no parent in this clone, so the base arm has no base: a shallow clone lacks that history (git fetch --unshallow)\n`
    );
  }, 60_000);

  test("fails the run with exit 1 where the driver assigns queuedMark in a form the script does not read", () => {
    const { checkout } = scratchCheckout(markAdded);
    const driver = join(checkout, driverFile);
    writeFileSync(
      driver,
      readFileSync(driver, "utf8").replace(/^const queuedMark = /m, "const queuedMark string = ")
    );
    const run = queuedBase(checkout);
    expect(run.code).toBe(1);
    expect(run.err).toContain(
      `FAIL arguments: ${driverFile} assigns no queuedMark as const queuedMark = "<text>" alone on its line, so this run cannot find the base, the parent of the first commit that adds the rule's mark\n`
    );
  }, 60_000);
});
