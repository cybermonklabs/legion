import { expect } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { createRunJobSteps, postgresFixture } from "./daemon-go-job-steps-fixture";

const stepGate = hostGate({ programs: ["bash", "python3", "jq", "tee", "mkfifo"] });
const runJobSteps = createRunJobSteps();

for (const [fixtureFault, reason, failStep] of [
  ["build", "Bazel build", undefined],
  ["output-base", "execution root and output base", undefined],
  [
    "missing-output",
    "Bazel did not produce the required files for LEGION_TEST_POSTGRES16",
    undefined,
  ],
  ["missing-env", "2.env", 3],
  ["missing-binding", "LEGION_TEST_PGBOUNCER", undefined],
  ["empty-binding", "LEGION_TEST_PGBOUNCER", undefined],
  ["undeclared-data", "does not include it in data", undefined],
  [
    "non-executable",
    "Bazel did not produce the required files for LEGION_TEST_BUILT_LEGION",
    undefined,
  ],
  [
    "directory-output",
    "Bazel did not produce the required files for DISPATCH_MIGRATION_BASE_STATE",
    undefined,
  ],
] as const) {
  stepGate.test(`stops only the dependent step on a ${fixtureFault} fixture error`, async () => {
    const { exitCode, stderr, root, out, remote } = await runJobSteps({ fixtureFault, failStep });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-commands"), "utf8")).toBe("mod\ntest\nmod\ntest\n");
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps[1]).toMatchObject({ setup_failed: true, tests: ["TestStep2"] });
    expect(run.step_exit_codes).toEqual([0, null, failStep === 3 ? 1 : 0]);
    const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(failure).toContain(postgresFixture);
    expect(failure).toContain(reason);
    if (fixtureFault === "non-executable")
      expect(failure).toContain(join(root, "bazel-bin/postgres"));
    if (
      fixtureFault === "build" ||
      fixtureFault === "output-base" ||
      fixtureFault === "missing-env"
    ) {
      expect(failure).toContain("LEGION_TEST_POSTGRES16");
    }
    expect(stderr).toContain(failure.trim());
    expect(stderr).toContain("Step 1: TestStep1 PASS in ./step1");
    expect(stderr).toContain(`Step 3: TestStep3 ${failStep === 3 ? "FAIL" : "PASS"} in ./step3`);
    expect(existsSync(join(out, "step-2.verdict"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  });
}

stepGate.test("keeps a separately built fixture available when another batch fails", async () => {
  const { exitCode, root, remote } = await runJobSteps({
    fixtureFault: "build",
    step3Fixture: true,
  });
  expect(exitCode).toBe(3);
  const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
  expect(run.steps[1]).toMatchObject({ setup_failed: true, tests: ["TestStep2"] });
  expect(run.step_exit_codes).toEqual([0, null, 0]);
  expect(readFileSync(join(root, "step3-fixture"), "utf8")).toBe(
    `${join(root, "bazel-bin/independent")}\n`
  );
  expect(readFileSync(join(remote, "step-3.log"), "utf8")).toContain('"Action":"pass"');
  expect(readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8")).toContain(
    postgresFixture
  );
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});

stepGate.test(
  "refuses a timed-out fixture build even when its executable already exists",
  async () => {
    const { exitCode, root, out, remote } = await runJobSteps({ fixtureFault: "timeout" });
    expect(existsSync(join(root, "bazel-bin/postgres"))).toBe(true);
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-commands"), "utf8")).toBe("mod\ntest\nmod\ntest\n");
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps[1].setup_failed).toBe(true);
    expect(run.step_exit_codes).toEqual([0, null, 0]);
    expect(existsSync(join(out, "step-2.log"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  }
);
