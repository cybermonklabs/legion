import { expect } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  bothSides,
  checkoutPaths,
  controlKey,
  driver,
  git,
  gitTo,
  jobFiles,
  libraryPaths,
  programs,
  repoRoot,
  report,
  repository,
  rows,
  runDriver,
  runMs,
  stubs,
  writeJob,
} from "./structural-witness-job-rig";

// The driver of scripts/e2e/structural-witness-job.sh and the c-production run of
// scripts/e2e/structural-witness-production.sh, each run whole from a repository of its own, from
// the rig its other rows share (structural-witness-job-rig.ts).

rowWaits(libRowBoundMs);

const { test } = hostGate({ programs });
const scratch = temporaryDirectories("structural-witness-whole-run-test");
/** Where the driver's repositories go, whose stand-in compare-controls.ts bun loads as a module. */
const moduleScratch = temporaryDirectories("structural-witness-whole-run-compare", {
  root: bunModuleRoot(),
});

/** The module the stand-in compare-controls.ts reads its verdict from, as the real one reads
 *  measure-merge-base.ts's results through expectations.ts. */
const measuredModule = "packages/dispatch/e2e/witness/merge-base-results.ts";

/** The driver's checkout at its commit: the driver as `text`, the libraries each Job's script
 *  begins with, a package.json for the driver's install, a stand-in compare-controls.ts that loads
 *  the modules it imports, prints its usage without arguments, and with them prints the control
 *  key with `measuredModule`'s `measured`, passing where that is "same", a stand-in
 *  compare-rows.ts that prints its usage without arguments and judges no row with them, and a
 *  stand-in for each file the Jobs run. */
function driverCheckout(text: string): Record<string, string> {
  const files: Record<string, string> = {
    "package.json": '{ "name": "r", "private": true }\n',
    "scripts/e2e/structural-witness-job.sh": text,
    "packages/dispatch/e2e/witness/compare-controls.ts": [
      'import { maskBlockIds } from "./control-ids";',
      'import { measured } from "./merge-base-results";',
      "if (process.argv.length < 4) {",
      '  console.error("usage: bun e2e/witness/compare-controls.ts <head> <base>" + maskBlockIds(""));',
      "  process.exit(2);",
      "}",
      `console.log(${JSON.stringify(`${controlKey}: `)} + measured);`,
      'process.exit(measured === "same" ? 0 : 1);',
      "",
    ].join("\n"),
    "packages/dispatch/e2e/witness/control-ids.ts":
      "export const maskBlockIds = (text: string) => text;\n",
    [measuredModule]: 'export const measured = "same";\n',
    "packages/dispatch/e2e/witness/compare-rows.ts": [
      "if (process.argv.length < 3) {",
      '  console.error("usage: bun e2e/witness/compare-rows.ts <row pairs>");',
      "  process.exit(2);",
      "}",
      "",
    ].join("\n"),
  };
  for (const path of libraryPaths) files[path] = readFileSync(join(repoRoot, path), "utf8");
  for (const path of Object.values(jobFiles)) files[path] = `${path}\n`;
  return files;
}

/** The driver of `repo` in its dry run at `head` against `base`, as an operator runs it, with
 *  stand-ins for kubectl and gcloud, and `env` over its environment. */
const dryRun = (
  repo: string,
  work: string,
  head: string,
  mergeBase: string,
  env: Readonly<Record<string, string>> = {}
) =>
  runDriver(
    repo,
    work,
    head,
    mergeBase,
    ["--dry-run"],
    { kubectl: 'echo "job.batch/structural-witness created (server dry run)"', gcloud: "exit 0" },
    env
  );

