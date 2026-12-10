import { expect, test } from "bun:test";
import { cpSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { compareCapturedReport } from "../ci-target-results-compare";

const temporary = temporaryDirectories("ci-target-comparator-");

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
    process.execPath,
    join(import.meta.dir, "../ci-target-results-compare.ts"),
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
  const positive = Bun.spawn(args, { stdout: "pipe", stderr: "pipe" });
  const [code, stdout, stderr] = await Promise.all([
    positive.exited,
    new Response(positive.stdout).text(),
    new Response(positive.stderr).text(),
  ]);
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(stdout).toContain(`agreement: ${target} at ${head}; status/verdict pass`);
  const path = join(records, "envoy-client/test-results.jsonl");
  const lines = readFileSync(path, "utf8").split("\n");
  const index = lines.findIndex((line) => line.includes(`"label":"${target}"`));
  expect(index).toBeGreaterThanOrEqual(0);
  lines[index] = lines[index].replace('"status":"PASSED"', '"status":"FAILED"');
  writeFileSync(path, lines.join("\n"));
  const negative = Bun.spawn(args, { stdout: "pipe", stderr: "pipe" });
  const [negativeCode, negativeOut, negativeError] = await Promise.all([
    negative.exited,
    new Response(negative.stdout).text(),
    new Response(negative.stderr).text(),
  ]);
  expect(negativeCode).toBe(1);
  expect(negativeOut).toBe("");
  expect(negativeError).toContain(`${target} status mismatch`);
  expect(negativeError).toContain("FAILED");
  expect(negativeError).toContain("PASSED");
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
