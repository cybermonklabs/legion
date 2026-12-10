import { expect, test } from "bun:test";
import { cpSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const temporary = temporaryDirectories("ci-target-comparator-");

test("compares target provenance and detects a flipped status", async () => {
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
    join(import.meta.dir, "ci-target-results-compare.ts"),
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
  expect(stdout).toContain("external rule checked");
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