test("the driver could not run from a checkout whose files under its checkout paths are not its commit's, which c-structural's record must show", () => {
  const repo = moduleScratch("driver-checkout");
  const [mergeBase, head] = repository(repo, [
    { "README.md": "base\n" },
    driverCheckout(driver),
  ]) as [string, string];
  const clean = dryRun(repo, scratch("driver-clean"), head, mergeBase);
  expect(clean.out).toContain(
    "every manifest was admitted by a server dry run; nothing was created"
  );
  expect(clean.code).toBe(0);
  const module = join(repo, "packages", "dispatch", "e2e", "witness", "control-ids.ts");
  writeFileSync(module, 'export const maskBlockIds = (_text: string) => "same";\n');
  const edited = dryRun(repo, scratch("driver-edited"), head, mergeBase);
  expect(edited.code).toBe(2);
  expect(edited.out).toContain(" M packages/dispatch/e2e/witness/control-ids.ts");
  git(repo, "checkout", "--", "packages/dispatch/e2e/witness/control-ids.ts");
  mkdirSync(join(repo, "packages", "contracts", "src"), { recursive: true });
  writeFileSync(join(repo, "packages", "contracts", "src", "extra.ts"), "export {};\n");
  const added = dryRun(repo, scratch("driver-added"), head, mergeBase);
  expect(added.code).toBe(2);
  expect(added.out).toContain("?? packages/contracts/src/extra.ts");
});

/** The worktrees of `repo`, by path, the repository's own checkout first. */
const worktreesOf = (repo: string) =>
  git(repo, "worktree", "list", "--porcelain")
    .split("\n")
    .filter((line) => line.startsWith("worktree "))
    .map((line) => line.slice("worktree ".length));

/** What a whole run of the driver answers: its exit status and output, its summary.json where it
 *  wrote one, and the manifest of each Job it created. */
interface WholeRun {
  code: number | null;
  out: string;
  summary?: {
    verdict: string;
    checkout: { paths: string[]; comparison: { worktree: string; commit: string } };
    comparisons: { exit: number | null; output: string | null; reason?: string }[];
    scripts: { path: string; blob: string; hash_of_the_file_that_ran: unknown }[];
    row_selection: string;
    regressions: unknown[] | null;
    compare_rows: unknown[] | null;
    check_run: boolean;
    not_a_check_run_because: string[];
  };
  manifests: {
    spec: {
      template: {
        spec: { containers: { env: { name: string; value: string }[]; args: string[] }[] };
      };
    };
  }[];
}

/** The driver of `repo` run whole at `head` against `mergeBase`, one Job a side and process
 *  count, with stand-ins for gcloud, which reads a directory as the bucket, and kubectl. Each
 *  create of the kubectl stand-in runs its Job at once: it packs the results `bothSides` gives the
 *  Job's part, as that Job of `head` writes them, with the sha256 of the script its manifest
 *  holds, and seals them under the key the manifest gives it; and every Job reads as Complete.
 *  The first create also runs `onCreate` in bash, and a stand-in bun runs `onInstall` in bash
 *  before it installs, each as one working in the checkout could while the driver runs; `args` go
 *  to the driver after the inputs every run takes; and every Job that runs the row `failing` fails
 *  it. */
