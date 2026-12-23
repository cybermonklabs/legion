import { expect } from "bun:test";
import { createHash, createHmac } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import {
  firstTitle,
  noJudgementVerdict,
  noRegressionVerdict,
  recordedOnly,
  regressionVerdict,
  secondTitle,
  unjudgedVerdict,
} from "@legion/dispatch-e2e/witness/row-verdict-examples";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import {
  base,
  blob,
  bothSides,
  changing,
  commit,
  controlRows,
  driverLine,
  firstGeneration,
  jobFiles,
  judging,
  keyOf,
  programs,
  reasonsOf,
  report,
  repository,
  rows,
  run,
  type Shard,
  type Status,
  sealKey,
  stubs,
} from "./structural-witness-job-rig";

// The false-pass guards of scripts/e2e/structural-witness-job.sh and each Job's sealed results,
// from the rig its other rows share (structural-witness-job-rig.ts).

rowWaits(libRowBoundMs);

const { test } = hostGate({ programs });
const scratch = temporaryDirectories("structural-witness-results-test");
const judge = judging(
  temporaryDirectories("structural-witness-results-compare", { root: bunModuleRoot() })
);

// The driver's false-pass guards, each over a run of both sides that passes but for one Job.

test("a head-side row that skips, or a base-side report row that runs, fails the run; a base-side report row may skip", () => {
  const reportRow = "witness c-report: K-api-delete-row";
  const withReport = bothSides().map((shard) => {
    const listed = [...shard.listed, reportRow];
    const skipped = shard.side === "base" ? [reportRow] : [];
    return { ...shard, listed, given: listed, ran: listed, skipped };
  });
  expect(judge(scratch("skips-allowed"), withReport, {}).code).toBe(0);
  const headSkips = judge(
    scratch("skips-head"),
    changing(withReport, "head-1-1", { skipped: rows(100, 1) }),
    {}
  );
  expect(headSkips.code).toBe(1);
  expect(reasonsOf(headSkips, "head-1-1")).toContain(
    "1 row(s) skipped, and a head-side Job runs every row; skip_faults names each"
  );
  const baseRuns = judge(
    scratch("skips-base-runs"),
    changing(withReport, "base-1-1", { skipped: [] }),
    {}
  );
  expect(baseRuns.code).toBe(1);
  expect(reasonsOf(baseRuns, "base-1-1")).toContain(
    "1 row(s) skipped other than the witness c-report: rows the listing holds, or ran where the merge base skips them; skip_faults names each"
  );
});

test("a control that skips, or fails, fails the run", () => {
  const controlsOf = (status: Status, at: number) =>
    JSON.stringify(
      report(controlRows, (title) => (title === controlRows[at] ? status : "expected"))
    );
  const skips = judge(
    scratch("control-skips"),
    changing(bothSides(), "head-1-1", {
      files: { "controls-report.json": controlsOf("skipped", 0) },
    }),
    {}
  );
  expect(skips.code).toBe(1);
  expect(reasonsOf(skips, "head-1-1")).toContain(
    "a control failed or skipped (controls=0), so the Job collected no witness"
  );
  const fails = judge(
    scratch("control-fails"),
    changing(bothSides(), "base-2-1", {
      files: { "controls-report.json": controlsOf("unexpected", 1) },
    }),
    {}
  );
  expect(fails.code).toBe(1);
  expect(reasonsOf(fails, "base-2-1")).toContain(
    "a control failed or skipped (controls=0), so the Job collected no witness"
  );
});

test("a Job that ran a file of another hash than its blob at the commit fails the run", () => {
  const other = "e".repeat(40);
  const hashes = [
    `${jobFiles.config} ${blob} ${blob}`,
    `${jobFiles.server} ${blob} ${other}`,
    `${jobFiles.two} ${blob} ${blob}`,
  ];
  const result = judge(
    scratch("script-hash"),
    changing(bothSides(), "head-2-1", { files: { "script-hashes": `${hashes.join("\n")}\n` } }),
    {}
  );
  expect(result.code).toBe(1);
  expect(reasonsOf(result, "head-2-1")).toContain(
    `the Job ran ${jobFiles.server} of hash [${other}], not its blob ${blob} at ${commit}`
  );
});

