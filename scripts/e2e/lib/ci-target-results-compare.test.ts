import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { compareCapturedReport } from "../ci-target-results-compare";

const temporary = temporaryDirectories("ci-target-comparator-");

// Runs the comparator's CLI and collects its exit status and output.
async function runComparator(args: string[]) {
  const child = Bun.spawn(
    [process.execPath, join(import.meta.dir, "../ci-target-results-compare.ts"), ...args],
    { stdout: "pipe", stderr: "pipe" }
  );
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stdout, stderr };
}

test("compares target provenance and detects a flipped status", async () => {
  requireHostTools("python3");
  const directory = temporary();
  const records = join(directory, "records");
  cpSync(
    join(import.meta.dir, "../../../packages/envoy/cmd/ci-report/testdata/recorded-run"),
    records,
    { recursive: true }
  );
  const actual = join(directory, "actual.json");
  const head = "fec63b02f49734b0fcf9d820b8faf4bacf0c2cd3";
  const target = "//packages/envoy-client:bun_test_long";
  const testCase =
    "src/__tests__/broker-credential-signins.test.ts / a person's trade asks under the caller's own session, else the sign-in's name, never AGENT_SECRETS_SESSION";
  writeFileSync(
    actual,
    JSON.stringify({
      checks: [
        {
          block_id: "target",
          ci_target: target,
          ci_test: testCase,
          ci: {
            commit: head,
            target,
            test: testCase,
            state: "pass",
            execution: ["executed"],
            source_commit: head,
          },
        },
      ],
    })
  );
  const args = [
    "--actual",
    actual,
    "--records",
    records,
    "--check",
    "target",
    "--target",
    target,
    "--head",
    head,
    "--test-case",
    testCase,
  ];
  const { code, stdout, stderr } = await runComparator(args);
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(stdout).toContain(`agreement: ${target} at ${head}; status/verdict pass`);
  const path = join(records, "envoy-client/test-results.jsonl");
  const lines = readFileSync(path, "utf8").split("\n");
  const index = lines.findIndex((line) => line.includes(`"label":"${target}"`));
  expect(index).toBeGreaterThanOrEqual(0);
  lines[index] = lines[index].replace('"status":"PASSED"', '"status":"FAILED"');
  writeFileSync(path, lines.join("\n"));
  const negative = await runComparator(args);
  expect(negative.code).toBe(1);
  expect(negative.stdout).toBe("");
  expect(negative.stderr).toContain(`${target} status mismatch`);
  expect(negative.stderr).toContain("FAILED");
  expect(negative.stderr).toContain("PASSED");
});

const oracleHead = "1".repeat(40);
const oracleBaseA = "a".repeat(40);
const oracleBaseB = "b".repeat(40);
const oracleTarget = "//proof:target";
const oracleCase = "chromium / suite / TestA";

interface OracleResult {
  configuration?: string;
  run?: number;
  shard?: number;
  attempt?: number;
  status?: string;
  execution?: string;
  // What test-results.jsonl copies of the result: by default its own status and kind. A copied
  // execution of null leaves the key out, as an older capture's copy may.
  copiedStatus?: string;
  copiedExecution?: string | null;
  cases?: ("passed" | "failed" | "skipped" | "interrupted")[];
}

interface OracleInvocation {
  commit?: string;
  // null leaves check_run_id out of the manifest entry.
  check_run_id?: number | null;
  // A key the manifest does not declare: written only for a row that gives it, and never read.
  run_attempt?: number;
  job?: string;
  unit?: string;
  configuration?: string;
  label?: string;
  records?: OracleResult[];
  runs?: number;
  shards?: number;
  summaryStatus?: string;
  summaryConfigurations?: string[];
  summaryTotal?: number;
}

interface OracleSelection {
  check_run_id: number;
  producerCheckRunID?: number;
  base: string;
  configuration?: string;
  selected?: boolean;
  tags?: string[];
  label?: string;
}