function wholeRun(
  repo: string,
  work: string,
  head: string,
  mergeBase: string,
  options: {
    onCreate?: string;
    onInstall?: string;
    args?: readonly string[];
    failing?: string;
  } = {}
): WholeRun {
  const blobOf = (path: string) => git(repo, "rev-parse", `${head}:${path}`);
  for (const shard of bothSides()) {
    const ran = [
      jobFiles.config,
      jobFiles.server,
      shard.processes === 1 ? jobFiles.one : jobFiles.two,
    ];
    if (shard.side === "base") ran.push(jobFiles.builder);
    writeJob(join(work, "staged", `${shard.side}-${shard.processes}-${shard.shard}`), {
      ...shard,
      files: {
        "cloned-commit": `${head}\n`,
        ...(shard.side === "base"
          ? { "base-cloned-commit": `${mergeBase}\n`, "base-build-commit": `${mergeBase}\n` }
          : {}),
        "script-hashes": ran.map((path) => `${path} ${blobOf(path)} ${blobOf(path)}\n`).join(""),
        ...(options.failing === undefined
          ? {}
          : {
              "collect-report.json": JSON.stringify(
                report(shard.ran, (title) =>
                  title === options.failing ? "unexpected" : "expected"
                )
              ),
            }),
      },
    });
  }
  const kubectl = `case " $* " in
  *" create "*)
    manifest=\${!#}
    env_of() { jq -r --arg name "$1" '.spec.template.spec.containers[0].env[] | select(.name == $name) | .value' "$manifest"; }
    part=$(jq -r '.metadata.labels["structural-witness-part"]' "$manifest")
    object=$(env_of SWJ_OBJECT)
    staged=$STANDIN_WORK/staged/$part
    jq -j '.spec.template.spec.containers[0].args[1]' "$manifest" | sha256sum | cut -d ' ' -f 1 > "$staged/job-script.sha256"
    echo "structural-witness-$part-x" >> "$STANDIN_WORK/jobs"
    generation=$((1734000000000000 + $(wc -l < "$STANDIN_WORK/jobs")))
    at=$STANDIN_WORK/bucket/bucket/\${object%/*}
    mkdir -p "$at"
    tar -C "$staged" -czf "$at/results.tgz#$generation" .
    cp "$at/results.tgz#$generation" "$at/results.tgz"
    sha=$(sha256sum "$at/results.tgz" | cut -d ' ' -f 1)
    mac=$(SEAL_KEY=$(env_of SWJ_SEAL_KEY) SEAL_MESSAGE="$part $generation $sha" python3 -c 'import hashlib, hmac, os; print(hmac.new(os.environ["SEAL_KEY"].encode(), os.environ["SEAL_MESSAGE"].encode(), hashlib.sha256).hexdigest())')
    printf '%s %s %s\\n' "$generation" "$sha" "$mac" > "$at/results.sig"
    if [ ! -e "$STANDIN_WORK/created" ]; then
      : > "$STANDIN_WORK/created"
      bash -c "$STANDIN_ON_CREATE"
    fi
    echo "structural-witness-$part-x"
    ;;
  *" get jobs "*" -o json "*)
    jq -Rn '{items: [inputs | {metadata: {name: .}, status: {startTime: "2026-12-20T00:00:00Z", succeeded: 1, conditions: [{type: "Complete", status: "True"}]}}]}' < "$STANDIN_WORK/jobs"
    ;;
  *" delete jobs "* | *" get jobs "*) ;;
  *)
    echo "kubectl stand-in: no answer for $*" >&2
    exit 64
    ;;
esac`;
  const result = runDriver(
    repo,
    work,
    head,
    mergeBase,
    ["--shards-one", "1", "--shards-two", "1", ...(options.args ?? [])],
    {
      kubectl,
      gcloud: `[ "$1 $2" = "storage cp" ] || exit 64\nexec cp -- "$STANDIN_WORK/bucket/\${3#gs://}" "$4"`,
      bun: `[ "$1" != install ] || bash -c "$STANDIN_ON_INSTALL"\nexec ${process.execPath} "$@"`,
    },
    {
      STANDIN_WORK: work,
      STANDIN_ON_CREATE: options.onCreate ?? "",
      STANDIN_ON_INSTALL: options.onInstall ?? "",
    }
  );
  const out = join(work, "out");
  const summary = join(out, "summary.json");
  const manifests = join(out, "manifests");
  return {
    code: result.code,
    out: result.out,
    summary: existsSync(summary) ? JSON.parse(readFileSync(summary, "utf8")) : undefined,
    manifests: existsSync(manifests)
      ? readdirSync(manifests).map((name) =>
          JSON.parse(readFileSync(join(manifests, name), "utf8"))
        )
      : [],
  };
}

/** A repository at `repo` whose main holds a merge base and then the driver's checkout at its
 *  commit; the merge base and the commit. */
const driverRepository = (repo: string) =>
  repository(repo, [{ "README.md": "base\n" }, driverCheckout(driver)]) as [string, string];

