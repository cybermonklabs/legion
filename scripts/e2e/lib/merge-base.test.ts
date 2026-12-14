import { expect } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const { test } = hostGate({ programs: ["bash", "git", "jq"] });
const fixtures = join(import.meta.dir, "../testdata/github-compare");
const lib = join(import.meta.dir, "merge-base.sh");
const scratch = temporaryDirectories("merge-base-test");

type Compare = { merge_base_commit: { sha?: string } };

/** Reads a capture and its HTTP status without substituting a synthetic response. */
function capture(name: string) {
  const file = join(fixtures, `${name}.json`);
  const status = readFileSync(join(fixtures, `${name}.headers`), "utf8").split(/\s+/)[1];
  return { file, status, body: readFileSync(file, "utf8") };
}

/** Calls merge_base_sha the way the hosted driver does. */
function mergeBase(status: string, body: string) {
  const run = Bun.spawnSync([
    "bash",
    "-c",
    'set -euo pipefail; . "$1"; merge_base_sha "$2" "$3"',
    "bash",
    lib,
    status,
    body,
  ]);
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

/** A successful compare prints the merge-base SHA, not the head SHA. */
test("prints the merge base from the pushed head's compare", () => {
  const { file, status, body } = capture("pushed-head");
  const answer: Compare = JSON.parse(body);
  expect(status).toBe("200");
  expect(mergeBase(status, file)).toEqual({
    code: 0,
    out: `${answer.merge_base_commit.sha}\n`,
    err: "",
  });
});

/** The unknown commit's actual error appears on stderr, with no SHA. */
test("refuses the unknown commit's 404", () => {
  const { file, status, body } = capture("unknown-commit");
  expect(status).toBe("404");
  const result = mergeBase(status, file);
  expect(result.code).toBe(1);
  expect(result.out).toBe("");
  expect(result.err).toContain(`HTTP 404: ${body.trimEnd()}`);
});

/** HTTP 200 alone cannot pass a compare with an invalid or absent SHA. */
test("refuses a shortened or missing SHA in a 200 response", () => {
  const fixture = capture("pushed-head");
  const answer: Compare = JSON.parse(fixture.body);
  const short = answer.merge_base_commit.sha?.slice(0, 39);
  expect(short).toHaveLength(39);
  const file = join(scratch(), "compare.json");
  for (const sha of [short, undefined]) {
    if (sha === undefined) delete answer.merge_base_commit.sha;
    else answer.merge_base_commit.sha = sha;
    const changed = JSON.stringify(answer);
    writeFileSync(file, changed);
    const result = mergeBase(fixture.status, file);
    expect(result.code).toBe(1);
    expect(result.out).toBe("");
    expect(result.err).toContain("HTTP 200");
    expect(result.err).toContain("merge_base_commit.sha");
    expect(result.err).toContain(changed.slice(0, 500));
  }
});

/** A valid body does not rescue a non-200 status or reach the JSON parser. */
test("reports a non-200 status before parsing the SHA", () => {
  const { file, body } = capture("pushed-head");
  for (const status of ["201", "403", "429", "500"]) {
    expect(mergeBase(status, file)).toEqual({
      code: 1,
      out: "",
      err: `GitHub compare HTTP ${status}: ${body.slice(0, 500).trimEnd()}\n`,
    });
  }
  const noJQ = Bun.spawnSync([
    "bash",
    "-c",
    'jq() { echo "unexpected JSON parse" >&2; }; . "$1"; merge_base_sha 429 "$2"',
    "bash",
    lib,
    file,
  ]);
  expect(noJQ.exitCode).toBe(1);
  expect(noJQ.stderr.toString()).not.toContain("unexpected JSON parse");
});

/** A base that is the checkout's HEAD is refused, naming it; its parent passes silently. */
test("refuses a base that is HEAD and admits the commit HEAD sits on", () => {
  const repo = scratch();
  const git = (...args: string[]) => {
    const run = Bun.spawnSync(["git", "-C", repo, ...args], {
      env: { ...process.env, GIT_CONFIG_NOSYSTEM: "1", HOME: repo },
    });
    expect(run.exitCode).toBe(0);
    return run.stdout.toString().trim();
  };
  git("init", "-q");
  for (const message of ["base", "head"]) {
    git(
      "-c",
      "user.name=t",
      "-c",
      "user.email=t@example.test",
      "commit",
      "-q",
      "--allow-empty",
      "-m",
      message
    );
  }
  const head = git("rev-parse", "HEAD");
  const parent = git("rev-parse", "HEAD^");
  const refuse = (sha: string) => {
    const run = Bun.spawnSync([
      "bash",
      "-c",
      'set -euo pipefail; . "$1"; refuse_head_base "$2" "$3"',
      "bash",
      lib,
      repo,
      sha,
    ]);
    return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
  };
  const self = refuse(head);
  expect(self.code).toBe(1);
  expect(self.out).toBe("");
  expect(self.err).toContain(`the base ${head} is HEAD ${head}`);
  expect(refuse(parent)).toEqual({ code: 0, out: "", err: "" });
});
