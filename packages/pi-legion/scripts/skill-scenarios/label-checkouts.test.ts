// label-checkouts.sh's labels, on a repository of its own: one ablate label, ablate-x, whose patch
// deletes the one line of docs/rule.md. The labels are the patches' names.
//
//   bun test label-checkouts.test.ts

import { beforeAll, expect, setDefaultTimeout, test } from "bun:test";
import { lstatSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { fileRowLimit, LABEL_CHECKOUTS, VCS_COMMAND } from "./test-limit";

// Each row clones the fixture repository twice and runs `bun install` in each clone, so each test
// and hook gets the limit test-limit.ts computes from the bounds of what they wait for.
fileRowLimit(LABEL_CHECKOUTS, LABEL_CHECKOUTS);
setDefaultTimeout(60_000);

const SCRIPT = path.join(import.meta.dir, "label-checkouts.sh");
const scratch = temporaryDirectory("label-checkouts", { real: true });
const repo = path.join(scratch, "repo");
let commit = "";

function git(cwd: string, ...args: string[]): string {
  const run = spawnWithin(
    { ...VCS_COMMAND, part: `git ${args.join(" ")}` },
    [
      "git",
      "-c",
      "user.name=Fixture",
      "-c",
      "user.email=fixture@example.invalid",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ],
    { cwd, stdout: "pipe", stderr: "pipe" }
  );
  if (run.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
  return run.stdout.toString().trim();
}

beforeAll(() => {
  mkdirSync(path.join(repo, "docs"), { recursive: true });
  writeFileSync(path.join(repo, "package.json"), '{"name":"fixture","private":true}\n');
  writeFileSync(path.join(repo, "docs/rule.md"), "The rule.\n");
  git(scratch, "init", "-q", "-b", "main", repo);
  git(repo, "add", "-A");
  git(repo, "commit", "-qm", "fixture");
  commit = git(repo, "rev-parse", "HEAD");
  writeFileSync(
    path.join(scratch, "ablate-x.patch"),
    [
      "diff --git a/docs/rule.md b/docs/rule.md",
      "--- a/docs/rule.md",
      "+++ b/docs/rule.md",
      "@@ -1 +0,0 @@",
      "-The rule.",
      "",
    ].join("\n")
  );
  writeFileSync(
    path.join(scratch, "ablate-z.patch"),
    [
      "diff --git a/docs/other.md b/docs/other.md",
      "--- a/docs/other.md",
      "+++ b/docs/other.md",
      "@@ -1 +0,0 @@",
      "-A line the commit does not hold.",
      "",
    ].join("\n")
  );
  // A patch whose name is no label of rig.sh's grammar, holding the diff of ablate-x, which
  // applies: what such a run costs is decided by its name alone.
  writeFileSync(
    path.join(scratch, "Ablate_X.patch"),
    readFileSync(path.join(scratch, "ablate-x.patch"), "utf8")
  );
}, 300_000);

/** label-checkouts.sh on the fixture, its scratch directories under a TMPDIR of the row's own, so
 * each row reads only its own labels.tsv. `missingTmpdir` leaves that TMPDIR unmade, where
 * `mktemp -d` fails: a run that refuses there instead stopped before the first clone. */
function run(row: string, args: string[], { missingTmpdir = false } = {}) {
  const tmp = path.join(scratch, row);
  if (!missingTmpdir) mkdirSync(tmp);
  const result = spawnWithin(LABEL_CHECKOUTS, ["bash", SCRIPT, repo, commit, ...args], {
    env: { ...process.env, TMPDIR: tmp },
    stdout: "pipe",
    stderr: "pipe",
  });
  const out = result.stdout.toString();
  const err = result.stderr.toString();
  const tsv = /list (\S+)$/m.exec(out)?.[1];
  const rows = tsv === undefined ? [] : readFileSync(tsv, "utf8").trim().split("\n");
  const checkouts = new Map(rows.map((line) => line.split("\t") as [string, string]));
  const head = /head (\S+), labels/.exec(out)?.[1];
  return { code: result.exitCode, out, err, checkouts, head, tmp };
}

// Catches: a label that shares the head's checkout (score.ts leaves unscored a run that reads
// inside another label's checkout), or whose checkout lacks its patch.
test("each label gets a checkout of its own, with its patch applied, and labels.tsv lists it alone", () => {
  const { code, err, checkouts, head } = run("plain", [path.join(scratch, "ablate-x.patch")]);
  expect({ code, err }).toEqual({ code: 0, err: "" });
  expect([...checkouts.keys()]).toEqual(["ablate-x"]);
  const checkout = checkouts.get("ablate-x") ?? "";
  expect(new Set([checkout, head]).size).toBe(2);
  expect(readFileSync(path.join(checkout, "docs/rule.md"), "utf8")).toBe("");
  expect(readFileSync(path.join(head ?? "", "docs/rule.md"), "utf8")).toBe("The rule.\n");
  // No name under the labels' directory, and no file under it, node_modules included, holds the
  // label: a worker in its checkout cannot read which label its run measures.
  const labels = path.dirname(checkout);
  const under = readdirSync(labels, { recursive: true }) as string[];
  expect(under.filter((entry) => entry.includes("ablate-x"))).toEqual([]);
  const holding = under
    .map((entry) => path.join(labels, entry))
    .filter(
      (file) => lstatSync(file).isFile() && readFileSync(file, "latin1").includes("ablate-x")
    );
  expect(holding).toEqual([]);
});

// Catches: a label's checkout made from a patch that does not apply to the commit, which would
// measure the head's words under the label's name.
test("a patch that does not apply at the commit is refused, and its clones are removed", () => {
  const { code, err, tmp } = run("unapplied", [path.join(scratch, "ablate-z.patch")]);
  expect(code).toBe(2);
  expect(err).toContain("the patch of ablate-z does not apply at");
  expect(readdirSync(tmp)).toEqual([]);
});

// Catches: a label rig.sh's label_dir refuses (`^[a-z0-9][a-z0-9-]*$`), whose profile no run can
// then load, paid for with a clone and a `bun install` of its own, and a refusal that leaves those
// behind under TMPDIR, where nothing names them.
test("a label that breaks the grammar is refused before any clone, and leaves nothing behind", () => {
  const { code, err, tmp } = run("grammar", [path.join(scratch, "Ablate_X.patch")]);
  expect(code).toBe(2);
  expect(err).toContain("is not lower-case letters, digits and hyphens: Ablate_X");
  expect(readdirSync(tmp)).toEqual([]);
  // The same refusal with a TMPDIR that does not exist, where the first `mktemp -d` fails: the
  // name is read before it.
  const early = run("grammar-unmade", [path.join(scratch, "Ablate_X.patch")], {
    missingTmpdir: true,
  });
  expect({ code: early.code, err: early.err }).toEqual({ code: 2, err });
});