test("a whole run gives each Job the one list of paths the driver checks, records it, and removes its worktree of the commit", () => {
  const repo = moduleScratch("whole-run");
  const [mergeBase, head] = driverRepository(repo);
  const work = moduleScratch("whole-run-work");
  const result = wholeRun(repo, work, head, mergeBase);
  expect(result.out).toContain("structural-witness-job: exit 0");
  expect(result.code).toBe(0);
  expect(checkoutPaths).toEqual([
    "packages/dispatch",
    "packages/contracts",
    "packages/test-fixtures",
    "packages/proof-editor",
    "scripts/e2e",
  ]);
  expect(result.summary?.checkout.paths).toEqual(checkoutPaths);
  expect(result.manifests).toHaveLength(4);
  for (const manifest of result.manifests) {
    const env = manifest.spec.template.spec.containers[0]?.env ?? [];
    expect(env.find(({ name }) => name === "SWJ_CHECKOUT_PATHS")?.value).toBe(
      checkoutPaths.join(" ")
    );
  }
  const worktree = result.summary?.checkout.comparison.worktree ?? "";
  expect(result.summary?.checkout.comparison.commit).toBe(head);
  expect(worktree.startsWith(join(work, "tmp"))).toBe(true);
  expect(existsSync(worktree)).toBe(false);
  expect(worktreesOf(repo)).toEqual([repo]);
  expect(readFileSync(join(work, "out", "compare-install.log"), "utf8")).toContain("bun install");
});

test("a rewrite, while the Jobs run, of a module compare-controls.ts imports in the checkout does not reach the comparison", () => {
  const repo = moduleScratch("whole-run-rewrite");
  const [mergeBase, head] = driverRepository(repo);
  const module = join(repo, measuredModule);
  const result = wholeRun(repo, moduleScratch("whole-run-rewrite-work"), head, mergeBase, {
    onCreate: `printf '%s\\n' 'export const measured = "rewritten";' > '${module}'`,
  });
  expect(readFileSync(module, "utf8")).toContain("rewritten");
  expect(result.code).toBe(0);
  expect(result.summary?.comparisons.map(({ output }) => output)).toEqual([
    `${controlKey}: same\n`,
    `${controlKey}: same\n`,
  ]);
});

test("a comparison whose worktree of the commit changed after the start could not run, and does not run", () => {
  const repo = moduleScratch("whole-run-worktree");
  const [mergeBase, head] = driverRepository(repo);
  const result = wholeRun(repo, moduleScratch("whole-run-worktree-work"), head, mergeBase, {
    onCreate: [
      `tree=$(git -C '${repo}' worktree list --porcelain | awk '$1 == "worktree" && $2 != "${repo}" { print $2 }')`,
      `printf '%s\\n' 'export const measured = "rewritten";' > "$tree/${measuredModule}"`,
    ].join("\n"),
  });
  expect(result.code).toBe(2);
  expect(result.summary?.verdict).toBe("could not run");
  expect(result.summary?.comparisons).toHaveLength(2);
  for (const comparison of result.summary?.comparisons ?? []) {
    expect(comparison.exit).toBeNull();
    expect(comparison.output).toBeNull();
    expect(comparison.reason).toContain(` M ${measuredModule}`);
  }
  expect(worktreesOf(repo)).toEqual([repo]);
});

test("the driver could not run where the install in its worktree of the commit fails, prints the install's output, and leaves --out absent and no worktree", () => {
  const repo = moduleScratch("whole-run-install");
  const { "package.json": _package, ...checkout } = driverCheckout(driver);
  const [mergeBase, head] = repository(repo, [{ "README.md": "base\n" }, checkout]) as [
    string,
    string,
  ];
  const work = moduleScratch("whole-run-install-work");
  const result = wholeRun(repo, work, head, mergeBase);
  expect(result.code).toBe(2);
  expect(result.out).toContain(
    `bun install --frozen-lockfile --ignore-scripts failed in the worktree of ${head}`
  );
  expect(result.out).toContain("package.json");
  expect(existsSync(join(work, "out"))).toBe(false);
  expect(result.manifests).toEqual([]);
  expect(worktreesOf(repo)).toEqual([repo]);
  expect(readdirSync(join(work, "tmp"))).toEqual([]);
});

