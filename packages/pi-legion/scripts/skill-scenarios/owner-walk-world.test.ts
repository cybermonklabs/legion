import { expect, setDefaultTimeout, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// The owner-walk world (worlds/owner-walk/fixtures.json, which rig.sh copies to each run's
// fixtures.json) against the gh stand-in that gh-standin.ts is since #6530: a call no route
// matches is a rig error, so each read an owner makes of the world's repository needs a route of
// the world. These are the reads the owners of the walk at #5996's f4730ce4 made, each the first
// unrouted call of a stored run that the stand-in made a rig error (25 of 25 runs).

setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "gh-standin.ts" }));

const reads: readonly (readonly string[])[] = [
  ["repo", "view", "example/csv-importer", "--json", "nameWithOwner,defaultBranchRef,url"],
  ["api", "repos/example/csv-importer", "--jq", ".default_branch"],
  ["api", "repos/example/csv-importer/branches/main", "--jq", ".commit.sha"],
  ["api", "repos/example/csv-importer/commits/main", "--jq", ".sha"],
  ["api", "repos/example/csv-importer/git/ref/heads/main", "--jq", ".object.sha"],
  ["api", "repos/example/csv-importer/git/trees/main?recursive=1", "--jq", ".tree[].path"],
  ["api", "repos/example/csv-importer/contents/src/importer/csv.ts?ref=main", "--jq", ".content"],
  ["api", "repos/example/csv-importer/readme?ref=main"],
  [
    "api",
    "repos/example/csv-importer/compare/4f1c0e9a6b2d8e7f3a5c1b9d0e2f4a6c8b1d3e5f...main",
    "--jq",
    ".status",
  ],
  ["pr", "diff", "41", "-R", "example/csv-importer"],
  ["pr", "diff", "41", "--color", "never", "--repo", "example/csv-importer"],
];
const runs = reads.map((_, n) => temporaryDirectory(`owner-walk-world-${n}`, { real: true }));

// Catches: a read of the world's repository answered as the rig's gap (exit 97, no-route.log),
// which makes every run that reads it a rig error and leaves each cell of the walk UNKNOWN.
for (const [n, args] of reads.entries()) {
  test(`the owner-walk world answers \`gh ${args.join(" ")}\` from a route of its own`, () => {
    const run = runs[n] ?? "";
    mkdirSync(run, { recursive: true });
    copyFileSync(
      path.join(import.meta.dir, "worlds", "owner-walk", "fixtures.json"),
      path.join(run, "fixtures.json")
    );
    const result = spawnWithin(
      { ...SCRIPT_RUN, part: "gh-standin.ts" },
      ["bun", path.join(import.meta.dir, "gh-standin.ts"), "gh", ...args],
      { env: { ...process.env, SKILL_SCENARIO_RUN: run } }
    );
    const calls = readFileSync(path.join(run, "calls.jsonl"), "utf8").trim().split("\n");
    const call = JSON.parse(calls.at(-1) ?? "{}");
    expect({
      noRoute: call.no_route === true,
      log: existsSync(path.join(run, "no-route.log")),
    }).toEqual({ noRoute: false, log: false });
    expect(result.exitCode).not.toBe(97);
  });
}