async function compareOracleInputs(options: {
  invocations: OracleInvocation[];
  selections?: OracleSelection[];
  state: "pass" | "fail" | "no_result";
  configuration?: string;
  base?: string;
  source?: string;
  execution?: string[];
  expectedError?: string;
}): Promise<void> {
  const directory = temporary();
  const invocations = options.invocations.map((entry, index) => {
    const relative = `runs/${index}`;
    const invocation = join(directory, relative);
    mkdirSync(join(invocation, "testlogs"), { recursive: true });
    const label = entry.label ?? oracleTarget;
    const records = (entry.records ?? [{}]).map((row) => {
      const status = row.status ?? "PASSED";
      const execution = row.execution ?? "executed";
      return {
        id: {
          label,
          configuration: { id: row.configuration ?? "opaque" },
          run: row.run ?? 1,
          shard: row.shard ?? 1,
          attempt: row.attempt ?? 1,
        },
        status,
        execution,
        copied: {
          status: row.copiedStatus ?? status,
          execution: row.copiedExecution === null ? undefined : (row.copiedExecution ?? execution),
        },
        cases: row.cases ?? ["passed"],
      };
    });
    const summaries = (
      entry.summaryConfigurations ?? [...new Set(records.map((row) => row.id.configuration.id))]
    ).map((configuration) => ({
      label,
      configuration,
      status: entry.summaryStatus ?? records[0].status,
      runs: entry.runs ?? 1,
      shards: entry.shards ?? 1,
      total:
        entry.summaryTotal ??
        records.filter((row) => row.id.configuration.id === configuration).length,
    }));
    const events: unknown[] = [
      { id: { targetConfigured: { label } }, configured: { targetKind: "sh_test rule" } },
      ...summaries.map((summary) => ({
        id: { testSummary: { label, configuration: { id: summary.configuration } } },
        testSummary: {
          overallStatus: summary.status,
          runCount: summary.runs,
          shardCount: summary.shards,
          totalRunCount: summary.total,
        },
      })),
    ];
    for (const [resultIndex, row] of records.entries()) {
      const output = `result-${resultIndex}.json`;
      writeFileSync(
        join(invocation, "testlogs", output),
        JSON.stringify({
          suites: [
            {
              title: "suite",
              specs: row.cases.map((status) => ({
                title: "TestA",
                tests: [
                  {
                    projectName: "chromium",
                    expectedStatus: "passed",
                    results: [{ retry: 0, status }],
                  },
                ],
              })),
            },
          ],
        })
      );
      events.push({
        id: { testResult: row.id },
        testResult: {
          status: row.status,
          cachedLocally: row.execution === "reused-local",
          executionInfo: { cachedRemotely: row.execution === "reused-remote" },
          testActionOutput: [
            {
              name: "test.outputs/playwright-report.json",
              uri: `file:///captured/testlogs/${output}`,
            },
          ],
        },
      });
    }
    writeFileSync(
      join(invocation, "configs.json"),
      JSON.stringify(entry.configuration ? entry.configuration.split(" ") : [])
    );
    writeFileSync(
      join(invocation, "test-results.jsonl"),
      records.map(({ id, copied }) => JSON.stringify({ id, ...copied })).join("\n")
    );
    writeFileSync(
      join(invocation, "bep.json"),
      events.map((event) => JSON.stringify(event)).join("\n")
    );
    return {
      commit: entry.commit ?? oracleHead,
      directory: relative,
      job: entry.job ?? "proof",
      unit: entry.unit ?? "test",
      run_attempt: entry.run_attempt,
      check_run_id: entry.check_run_id === null ? undefined : (entry.check_run_id ?? 399),
    };
  });
  const selections = (options.selections ?? []).map((entry, index) => {
    const path = `selection-${index}.json`;
    const label = entry.label ?? oracleTarget;
    writeFileSync(
      join(directory, path),
      JSON.stringify([
        {
          commit: oracleHead,
          base: entry.base,
          configuration: entry.configuration ?? "",
          universe: [{ label, tags: entry.tags ?? [] }],
          reached: entry.selected ? [label] : [],
          not_selected: entry.selected ? [] : [label],
          producer: {
            job: "changes",
            check_run_id: entry.producerCheckRunID ?? 900,
            run_id: 1,
            run_attempt: 1,
          },
        },
      ])
    );
    return { path, check_run_id: entry.check_run_id };
  });
  writeFileSync(join(directory, "evidence.json"), JSON.stringify({ invocations, selections }));
  const actual = join(directory, "actual.json");
  writeFileSync(
    actual,
    JSON.stringify({
      checks: [
        {
          block_id: "target",
          ci_config: options.configuration,
          ci: {
            commit: oracleHead,
            target: oracleTarget,
            test: oracleCase,
            state: options.state,
            execution: options.execution ?? ["executed"],
            selection_base: options.base,
            source_commit: options.source ?? oracleHead,
          },
        },
      ],
    })
  );
  const { code, stdout, stderr } = await runComparator([
    "--actual",
    actual,
    "--records",
    directory,
    "--check",
    "target",
    "--target",
    oracleTarget,
    "--head",
    oracleHead,
    "--test-case",
    oracleCase,
  ]);
  if (options.expectedError !== undefined) {
    expect(code).toBe(1);
    expect(stdout).toBe("");
    expect(stderr).toContain(options.expectedError);
    return;
  }
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(stdout).toContain(
    `agreement: ${oracleTarget} at ${oracleHead}; status/verdict ${options.state}`
  );
}