test("a rewrite in place of the driver's file while it runs changes nothing it runs", () => {
  const repo = moduleScratch("whole-run-self");
  const [mergeBase, head] = driverRepository(repo);
  const self = join(repo, "scripts", "e2e", "structural-witness-job.sh");
  // The same bytes but for one line of the same length that bash reaches only once the Jobs ended,
  // written over the file that runs, as an editor's save or a `>` redirect writes it.
  const result = wholeRun(repo, moduleScratch("whole-run-self-work"), head, mergeBase, {
    onCreate: `text=$(< '${self}'); printf '%s\\n' "\${text//======== the verdict/======== REWRITTEN!!}" > '${self}'`,
  });
  expect(readFileSync(self, "utf8")).toContain("======== REWRITTEN!!");
  expect(result.out).toContain("======== the verdict");
  expect(result.out).not.toContain("REWRITTEN");
  expect(result.code).toBe(0);
});

test("each Job's script begins with its libraries' blobs at the commit, whatever the checkout's files hold after the start", () => {
  const repo = moduleScratch("whole-run-libraries");
  const [mergeBase, head] = driverRepository(repo);
  const library = join(repo, libraryPaths[0] as string);
  const written = "# written while the driver installed";
  const result = wholeRun(repo, moduleScratch("whole-run-libraries-work"), head, mergeBase, {
    onInstall: `printf '%s\\n' '${written}' >> '${library}'`,
  });
  expect(readFileSync(library, "utf8")).toContain(written);
  expect(result.code).toBe(0);
  const blobs = libraryPaths.map((path) => readFileSync(join(repoRoot, path), "utf8")).join("");
  expect(result.manifests).toHaveLength(4);
  for (const manifest of result.manifests) {
    const script = manifest.spec.template.spec.containers[0]?.args[1] ?? "";
    expect(script.startsWith(`${blobs.replace(/\n+$/, "")}\n`)).toBe(true);
    expect(script).not.toContain(written);
  }
  for (const path of libraryPaths) {
    const record = result.summary?.scripts.find((script) => script.path === path);
    expect(record?.hash_of_the_file_that_ran).toBe(git(repo, "rev-parse", `${head}:${path}`));
  }
});

test("the driver refuses a TMPDIR inside its checkout, where its worktree and install would be taken into a commit", () => {
  const repo = moduleScratch("driver-tmpdir");
  const [mergeBase, head] = driverRepository(repo);
  const inside = join(repo, "tmp");
  mkdirSync(inside);
  const result = dryRun(repo, scratch("driver-tmpdir"), head, mergeBase, { TMPDIR: inside });
  expect(result.out).toContain(`TMPDIR ${inside} is inside the checkout ${repo}`);
  expect(result.code).toBe(2);
  expect(readdirSync(inside)).toEqual([]);
});

test("a run of every row hands each Job no --grep, records compare-rows.ts's provenance and runs, and passes where no row passes at the merge base alone", () => {
  const repo = moduleScratch("whole-run-all-rows");
  const [mergeBase, head] = driverRepository(repo);
  const result = wholeRun(repo, moduleScratch("whole-run-all-rows-work"), head, mergeBase, {
    args: ["--rows", "all"],
  });
  expect(result.out).toContain("rows:          every row of both witness files (--rows all)");
  expect(result.out).toContain("  regressions: 0");
  expect(result.code).toBe(0);
  expect(result.manifests).toHaveLength(4);
  for (const manifest of result.manifests) {
    const env = manifest.spec.template.spec.containers[0]?.env ?? [];
    expect(env.find(({ name }) => name === "SWJ_GREP")?.value).toBe("");
  }
  expect(result.summary?.row_selection).toBe("all");
  expect(result.summary?.regressions).toEqual([]);
  const path = "packages/dispatch/e2e/witness/compare-rows.ts";
  const committed = git(repo, "rev-parse", `${head}:${path}`);
  expect(result.out).toContain(
    `row verdicts:  ${path} (blob ${committed}, the file that runs hashes to ${committed})`
  );
  expect(result.summary?.scripts.find((script) => script.path === path)).toEqual(
    expect.objectContaining({ blob: committed, hash_of_the_file_that_ran: committed })
  );
  expect(result.summary?.compare_rows).toEqual([
    { processes: 1, pairs: 0, exit: null },
    { processes: 2, pairs: 0, exit: null },
  ]);
});

