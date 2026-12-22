import { beforeAll, expect } from "bun:test";
import {
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

const programs = [
  "bash",
  "git",
  "jq",
  "awk",
  "sed",
  "sort",
  "uniq",
  "comm",
  "cut",
  "paste",
  "grep",
  "cat",
  "mktemp",
  "rm",
  "dirname",
  "tar",
  "mkdir",
];
const found = new Map(programs.map((name) => [name, hostTool(name)] as const));
const { missing, test } = hostGate({ programs });
const scratch = temporaryDirectories("stale-plugin-baseline");
const gitDirectory = temporaryDirectory("stale-plugin-baseline-git");
const lib = join(import.meta.dir, "stale-plugin-baseline.sh");
const scripts = join(import.meta.dir, "../..");
const api = "packages/daemon/internal/api";
const fixtures = "packages/contracts/fixtures/daemon-api";
const repairId = "20261222033858";
const repair = `${repairId}_stale-plugin-drain`;
const later = "20261222090000_later";

beforeAll(async () => {
  if (missing) return;
  const inheritedGit = Object.keys(process.env).filter((name) => name.startsWith("GIT_"));
  const restore = captureEnvironment(inheritedGit);
  try {
    for (const name of inheritedGit) delete process.env[name];
    found.set("git", await gitBinary(gitDirectory));
  } finally {
    restore();
  }
});

/** A real repository, real contract readers, and a PATH and home with no pod configuration. */
function repository(released = 275) {
  const dir = scratch();
  const root = join(dir, "checkout");
  const bin = join(dir, "bin");
  mkdirSync(root);
  mkdirSync(bin);
  for (const [name, path] of found) {
    if (path !== null) symlinkSync(path, join(bin, name));
  }
  const env = {
    ...versionControlEnvironment(join(dir, "home")),
    PATH: bin,
    TMPDIR: dir,
    LC_ALL: "C",
    GIT_AUTHOR_NAME: "Fixture",
    GIT_AUTHOR_EMAIL: "fixture@example.invalid",
    GIT_COMMITTER_NAME: "Fixture",
    GIT_COMMITTER_EMAIL: "fixture@example.invalid",
  };
  function run(program: string, args: string[]) {
    return Bun.spawnSync([join(bin, program), ...args], { cwd: root, env });
  }
  function git(...args: string[]) {
    const result = run("git", args);
    expect({ args, code: result.exitCode, err: result.stderr.toString() }).toEqual({
      args,
      code: 0,
      err: "",
    });
    return result.stdout.toString().trim();
  }
  function write(path: string, text: string) {
    const target = join(root, path);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, text);
  }
  function commit(name: string) {
    git("add", ".");
    git("commit", "-q", "--allow-empty", "-m", name);
    return git("rev-parse", "HEAD");
  }
  function entry(id: string) {
    write(`${api}/contract_${id}.go`, "package api\n");
    write(`${fixtures}/contracts/${id}.json`, "{}\n");
  }
  function main(sha = git("rev-parse", "HEAD")) {
    git("update-ref", "refs/remotes/origin/main", sha);
  }
  function select(...old: string[]) {
    const result = run("bash", [
      "-c",
      'set -euo pipefail; . "$1"; shift; stale_plugin_baseline "$@"; printf "%s\\n" "$old_sha" "$head_sha" "$old_stamp" "$stamp"',
      "bash",
      lib,
      root,
      ...old,
    ]);
    return { code: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
  }
  function selected(want: string, ...old: string[]) {
    const result = select(...old);
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const lines = result.out.trimEnd().split("\n");
    expect(lines[0]).toBe(want);
    expect(lines[1]).toBe(git("rev-parse", "HEAD"));
    expect(lines).toHaveLength(4);
    return lines;
  }
  /** The store migration files stale_plugin_migrations takes from rev, by name, with their text. */
  function migrations(rev: string) {
    const into = join(dir, `migrations-${rev}`);
    const result = run("bash", [
      "-c",
      'set -euo pipefail; . "$1"; stale_plugin_migrations "$2" "$3" "$4"',
      "bash",
      lib,
      root,
      rev,
      into,
    ]);
    const files =
      result.exitCode === 0
        ? Object.fromEntries(
            readdirSync(into)
              .filter((name) => name.endsWith(".up.sql"))
              .sort()
              .map((name) => [name, readFileSync(join(into, name), "utf8")])
          )
        : {};
    return { code: result.exitCode, err: result.stderr.toString(), files };
  }
  git("init", "-q", "-b", "main");
  mkdirSync(join(root, "scripts"));
  for (const script of ["daemon-contract.sh", "daemon-contract-order.sh"]) {
    copyFileSync(join(scripts, script), join(root, "scripts", script));
  }
  write(`${fixtures}/released-contracts.json`, `[${released}]\n`);
  write("implementation.txt", "unrepaired\n");
  const initial = commit("supported old build");
  main();
  return { root, git, run, write, commit, entry, main, select, selected, migrations, initial };
}

function repairedMain() {
  const repo = repository();
  repo.write("before.txt", "main immediately before the repair\n");
  const boundary = repo.commit("last pre-repair main commit");
  repo.entry(repair);
  repo.write("implementation.txt", "repaired\n");
  const introduction = repo.commit("repair reaches main");
  repo.main();
  return { ...repo, boundary, introduction };
}

interface BaselineFixture {
  select(...old: string[]): { code: number; out: string; err: string };
}

function refused(repo: BaselineFixture, why: string, ...old: string[]) {
  const result = repo.select(...old);
  expect(result.code).toBe(1);
  expect(result.out).toBe("");
  expect(result.err).toContain(why);
}

test("main's head and its unchanged-contract descendants select the last pre-repair main tree", () => {
  const repo = repairedMain();
  for (const descendant of [false, true]) {
    if (descendant) {
      repo.commit("no contract change");
      repo.main();
    }
    const lines = repo.selected(repo.boundary);
    expect(lines.slice(2)).toEqual(["v1:", `v1:${repairId}`]);
    expect(repo.git("show", `${lines[0]}:implementation.txt`)).toBe("unrepaired");
  }
});

test("an ordinary same-contract PR uses the same baseline as main's head", () => {
  const repo = repairedMain();
  repo.git("checkout", "-q", "-b", "feature");
  repo.commit("ordinary feature, unchanged contract");
  repo.selected(repo.boundary);
});

test("a pre-repair feature PR keeps its distinct supported lower-contract merge base", () => {
  const repo = repository();
  repo.entry(repair);
  repo.write("implementation.txt", "repaired\n");
  repo.commit("main already has a repair this feature does not hold");
  repo.main();
  repo.git("checkout", "-q", "-b", "feature", repo.initial);
  repo.write("implementation.txt", "repaired\n");
  repo.commit("implementation before the entry");
  repo.entry(repair);
  repo.commit("feature contract entry");
  repo.selected(repo.initial);
});

test("later contracts never turn a lower-contract repaired merge base into the unfixed arm", () => {
  const repo = repairedMain();
  repo.git("checkout", "-q", "-b", "feature");
  repo.entry(later);
  repo.commit("later API contract on feature");
  repo.selected(repo.boundary);
  repo.main();
  repo.selected(repo.boundary);
});

test("the boundary is main's first-parent introduction, not the repair branch's entry parent", () => {
  const repo = repository();
  repo.git("checkout", "-q", "-b", "repair");
  repo.write("implementation.txt", "repaired\n");
  const implementation = repo.commit("implementation precedes contract entry");
  repo.entry(repair);
  repo.commit("entry on repair branch");
  repo.git("checkout", "-q", "main");
  repo.write("main-only.txt", "main advanced\n");
  const boundary = repo.commit("last unrepaired main");
  repo.git(
    "merge",
    "--quiet",
    "--no-ff",
    "repair",
    "-m",
    "repair reaches main in a two-parent merge"
  );
  repo.main();
  repo.selected(boundary);
  // A branch based on implementation alone has a distinct lower contract but is already repaired.
  repo.git("checkout", "-q", "-b", "feature", implementation);
  repo.entry(repair);
  repo.entry(later);
  repo.commit("feature adds entries after the earlier implementation");
  // Hold main's merged repair too, without changing this branch's first parent.
  repo.git("merge", "--quiet", "--no-ff", "main", "-m", "bring main into feature");
  repo.selected(boundary);
});

test("numeric fixture counts, not different stamps, determine whether contracts differ", () => {
  const repo = repairedMain();
  repo.git("checkout", "-q", "-b", "feature");
  repo.git("rm", "-q", `${api}/contract_${repair}.go`, `${fixtures}/contracts/${repair}.json`);
  repo.entry("20261222090000_stale-plugin-drain");
  repo.commit("the entry under a different id, same number of fixtures");
  const lines = repo.selected(repo.boundary);
  expect(lines[3]).toBe("v1:20261222090000");
});

test("explicit revisions select exactly their commit, not the default's", () => {
  const repo = repairedMain();
  repo.entry(later);
  repo.commit("newer contract");
  repo.main();
  repo.git("tag", "named-old", repo.initial);
  repo.selected(repo.initial, "named-old");
  repo.selected(repo.boundary, repo.boundary);
});

test("an explicit old side that already holds the stale-plugin-drain entry refuses", () => {
  const repo = repairedMain();
  repo.entry(later);
  repo.commit("newer contract");
  repo.main();
  refused(
    repo,
    `already holds the stale-plugin-drain contract entry ${api}/contract_${repair}.go`,
    repo.introduction
  );
});

test("the stale-plugin-drain entry is found by its slug, whatever its id", () => {
  const renumbered = "20261222102343_stale-plugin-drain";
  const firstEntry = "20261222000001_stale-plugin-drain";
  const repo = repository();
  repo.write("before.txt", "main immediately before the repair\n");
  const boundary = repo.commit("last pre-repair main commit");
  repo.git("checkout", "-q", "-b", "first-id", boundary);
  repo.entry(firstEntry);
  const firstId = repo.commit("the entry under its first id");
  repo.git("checkout", "-q", "main");
  repo.entry(renumbered);
  repo.write("implementation.txt", "repaired\n");
  repo.commit("repair reaches main under a later id");
  repo.main();
  repo.selected(boundary);
  refused(
    repo,
    `already holds the stale-plugin-drain contract entry ${api}/contract_${firstEntry}.go`,
    firstId
  );
});

test("a head with two stale-plugin-drain entries refuses, naming both", () => {
  const repo = repairedMain();
  const renumbered = "20261222102343_stale-plugin-drain";
  repo.entry(renumbered);
  repo.commit("the entry under a second id");
  repo.main();
  const both = `${api}/contract_${repair}.go, ${api}/contract_${renumbered}.go`;
  refused(repo, `holds more than one stale-plugin-drain contract entry: ${both}`);
  refused(repo, `holds more than one stale-plugin-drain contract entry: ${both}`, repo.boundary);
});

test("the old side's migrations are its own tree's files by name, not a later commit's", () => {
  const repo = repairedMain();
  const store = "packages/daemon/internal/store/migrations";
  repo.write(`${store}/0001_init.up.sql`, "select 1;\n");
  repo.write(`${store}/20261221215139_step_pull_request.up.sql`, "select 1;\n");
  repo.write(`${store}/embed.go`, "package migrations\n");
  const older = repo.commit("the older side's store");
  repo.write(`${store}/20261222013829_branch_start_mark_removed.up.sql`, "select 2;\n");
  repo.write(`${store}/20261212082621_tree_locks.up.sql`, "select 2;\n");
  repo.write(`${store}/20261221215139_step_pull_request.up.sql`, "select 2;\n");
  const newer = repo.commit("two later migrations, one numbered below the older side's newest");
  expect(repo.migrations(older)).toEqual({
    code: 0,
    err: "",
    files: {
      "0001_init.up.sql": "select 1;\n",
      "20261221215139_step_pull_request.up.sql": "select 1;\n",
    },
  });
  expect(Object.keys(repo.migrations(newer).files)).toEqual([
    "0001_init.up.sql",
    "20261212082621_tree_locks.up.sql",
    "20261221215139_step_pull_request.up.sql",
    "20261222013829_branch_start_mark_removed.up.sql",
  ]);
  const none = repo.migrations(repo.initial);
  expect({ code: none.code, files: none.files }).toEqual({ code: 1, files: {} });
  expect(none.err).toContain("holds no store migration");
});

test("explicit HEAD, equal-contract and invalid inputs refuse instead of falling back", () => {
  const repo = repairedMain();
  repo.commit("same-contract head");
  repo.main();
  refused(repo, "is HEAD itself", "HEAD");
  repo.git("checkout", "-q", "-b", "equal", repo.boundary);
  repo.entry("20261211000000_other");
  const equal = repo.commit("a pre-repair commit at HEAD's contract");
  repo.git("checkout", "-q", "main");
  refused(repo, "both sides speak contract 276", equal);
  refused(repo, "names no commit", "missing-revision");
  refused(repo, "OLD_REV must not be empty", "");
  refused(repo, "names no commit", "--not-a-revision");
  refused(repo, "usage:", "HEAD", "extra");
  for (const args of [[], [""]]) {
    const result = repo.run("bash", [
      "-c",
      'set -euo pipefail; . "$1"; shift; stale_plugin_baseline "$@"',
      "bash",
      lib,
      ...args,
    ]);
    expect(result.exitCode).toBe(1);
    expect(result.stdout.toString()).toBe("");
    expect(result.stderr.toString()).toContain("usage:");
  }
});

test("an explicit old side that HEAD's history does not hold refuses", () => {
  const repo = repairedMain();
  repo.git("checkout", "-q", "-b", "side", repo.initial);
  repo.write("side.txt", "a commit HEAD never grew from\n");
  const side = repo.commit("a pre-repair commit off HEAD's history");
  repo.git("checkout", "-q", "main");
  refused(repo, `the old side ${side} is not an ancestor of HEAD`, side);
  repo.selected(repo.boundary, repo.boundary);
});

test("a head with no stale-plugin-drain entry refuses instead of falling back", () => {
  const repo = repository();
  refused(repo, "holds no stale-plugin-drain contract entry");
  repo.commit("another commit with no entry");
  refused(repo, "holds no stale-plugin-drain contract entry", repo.initial);
});

test("a head whose main history has no introduction and no supported merge base has no fallback", () => {
  const repo = repository(47);
  repo.git("checkout", "-q", "-b", "feature");
  repo.entry(repair);
  repo.commit("the entry on a feature whose merge base speaks contract 47");
  refused(repo, "no pre-repair baseline");
});

test("a root introduction cannot provide a parent baseline", () => {
  const repo = repository();
  repo.entry(repair);
  repo.git("add", ".");
  repo.git("commit", "-q", "--amend", "--no-edit");
  repo.main();
  refused(repo, "has no first parent");
});

test("unsupported and non-lower fallback contracts refuse", () => {
  const unsupported = repository(47);
  unsupported.entry(repair);
  unsupported.commit("repair");
  unsupported.main();
  refused(unsupported, "below 48");
  refused(unsupported, "below 48", unsupported.initial);

  const equal = repairedMain();
  equal.write(`${fixtures}/released-contracts.json`, "[274]\n");
  equal.commit("fixture count no longer makes the repair contract higher");
  equal.main();
  refused(equal, "not below HEAD's contract");
});

test("missing main, unrelated history and shallow history refuse before selecting a commit", () => {
  const repo = repairedMain();
  repo.git("update-ref", "-d", "refs/remotes/origin/main");
  refused(repo, "origin/main");
  repo.git("checkout", "-q", "--orphan", "unrelated");
  repo.git("rm", "-q", "-rf", ".");
  const other = repo.commit("unrelated root");
  repo.git("checkout", "-q", "main");
  repo.main(other);
  refused(repo, "no merge base");
  repo.main();
  writeFileSync(join(repo.root, ".git", "shallow"), `${repo.git("rev-parse", "HEAD")}\n`);
  refused(repo, "shallow");
});

test("contract and stamp readers' failures are not treated as permission to use another commit", () => {
  const malformed = repairedMain();
  malformed.write(`${fixtures}/released-contracts.json`, "not JSON\n");
  malformed.commit("unreadable contract");
  malformed.main();
  refused(malformed, "cannot read the numeric contract");

  const badOld = repairedMain();
  badOld.git("checkout", "-q", "-b", "bad-old", badOld.initial);
  badOld.write(`${fixtures}/released-contracts.json`, "not JSON\n");
  const old = badOld.commit("old contract read fails");
  badOld.git("checkout", "-q", "main");
  refused(badOld, "cannot read the numeric contract", old);

  const stamp = repairedMain();
  stamp.entry(`${repairId}_duplicate-id`);
  stamp.commit("two entries cannot have one stamped id");
  stamp.main();
  refused(stamp, "cannot read the contract stamp");

  const oldStamp = repairedMain();
  oldStamp.git("checkout", "-q", "-b", "bad-stamp", oldStamp.boundary);
  oldStamp.entry("20261211000000_one");
  oldStamp.entry("20261211000000_two");
  const duplicate = oldStamp.commit("a pre-repair old side whose two entries share an id");
  oldStamp.git("checkout", "-q", "main");
  oldStamp.entry(later);
  oldStamp.entry("20261211100000_another");
  oldStamp.commit("head has valid entries at a higher contract");
  oldStamp.main();
  refused(oldStamp, "cannot read the contract stamp of the old side", duplicate);
});