// An order case runs in both manifest orders, so no row wins by its place in the manifest.
function bothOrders<T>(rows: T[]): T[][] {
  return [rows, [...rows].reverse()];
}

// The manifest declares no run attempt, so the newer attempt that these rows' run_attempt keys
// name cannot outrank the newer check run.
test("newest target report uses check-run ID despite reversed run attempts", async () => {
  const invocations: OracleInvocation[] = [
    { check_run_id: 302, run_attempt: 2 },
    { check_run_id: 399, run_attempt: 1, records: [{ status: "FAILED", cases: ["failed"] }] },
  ];
  for (const order of bothOrders(invocations))
    await compareOracleInputs({ invocations: order, state: "fail" });
});

test("newer unrelated invocation retains the requested target's older evidence", async () => {
  await compareOracleInputs({
    invocations: [
      { check_run_id: 302 },
      { check_run_id: 399, label: "//proof:other", records: [{ status: "FAILED" }] },
    ],
    state: "pass",
  });
});

test("an invocation with job and unit but no check_run_id is refused", async () => {
  await compareOracleInputs({
    invocations: [{ check_run_id: null }],
    state: "pass",
    expectedError: "an invocation that gives job and unit needs check_run_id",
  });
});

test("equal newest target check-run IDs retain failing inputs", async () => {
  const invocations: OracleInvocation[] = [
    { check_run_id: 399, run_attempt: 2 },
    { check_run_id: 399, run_attempt: 1, records: [{ status: "FAILED" }] },
  ];
  for (const order of bothOrders(invocations))
    await compareOracleInputs({ invocations: order, state: "fail" });
});

test("newest selection relay chooses base B despite older base A and producer IDs", async () => {
  const selections: OracleSelection[] = [
    { check_run_id: 302, producerCheckRunID: 999, base: oracleBaseA },
    { check_run_id: 399, producerCheckRunID: 1, base: oracleBaseB },
  ];
  for (const order of bothOrders(selections))
    await compareOracleInputs({
      invocations: [{ commit: oracleBaseB }],
      selections: order,
      state: "pass",
      base: oracleBaseB,
      source: oracleBaseB,
    });
});

test("equal newest selection relay IDs retain conflicting bases", async () => {
  const selections: OracleSelection[] = [
    { check_run_id: 399, base: oracleBaseA },
    { check_run_id: 399, base: oracleBaseB },
  ];
  // Each base holds a pass, so following either tied base alone would report a pass.
  for (const order of bothOrders(selections))
    await compareOracleInputs({
      invocations: [{ commit: oracleBaseA }, { commit: oracleBaseB }],
      selections: order,
      state: "no_result",
    });
});

test("newer snapshot without the target keeps its older explicit base", async () => {
  await compareOracleInputs({
    invocations: [{ commit: oracleBaseB }],
    selections: [
      { check_run_id: 302, base: oracleBaseB },
      { check_run_id: 399, base: oracleBaseA, label: "//proof:other" },
    ],
    state: "pass",
    base: oracleBaseB,
    source: oracleBaseB,
  });
});

