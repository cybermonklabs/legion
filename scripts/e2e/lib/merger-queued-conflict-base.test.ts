import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
} from "./script-functions";

// The base arm runs on a fixed commit (the script's base_sha), never one found by searching history
// for words of a skill. queued_base checks the clone holds it, through git's boundary.
const script = join(import.meta.dir, "..", "merger-queued-conflict.sh");
const fn = scriptFunctions(script);
const assigned = scriptAssignments(script);
const lib = scriptFunctions(join(import.meta.dir, "live-daemon-proof.sh"));
const helperGuard = nameMissingHelpers(script);
const scratch = temporaryDirectories("merger-queued-conflict-base-test");

// Git with no configuration of this machine's, so no hook or signing setting reaches a commit.
const gitEnv = {
  ...process.env,
  GIT_CONFIG_GLOBAL: "/dev/null",
  GIT_CONFIG_NOSYSTEM: "1",
  GIT_AUTHOR_NAME: "base test",
  GIT_AUTHOR_EMAIL: "base-test@example.com",
  GIT_COMMITTER_NAME: "base test",
  GIT_COMMITTER_EMAIL: "base-test@example.com",
};

/** Runs queued_base in its arguments check over root, with base_sha as base, or the script's own
 * where base is undefined; with failing set, every git call fails and is counted. */
function queuedBase(root: string, base: string | undefined, failing: boolean) {
  const stub = failing
    ? `git() {
  printf '%s\\n' "$*" >>"$SCRATCH_ROOT/git-calls"
  return 1
}`
    : "";
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -euo pipefail
${helperGuard}
${lib("note")}
${lib("fail")}
${lib("refuse")}
${stub}
${assigned("base_sha")}
${base === undefined ? "" : `base_sha=${base}`}
${fn("queued_base")}
root=$SCRATCH_ROOT check=arguments
queued_base
echo "base_sha=$base_sha"`,
    ],
    { env: { ...gitEnv, SCRATCH_ROOT: root } }
  );
  const out = run.stdout.toString();
  expectNoMissingHelpers(out, run.stderr.toString());
  return { code: run.exitCode, base: /^base_sha=(.*)$/m.exec(out)?.[1] };
}

test("the script's base is a fixed commit", () => {
  const run = Bun.spawnSync(["bash", "-c", `${assigned("base_sha")}\nprintf '%s' "$base_sha"`]);
  expect(run.stdout.toString()).toMatch(/^[0-9a-f]{40}$/);
});

test("the merger base resolver refuses a missing base without another lookup", () => {
  const root = scratch();
  const run = queuedBase(root, undefined, true);
  expect(run.code).toBe(2);
  expect(run.base).toBeUndefined();
  expect(readFileSync(join(root, "git-calls"), "utf8").trimEnd().split("\n")).toHaveLength(1);
});

test("the merger base resolver takes a base the clone holds", () => {
  const root = scratch();
  const git = (...args: string[]) => {
    const run = Bun.spawnSync(["git", "-C", root, ...args], { env: gitEnv });
    if (run.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr}`);
    return run.stdout.toString().trim();
  };
  git("init", "--quiet");
  git("commit", "--quiet", "--allow-empty", "-m", "base");
  const commit = git("rev-parse", "HEAD");
  expect(queuedBase(root, commit, false)).toEqual({ code: 0, base: commit });
  expect(queuedBase(root, "0".repeat(40), false).code).toBe(2);
});