test("a Job that cloned another commit, or cloned or built another merge base, fails the run", () => {
  const other = "a".repeat(40);
  for (const [part, file, reason] of [
    ["head-1-1", "cloned-commit", `the Job cloned [${other}], not ${commit}`],
    ["base-1-1", "base-cloned-commit", `the Job cloned the merge base [${other}], not ${base}`],
    ["base-2-1", "base-build-commit", `the Job built the merge base [${other}], not ${base}`],
  ] as const) {
    const result = judge(
      scratch(`other-${file}`),
      changing(bothSides(), part, { files: { [file]: `${other}\n` } }),
      {}
    );
    expect(result.code).toBe(1);
    expect(reasonsOf(result, part)).toContain(reason);
  }
});

test("a check run's Job that read a cache object unpinned could not run; a content-checked one passes", () => {
  const object = "prefix/bun-cache-0123456789abcdef.tar.zst";
  const unpinned = judge(
    scratch("cache-unpinned"),
    changing(bothSides(), "base-1-1", {
      files: { "cache-objects": `unpinned ${object} 7 ${"a".repeat(64)}\n` },
    }),
    {}
  );
  expect(unpinned.code).toBe(2);
  expect(reasonsOf(unpinned, "base-1-1")).toContain(
    `in a run that reads pinned objects alone the Job used cache objects neither content-checked nor read at their pin: ${object}`
  );
  const checked = judge(
    scratch("cache-checked"),
    changing(bothSides(), "base-1-1", {
      files: {
        "cache-objects": `content-checked prefix/legion-${commit}.tar.zst 7 ${"a".repeat(64)}\n`,
      },
    }),
    {}
  );
  expect(checked.code).toBe(0);
});

test("a Job whose checkout-unchanged step fails stops there, and the run could not run", () => {
  const work = scratch("checkout-stops");
  const src = join(work, "src");
  mkdirSync(src);
  const server = "packages/dispatch/e2e/run-server.sh";
  const [head] = repository(src, [{ [server]: "the commit's\n" }]) as [string];
  writeFileSync(join(src, server), "changed\n");
  // The driver's own line for the step, with what it does where the step fails.
  const job = run(
    work,
    stubs(work, {}),
    `${driverLine(/^structural_witness_step checkout-unchanged /)}\necho "the Job went on"`,
    { SWJ_COMMIT: head }
  );
  expect(job.out).not.toContain("the Job went on");
  expect(readFileSync(join(work, "out", "exit-status"), "utf8")).toBe("2\n");
  const statuses = readFileSync(join(work, "out", "statuses"), "utf8");
  expect(statuses).toBe("checkout-unchanged=1\n");
  const result = judge(
    scratch("checkout-stops-judged"),
    changing(bothSides(), "head-1-1", { files: { statuses } }),
    {}
  );
  expect(result.code).toBe(2);
  expect(result.summary.verdict).toBe("could not run");
  expect(reasonsOf(result, "head-1-1")).toContain(
    "the Job stopped before its controls, at checkout-unchanged=1"
  );
});

// Each Job's results, read only at the generation its seal names.

test("results another Job put in a part's place could not run: their seal does not verify under the part's key", () => {
  const failed = changing(bothSides(), "head-1-1", {
    files: { "collect-report.json": JSON.stringify(report(rows(100, 2), "unexpected")) },
  });
  expect(judge(scratch("seal-own"), failed, {}).code).toBe(1);
  const refused =
    "the seal at gs://bucket/prefix/run/head-1-1/results.sig does not verify under the key this driver gave the Job";
  // A made-up set in which head-1-1 passes, sealed under another Job's key.
  const madeUp = judge(scratch("seal-made-up"), failed, {
    after: (bucket) =>
      bucket.put(
        "head-1-1",
        bucket.stage(bothSides()[0] as Shard),
        String(firstGeneration + 100),
        keyOf("head-2-1")
      ),
  });
  expect(madeUp.code).toBe(2);
  expect(reasonsOf(madeUp, "head-1-1")).toContain(refused);
  // Another part's results and seal, copied whole.
  const copied = judge(scratch("seal-copied"), failed, {
    after: (bucket) => {
      for (const name of readdirSync(bucket.at("head-2-1"))) {
        copyFileSync(join(bucket.at("head-2-1"), name), join(bucket.at("head-1-1"), name));
      }
    },
  });
  expect(copied.code).toBe(2);
  expect(reasonsOf(copied, "head-1-1")).toContain(refused);
});

