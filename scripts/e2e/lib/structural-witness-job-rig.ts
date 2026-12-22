import { createHash, createHmac } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";

// The rig of the tests of scripts/e2e/structural-witness-job.sh: structural-witness-job.test.ts,
// its steps, its row coverage and comparisons; structural-witness-results.test.ts, its false-pass
// guards and each Job's sealed results; and structural-witness-whole-run.test.ts, the driver and
// c-production run whole. Each runs a part of the driver's own text: a step of the in-Job script
// after the text it begins with (`run`), the driver's verdict over Jobs' sealed results
// (`judging`), or the driver whole from a repository of its own (`runDriver`).
// STRUCTURAL_WITNESS_JOB_SCRIPT names another copy of the driver to run, such as one with a fix
// taken out, to show a row failing without it.

// bun, bunx and python3: the prelude's dispatch_driver_isolate_work links each from PATH, and
// refuses where one is missing. git and setsid: the rows that run the driver and the production
// check whole, from a repository of their own.
export const programs = [
  "bash",
  "tar",
  "gzip",
  "sleep",
  "timeout",
  "jq",
  "awk",
  "bun",
  "bunx",
  "python3",
  "git",
  "setsid",
];
export const repoRoot = join(import.meta.dir, "..", "..", "..");
const driverPath =
  process.env["STRUCTURAL_WITNESS_JOB_SCRIPT"] ||
  join(repoRoot, "scripts", "e2e", "structural-witness-job.sh");
export const driver = readFileSync(driverPath, "utf8");

/** `text` cut from its first `from` to its first `to` after that, which must both be there. */
function between(text: string, from: string, to: string): string {
  const start = text.indexOf(from);
  if (start === -1) throw new Error(`${driverPath} holds no ${JSON.stringify(from)}`);
  const end = text.indexOf(to, start + from.length);
  if (end === -1)
    throw new Error(`${driverPath} holds no ${JSON.stringify(to)} after ${JSON.stringify(from)}`);
  return text.slice(start + from.length, end);
}

/** The libraries each Job's script begins with, in the order the driver's job_libraries gives. */
export const libraryPaths = between(driver, "\njob_libraries=(", ")\n")
  .split(/\s+/)
  .filter(Boolean);

/** The paths of the checkouts whose files must be the commit's, as the driver's checkout_paths
 *  lists them: the driver checks its own checkout's and gives the list to each Job. */
export const checkoutPaths = between(driver, "\ncheckout_paths=(", ")\n")
  .split(/\s+/)
  .filter(Boolean);

/** Each Job's script as the driver writes it: the libraries its job_libraries names, in its order,
 *  then the heredoc IN_JOB_SCRIPT, with the Job's /work moved to `$SWJ_TEST_W`. */
export const jobScript = (() => {
  const inJob = between(driver, "<< 'IN_JOB_SCRIPT' || true\n", "\nIN_JOB_SCRIPT\n");
  if (!inJob.includes("\nW=/work\n"))
    throw new Error(`${driverPath}'s in-Job script sets no W=/work`);
  const libraries = libraryPaths.map((path) => readFileSync(join(repoRoot, path), "utf8"));
  return [...libraries, inJob.replace("\nW=/work\n", "\nW=$SWJ_TEST_W\n")].join("\n");
})();

/**
 * What each Job's script runs before its first step: `jobScript` up to its cache code, which
 * defines every step function, outside the group its body is, so that a step can run after it.
 * The results upload is a no-op.
 */
const prelude = [
  between(jobScript, "", '[ -z "$SWJ_CACHE_BUCKET" ] || mkdir -p "$CACHE"').replace(
    "\n{\nset -uo pipefail\n",
    "\nset -uo pipefail\n"
  ),
  "structural_witness_upload() { :; }\n",
].join("\n");

/** The driver's own line that `pattern` matches. */
export function driverLine(pattern: RegExp): string {
  const line = driver.split("\n").find((each) => pattern.test(each));
  if (line === undefined) throw new Error(`${driverPath} holds no line that matches ${pattern}`);
  return line.trim();
}

/** The driver's own line for a step, without its `|| exit 2`. */
export const stepLine = (pattern: RegExp) => driverLine(pattern).replace(/ \|\| exit 2$/, "");