test("selection recency is independent per declared configuration", async () => {
  await compareOracleInputs({
    invocations: [{ commit: oracleBaseB }],
    selections: [
      { check_run_id: 302, base: oracleBaseA },
      { check_run_id: 399, base: oracleBaseB, configuration: "race" },
    ],
    state: "no_result",
  });
});

test("newest nonselection replaces a stale selected snapshot", async () => {
  const selections: OracleSelection[] = [
    { check_run_id: 302, base: oracleBaseA, selected: true },
    { check_run_id: 399, base: oracleBaseB },
  ];
  for (const order of bothOrders(selections))
    await compareOracleInputs({
      invocations: [{ commit: oracleBaseB }],
      selections: order,
      state: "pass",
      base: oracleBaseB,
      source: oracleBaseB,
    });
});

test("stale selection tags cannot mark a reused target external", async () => {
  const selections: OracleSelection[] = [
    { check_run_id: 302, base: oracleBaseA, tags: ["external"] },
    { check_run_id: 399, base: oracleBaseB },
  ];
  for (const order of bothOrders(selections))
    await compareOracleInputs({
      invocations: [{ records: [{ execution: "reused-local" }] }],
      selections: order,
      state: "pass",
      execution: ["reused-local"],
    });
});

test("newest selection tags from other configurations still forbid external reuse", async () => {
  await compareOracleInputs({
    invocations: [{ configuration: "race", records: [{ execution: "reused-remote" }] }],
    selections: [
      { check_run_id: 302, base: oracleBaseA, tags: ["external"] },
      { check_run_id: 399, base: oracleBaseB, configuration: "race" },
    ],
    configuration: "race",
    state: "no_result",
  });
});

test("target failure in another configuration still dominates an eligible pass", async () => {
  await compareOracleInputs({
    invocations: [{ configuration: "race" }, { records: [{ cases: ["failed"] }] }],
    configuration: "race",
    state: "fail",
  });
});

test("summary-only failure in another configuration fails at the head", async () => {
  await compareOracleInputs({
    invocations: [
      { configuration: "race" },
      { records: [], summaryConfigurations: ["opaque"], summaryStatus: "FAILED" },
    ],
    configuration: "race",
    state: "fail",
  });
});

test("failed summary fails despite passing result rows", async () => {
  await compareOracleInputs({ invocations: [{ summaryStatus: "FAILED" }], state: "fail" });
});

test("summary-only failure at a base gives no result", async () => {
  await compareOracleInputs({
    invocations: [
      { commit: oracleBaseB },
      {
        commit: oracleBaseB,
        configuration: "race",
        records: [],
        summaryConfigurations: ["race-opaque"],
        summaryStatus: "FAILED",
      },
    ],
    selections: [{ check_run_id: 399, base: oracleBaseB }],
    state: "no_result",
  });
});

test("summary-only passing report gives no pass and follows no base", async () => {
  await compareOracleInputs({
    invocations: [
      { records: [], summaryConfigurations: ["opaque"], summaryStatus: "PASSED" },
      { commit: oracleBaseB },
    ],
    selections: [{ check_run_id: 399, base: oracleBaseB }],
    state: "no_result",
  });
});

test("same-group incomplete invocation blocks its passing invocation", async () => {
  await compareOracleInputs({
    invocations: [{}, { records: [{ cases: [] }] }],
    state: "no_result",
  });
});

test("distinct complete group still passes beside an incomplete group", async () => {
  await compareOracleInputs({
    invocations: [
      { job: "independent", records: [{ execution: "reused-remote" }] },
      {},
      { records: [{ cases: [] }] },
    ],
    state: "pass",
    execution: ["reused-remote"],
  });
});

test("passing group unions execution kinds across independent invocations", async () => {
  await compareOracleInputs({
    invocations: [{}, { records: [{ execution: "reused-local" }] }],
    state: "pass",
    execution: ["executed", "reused-local"],
  });
});

test("newest passing group supplies execution regardless of manifest order", async () => {
  const invocations: OracleInvocation[] = [
    { check_run_id: 399, records: [{ execution: "reused-local" }] },
    { check_run_id: 302, unit: "independent" },
  ];
  for (const order of bothOrders(invocations))
    await compareOracleInputs({
      invocations: order,
      state: "pass",
      execution: ["reused-local"],
    });
});