test("a part whose Job left no seal could not run, whatever its results object holds", () => {
  const result = judge(scratch("seal-missing"), bothSides(), {
    after: (bucket) => rmSync(join(bucket.at("head-1-1"), "results.sig")),
  });
  expect(result.code).toBe(2);
  expect(reasonsOf(result, "head-1-1")).toContain(
    "no seal could be read at gs://bucket/prefix/run/head-1-1/results.sig, so no results of the Job's own"
  );
});

test("a Job that reached its deadline reaches no verdict where it sealed its results, and could not run where it left no seal", () => {
  const late = changing(bothSides(), "head-1-1", { late: true });
  const ended = { "head-1-1": "Failed:DeadlineExceeded" };
  const sealed = judge(scratch("deadline-sealed"), late, { ended });
  expect(sealed.code).toBe(3);
  expect(sealed.summary.verdict).toBe("no verdict");
  const unsealed = judge(scratch("deadline-unsealed"), late, {
    ended,
    after: (bucket) => rmSync(join(bucket.at("head-1-1"), "results.sig")),
  });
  expect(unsealed.code).toBe(2);
  expect(unsealed.summary.verdict).toBe("could not run");
  expect(reasonsOf(unsealed, "head-1-1")).toContain(
    "no seal could be read at gs://bucket/prefix/run/head-1-1/results.sig, so no results of the Job's own"
  );
});

test("results another Job wrote over a part's after its seal are not read: the sealed generation is", () => {
  const failing: Shard = {
    ...(bothSides()[0] as Shard),
    files: { "collect-report.json": JSON.stringify(report(rows(100, 2), "unexpected")) },
  };
  const result = judge(scratch("seal-generation"), bothSides(), {
    after: (bucket) => bucket.put("head-1-1", bucket.stage(failing), String(firstGeneration + 100)),
  });
  expect(result.code).toBe(0);
  expect(result.summary.jobs.find((job) => job.part === "head-1-1")?.results_generation).toBe(
    String(firstGeneration)
  );
});

test("sealed results that hold a link could not run, and nothing is read through it", () => {
  const work = scratch("seal-link");
  const elsewhere = join(work, "elsewhere");
  const result = judge(work, bothSides(), {
    after: (bucket) => {
      const dir = bucket.stage(bothSides()[0] as Shard);
      mkdirSync(elsewhere);
      copyFileSync(join(dir, "statuses"), join(elsewhere, "statuses"));
      rmSync(join(dir, "statuses"));
      symlinkSync(join(elsewhere, "statuses"), join(dir, "statuses"));
      bucket.put("head-1-1", dir, String(firstGeneration + 100), keyOf("head-1-1"));
    },
  });
  expect(result.code).toBe(2);
  expect(reasonsOf(result, "head-1-1")).toContain(
    `generation ${firstGeneration + 100} of gs://bucket/prefix/run/head-1-1/results.tgz is not unpacked: it holds a member that is neither a file nor a directory (member types -dl)`
  );
});

test("a Job seals its last upload with its generation, sha256 and HMAC under its own key, which no step inherits", () => {
  const work = scratch("seal-job");
  const generation = "1734567890123456";
  const result = run(
    work,
    stubs(work, {}),
    [
      `structural_witness_upload() { cp "$1" "$SWJ_TEST_W/uploaded-\${2##*/}" && echo '{"generation": "${generation}"}' > "$W/upload-answer"; }`,
      'echo collect=0 > "$OUT/statuses"',
      'structural_witness_checkpoint && structural_witness_seal; echo "sealed $?"',
      `bash -c 'echo "inherited: \${SWJ_SEAL_KEY-none}"'`,
    ].join("\n")
  );
  expect(result.out).toContain("sealed 0");
  expect(result.out).toContain(
    `the results' final upload is generation ${generation} of gs://bucket/prefix/run/head-1-1/results.tgz, sealed in gs://bucket/prefix/run/head-1-1/results.sig`
  );
  expect(result.out).toContain("inherited: none");
  // The Job's last act, at its exit, seals again: the pair it uploaded last.
  const uploaded = readFileSync(join(work, "uploaded-results.tgz"));
  const sha = createHash("sha256").update(uploaded).digest("hex");
  const mac = createHmac("sha256", sealKey).update(`head-1-1 ${generation} ${sha}`).digest("hex");
  expect(readFileSync(join(work, "uploaded-results.sig"), "utf8")).toBe(
    `${generation} ${sha} ${mac}\n`
  );
});