/** How long one run may take: a build whose bound is gone ends here, not at its stand-in's sleep. */
export const runMs = 60_000;

interface Run {
  out: string;
  log: (step: string) => string;
  seconds: number;
}

/** The key the driver gives the Job that `run` runs as, head-1-1, for its seal. */
export const sealKey = "5e".repeat(32);

/** The environment the driver gives the Job of head-1-1, over `work`, with `stub` first on PATH. */
const jobEnv = (work: string, stub: string) => ({
  PATH: `${stub}:${process.env.PATH ?? ""}`,
  SWJ_TEST_W: work,
  SWJ_REPOSITORY_URL: "https://github.com/o/r.git",
  SWJ_COMMIT: "c".repeat(40),
  SWJ_BASE: "b".repeat(40),
  SWJ_SIDE: "head",
  SWJ_PROCESSES: "1",
  SWJ_SHARD: "1",
  SWJ_SHARDS: "1",
  SWJ_GREP: "",
  SWJ_BUCKET: "bucket",
  SWJ_OBJECT: "prefix/run/head-1-1/results.tgz",
  SWJ_DEADLINE: "10800",
  SWJ_SEAL_KEY: sealKey,
  SWJ_CHECKOUT_PATHS: checkoutPaths.join(" "),
});

/** `argv` as the Job of head-1-1 over `work`, with `stub` first on PATH and `env` over its
 *  environment. */
function runAsJob(
  work: string,
  stub: string,
  argv: string[],
  env: Readonly<Record<string, string>>
): Run {
  const started = performance.now();
  const result = Bun.spawnSync(argv, {
    env: { ...jobEnv(work, stub), ...env },
    stdout: "pipe",
    stderr: "pipe",
    timeout: runMs,
  });
  return {
    out: result.stdout.toString() + result.stderr.toString(),
    log: (step) => {
      const file = join(work, "out", `${step}.log`);
      return existsSync(file) ? readFileSync(file, "utf8") : "";
    },
    seconds: (performance.now() - started) / 1000,
  };
}

/** `body` after the prelude in a Job's shell over `work`, with `stub` first on PATH, and `env`
 *  over the environment the driver gives the Job of head-1-1. */
export function run(
  work: string,
  stub: string,
  body: string,
  env: Readonly<Record<string, string>> = {}
): Run {
  return runAsJob(work, stub, ["bash", "-c", `${prelude}\n${body}`], env);
}

/** `jobScript` whole, as the Job runs it: written to `work`/job.sh and run from that file, as the
 *  Job of head-1-1 with `stub` first on PATH. */
export function runJobScript(work: string, stub: string): Run {
  writeFileSync(join(work, "job.sh"), jobScript);
  return runAsJob(work, stub, ["bash", join(work, "job.sh")], {});
}

/** A directory of stand-ins, each `name` a shell script of `text`. */
export function stubs(work: string, scripts: Record<string, string>): string {
  const dir = join(work, "stub");
  mkdirSync(dir, { recursive: true });
  for (const [name, text] of Object.entries(scripts)) {
    writeFileSync(join(dir, name), `#!/usr/bin/env bash\n${text}\n`);
    chmodSync(join(dir, name), 0o755);
  }
  return dir;
}

/** The driver from its download of the Jobs' results to its exit: every function and step that
 *  reads each Job's sealed upload and judges the run, without the brace that closes the group the
 *  driver past its header is. */
const verdictTail = (() => {
  const start = driver.indexOf("# The results, each Job's own sealed upload.");
  if (start === -1) throw new Error(`${driverPath} holds no section of the results' download`);
  return driver.slice(start, /\n\}\n*$/.exec(driver)?.index ?? driver.length);
})();
const filesOf = `structural_witness_files_of() {${between(driver, "\nstructural_witness_files_of() {", "\n}\n")}\n}\n`;
/** The driver's account of the run its inputs make: whether it is a check run and why not, and
 *  whether its Jobs read unpinned cache objects. */
const runKind = `check_run=true\n${between(driver, "\ncheck_run=true\n", '\n\necho "== structural-witness-job"\n')}`;