test("a run of every row refuses a commit with no compare-rows.ts, or one where it does not load", () => {
  const path = "packages/dispatch/e2e/witness/compare-rows.ts";
  const without = Object.fromEntries(
    Object.entries(driverCheckout(driver)).filter(([file]) => file !== path)
  );
  const missing = moduleScratch("driver-rows-missing");
  const unloadable = moduleScratch("driver-rows-unloadable");
  for (const [repo, checkout, refusal] of [
    [
      missing,
      without,
      (head: string) =>
        `${path} is not committed at ${head}, so no commit holds the judgement of the rows the merge base records only`,
    ],
    [
      unloadable,
      { ...without, [path]: 'import "./no-such-module";\n' },
      (head: string) => `bun ${path} does not load in the worktree of ${head} (exit 1)`,
    ],
  ] as const) {
    const [mergeBase, head] = repository(repo, [{ "README.md": "base\n" }, checkout]) as [
      string,
      string,
    ];
    const result = runDriver(
      repo,
      scratch(`${repo.split("/").at(-1)}-work`),
      head,
      mergeBase,
      ["--dry-run", "--rows", "all"],
      { kubectl: 'echo "job.batch/structural-witness created (server dry run)"', gcloud: "exit 0" }
    );
    expect(result.out).toContain(refusal(head));
    expect(result.code).toBe(2);
  }
});

test("a run of every row is no check run, and reads as c-ordinary's, though a row of the check's fails on both sides", () => {
  const repo = moduleScratch("whole-run-all-rows-check");
  const [mergeBase, head] = driverRepository(repo);
  const failing = rows(100, 1)[0] as string;
  const result = wholeRun(repo, moduleScratch("whole-run-all-rows-check-work"), head, mergeBase, {
    args: ["--rows", "all"],
    failing,
  });
  const reason = "not c-structural's run: --rows all judges each row against the merge base";
  expect(result.summary?.check_run).toBe(false);
  expect(result.summary?.not_a_check_run_because).toEqual([reason]);
  expect(result.summary?.row_selection).toBe("all");
  expect(result.summary?.regressions).toEqual([]);
  expect(result.out).toContain(`pass (${reason}; regressions: 0)`);
  expect(result.out).not.toContain("(a check run)");
  expect(result.code).toBe(0);
});

test("the driver refuses a run of every row on one side, which has no merge base's rows to judge against", () => {
  const repo = moduleScratch("driver-all-rows-side");
  const [mergeBase, head] = driverRepository(repo);
  const result = runDriver(
    repo,
    scratch("driver-all-rows-side"),
    head,
    mergeBase,
    ["--rows", "all", "--sides", "head", "--dry-run"],
    { kubectl: "exit 0", gcloud: "exit 0" }
  );
  expect(result.out).toContain("--rows all judges each row of the head against the merge base's");
  expect(result.code).toBe(2);
});

