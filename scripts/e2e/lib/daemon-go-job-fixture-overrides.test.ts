import { expect } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { createRunJobSteps } from "./daemon-go-job-steps-fixture";

const stepGate = hostGate({ programs: ["bash", "python3", "jq", "tee", "mkfifo"] });
const runJobSteps = createRunJobSteps();

stepGate.test("refuses a missing executable override before inventory or execution", async () => {
  const { exitCode, root, out, remote } = await runJobSteps({ fixtureFault: "missing-override" });
  expect(exitCode).toBe(3);
  expect(readFileSync(join(root, "go-commands"), "utf8")).toBe("mod\ntest\nmod\ntest\n");
  expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
  const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
  expect(run.steps[1].setup_failed).toBe(true);
  expect(run.step_exit_codes).toEqual([0, null, 0]);
  const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
  expect(failure).toContain("LEGION_TEST_BUILT_LEGION");
  expect(failure).toContain(join(root, "missing-legion"));
  expect(existsSync(join(out, "step-2.log"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});

stepGate.test("refuses an existing relative Quality override before invoking Go", async () => {
  const { exitCode, root, out, remote } = await runJobSteps({
    fixtureFault: "relative-quality-override",
  });
  expect(existsSync(join(root, "packages/envoy/step2/chosen-quality"))).toBe(true);
  expect(exitCode).toBe(3);
  expect(readFileSync(join(root, "go-commands"), "utf8")).toBe("mod\ntest\nmod\ntest\n");
  expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
  const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
  expect(run.steps[1].setup_failed).toBe(true);
  expect(run.step_exit_codes).toEqual([0, null, 0]);
  const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
  expect(failure).toContain("QUALITY_TEST_BINARY='chosen-quality' must be an absolute path");
  expect(failure).toContain("//packages/envoy/step2:quality");
  expect(existsSync(join(out, "step-2.log"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});

for (const qualitySuffix of ["/", "/."]) {
  stepGate.test(`refuses a Quality executable override ending in ${qualitySuffix}`, async () => {
    const { exitCode, root, out, remote } = await runJobSteps({
      fixtureFault: "absolute-quality-override",
      qualitySuffix,
    });
    const executable = join(root, "packages/envoy/step2/chosen-quality");
    expect(existsSync(executable)).toBe(true);
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-commands"), "utf8")).toBe("mod\ntest\nmod\ntest\n");
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps[1].setup_failed).toBe(true);
    expect(run.step_exit_codes).toEqual([0, null, 0]);
    const error = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(error).toContain(`QUALITY_TEST_BINARY='${executable}${qualitySuffix}'`);
    expect(existsSync(join(out, "step-2.log"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  });
}

for (const [name, fixtureFault, fixturePath] of [
  [
    "uses a valid executable override for inventory and execution",
    "valid-override",
    "chosen-legion",
  ],
  [
    "uses an absolute Quality override for inventory and execution",
    "absolute-quality-override",
    "packages/envoy/step2/chosen-quality",
  ],
] as const) {
  stepGate.test(name, async () => {
    const { exitCode, root, remote } = await runJobSteps({ fixtureFault });
    expect(exitCode).toBe(0);
    const chosen = join(root, fixturePath);
    expect(readFileSync(join(root, "step2-fixture"), "utf8")).toBe(
      `inventory\t${chosen}\nexecution\t${chosen}\n`
    );
    expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toContain("2\tTestStep2\tPASS\t");
  });
}