type Side = "head" | "base";
export const commit = "c".repeat(40);
export const base = "b".repeat(40);
export const blob = "f".repeat(40);
const scriptSha = "5".repeat(64);
export const jobFiles = {
  config: "packages/dispatch/e2e/playwright.config.ts",
  server: "packages/dispatch/e2e/run-server.sh",
  one: "packages/dispatch/e2e/concurrent-witness.e2e.ts",
  two: "packages/dispatch/e2e/concurrent-witness.multiprocess.e2e.ts",
  builder: "packages/envoy/scripts/build-dispatch-build.sh",
};

/** A loss, a duplicate and an extra a witness record's judgement names (`Loss`, `Duplicate` and
 *  `Extra` in packages/dispatch/e2e/witness/judge.ts). */
export interface Loss {
  surface: string;
  kind: "word" | "mark" | "box";
  what: string;
  process?: string;
  detail: string;
}
export interface Duplicate {
  surface: string;
  kind: "word" | "fragment";
  text: string;
  of: string;
  within: string;
}
export interface Extra {
  surface: string;
  kind: "deleted word" | "other";
  text: string;
  within: string;
}

/** A stub row's witness record: its judgement's lists, the words of its case's fixture, and the
 *  text of its final stored state, a paragraph for each string, and of process a's live Markdown,
 *  each where it gives one. */
export interface StubRecord {
  lost?: readonly Loss[];
  duplicated?: readonly Duplicate[];
  extra?: readonly Extra[];
  words?: readonly string[];
  stored?: readonly string[];
  live?: string;
}

/** One Job of a run whose every step passed, or where `late` whose rows reached their time budget
 *  and left no report: `listed` its listing of the file, `given` its listing of its shard, `ran` the
 *  rows its report holds, each passed but those of `skipped`, which skipped, and of `failed`, which
 *  failed; each row of `ran` that `records` names wrote its witness record in its output directory,
 *  which its result attaches, as that record gives it, or with no judgement where null; `files`, by
 *  name, are written over what such a Job writes. */
export interface Shard {
  side: Side;
  processes: 1 | 2;
  shard: number;
  shards: number;
  listed: readonly string[];
  given: readonly string[];
  ran: readonly string[];
  late?: boolean;
  skipped?: readonly string[];
  failed?: readonly string[];
  records?: Readonly<Record<string, StubRecord | null>>;
  files?: Readonly<Record<string, string>>;
}

/** What the stand-in compare-controls.ts prints, and its exit status. */
export interface Answer {
  stdout: string;
  stderr: string;
  code: number;
}
export const controlKey = "K-api-move-paragraph alone 1 process(es) @default";
export const sameControl: Answer = { stdout: `${controlKey}: same`, stderr: "", code: 0 };

interface Verdict {
  code: number | null;
  out: string;
  summary: {
    verdict: string;
    exit: number;
    rows: { side: Side; processes: number; exhaustive: boolean; reason?: string }[];
    comparisons: { processes: number; exit: number | null; reason?: string }[];
    jobs: { part: string; verdict: string; reasons: string[]; results_generation: string | null }[];
    regressions?:
      | {
          processes: number;
          title: string;
          head: string;
          class?: string;
          lost?: { surface: string; kind: string; what: string }[];
          duplicated?: { surface: string; kind: string; text: string }[];
          extra?: { surface: string; kind: string; text: string }[];
          order?: { surface: string; head: string[]; base: string[] }[];
          judgement?: null;
        }[]
      | null;
    unmatched?: { processes: number; title: string; base: string }[] | null;
    unjudged?: { processes: number; title: string; base?: string; head?: string }[] | null;
  };
}

const partOf = (shard: Shard) => `${shard.side}-${shard.processes}-${shard.shard}`;

export type Status = "expected" | "skipped" | "unexpected";

/** A Playwright JSON report, or a `--list` listing, of `titles` in one anonymous describe, each test
 *  of `status`, or of the status `status` gives its title, and with a result that attaches the path
 *  `attached` gives its title as its witness record, where it gives one. */