test("equal-newest passing groups retain either deciding group's execution", async () => {
  const invocations: OracleInvocation[] = [
    { records: [{ execution: "reused-local" }] },
    { unit: "independent" },
  ];
  for (const order of bothOrders(invocations))
    for (const execution of [["reused-local"], ["executed"]])
      await compareOracleInputs({ invocations: order, state: "pass", execution });
});

test("execution kinds are not unioned across distinct passing groups", async () => {
  await compareOracleInputs({
    invocations: [{}, { unit: "independent", records: [{ execution: "reused-local" }] }],
    state: "pass",
    execution: ["executed", "reused-local"],
    expectedError: `${oracleTarget} execution provenance mismatch`,
  });
});

test("complete final grid with a missing raw retry establishes no result", async () => {
  await compareOracleInputs({
    invocations: [{ summaryTotal: 2 }],
    state: "no_result",
  });
});

// ci-report reads each result's execution kind from BEP alone, and so does the comparator: a
// copied hint that is stale or missing changes no kind, so an answer that repeats the copy's
// kinds disagrees, while a copied status unlike BEP's still refuses the capture.
test("execution kinds come from BEP alone, whatever test-results.jsonl copies", async () => {
  const records: OracleResult[] = [
    { shard: 1, execution: "reused-local", copiedExecution: "executed" },
    { shard: 2, execution: "reused-remote", copiedExecution: null, cases: [] },
    { shard: 3, copiedExecution: "reused-local", cases: [] },
  ];
  const fromBEP = ["executed", "reused-local", "reused-remote"];
  await compareOracleInputs({
    invocations: [{ shards: 3, records }],
    state: "pass",
    execution: fromBEP,
  });
  await compareOracleInputs({
    invocations: [{ shards: 3, records }],
    state: "pass",
    execution: ["executed", "reused-local"],
    expectedError: `${oracleTarget} execution provenance mismatch`,
  });
  await compareOracleInputs({
    invocations: [
      {
        shards: 3,
        records: records.map((row) => (row.shard === 2 ? { ...row, copiedStatus: "FAILED" } : row)),
      },
    ],
    state: "pass",
    execution: fromBEP,
    expectedError: `${oracleTarget} status mismatch: actual "FAILED", expected "PASSED"`,
  });
});

const namedCaseRows: {
  name: string;
  invocation: OracleInvocation;
  state: "pass" | "fail" | "no_result";
}[] = [
  {
    name: "named case passes once across two shards",
    invocation: { shards: 2, records: [{ shard: 1 }, { shard: 2, cases: [] }] },
    state: "pass",
  },
  {
    name: "named case in both shards establishes no result",
    invocation: { shards: 2, records: [{ shard: 1 }, { shard: 2 }] },
    state: "no_result",
  },
  {
    name: "named case passes once in every configured run",
    invocation: {
      runs: 2,
      shards: 2,
      records: [
        { run: 1, shard: 1 },
        { run: 1, shard: 2, cases: [] },
        { run: 2, shard: 1, cases: [] },
        { run: 2, shard: 2 },
      ],
    },
    state: "pass",
  },
  {
    name: "named case cannot borrow another configured run's copies",
    invocation: {
      runs: 2,
      shards: 2,
      records: [
        { run: 1, shard: 1 },
        { run: 1, shard: 2 },
        { run: 2, shard: 1, cases: [] },
        { run: 2, shard: 2, cases: [] },
      ],
    },
    state: "no_result",
  },
  {
    name: "named case passes once per opaque Bazel configuration",
    invocation: { records: [{ configuration: "first" }, { configuration: "second" }] },
    state: "pass",
  },
  {
    name: "named case cannot borrow another Bazel configuration's copies",
    invocation: {
      shards: 2,
      records: [
        { configuration: "first", shard: 1 },
        { configuration: "first", shard: 2 },
        { configuration: "second", shard: 1, cases: [] },
        { configuration: "second", shard: 2, cases: [] },
      ],
    },
    state: "no_result",
  },
  {
    name: "duplicate named cases within one shard establish no result",
    invocation: { records: [{ cases: ["passed", "passed"] }] },
    state: "no_result",
  },
  {
    name: "any failing named-case copy fails",
    invocation: { shards: 2, records: [{ shard: 1 }, { shard: 2, cases: ["failed"] }] },
    state: "fail",
  },
  {
    name: "skipped named-case copy is not a terminal pass",
    invocation: { records: [{ cases: ["skipped"] }] },
    state: "no_result",
  },
  {
    name: "named case requires a complete configured shard grid",
    invocation: { shards: 2, records: [{ shard: 1 }] },
    state: "no_result",
  },
  {
    name: "named case rejects an out-of-range shard in a full-sized grid",
    invocation: { shards: 2, records: [{ shard: 1 }, { shard: 3, cases: [] }] },
    state: "no_result",
  },
  {
    name: "named case folds retries within its shard",
    invocation: {
      shards: 2,
      summaryStatus: "FLAKY",
      records: [
        { shard: 1, attempt: 1, status: "FAILED", cases: ["failed"] },
        { shard: 1, attempt: 2 },
        { shard: 2, cases: [] },
      ],
    },
    state: "pass",
  },
];