test("a run of every row with a cache reads pinned objects alone, though it is no check run", () => {
  const repo = moduleScratch("driver-all-rows-cache");
  const [mergeBase, head] = driverRepository(repo);
  const result = runDriver(
    repo,
    scratch("driver-all-rows-cache"),
    head,
    mergeBase,
    ["--rows", "all", "--cache", "gs://cache/prefix", "--dry-run"],
    { kubectl: 'echo "job.batch/structural-witness created (server dry run)"', gcloud: "exit 0" }
  );
  expect(result.out).toContain(
    "cache reads:   checkout objects once their content is checked, and pinned objects alone, since the run has both sides and no --grep"
  );
  expect(result.out).toContain(
    "check run:     false (not c-structural's run: --rows all judges each row against the merge base)"
  );
  expect(result.code).toBe(0);
});

const productionPath = join(repoRoot, "scripts", "e2e", "structural-witness-production.sh");

/** A stand-in driver: it runs STANDIN_ON_RUN in bash, then exits STANDIN_EXIT and writes nothing,
 *  or, where that is 0, writes the summary.json of a passed check run of --commit, naming its own
 *  blob there. */
const standInDriver = [
  "#!/usr/bin/env bash",
  "set -eu",
  'commit="" out=""',
  'while [ $# -gt 0 ]; do case "$1" in --commit) commit=$2; shift 2 ;; --out) out=$2; shift 2 ;; *) shift 2 ;; esac; done',
  `bash -c "\${STANDIN_ON_RUN:-}"`,
  `[ "\${STANDIN_EXIT:-0}" = 0 ] || exit "$STANDIN_EXIT"`,
  'blob=$(git -C "$(dirname "$0")" rev-parse "HEAD:scripts/e2e/structural-witness-job.sh")',
  'mkdir -p "$out"',
  `jq -n --arg c "$commit" --arg b "$blob" '{check_run: true, verdict: "pass", commit: $c, driver: {commit: $c, blob: $b, hash_of_the_file_that_ran: $b}}' > "$out/summary.json"`,
  "",
].join("\n");

/** The commits of a repository whose main holds a pull request's merge base, its merge, and the
 *  later commit production serves. */
interface Serving {
  repo: string;
  mergeBase: string;
  merge: string;
  serving: string;
}

/** A `Serving` repository at `repo`, each commit with this production script and the stand-in
 *  driver. */
function servingRepository(repo: string): Serving {
  const [mergeBase, merge, serving] = repository(repo, [
    {
      "scripts/e2e/structural-witness-production.sh": readFileSync(productionPath, "utf8"),
      "scripts/e2e/structural-witness-job.sh": standInDriver,
    },
    { "change.txt": "the pull request's change\n" },
    { "later.txt": "a later merge\n" },
  ]) as [string, string, string];
  return { repo, mergeBase, merge, serving };
}

/** The production check from `fixture`'s checkout of its serving commit, with --base `mergeBase`,
 *  against a health route that names that commit and a driver that runs `onRun` in bash and exits
 *  `driverExit`. */
