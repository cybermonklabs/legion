// daemon-standin.ts as the rig runs it: a real process, given a command line it must refuse
// before it listens (daemon-standin-harness.ts's refused).
import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PROJECT, REPO, refused } from "./daemon-standin-harness";
import { worldIssueKey } from "./rig-world";

// Each row starts a Bun process.
setDefaultTimeout(60_000);

const freshDir = temporaryDirectories("daemon-standin");

// Catches: a `--generation` whose key names an issue the stand-in records nothing of, served as a
// stand-in that states that generation nowhere: the rig would read the owner's issue at 1 and see
// no refusal.
test("a --generation that names an issue the stand-in records nothing of is refused, naming it", () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      { key: worldIssueKey(1), tree: worldIssueKey(1), phase: "implementing", status: "todo" },
      { key: worldIssueKey(3), tree: worldIssueKey(1), phase: null, status: "backlog" },
    ])
  );
  for (const key of [worldIssueKey(3), worldIssueKey(9)]) {
    const result = refused(dir, [
      PROJECT,
      worldIssueKey(2),
      "architect",
      ...REPO,
      "planning",
      "--tree",
      worldIssueKey(1),
      "--issues",
      issuesFile,
      "--generation",
      "3",
      key,
    ]);
    expect({ key, code: result.code }).toEqual({ key, code: 2 });
    expect(result.stderr).toContain(
      `--generation 3 ${key}: this stand-in records nothing of ${key}, so no record of it states that generation`
    );
  }
});

// Catches: a generation that is no positive whole number served as the claim's issue's, which no
// daemon records.
test("a --generation that is no positive whole number is refused, naming it", () => {
  const dir = freshDir();
  for (const generation of ["0", "2.5", "three"]) {
    const result = refused(dir, [
      PROJECT,
      worldIssueKey(7),
      "architect",
      ...REPO,
      "planning",
      "--generation",
      generation,
    ]);
    expect(result.code).toBe(2);
    expect(result.stderr).toContain(`--generation ${generation} is no positive whole number`);
  }
});

// Catches: an --issues file that would make the claim's own issue stand in another phase or tree
// than the stand-in's command line gives it, which the run's worker and owner read.
test("an --issues file that gives the claim's issue another phase or tree is refused, naming both", () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      {
        key: worldIssueKey(7),
        tree: worldIssueKey(7),
        phase: "implementing",
        status: "in_progress",
      },
    ])
  );
  const phase = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "accepting",
    "--issues",
    issuesFile,
  ]);
  expect(phase.code).toBe(2);
  expect(phase.stderr).toContain("implementing");
  expect(phase.stderr).toContain("accepting");
  const tree = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "implementing",
    "--tree",
    worldIssueKey(1),
    "--issues",
    issuesFile,
  ]);
  expect(tree.code).toBe(2);
  expect(tree.stderr).toContain(worldIssueKey(1));
  expect(tree.stderr).toContain(worldIssueKey(7));
});

/** A file of the command line the stand-in cannot read or decode: the option that names it (or
 *  `boot token file`), the text the file holds (none: the file is missing), and the words that name
 *  it after the claim. */
const UNREADABLE: readonly {
  readonly what: string;
  readonly option: string;
  readonly text?: string;
  readonly args: (file: string) => string[];
}[] = [
  { what: "a missing --issues file", option: "--issues", args: (file) => ["--issues", file] },
  {
    what: "an --issues file of malformed JSON",
    option: "--issues",
    text: "[{",
    args: (file) => ["--issues", file],
  },
  { what: "a missing --label checkout", option: "--label", args: (file) => ["--label", file] },
  {
    what: "a missing --dispatch token file",
    option: "--dispatch",
    args: (file) => ["--dispatch", "http://127.0.0.1:9", file],
  },
  { what: "a missing boot token file", option: "boot token file", args: () => [] },
];

// Catches: a file of the command line that the stand-in cannot read or decode thrown out of it
// (exit 1, a stack trace) in place of the refusal every such file gets: exit 2, naming the option
// and the file, before it listens.
for (const row of UNREADABLE)
  test(`${row.what} is refused with exit 2 before the stand-in listens, naming "${row.option}" and the file`, () => {
    const dir = freshDir();
    const file = path.join(dir, "input");
    if (row.text !== undefined) writeFileSync(file, row.text);
    const result = refused(
      dir,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "implementing", ...row.args(file)],
      row.option === "boot token file" ? file : undefined
    );
    expect(result.code).toBe(2);
    expect(result.stderr).toContain(row.option);
    expect(result.stderr).toContain(file);
    expect(existsSync(path.join(dir, "daemon.log"))).toBe(false);
  });

// Catches: a directory of role files the label's plan-check could not read from the run's own
// directory, named by a relative path, taken by the stand-in.
test("a --roles directory named by a relative path is refused with exit 2 before the stand-in listens", () => {
  const dir = freshDir();
  const result = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "implementing",
    "--roles",
    ".legion/roles",
  ]);
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("--roles .legion/roles");
});