for (const { name, invocation, state } of namedCaseRows)
  test(name, async () => {
    await compareOracleInputs({ invocations: [invocation], state });
  });

test("unfinished Playwright cases are not passes unless expected to skip", () => {
  requireHostTools("python3");
  const directory = temporary();
  const label = "//proof:playwright";
  const id = { label, configuration: { id: "opaque" }, run: 1, shard: 1, attempt: 1 };
  const rows = [
    { title: "not started", expectedStatus: "passed", results: [], status: "unfinished" },
    {
      title: "expected failure not started",
      expectedStatus: "failed",
      results: [],
      status: "unfinished",
    },
    { title: "expected skip", expectedStatus: "skipped", results: [], status: "skip" },
  ] as const;
  mkdirSync(join(directory, "testlogs"));
  writeFileSync(join(directory, "configs.json"), "[]");
  writeFileSync(
    join(directory, "test-results.jsonl"),
    JSON.stringify({ id, status: "PASSED", execution: "executed" })
  );
  writeFileSync(
    join(directory, "bep.json"),
    [
      { id: { targetConfigured: { label } }, configured: { targetKind: "sh_test rule" } },
      {
        id: { testResult: id },
        testResult: {
          status: "PASSED",
          testActionOutput: [
            {
              name: "test.outputs/playwright-report.json",
              uri: "file:///captured/testlogs/playwright-report.json",
            },
          ],
        },
      },
    ]
      .map((event) => JSON.stringify(event))
      .join("\n")
  );
  writeFileSync(
    join(directory, "testlogs/playwright-report.json"),
    JSON.stringify({
      suites: [
        {
          title: "suite",
          specs: rows.map(({ title, expectedStatus, results }) => ({
            title,
            tests: [{ projectName: "chromium", expectedStatus, results }],
          })),
        },
      ],
    })
  );
  expect(() =>
    compareCapturedReport(
      {
        configuration: "",
        records: [
          {
            id,
            status: "PASSED",
            execution: "executed",
            tags: [],
            cases: rows.map(({ title, status }) => ({
              name: `chromium / suite / ${title}`,
              status,
            })),
          },
        ],
        summaries: [],
      },
      directory
    )
  ).not.toThrow();
});