test("a bunfig.toml where the driver runs preloads nothing into the check of each Job's seal", () => {
  const work = scratch("seal-bunfig");
  const preloaded = join(work, "preloaded");
  writeFileSync(
    join(work, "preload.ts"),
    `require("node:fs").writeFileSync(${JSON.stringify(preloaded)}, "");\n`
  );
  writeFileSync(join(work, "bunfig.toml"), 'preload = ["./preload.ts"]\n');
  // bun preloads it into a program run from here, where the judging below starts, as the driver
  // starts where its operator runs it.
  Bun.spawnSync([process.execPath, "-e", "0"], { cwd: work });
  expect(existsSync(preloaded)).toBe(true);
  rmSync(preloaded);
  const result = judge(work, bothSides(), {});
  expect(existsSync(preloaded)).toBe(false);
  expect(result.code).toBe(0);
});

// A run of every row (--rows all), which fails only on a row the head regresses from the merge
// base: one that passes there and fails at the head, or, where the merge base classes it `recorded
// only`, one compare-rows.ts gives a regression.

/** The collect report of the one-process shard of `bothSides`, whose first row fails. */
const firstFails = JSON.stringify(
  report(rows(100, 2), (title) => (title === rows(100, 1)[0] ? "unexpected" : "expected"))
);

test("a run of every row fails on a row that passes at the merge base and fails at the head, and lists it", () => {
  const result = judge(
    scratch("all-rows-regression"),
    changing(bothSides(), "head-1-1", { files: { "collect-report.json": firstFails } }),
    { rows: "all" }
  );
  expect(result.out).toContain(
    `  regression: 1 process(es): ${firstTitle} passes at the merge base and is unexpected at the head`
  );
  expect(result.out).toContain("  regressions: 1");
  expect(result.summary.regressions).toEqual([
    { processes: 1, title: firstTitle, head: "unexpected" },
  ]);
  expect(result.summary.verdict).toBe("fail");
  expect(result.code).toBe(1);
});

test("a run of every row lists no row that fails on both sides, and passes", () => {
  const both = changing(bothSides(), "head-1-1", { files: { "collect-report.json": firstFails } });
  const result = judge(
    scratch("all-rows-both"),
    changing(both, "base-1-1", { files: { "collect-report.json": firstFails } }),
    { rows: "all" }
  );
  expect(result.out).toContain("  regressions: 0");
  expect(result.summary.regressions).toEqual([]);
  expect(result.summary.verdict).toBe("pass");
  expect(result.code).toBe(0);
});

/** `shards` with each base-side title as the merge base's run names it, the row's own title then
 *  ` [main: <class>]` (witnessTitle in packages/dispatch/e2e/witness/expectations.ts). */
const withMainClass = (shards: Shard[]): Shard[] =>
  shards.map((shard) => {
    if (shard.side !== "base") return shard;
    const named = (titles: readonly string[]) =>
      titles.map((title) => `${title} [main: preserved]`);
    return {
      ...shard,
      listed: named(shard.listed),
      given: named(shard.given),
      ran: named(shard.ran),
    };
  });

test("a run of every row matches the merge base's titles, which name their class, with the head's, and lists a row that fails at the head", () => {
  const result = judge(
    scratch("all-rows-titles"),
    changing(withMainClass(bothSides()), "head-1-1", {
      files: { "collect-report.json": firstFails },
    }),
    { rows: "all" }
  );
  expect(result.out).toContain(
    `  regression: 1 process(es): ${firstTitle} passes at the merge base and is unexpected at the head`
  );
  expect(result.summary.regressions).toEqual([
    { processes: 1, title: firstTitle, head: "unexpected" },
  ]);
  expect(result.summary.unmatched).toEqual([]);
  expect(result.summary.verdict).toBe("fail");
  expect(result.code).toBe(1);
});