export function report(
  titles: readonly string[],
  status: Status | ((title: string) => Status),
  attached: (title: string) => string | undefined = () => undefined
) {
  const statuses = titles.map((title) => (typeof status === "string" ? status : status(title)));
  const count = (each: Status) => statuses.filter((one) => one === each).length;
  return {
    suites: [
      {
        title: "concurrent-witness.e2e.ts",
        specs: [],
        suites: [
          {
            title: "",
            specs: titles.map((title, i) => {
              const path = attached(title);
              const attachment = { name: "witness record", contentType: "application/json", path };
              return {
                title,
                tests: [
                  {
                    expectedStatus: "passed",
                    status: statuses[i],
                    ...(path === undefined ? {} : { results: [{ attachments: [attachment] }] }),
                  },
                ],
              };
            }),
          },
        ],
      },
    ],
    errors: [],
    stats: {
      expected: count("expected"),
      skipped: count("skipped"),
      unexpected: count("unexpected"),
      flaky: 0,
    },
  };
}

export const controlRows = ["witness control:observer", "witness control:store-gate"];

/** The results of one Job in `dir`, as its checkpoint packs them. */
export function writeJob(dir: string, shard: Shard): void {
  mkdirSync(join(dir, "results", "collect"), { recursive: true });
  const write = (file: string, text: string) => writeFileSync(join(dir, file), text);
  const json = (file: string, value: unknown) => write(file, JSON.stringify(value));
  const steps = [
    "postgres",
    "checkout",
    "install",
    ...(shard.side === "base" ? ["base-objects", "base-build"] : ["head-build"]),
    "checkout-unchanged",
    "script-hashes",
    "rows",
    "shard-rows",
    "controls",
    "controls-records",
  ];
  const statuses = [
    ...steps.map((step) => `${step}=0`),
    ...(shard.late ? ["collect=timeout"] : ["collect=0", "collect-records=0"]),
  ];
  write("statuses", statuses.map((status) => `${status}\n`).join(""));
  write("job-script.sha256", `${scriptSha}\n`);
  write("cloned-commit", `${commit}\n`);
  if (shard.side === "base") {
    write("base-cloned-commit", `${base}\n`);
    write("base-build-commit", `${base}\n`);
  }
  const files = [
    jobFiles.config,
    jobFiles.server,
    shard.processes === 1 ? jobFiles.one : jobFiles.two,
  ];
  if (shard.side === "base") files.push(jobFiles.builder);
  write("script-hashes", files.map((file) => `${file} ${blob} ${blob}\n`).join(""));
  json("rows.json", report(shard.listed, "skipped"));
  json("shard-rows.json", report(shard.given, "skipped"));
  json("controls-report.json", report(controlRows, "expected"));
  if (!shard.late) {
    const skipped = shard.skipped ?? [];
    const failed = shard.failed ?? [];
    const records = shard.records ?? {};
    // The row's output directory under packages/dispatch, where the Job's harness writes its record
    // and under which the Job's results keep it.
    const outputOf = (title: string) =>
      `e2e/test-results/witness-${shard.side}/${shard.processes === 1 ? "one" : "two"}/row-${shard.ran.indexOf(title)}-chromium`;
    for (const [title, record] of Object.entries(records)) {
      const output = join("results", "collect", outputOf(title));
      mkdirSync(join(dir, output), { recursive: true });
      if (record === null) {
        json(join(output, "witness-record.json"), { judgement: null });
        continue;
      }
      const lost = record.lost ?? [];
      const content = (record.stored ?? []).map((text) => ({
        type: "paragraph",
        content: [{ type: "text", text }],
      }));
      json(join(output, "witness-record.json"), {
        fixture: { words: record.words ?? [] },
        judgement: {
          verdict: lost.length > 0 ? "loss" : "no loss",
          lost,
          duplicated: record.duplicated ?? [],
          extra: record.extra ?? [],
        },
        ...(record.stored === undefined
          ? {}
          : { stored: { final: { tree: { type: "doc", content } } } }),
        ...(record.live === undefined
          ? {}
          : { markdown: { a: { live: { status: 200, markdown: record.live } } } }),
      });
    }
    json(
      "collect-report.json",
      report(
        shard.ran,
        (title) =>
          skipped.includes(title) ? "skipped" : failed.includes(title) ? "unexpected" : "expected",
        (title) =>
          Object.hasOwn(records, title)
            ? `/work/src/packages/dispatch/${outputOf(title)}/attachments/witness-record-${createHash("sha1").update(title).digest("hex")}.json`
            : undefined
      )
    );
    write(join("results", "collect", "witness-row.json"), "{}");
  }
  for (const [name, text] of Object.entries(shard.files ?? {})) write(name, text);
}