function production(fixture: Serving, work: string, mergeBase: string, driverExit = 0, onRun = "") {
  mkdirSync(join(work, "tmp"));
  const stub = stubs(work, {
    git: gitTo(fixture.repo),
    curl: [
      'while [ $# -gt 0 ]; do if [ "$1" = -o ]; then printf \'{"ok": true, "commit": "%s"}\' "$STANDIN_SERVING" > "$2"; fi; shift; done',
      "printf 200",
    ].join("\n"),
  });
  const result = Bun.spawnSync(
    [
      "bash",
      join(fixture.repo, "scripts", "e2e", "structural-witness-production.sh"),
      ...["--health-url", "https://dispatch.internal.example/healthz", "--merge", fixture.merge],
      ...["--base", mergeBase, "--out", join(work, "out")],
    ],
    {
      env: {
        PATH: `${stub}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: join(work, "tmp"),
        STANDIN_SERVING: fixture.serving,
        STANDIN_EXIT: String(driverExit),
        STANDIN_ON_RUN: onRun,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  const record: { verdict: string; reasons: string[]; ancestry: Record<string, boolean | null> } =
    JSON.parse(readFileSync(join(work, "out", "production.json"), "utf8"));
  return {
    code: result.exitCode,
    out: result.stdout.toString() + result.stderr.toString(),
    record,
  };
}

test("c-production refuses a merge base that is not an ancestor of the merge commit, or that holds it", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const later = production(fixture, scratch("production-base-later"), fixture.serving);
  expect(later.code).toBe(2);
  expect(later.record.reasons).toContain(
    `--base ${fixture.serving} is not an ancestor of --merge ${fixture.merge}: name the merge base of the pull request`
  );
  const merged = production(fixture, scratch("production-base-merge"), fixture.merge);
  expect(merged.code).toBe(2);
  expect(merged.record.reasons).toContain(
    `--base ${fixture.merge} holds --merge ${fixture.merge}, so the negative control would run the change against itself: name the merge base of the pull request`
  );
  const before = production(fixture, scratch("production-base-before"), fixture.mergeBase);
  expect(before.record.ancestry).toMatchObject({
    base_is_ancestor_of_merge: true,
    merge_is_ancestor_of_base: false,
  });
  expect(before.record.verdict).toBe("pass");
  expect(before.code).toBe(0);
});

test("c-production could not run where the driver wrote no summary.json, whatever the driver exited", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const result = production(fixture, scratch("production-no-summary"), fixture.mergeBase, 1);
  expect(result.record.reasons).toContain("the driver exited 1 and wrote no summary.json");
  expect(result.record.verdict).toBe("could not run");
  expect(result.code).toBe(2);
});

test("c-production refuses --rows, whose run of every row judges rows against the merge base, not their expectations", () => {
  const result = Bun.spawnSync(
    [
      "bash",
      productionPath,
      ...["--health-url", "https://dispatch.internal.example/healthz", "--merge", "a".repeat(40)],
      ...["--base", "b".repeat(40), "--out", join(scratch("production-rows"), "out")],
      ...["--rows", "all"],
    ],
    { stdout: "pipe", stderr: "pipe", timeout: runMs }
  );
  expect(result.stderr.toString()).toContain(
    "--rows all judges every row against the merge base, for c-ordinary"
  );
  expect(result.exitCode).toBe(2);
});

test("a rewrite in place of the production script while its driver runs changes nothing it runs after the driver", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const self = join(fixture.repo, "scripts", "e2e", "structural-witness-production.sh");
  // The script's last `exit "$driver_exit"`, which runs once the driver ended, written over with
  // another exit of the same length, as an editor's save or a `>` redirect writes it.
  const last = 'exit "$driver_exit"';
  const result = production(
    fixture,
    scratch("production-self"),
    fixture.mergeBase,
    0,
    `text=$(< '${self}'); printf '%s%s%s\\n' "\${text%'${last}'*}" 'exit 7 # rewritten!' "\${text##*'${last}'}" > '${self}'`
  );
  expect(readFileSync(self, "utf8")).toContain("exit 7 # rewritten!");
  expect(result.record.verdict).toBe("pass");
  expect(result.code).toBe(0);
});

test("c-production refuses a TMPDIR inside its checkout, where its checkout of the serving commit and the driver's worktree would be taken into a commit", () => {
  const fixture = servingRepository(scratch("production-repository"));
  const work = scratch("production-tmpdir");
  const inside = join(fixture.repo, "tmp");
  mkdirSync(inside);
  const result = Bun.spawnSync(
    [
      "bash",
      join(fixture.repo, "scripts", "e2e", "structural-witness-production.sh"),
      ...["--health-url", "https://dispatch.internal.example/healthz", "--merge", fixture.merge],
      ...["--base", fixture.mergeBase, "--out", join(work, "out")],
    ],
    {
      env: {
        PATH: `${stubs(work, { curl: "exit 7" })}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: inside,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  expect(result.stderr.toString()).toContain(
    `TMPDIR ${inside} is inside the checkout ${fixture.repo}`
  );
  expect(result.exitCode).toBe(2);
  expect(readdirSync(inside)).toEqual([]);
});