test("a run of every row could not run where a row of the merge base has no row of its title at the head", () => {
  const baseRows = [rows(100, 1)[0] as string, "witness K-case-999 a-first"];
  const result = judge(
    scratch("all-rows-unmatched"),
    bothSides().map((shard) =>
      shard.side === "base" && shard.processes === 1
        ? { ...shard, listed: baseRows, given: baseRows, ran: baseRows }
        : shard
    ),
    { rows: "all" }
  );
  const title = "concurrent-witness.e2e.ts › witness K-case-999 a-first";
  expect(result.out).toContain(
    `  unmatched row: 1 process(es): ${title} is expected at the merge base, and the head has no row of that title`
  );
  expect(result.summary.unmatched).toEqual([{ processes: 1, title, base: "expected" }]);
  expect(result.summary.regressions).toEqual([]);
  expect(result.summary.verdict).toBe("could not run");
  expect(result.code).toBe(2);
});

test("a run of every row could not run where a merge-base row whose class asserts main's result fails there, and lists it", () => {
  const classed =
    (classes: readonly string[]) =>
    (shard: Shard): Shard => {
      const named = shard.ran.map((title, index) => `${title} [main: ${classes[index]}]`);
      return { ...shard, listed: named, given: named, ran: named, failed: named.slice(0, 1) };
    };
  const result = judge(
    scratch("all-rows-stale"),
    bothSides().map((shard) => {
      if (shard.side !== "base") return shard;
      if (shard.processes === 1) return classed(["lost as at main", "preserved"])(shard);
      return classed(["lost to a limit", "lost as at main"])(shard);
    }),
    { rows: "all" }
  );
  const stale = [
    [
      1,
      `concurrent-witness.e2e.ts › ${rows(100, 1)[0]} [main: lost as at main]`,
      "lost as at main",
    ],
    [
      2,
      `concurrent-witness.e2e.ts › ${rows(200, 1)[0]} [main: lost to a limit]`,
      "lost to a limit",
    ],
  ] as const;
  for (const [processes, title] of stale) {
    expect(result.out).toContain(
      `  stale result: ${processes} process(es): ${title} is unexpected at the merge base, whose class asserts the result main gives there`
    );
  }
  expect(result.out).toContain("  stale results: 2");
  expect(result.summary.stale).toEqual(
    stale.map(([processes, title, kind]) => ({ processes, title, class: kind, base: "unexpected" }))
  );
  expect(result.summary.regressions).toEqual([]);
  expect(result.summary.unmatched).toEqual([]);
  expect(result.summary.verdict).toBe("could not run");
  expect(result.code).toBe(2);
});

// A merge-base row of class `recorded only` holds the merge base to no result of its own, so a run
// of every row judges it by its witness record through compare-rows.ts. These rows hold the
// driver's part with a stand-in reader: the pairs it hands the reader, how the reader's verdicts
// reach the summary and the exit status, the reader's failure, and the counts it judges at all.
// What a verdict is, and every row of what is a regression, are the real reader's, in
// packages/dispatch/e2e/__tests__/witness-compare-rows.test.ts, which holds the real reader to
// print the verdicts of packages/dispatch/e2e/witness/row-verdict-examples.ts that the stand-in
// prints here.

const [firstRow, secondRow] = rows(100, 2) as [string, string];

/** `bothSides`, with the merge base's one-process rows classed `recorded only` as its run names
 *  them, each attaching a witness record, the head's one-process rows failed, each of `recorded`
 *  attaching one. */
function recordedOnlyRun(recorded: readonly string[] = [firstRow, secondRow]): Shard[] {
  return bothSides().map((shard) => {
    if (shard.processes !== 1) return shard;
    if (shard.side === "head") return { ...shard, failed: shard.ran, recorded };
    const named = shard.ran.map(recordedOnly);
    return { ...shard, listed: named, given: named, ran: named, recorded: named };
  });
}