/** The key the driver gives the Job of `part`, a different one for each part. */
export const keyOf = (part: string) =>
  createHash("sha256").update(`the key of ${part}`).digest("hex");

/** The objects each Job of a run writes, under <bucket>/bucket/prefix/run/<part>/: each generation
 *  of results.tgz as results.tgz#<generation>, the live one also as results.tgz, and results.sig. */
export interface Bucket {
  /** The directory of `part`'s objects. */
  at(part: string): string;
  /** A directory of `shard`'s results, as `writeJob` writes them. */
  stage(shard: Shard): string;
  /** `dir` packed as a Job's checkpoint packs it and written as generation `generation` of
   *  `part`'s results object, which it makes the live one; sealed under `key` where one is given,
   *  as a Job seals its last upload. */
  put(part: string, dir: string, generation: string, key?: string): void;
}

function bucketIn(work: string): Bucket {
  let staged = 0;
  const bucket: Bucket = {
    at: (part) => join(work, "bucket", "bucket", "prefix", "run", part),
    stage: (shard) => {
      staged += 1;
      const dir = join(work, "staged", String(staged));
      writeJob(dir, shard);
      return dir;
    },
    put: (part, dir, generation, key) => {
      const at = bucket.at(part);
      mkdirSync(at, { recursive: true });
      const object = join(at, `results.tgz#${generation}`);
      const packed = Bun.spawnSync(["tar", "-C", dir, "-czf", object, "."]);
      if (packed.exitCode !== 0) throw new Error(`tar -C ${dir} failed: ${packed.stderr}`);
      copyFileSync(object, join(at, "results.tgz"));
      if (key === undefined) return;
      const sha = createHash("sha256").update(readFileSync(object)).digest("hex");
      const mac = createHmac("sha256", key).update(`${part} ${generation} ${sha}`).digest("hex");
      writeFileSync(join(at, "results.sig"), `${generation} ${sha} ${mac}\n`);
    },
  };
  return bucket;
}

/** The generation of the first Job's sealed upload; each later Job's is one more. */
export const firstGeneration = 1_734_000_000_000_000;

/** A shell single-quoted word of `text`. */
export const quoted = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;

/** The driver's judging of a run of `shards`, each of which sealed its results, with `grep` where
 *  the run had --grep, `rows` "all" where it had --rows all, `answer` as what compare-controls.ts
 *  prints for each process count, `ended` as how the Job of a part ended where it did not end
 *  Failed:BackoffLimitExceeded, and `after` run on the bucket once every Job wrote its objects, as
 *  another Job could; the stand-in compare-controls.ts goes in a directory `moduleScratch` makes,
 *  from which bun loads it. */
