// scripts/e2e/lib/owner-tree-tests.ts: the owner tree step of a rehearsal. It runs the pinned
// owner tree tests (packages/envoy/cmd/dispatch/testdata/identifier-refusals/owner-tree-tests.json)
// on B's tree and on one other tree, each with IDENTIFIER_TREE_DUMP_DIR, once it has copied the
// list's files from the head checkout into both, and judges the two sets of dumps with
// TestIdentifierTreeDumpsCompareBToH from the head: by H's rule where the other tree is H's, and by
// the rehearsal's where it is the tree a rehearsal image is built from. A pinned test that does not
// build, does not run, skips, runs no subtest its selector names, or leaves no dump on either tree
// fails naming it; so does a test of H's tree that fails, and a case of the list's items none of
// whose subtests ended. Each run takes two controls: the tree's run of the first pinned test with
// that test taken out of its file must fail naming it, and the judge must fail naming the test
// whose dump the control changed (on H's side a stand-in's answer status, on a rehearsal's side a
// lone CR written as a line feed).
//
// dispatch-identifier-refusals-recovery.sh's rehearse runs it in the harness container on the
// image's source tree; a run on H's own tree from source claims no image execution and says so in
// its label. It writes <out>/owner-tree-result.json, which binds every result to both trees'
// commits and to the commit and SHA-256 of each copied file, prints one line per result, and exits
// 0, or 1 naming each problem.
//
//   bun scripts/e2e/lib/owner-tree-tests.ts --head <dir> --head-commit <40 hex> --b <dir>
//     --b-commit <40 hex> --tree <dir> --tree-commit <40 hex> --side h|rehearsal
//     [--history <rehearsal history.json>] --label <text> --out <dir>
//   with LEGION_TEST_PG_DSN naming the Postgres server the tests make their databases on.

import { createHash } from "node:crypto";
import {
  cpSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, relative, resolve } from "node:path";

export type ListTest = { case: string; package: string; test: string; run: string; path: string[] };
export type ListItem = { item: string; package: string; test: string; subtests?: string };
export type TreeList = { items: ListItem[]; copied: string[]; tests: ListTest[] };

const listPath = "packages/envoy/cmd/dispatch/testdata/identifier-refusals/owner-tree-tests.json";

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

export type Outcome = {
  built: boolean;
  ran: boolean;
  passed: boolean;
  skipped: string[];
  subtests: number;
};

// testOutcome reads `go test -v` output of one pinned test's run: whether its package built,
// whether the test itself ran and passed, each SKIP line under it, and how many of its subtests
// ended.
export function testOutcome(log: string, test: string): Outcome {
  const name = escapeRegExp(test);
  const ended = new RegExp(`^--- (PASS|FAIL): ${name} \\(`, "m").exec(log);
  return {
    built: !/^FAIL\s+\S+\s+\[(build|setup) failed\]$/m.test(log),
    ran: new RegExp(`^=== RUN\\s+${name}$`, "m").test(log) && ended !== null,
    passed: ended?.[1] === "PASS",
    skipped: log
      .split("\n")
      .filter((line) => new RegExp(`^\\s*--- SKIP: ${name}(/|\\s)`).test(line)),
    subtests: log
      .split("\n")
      .filter((line) => new RegExp(`^\\s+--- (PASS|FAIL): ${name}/`).test(line)).length,
  };
}

// testProblems names each way one pinned test's run on a tree fails the step.
export function testProblems(
  tree: string,
  entry: ListTest,
  outcome: Outcome,
  dumps: number,
  mustPass: boolean
): string[] {
  const at = `${entry.test} (${entry.case}, ${entry.package}) on ${tree}`;
  if (!outcome.built) return [`${at} did not build`];
  if (!outcome.ran) return [`${at} did not run: the tree holds no test of that name`];
  const problems: string[] = [];
  if (outcome.skipped.length)
    problems.push(`${at} skipped: ${outcome.skipped.map((line) => line.trim()).join("; ")}`);
  if (entry.run.includes("/") && outcome.subtests === 0)
    problems.push(`${at} ran no subtest its selector ${entry.run} names`);
  if (dumps === 0) problems.push(`${at} left no dump`);
  if (mustPass && !outcome.passed) problems.push(`${at} failed`);
  return problems;
}