test("a run of every row hands compare-rows.ts each recorded-only pair with each side's record, and lists the regressions it gives", () => {
  const work = scratch("all-rows-recorded-regressions");
  const result = judge(work, recordedOnlyRun([firstRow]), {
    rows: "all",
    reader: { verdicts: [regressionVerdict, noJudgementVerdict] },
  });
  const collected = (side: string, row: number) =>
    join(
      work,
      "out",
      "jobs",
      `${side}-1-1`,
      "results",
      "collect",
      "e2e",
      "test-results",
      `witness-${side}`,
      "one",
      `row-${row}-chromium`
    );
  expect(JSON.parse(readFileSync(join(work, "out", "compare", "rows-1.json"), "utf8"))).toEqual(
    [firstTitle, secondTitle].map((title, row) => ({
      processes: 1,
      title,
      head: { title, status: "unexpected", records: row === 0 ? [collected("head", 0)] : [] },
      base: { title: recordedOnly(title), status: "expected", records: [collected("base", row)] },
    }))
  );
  expect(JSON.parse(readFileSync(join(work, "out", "compare", "rows-2.json"), "utf8"))).toEqual([]);
  expect(result.summary.compare_rows).toEqual([
    { processes: 1, pairs: 2, exit: 0 },
    { processes: 2, pairs: 0, exit: null },
  ]);
  expect(result.out).toContain(`  ${regressionVerdict.line}`);
  expect(result.out).toContain(`  ${noJudgementVerdict.line}`);
  expect(result.out).toContain("  regressions: 2");
  expect(result.summary.regressions).toEqual([
    {
      class: "recorded only",
      head: "unexpected",
      lost: [{ kind: "word", surface: "stored", what: "CHARLIE" }],
      processes: 1,
      title: firstTitle,
    },
    {
      class: "recorded only",
      head: "unexpected",
      judgement: null,
      processes: 1,
      title: secondTitle,
      why: "whose record holds no judgement",
    },
  ]);
  expect(result.summary.unjudged).toEqual([]);
  expect(result.summary.verdict).toBe("fail");
  expect(result.code).toBe(1);
});

test("a run of every row hands compare-rows.ts no directory of an attached record whose path would leave the Job's results", () => {
  const work = scratch("all-rows-recorded-outside");
  const named = rows(100, 2).map(recordedOnly);
  const outside = [
    "/work/src/packages/dispatch/e2e/../../../../etc/attachments/witness-record-0.json",
    "/elsewhere/row-1-chromium/attachments/witness-record-1.json",
  ];
  const attached = (title: string) => outside[named.indexOf(title)];
  judge(
    work,
    changing(recordedOnlyRun(), "base-1-1", {
      files: { "collect-report.json": JSON.stringify(report(named, "expected", attached)) },
    }),
    { rows: "all", reader: { verdicts: [noRegressionVerdict, noRegressionVerdict] } }
  );
  const pairs: { base: { records: unknown } }[] = JSON.parse(
    readFileSync(join(work, "out", "compare", "rows-1.json"), "utf8")
  );
  expect(pairs.map((pair) => pair.base.records)).toEqual([[null], [null]]);
});

test("a run of every row could not run where compare-rows.ts leaves a recorded-only row unjudged, and lists it", () => {
  const result = judge(scratch("all-rows-recorded-unjudged"), recordedOnlyRun(), {
    rows: "all",
    reader: { verdicts: [unjudgedVerdict, noRegressionVerdict] },
  });
  expect(result.out).toContain(`  ${unjudgedVerdict.line}`);
  expect(result.out).toContain("  unjudged rows: 1");
  expect(result.summary.unjudged).toEqual([
    {
      base: "expected",
      processes: 1,
      title: recordedOnly(firstTitle),
      why: "whose record holds no judgement",
    },
  ]);
  expect(result.summary.regressions).toEqual([]);
  expect(result.summary.verdict).toBe("could not run");
  expect(result.code).toBe(2);
});

test("a run of every row could not run where compare-rows.ts fails, quotes its error, and lists none of the rows it was to judge", () => {
  const uncaught = [
    '1 | throw new Error("the pairs could not be read");',
    "    ^",
    "error: the pairs could not be read",
    "      at /checkout/compare-rows.ts:1:7",
  ].join("\n");
  for (const [name, stderr, quoted] of [
    ["text", "the pairs could not be read", "the pairs could not be read"],
    ["uncaught", uncaught, "error: the pairs could not be read"],
  ] as const) {
    const result = judge(scratch(`all-rows-recorded-reader-fails-${name}`), recordedOnlyRun(), {
      rows: "all",
      reader: { verdicts: [], stderr, code: 1 },
    });
    const reason = `compare-rows.ts exited 1 (${quoted})`;
    expect(result.out).toContain(
      `  1 process(es): the rows of class recorded only not judged, since ${reason}`
    );
    expect(result.summary.compare_rows).toEqual([
      { processes: 1, pairs: 2, exit: 1, reason },
      { processes: 2, pairs: 0, exit: null },
    ]);
    expect(result.summary.regressions).toEqual([]);
    expect(result.summary.unjudged).toEqual([]);
    expect(result.summary.verdict).toBe("could not run");
    expect(result.code).toBe(2);
  }
});