export const judging =
  (moduleScratch: TemporaryDirectoryMaker) =>
  (
    work: string,
    shards: readonly Shard[],
    options: {
      grep?: string;
      answer?: Answer;
      ended?: Readonly<Record<string, string>>;
      rows?: "all";
      after?: (bucket: Bucket) => void;
    }
  ): Verdict => {
    const out = join(work, "out");
    const bucket = bucketIn(work);
    for (const [i, shard] of shards.entries()) {
      const part = partOf(shard);
      bucket.put(part, bucket.stage(shard), String(firstGeneration + i), keyOf(part));
    }
    options.after?.(bucket);
    // gcloud storage cp gs://<object>[#<generation>] <file>, from the bucket's directory.
    const stub = stubs(work, {
      gcloud: `[ "$1 $2" = "storage cp" ] || exit 64\nexec cp -- "$SWJ_TEST_BUCKET/\${3#gs://}" "$4"`,
    });
    const answer = options.answer ?? sameControl;
    const checkout = moduleScratch("checkout");
    const compare = join(checkout, "compare-controls.ts");
    writeFileSync(
      compare,
      [
        ...(answer.stdout === "" ? [] : [`console.log(${JSON.stringify(answer.stdout)});`]),
        ...(answer.stderr === "" ? [] : [`console.error(${JSON.stringify(answer.stderr)});`]),
        `process.exit(${answer.code});`,
      ].join("\n")
    );
    const sides = [...new Set(shards.map((shard) => shard.side))];
    const parts = shards.map(partOf);
    const assoc = (value: (shard: Shard) => string | number) =>
      `(${shards.map((shard) => `[${partOf(shard)}]=${quoted(String(value(shard)))}`).join(" ")})`;
    const grep = options.grep;
    const prelude = [
      "set -euo pipefail",
      `out=${quoted(out)}`,
      `mkdir -p ${quoted(join(out, "jobs"))} ${quoted(join(out, "compare"))}`,
      `commit=${commit}`,
      `base=${base}`,
      "bucket=bucket results_prefix=prefix run_id=run queue_wait=10800",
      `grep_rows=${quoted(grep ?? "")}`,
      `grep_given=${grep === undefined ? 0 : 1}`,
      `run_head=${sides.includes("head") ? 1 : 0}`,
      `run_base=${sides.includes("base") ? 1 : 0}`,
      `sides=${sides.join(",")}`,
      `compare_tree=${quoted(checkout)} compare_tree_at=2026-12-20T00:00:00Z`,
      `work=${quoted(join(work, "driver"))}`,
      `mkdir -p "$work"`,
      `compare_script=${quoted(compare)}`,
      `job_script_sha256=${scriptSha}`,
      "cache='' cache_pins_json='{}'",
      `repository=o/r driver_path=scripts/e2e/structural-witness-job.sh driver_commit=${commit}`,
      `driver_blob=${blob} driver_hash=${blob} compare_blob=${blob} compare_hash=${blob}`,
      `job_libraries_json='[]' job_files_json='[]' base_from=--base image=example/image@sha256:${"0".repeat(64)}`,
      `checkout_paths_json='["packages/dispatch"]'`,
      `shards_one=${shards.find((shard) => shard.processes === 1)?.shards ?? 1}`,
      `shards_two=${shards.find((shard) => shard.processes === 2)?.shards ?? 1}`,
      "check_rows=witness job_grep=witness started_at=2026-12-20T00:00:00Z",
      `job_config=${jobFiles.config} job_server=${jobFiles.server}`,
      `job_spec_one=${jobFiles.one} job_spec_two=${jobFiles.two} job_builder=${jobFiles.builder}`,
      `declare -A file_blob=(${Object.values(jobFiles)
        .map((file) => `[${file}]=${blob}`)
        .join(" ")})`,
      `parts=(${parts.join(" ")})`,
      `declare -A part_shards=${assoc((shard) => shard.shards)}`,
      `declare -A seal_key=${assoc((shard) => keyOf(partOf(shard)))}`,
      `declare -A job_name=${assoc((shard) => `structural-witness-${partOf(shard)}`)}`,
      `declare -A part_outcome=${assoc((shard) => options.ended?.[partOf(shard)] ?? "Failed:BackoffLimitExceeded")}`,
      `row_selection=${options.rows ?? "check"}`,
      runKind,
      filesOf,
      // The check of the worktree before each comparison, which the whole runs of
      // structural-witness-whole-run.test.ts hold, finds nothing here.
      "structural_witness_tree_fault() { :; }",
    ].join("\n");
    const result = Bun.spawnSync(["bash", "-c", `${prelude}\n${verdictTail}`], {
      env: {
        PATH: `${stub}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: work,
        SWJ_TEST_BUCKET: join(work, "bucket"),
      },
      cwd: work,
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    });
    const summary = join(out, "summary.json");
    return {
      code: result.exitCode,
      out: result.stdout.toString() + result.stderr.toString(),
      summary: existsSync(summary) ? JSON.parse(readFileSync(summary, "utf8")) : undefined,
    };
  };

/** `shards`, with `change` made to the one of `part`. */
export const changing = (shards: readonly Shard[], part: string, change: Partial<Shard>): Shard[] =>
  shards.map((shard) => (partOf(shard) === part ? { ...shard, ...change } : shard));

/** The reasons summary.json gives for the Job of `part`. */
export const reasonsOf = (result: Verdict, part: string) =>
  result.summary.jobs.find((job) => job.part === part)?.reasons ?? [];

/** `count` row titles of one witness case each, from `from`. */
export const rows = (from: number, count: number) =>
  Array.from({ length: count }, (_, i) => `witness K-case-${from + i} a-first`);

/** Both sides of a run of one shard for each process count, each of which ran every row. */
export const bothSides = (): Shard[] =>
  (["head", "base"] as const).flatMap((side) =>
    ([1, 2] as const).map((processes) => {
      const listed = rows(processes * 100, 2);
      return { side, processes, shard: 1, shards: 1, listed, given: listed, ran: listed };
    })
  );

const realGit = Bun.which("git") ?? "git";

/** git in `cwd`, which throws where it fails. */
export function git(cwd: string, ...args: string[]): string {
  const result = Bun.spawnSync(
    [
      realGit,
      "-c",
      "user.name=t",
      "-c",
      "user.email=t@example.com",
      "-c",
      "commit.gpgsign=false",
      ...args,
    ],
    { cwd, env: { PATH: process.env.PATH ?? "", HOME: cwd, GIT_CONFIG_NOSYSTEM: "1" } }
  );
  if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")} in ${cwd}: ${result.stderr}`);
  return result.stdout.toString().trim();
}

/** A repository at `dir` whose main holds one commit for each of `commits`, each writing its
 *  files, with a GitHub address as origin, serving any commit to a fetch; the commits, in order. */
export function repository(
  dir: string,
  commits: readonly Readonly<Record<string, string>>[]
): string[] {
  git(dir, "init", "-q", "-b", "main");
  git(dir, "config", "uploadpack.allowAnySHA1InWant", "true");
  git(dir, "config", "uploadpack.allowFilter", "true");
  git(dir, "remote", "add", "origin", "https://github.com/o/r.git");
  return commits.map((files, i) => {
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(dirname(join(dir, path)), { recursive: true });
      writeFileSync(join(dir, path), text);
    }
    git(dir, "add", "-A");
    git(dir, "commit", "-q", "-m", `commit ${i + 1}`);
    return git(dir, "rev-parse", "HEAD");
  });
}

/** A git that sends origin's GitHub address to `repo`, but where `git remote get-url` reads it:
 *  that expands insteadOf, and the scripts hold origin to GitHub by it. */
export const gitTo = (repo: string) =>
  [
    'case " $* " in',
    `  *" remote get-url "*) exec ${realGit} "$@" ;;`,
    "esac",
    `exec ${realGit} -c url.${repo}.insteadOf=https://github.com/o/r.git "$@"`,
  ].join("\n");

/** The driver of `repo` run as an operator runs it, at `head` against `mergeBase`, with `args`
 *  after the inputs every run takes and --out <work>/out, a git that sends origin to `repo` and
 *  the stand-ins `scripts` first on PATH, TMPDIR <work>/tmp, and `env` over that environment. */
export function runDriver(
  repo: string,
  work: string,
  head: string,
  mergeBase: string,
  args: readonly string[],
  scripts: Readonly<Record<string, string>>,
  env: Readonly<Record<string, string>> = {}
): { code: number | null; out: string } {
  const kubeconfig = join(work, "kubeconfig");
  writeFileSync(kubeconfig, "apiVersion: v1\n");
  mkdirSync(join(work, "tmp"));
  const stub = stubs(work, { git: gitTo(repo), ...scripts });
  const result = Bun.spawnSync(
    [
      "bash",
      join(repo, "scripts", "e2e", "structural-witness-job.sh"),
      ...["--commit", head, "--base", mergeBase, "--namespace", "witness"],
      ...["--image", `example.com/image@sha256:${"0".repeat(64)}`, "--kubeconfig", kubeconfig],
      ...["--results", "gs://bucket/prefix", "--node-selector", "pool=test"],
      ...["--out", join(work, "out"), ...args],
    ],
    {
      env: {
        PATH: `${stub}:${dirname(process.execPath)}:${process.env.PATH ?? ""}`,
        HOME: work,
        TMPDIR: join(work, "tmp"),
        ...env,
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: runMs,
    }
  );
  return { code: result.exitCode, out: result.stdout.toString() + result.stderr.toString() };
}