// itemProblems names each case mapped to the pinned test whose subtests, as its item says, include
// none that ended in the test's run on a tree.
export function itemProblems(
  tree: string,
  items: ListItem[],
  entry: ListTest,
  log: string
): string[] {
  const prefix = `${entry.test}/`;
  const ended = log.split("\n").flatMap((line) => {
    const name = /^\s+--- (?:PASS|FAIL): (\S+) \(/.exec(line)?.[1];
    return name?.startsWith(prefix) ? [name.slice(prefix.length).split("/")[0]] : [];
  });
  return items
    .filter((item) => item.package === entry.package && item.test === entry.test && item.subtests)
    .filter((item) => !ended.some((name) => new RegExp(item.subtests as string).test(name)))
    .map(
      (item) =>
        `the case "${item.item}" ran no subtest of ${entry.test} matching ${item.subtests} on ${tree}`
    );
}

// convertFirstLoneCR writes the first lone CR of a JSON text's strings, a \r escape that no \n
// escape follows, as a \n escape; a \\r is a backslash and an r, and stays.
export function convertFirstLoneCR(text: string): string | undefined {
  for (let i = text.indexOf("\\r"); i >= 0; i = text.indexOf("\\r", i + 1)) {
    let backslashes = 0;
    for (let j = i; j >= 0 && text[j] === "\\"; j--) backslashes++;
    if (backslashes % 2 === 1 && text.slice(i + 2, i + 4) !== "\\n") {
      return `${text.slice(0, i)}\\n${text.slice(i + 2)}`;
    }
  }
  return undefined;
}

// changeFirstStatus gives the first exchange of a requests dump that holds an answer status
// another status.
export function changeFirstStatus(text: string): string | undefined {
  const match = /"status":(\d{3})/.exec(text);
  if (!match) return undefined;
  const other = match[1] === "299" ? "298" : "299";
  return `${text.slice(0, match.index)}"status":${other}${text.slice(match.index + match[0].length)}`;
}

function sha256(bytes: Uint8Array | string): string {
  return createHash("sha256").update(bytes).digest("hex");
}

function files(root: string, suffix = ""): string[] {
  if (!existsSync(root)) return [];
  const out: string[] = [];
  const walk = (dir: string) => {
    for (const name of readdirSync(dir).sort()) {
      const path = join(dir, name);
      if (statSync(path).isDirectory()) walk(path);
      else if (path.endsWith(suffix)) out.push(path);
    }
  };
  walk(root);
  return out;
}

type Args = Record<
  "head" | "headCommit" | "b" | "bCommit" | "tree" | "treeCommit" | "side" | "label" | "out",
  string
> & {
  history?: string;
};

function parseArgs(argv: string[]): Args {
  const names: Record<string, keyof Args> = {
    "--head": "head",
    "--head-commit": "headCommit",
    "--b": "b",
    "--b-commit": "bCommit",
    "--tree": "tree",
    "--tree-commit": "treeCommit",
    "--side": "side",
    "--history": "history",
    "--label": "label",
    "--out": "out",
  };
  const args: Partial<Args> = {};
  for (let i = 0; i < argv.length; i += 2) {
    const key = names[argv[i]];
    if (!key || argv[i + 1] === undefined)
      throw new Error(`owner-tree-tests: unknown or valueless option ${argv[i]}`);
    args[key] = argv[i + 1];
  }
  const flags = Object.fromEntries(Object.entries(names).map(([flag, key]) => [key, flag]));
  for (const key of [
    "head",
    "headCommit",
    "b",
    "bCommit",
    "tree",
    "treeCommit",
    "side",
    "label",
    "out",
  ] as const) {
    if (!args[key]) throw new Error(`owner-tree-tests: ${flags[key]} is required`);
  }
  for (const key of ["headCommit", "bCommit", "treeCommit"] as const) {
    if (!/^[0-9a-f]{40}$/.test(args[key] as string))
      throw new Error(`owner-tree-tests: ${flags[key]} must be a 40-char lowercase hex commit`);
  }
  if (args.side !== "h" && args.side !== "rehearsal")
    throw new Error("owner-tree-tests: --side must be h or rehearsal");
  if (args.side === "rehearsal" && !args.history)
    throw new Error("owner-tree-tests: --side rehearsal needs --history");
  if (args.side === "h" && args.history)
    throw new Error("owner-tree-tests: --history goes with --side rehearsal alone");
  // The judge runs in the head's module, so every path it reads must hold from any directory.
  for (const key of ["head", "b", "tree", "out", "history"] as const) {
    if (args[key]) args[key] = resolve(args[key] as string);
  }
  return args as Args;
}

function goTest(
  dir: string,
  args: string[],
  env: Record<string, string>
): { code: number; log: string } {
  const run = Bun.spawnSync(["go", "test", ...args], {
    cwd: dir,
    env: { ...process.env, ...env },
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: run.exitCode ?? 1, log: `${run.stdout.toString()}${run.stderr.toString()}` };
}

// bound is how a tree is held to its commit: its git checkout's HEAD, or the harness's fetch of the
// commit's archive, whose digest the evidence's source-archives.sha256 holds.
function bound(dir: string, commit: string, problems: string[], what: string): string {
  if (!existsSync(join(dir, ".git"))) return "the harness's fetch of the commit's archive";
  const head = Bun.spawnSync(["git", "-C", dir, "rev-parse", "HEAD"]).stdout.toString().trim();
  if (head !== commit) problems.push(`${what} ${dir} is checked out at ${head}, not ${commit}`);
  return "git HEAD";
}

if (import.meta.main) {
  const args = parseArgs(process.argv.slice(2));
  const dsn = process.env.LEGION_TEST_PG_DSN;
  if (!dsn) throw new Error("owner-tree-tests: LEGION_TEST_PG_DSN is required");
  if (existsSync(args.out) && readdirSync(args.out).length > 0) {
    throw new Error(
      `owner-tree-tests: ${args.out} is not empty, and the judge would read an earlier run's dumps`
    );
  }
  mkdirSync(args.out, { recursive: true });
  const say = (line: string) => console.log(`owner-tree [${args.label}]: ${line}`);
  const problems: string[] = [];
  const list = JSON.parse(readFileSync(join(args.head, listPath), "utf8")) as TreeList;
  const trees = { b: args.b, [args.side]: args.tree } as Record<string, string>;
  const commits = { b: args.bCommit, [args.side]: args.treeCommit } as Record<string, string>;
  const binding = {
    head: bound(args.head, args.headCommit, problems, "the head"),
    b: bound(args.b, args.bCommit, problems, "B's tree"),
    [args.side]: bound(args.tree, args.treeCommit, problems, `the ${args.side} tree`),
  };
  let history: Record<string, unknown> | undefined;
  if (args.history) {
    history = JSON.parse(readFileSync(args.history, "utf8"));
    if (history?.b_commit !== args.bCommit || history?.image_commit !== args.treeCommit) {
      problems.push(
        `the history ${args.history} names B ${history?.b_commit} and the image source ${history?.image_commit}, not ${args.bCommit} and ${args.treeCommit}`
      );
    }
  }

  // The same copies go into both trees: the head's bytes, checked after the copy.
  const headReal = realpathSync(args.head);
  const copied = list.copied.map((file) => {
    const bytes = readFileSync(join(args.head, file));
    const digest = sha256(bytes);
    for (const [name, root] of Object.entries(trees)) {
      const target = join(root, file);
      if (realpathSync(root) !== headReal) {
        mkdirSync(dirname(target), { recursive: true });
        writeFileSync(target, bytes);
      }
      if (sha256(readFileSync(target)) !== digest)
        problems.push(`${file} in ${name}'s tree is not the head's copy`);
    }
    return { file, sha256: digest };
  });
  say(
    `copied ${copied.length} files from the head ${args.headCommit} into B ${args.bCommit} and the ${args.side} tree ${args.treeCommit}`
  );

  const runTest = (root: string, entry: ListTest, dumpRoot: string) => {
    const dumpDir = join(dumpRoot, entry.package.split("/").at(-1) as string);
    mkdirSync(dumpDir, { recursive: true });
    const { code, log } = goTest(
      join(root, "packages/envoy"),
      ["-count=1", "-timeout", "25m", "-v", "-run", entry.run, `./${entry.package}`],
      {
        IDENTIFIER_TREE_DUMP_DIR: dumpDir,
        LEGION_TEST_PG_DSN: dsn,
      }
    );
    const dumps =
      files(join(dumpDir, entry.test)).length +
      (existsSync(`${join(dumpDir, entry.test)}.tables.json`) ? 1 : 0);
    return { code, log, outcome: testOutcome(log, entry.test), dumps };
  };

  const results: Record<string, unknown>[] = [];
  for (const [name, root] of Object.entries(trees)) {
    const logs = join(args.out, "logs", name);
    mkdirSync(logs, { recursive: true });
    for (const entry of list.tests) {
      const run = runTest(root, entry, join(args.out, "dumps", name));
      const logFile = join(logs, `${entry.test}.log`);
      writeFileSync(logFile, run.log);
      const tree = `${name}'s tree ${commits[name]}`;
      const found = testProblems(tree, entry, run.outcome, run.dumps, name === "h");
      if (run.outcome.ran) found.push(...itemProblems(tree, list.items, entry, run.log));
      problems.push(...found);
      say(
        `${name} ${commits[name]} ${entry.test}: exit=${run.code} built=${run.outcome.built} ran=${run.outcome.ran} passed=${run.outcome.passed} subtests=${run.outcome.subtests} dumps=${run.dumps}${found.length ? ` PROBLEM: ${found.join("; ")}` : ""}`
      );
      results.push({
        tree: name,
        commit: commits[name],
        ...entry,
        exit: run.code,
        ...run.outcome,
        dumps: run.dumps,
        log_sha256: sha256(run.log),
      });
    }
  }

  const judgeEnv = (treeDumps: string): Record<string, string> =>
    args.side === "h"
      ? { IDENTIFIER_TREE_DUMP_B: join(args.out, "dumps/b"), IDENTIFIER_TREE_DUMP_H: treeDumps }
      : {
          IDENTIFIER_TREE_DUMP_B: join(args.out, "dumps/b"),
          IDENTIFIER_TREE_DUMP_REHEARSAL: treeDumps,
          IDENTIFIER_TREE_REHEARSAL_HISTORY: args.history as string,
        };
  const judgeArgs = [
    "-tags",
    "e2e",
    "-count=1",
    "-timeout",
    "30m",
    "-v",
    "-run",
    "^TestIdentifierTreeDumpsCompareBToH$",
    "./cmd/dispatch/",
  ];
  const judge = goTest(
    join(args.head, "packages/envoy"),
    judgeArgs,
    judgeEnv(join(args.out, "dumps", args.side))
  );
  writeFileSync(join(args.out, "judge.log"), judge.log);
  const judgePassed =
    judge.code === 0 && /^--- PASS: TestIdentifierTreeDumpsCompareBToH \(/m.test(judge.log);
  if (!judgePassed)
    problems.push(
      `TestIdentifierTreeDumpsCompareBToH judged the ${args.side} tree's dumps against B's and did not pass (exit ${judge.code}; judge.log)`
    );
  for (const line of judge.log
    .split("\n")
    .filter((l) => /tree-(compare|rehearsal) |^\s*--- (PASS|FAIL)/.test(l)))
    say(`judge: ${line.trim()}`);

  // Control: the first pinned test taken out of its file in the tree under test must fail by name.
  const first = list.tests[0];
  const declaring = list.copied.find(
    (file) =>
      file.startsWith(`packages/envoy/${first.package}/`) &&
      readFileSync(join(args.tree, file), "utf8").includes(`func ${first.test}(t *testing.T)`)
  );
  let missingControl: Record<string, unknown> = { test: first.test, applied: false };
  if (!declaring) {
    problems.push(
      `the missing-test control finds no copied file of ${args.side}'s tree that declares ${first.test}`
    );
  } else {
    const file = join(args.tree, declaring);
    const original = readFileSync(file);
    writeFileSync(
      file,
      original
        .toString("utf8")
        .replace(`func ${first.test}(t *testing.T)`, `func ${first.test}TakenOut(t *testing.T)`)
    );
    try {
      const run = runTest(args.tree, first, join(args.out, "control-missing"));
      writeFileSync(join(args.out, "control-missing.log"), run.log);
      const named = testProblems(
        `${args.side}'s tree ${args.treeCommit}`,
        first,
        run.outcome,
        run.dumps,
        false
      );
      const ok = named.some((p) => p.startsWith(`${first.test} (`) && p.includes("did not run"));
      missingControl = {
        test: first.test,
        file: declaring,
        applied: true,
        failed_by_name: ok,
        problems: named,
      };
      say(
        `control, ${first.test} taken out of ${declaring}: ${ok ? "failed by name" : "NOT REFUSED"}: ${named.join("; ")}`
      );
      if (!ok)
        problems.push(
          `the missing-test control: a run of ${args.side}'s tree without ${first.test} was not refused naming it`
        );
    } finally {
      writeFileSync(file, original);
    }
    if (sha256(readFileSync(file)) !== sha256(original))
      problems.push(`the missing-test control did not restore ${declaring}`);
  }

  // Control: a dump of the tree's that differs must fail the judge, naming its test.
  const controlDumps = join(args.out, "control-dump");
  cpSync(join(args.out, "dumps", args.side), controlDumps, { recursive: true });
  const suffix = args.side === "h" ? ".requests.json" : ".tables.json";
  const edit = args.side === "h" ? changeFirstStatus : convertFirstLoneCR;
  let dumpControl: Record<string, unknown> = { applied: false };
  for (const file of files(controlDumps, suffix)) {
    const changed = edit(readFileSync(file, "utf8"));
    if (changed === undefined) continue;
    writeFileSync(file, changed);
    const name = relative(controlDumps, file).slice(0, -suffix.length);
    const run = goTest(join(args.head, "packages/envoy"), judgeArgs, judgeEnv(controlDumps));
    writeFileSync(join(args.out, "control-dump.log"), run.log);
    const ok =
      run.code !== 0 && run.log.includes(`--- FAIL: TestIdentifierTreeDumpsCompareBToH/${name} (`);
    dumpControl = {
      applied: true,
      dump: name,
      change: args.side === "h" ? "a stand-in's answer status" : "a lone CR written as a line feed",
      failed_by_name: ok,
    };
    say(
      `control, ${dumpControl.change} in ${name}: ${ok ? "the judge failed naming it" : "NOT REFUSED"}`
    );
    if (!ok)
      problems.push(
        `the dump control: the judge did not fail naming ${name} once ${dumpControl.change} changed in its dump`
      );
    break;
  }
  if (!dumpControl.applied)
    problems.push(
      `the dump control finds no ${suffix} dump of the ${args.side} tree it can change`
    );

  const record = {
    label: args.label,
    side: args.side,
    head_commit: args.headCommit,
    b_commit: args.bCommit,
    tree_commit: args.treeCommit,
    binding,
    list: { path: listPath, sha256: sha256(readFileSync(join(args.head, listPath))) },
    history_sha256: args.history ? sha256(readFileSync(args.history)) : undefined,
    copied_from: args.headCommit,
    copied,
    results,
    judge: { exit: judge.code, passed: judgePassed, log_sha256: sha256(judge.log) },
    controls: { missing_test: missingControl, differing_dump: dumpControl },
    problems,
  };
  writeFileSync(join(args.out, "owner-tree-result.json"), `${JSON.stringify(record, null, 2)}\n`);
  if (problems.length) {
    for (const problem of problems) say(`PROBLEM: ${problem}`);
    say(`FAIL: ${problems.length} problems; ${join(args.out, "owner-tree-result.json")}`);
    process.exit(1);
  }
  say(
    `PASS: every pinned test built and ran on B ${args.bCommit} and the ${args.side} tree ${args.treeCommit}, the judge passed and both controls failed by name`
  );
}