test("a run of every row could not run where compare-rows.ts exits 0 with no verdict, a verdict of a kind the driver does not read, or a line that is no JSON, and lists none of the rows it was to judge", () => {
  const unknown = JSON.stringify({ ...noRegressionVerdict, kind: "not judged", title: firstTitle });
  for (const [name, reader, why] of [
    ["none", { verdicts: [] }, "compare-rows.ts printed 0 verdict(s) for 2 row pair(s)"],
    [
      "unknown",
      { verdicts: [noRegressionVerdict], lines: [unknown] },
      `compare-rows.ts printed a verdict this driver does not read: ${unknown}`,
    ],
    [
      "text",
      { verdicts: [noRegressionVerdict], lines: ["judged"] },
      "compare-rows.ts printed a line that is no JSON (",
    ],
  ] as const) {
    const result = judge(scratch(`all-rows-recorded-reader-${name}`), recordedOnlyRun(), {
      rows: "all",
      reader,
    });
    expect(result.out).toContain(
      `  1 process(es): the rows of class recorded only not judged, since ${why}`
    );
    expect(result.summary.regressions).toEqual([]);
    expect(result.summary.unjudged).toEqual([]);
    expect(result.summary.verdict).toBe("could not run");
    expect(result.code).toBe(2);
  }
});

test("a run of every row judges no row of a process count where a shard's copy of its records reached its time budget after its rows, and the run reaches no verdict", () => {
  const work = scratch("all-rows-records-late");
  const result = judge(
    work,
    recordedOnlyRun().map((shard) =>
      shard.side === "base" && shard.processes === 1 ? { ...shard, recordsLate: true } : shard
    ),
    { rows: "all", reader: { verdicts: [unjudgedVerdict] } }
  );
  expect(result.out).toContain(
    "  1 process(es): not judged, since a shard of either side reached no verdict"
  );
  expect(existsSync(join(work, "out", "compare", "rows-1.json"))).toBe(false);
  expect(result.summary.unjudged).toEqual([]);
  expect(result.summary.regressions).toEqual([]);
  expect(result.summary.verdict).toBe("no verdict");
  expect(result.code).toBe(3);
});

test("a run of every row judges no row of a process count where a shard of either side ran no whole set of rows, leaves the verdict to the row coverage, and links no records for its comparison", () => {
  const lateWork = scratch("all-rows-late");
  const late = judge(lateWork, changing(bothSides(), "head-1-1", { late: true }), {
    rows: "all",
  });
  expect(late.out).toContain(
    "  1 process(es): not judged, since a shard of either side reached no verdict"
  );
  expect(late.out).not.toContain("unmatched row:");
  expect(late.summary.unmatched).toEqual([]);
  expect(existsSync(join(lateWork, "out", "compare", "base-1"))).toBe(false);
  expect(existsSync(join(lateWork, "out", "compare", "base-2", "base-2-1"))).toBe(true);
  expect(late.summary.verdict).toBe("no verdict");
  expect(late.code).toBe(3);
  const unreported = judge(
    scratch("all-rows-unreported"),
    changing(bothSides(), "head-1-1", { files: { "collect-report.json": "" } }),
    { rows: "all" }
  );
  expect(unreported.out).toContain(
    "  1 process(es): not judged, since a shard of either side kept no report of its rows or no records of them"
  );
  expect(unreported.out).not.toContain("unmatched row:");
  expect(unreported.summary.unmatched).toEqual([]);
  expect(unreported.code).toBe(2);
});

test("a run of every row, though no check run, could not run where a Job read a cache object unpinned", () => {
  const object = "prefix/bun-cache-0123456789abcdef.tar.zst";
  const result = judge(
    scratch("all-rows-cache"),
    changing(bothSides(), "base-1-1", {
      files: { "cache-objects": `unpinned ${object} 7 ${"a".repeat(64)}\n` },
    }),
    { rows: "all" }
  );
  expect(reasonsOf(result, "base-1-1")).toContain(
    `in a run that reads pinned objects alone the Job used cache objects neither content-checked nor read at their pin: ${object}`
  );
  expect(result.code).toBe(2);
});