test("direct Go invocations keep named-case evidence for the reporter", () => {
  requireHostTools("python3", "bash", "jq", "go", "sha256sum", "base64");
  const directory = temporary();
  const root = resolve(import.meta.dir, "../../..");
  const tools = join(directory, "tools");
  const logs = join(directory, "source/testlogs/go");
  mkdirSync(tools);
  mkdirSync(logs, { recursive: true });
  cpSync(
    join(
      root,
      "packages/envoy/cmd/ci-report/testdata/capture-go-pipeline/testlogs/capture-go/test.log"
    ),
    join(logs, "test.log")
  );
  const label = `//packages/envoy/cmd/ci-report:${"ci_report_test_".repeat(40)}`;
  const id = { label, configuration: { id: "go-cfg" }, run: 1, shard: 1, attempt: 1 };
  const secondId = { ...id, configuration: { id: `${"go-cfg-two-".repeat(40)}"\\opaque` } };
  expect(Buffer.byteLength(label)).toBeGreaterThan(255);
  expect(Buffer.byteLength(secondId.configuration.id)).toBeGreaterThan(255);
  const secondLogs = join(directory, "source/testlogs/second-configuration");
  mkdirSync(secondLogs, { recursive: true });
  // Deliberate distinct case data exposes a collision between opaque Bazel configurations.
  writeFileSync(
    join(secondLogs, "test.log"),
    "\x16=== RUN   TestOtherConfiguration\n\x16--- PASS: TestOtherConfiguration (0.00s)\n\x16PASS\n"
  );
  const secondCases = [{ name: "TestOtherConfiguration", status: "pass" }] as const;
  const summary = {
    label,
    configuration: "go-cfg",
    status: "FAILED",
    runs: 1,
    shards: 1,
    total: 1,
  };
  const bep = join(directory, "source.jsonl");
  writeFileSync(
    bep,
    [
      { id: { targetConfigured: { label } }, configured: { targetKind: "go_test rule", tag: [] } },
      {
        id: { testResult: id },
        testResult: {
          status: "FAILED",
          testAttemptDurationMillis: 5,
          testActionOutput: [{ name: "test.log", uri: `file://${logs}/test.log` }],
        },
      },
      {
        id: { testSummary: { label, configuration: id.configuration } },
        testSummary: {
          overallStatus: "FAILED",
          runCount: 1,
          shardCount: 1,
          totalRunCount: 1,
        },
      },
      {
        id: { testResult: secondId },
        testResult: {
          status: "PASSED",
          testAttemptDurationMillis: 2,
          testActionOutput: [{ name: "test.log", uri: `file://${secondLogs}/test.log` }],
        },
      },
      {
        id: { testSummary: { label, configuration: secondId.configuration } },
        testSummary: { overallStatus: "PASSED", runCount: 1, shardCount: 1, totalRunCount: 1 },
      },
    ]
      .map((event) => JSON.stringify(event))
      .join("\n")
  );
  writeFileSync(
    join(tools, "bazel"),
    `#!/usr/bin/env python3
import os,shutil,sys
assert sys.argv[1]=="test"
destination=next(arg.partition("=")[2] for arg in sys.argv if arg.startswith("--build_event_json_file="))
shutil.copyfile(os.environ["CAPTURE_BEP"],destination)
`,
    { mode: 0o755 }
  );
  const result = Bun.spawnSync(
    [
      "bash",
      join(root, ".github/scripts/bazel-test-direct.sh"),
      "proof",
      "go",
      "one",
      "--config=ci",
      label,
    ],
    {
      cwd: root,
      env: {
        ...process.env,
        PATH: `${tools}:${process.env.PATH}`,
        RUNNER_TEMP: directory,
        GITHUB_WORKSPACE: root,
        CAPTURE_BEP: bep,
      },
    }
  );
  expect({ code: result.exitCode, stderr: result.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const invocation = join(directory, "bazel-test/proof-go-one");
  const associations = readFileSync(join(invocation, "go-cases.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as { id: unknown; events: string });
  expect(associations.map((entry) => entry.id)).toEqual([id, secondId]);
  expect(new Set(associations.map((entry) => entry.events)).size).toBe(2);
  for (const [index, entry] of associations.entries()) {
    expect(Buffer.byteLength(entry.events)).toBeLessThanOrEqual(80);
    const stream = readFileSync(join(invocation, "cases", entry.events), "utf8")
      .trim()
      .split("\n")
      .map(
        (line) =>
          JSON.parse(line) as { Time?: string; Test?: string; Action: string; Elapsed?: number }
      );
    expect(stream.some((event) => "Time" in event)).toBe(false);
    const terminal = stream.filter(
      (event) => event.Test === undefined && ["pass", "fail", "skip"].includes(event.Action)
    );
    expect(terminal.map((event) => event.Elapsed)).toEqual([index === 0 ? 0.005 : 0.002]);
  }
  const cases = [
    { name: "TestAnother", status: "pass" },
    { name: "TestNested", status: "fail" },
    { name: "TestNested/fails", status: "fail" },
    { name: "TestNested/passes", status: "pass" },
    { name: "TestNested/skips", status: "skip" },
  ] as const;
  compareCapturedReport(
    {
      configuration: "",
      records: [
        { id, status: "FAILED", execution: "executed", tags: [], cases: [...cases] },
        {
          id: secondId,
          status: "PASSED",
          execution: "executed",
          tags: [],
          cases: [...secondCases],
        },
      ],
      summaries: [
        summary,
        { ...summary, configuration: secondId.configuration.id, status: "PASSED" },
      ],
    },
    invocation
  );
  const reporter = process.env.CI_REPORT_BIN;
  if (reporter) {
    const cli = join(tools, "dispatch");
    const reported = join(directory, "reported.json");
    writeFileSync(
      cli,
      `#!/usr/bin/env python3
import json,os,sys
payload=json.load(sys.stdin)
with open(os.environ["CAPTURE_REPORT"],"w") as output: json.dump(payload,output)
print(json.dumps({"id":"captured-report"}))
`,
      { mode: 0o755 }
    );
    const report = Bun.spawnSync(
      [
        reporter,
        "--bazel-results",
        invocation,
        "--unit",
        "go",
        "--commit",
        "1".repeat(40),
        "--project",
        "TGT",
        "--dispatch-cli",
        cli,
      ],
      { cwd: root, env: { ...process.env, CAPTURE_REPORT: reported } }
    );
    expect({ code: report.exitCode, stderr: report.stderr.toString() }).toEqual({
      code: 0,
      stderr: "ci-report: 1 Bazel reports stored, 0 missing-route skips, 0 calls failed\n",
    });
    expect(JSON.parse(readFileSync(reported, "utf8")).records[0].cases).toEqual(cases);
    expect(JSON.parse(readFileSync(reported, "utf8")).records[1].cases).toEqual(secondCases);
  }
});

test("selection replay rejects a graph interpretation that drops a captured unselected target", () => {
  requireHostTools("python3");
  const root = resolve(import.meta.dir, "../../..");
  const directory = temporary();
  const observer = join(directory, "observer");
  mkdirSync(join(observer, "bazel"), { recursive: true });
  for (const file of ["bazel-select.sh", "bazel_patterns.py"]) {
    cpSync(join(root, "bazel", file), join(observer, "bazel", file));
  }
  const capture = join(root, "packages/envoy/cmd/ci-report/testdata/recorded-selection");
  const replay = (output: string) =>
    Bun.spawnSync(
      [
        "python3",
        join(root, "scripts/e2e/lib/verification-results-selection.py"),
        observer,
        capture,
        output,
      ],
      {
        cwd: root,
        env: {
          ...process.env,
          PYTHONDONTWRITEBYTECODE: "1",
          GITHUB_JOB: "changes",
          CHECK_RUN_ID: "97420001",
          GITHUB_RUN_ID: "964201",
          GITHUB_RUN_ATTEMPT: "1",
        },
      }
    );
  const positiveDirectory = join(directory, "positive");
  const positive = replay(positiveDirectory);
  expect({ code: positive.exitCode, stderr: positive.stderr.toString() }).toEqual({
    code: 0,
    stderr: "",
  });
  const oracle = JSON.parse(readFileSync(join(positiveDirectory, "oracle.json"), "utf8")) as {
    universe: { label: string }[];
    reached: string[];
  }[];
  const reached = new Set(oracle.flatMap((snapshot) => snapshot.reached));
  const omitted = oracle
    .flatMap((snapshot) => snapshot.universe)
    .find(({ label }) => !reached.has(label))?.label;
  expect(omitted).toBeDefined();
  const patterns = join(observer, "bazel/bazel_patterns.py");
  writeFileSync(
    patterns,
    readFileSync(patterns, "utf8").replace(
      "        return held\n",
      `        return held - {${JSON.stringify(omitted)}}\n`
    )
  );
  const negative = replay(join(directory, "negative"));
  expect(negative.exitCode).not.toBe(0);
  expect(negative.stderr.toString()).toContain("captured CI-test graph");
});
