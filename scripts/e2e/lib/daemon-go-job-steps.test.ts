import { expect } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { comparisonRef, createRunJobSteps } from "./daemon-go-job-steps-fixture";

const stepGate = hostGate({ programs: ["bash", "python3", "jq", "tee", "mkfifo"] });
const jqGate = hostGate({ programs: ["jq"] });
const reportScratch = temporaryDirectories("go-ci-only-report");
const ciOnlyReport = join(import.meta.dir, "daemon-go-ci-only-report.jq");
const comparisonBase = "b".repeat(40);
const runJobSteps = createRunJobSteps();

jqGate.test("renders the same CI-only reasons with or without a step prefix", () => {
  const file = join(reportScratch(), "run.json");
  const run = {
    ci_only: [
      {
        step: 3,
        test: "TestUnprovided",
        package: "./step3",
        targets: [
          {
            requires: {
              services: ["//bazel/clickhouse:replicas", "//bazel/clickhouse:replicas"],
              tags: ["requires-docker", "requires-userns", "another-tag"],
            },
          },
        ],
      },
    ],
  };
  writeFileSync(file, JSON.stringify(run));
  const message =
    "CI only, not run here: TestUnprovided in ./step3. This Job lacks Docker and " +
    "an unprivileged user namespace and the Bazel service //bazel/clickhouse:replicas and the Bazel tag another-tag.\n";
  for (const [withStep, prefix] of [
    [false, ""],
    [true, "Step 3: "],
  ] as const) {
    const rendered = Bun.spawnSync([
      "jq",
      "-r",
      "--argjson",
      "with_step",
      `${withStep}`,
      "-f",
      ciOnlyReport,
      file,
    ]);
    expect(rendered.exitCode).toBe(0);
    expect(rendered.stdout.toString()).toBe(prefix + message);
  }
});

for (const [kind, mergeBase, requestedBase, expectedBase, expectedKind] of [
  ["main", comparisonRef, undefined, "unset", "none"],
  ["branch", comparisonBase, undefined, comparisonBase, "unset"],
  ["explicit base", comparisonRef, comparisonBase, comparisonBase, "unset"],
] as const) {
  stepGate.test(`passes the ${kind} comparison setting only to the two Bazel callers`, async () => {
    const { exitCode, root } = await runJobSteps({ ref: comparisonRef, mergeBase, requestedBase });
    expect(exitCode).toBe(0);
    expect(readFileSync(join(root, "bazel-env"), "utf8")).toBe(
      `fixtures\t${expectedBase}\t${expectedKind}\nenvoy\t${expectedBase}\t${expectedKind}\n`
    );
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n");
  });
}

stepGate.test(
  "uses no comparison base and reports why even if fixture preparation fails",
  async () => {
    const complete = await runJobSteps({ ref: comparisonRef, mergeBase: null });
    expect(complete.exitCode).toBe(0);
    expect(complete.stderr).toContain("Bazel uses no comparison base");
    expect(readFileSync(join(complete.root, "bazel-env"), "utf8")).toBe(
      "fixtures\tunset\tnone\nenvoy\tunset\tnone\n"
    );
    expect(readFileSync(join(complete.root, "go-env"), "utf8")).toBe("1\tunset\tunset\n");

    const stopped = await runJobSteps({
      ref: comparisonRef,
      mergeBase: null,
      fixtureFailure: true,
    });
    expect(stopped.exitCode).toBe(3);
    expect(stopped.stderr).toMatch(
      /Bazel uses no comparison base[\s\S]+planted fixture builder failure/
    );
    expect(existsSync(join(stopped.root, "go-env"))).toBe(false);
  }
);

stepGate.test(
  "publishes completed steps' evidence without a verdict after losing a route",
  async () => {
    const { exitCode, stderr, root, out, remote } = await runJobSteps({
      routeDamage: "directory",
      ref: comparisonRef,
      mergeBase: null,
    });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    expect(existsSync(join(remote, "run.json"))).toBe(true);
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps).toMatchObject([
      { tests: ["TestStep1"] },
      { setup_failed: true, tests: ["TestStep2"] },
      { tests: ["TestStep3", "TestUnprovided"] },
    ]);
    expect(run.step_exit_codes).toEqual([0, null, 0]);
    expect(
      run.database_skip_checks.map((check: { observed: string } | null) => check?.observed ?? null)
    ).toEqual(["step-1.log", null, "step-3.log"]);
    expect(run.ci_only).toMatchObject([
      {
        test: "TestUnprovided",
        step: 3,
        package: "./step3",
        targets: [{ label: "//packages/envoy/step3:step_test" }],
      },
    ]);
    expect(run.fixture_notice).toContain("Bazel uses no comparison base");
    const summary = stderr;
    expect(summary).toContain(
      "The Job has no test verdict. Steps stopped by a setup error: step 2."
    );
    expect(summary).toContain(run.fixture_notice);
    expect(summary).toContain("Step 1: TestStep1 PASS in ./step1");
    expect(summary).toContain("Step 3: TestStep3 PASS in ./step3");
    expect(summary).toMatch(
      /Step 3: CI only, not run here: TestUnprovided in \.\/step3\.[^\n]*Docker[^\n]*unprivileged user namespace/
    );
    expect(summary).not.toMatch(/TestUnprovided NOT_RUN/);
    expect(summary).not.toContain("TestStep2");
    expect(readFileSync(join(remote, "step-1.log"), "utf8")).toContain('"Action":"pass"');
    expect(readFileSync(join(remote, "step-3.log"), "utf8")).toContain('"Action":"pass"');
    for (const n of [1, 3]) {
      expect(readFileSync(join(remote, `artifacts/step-${n}.txt`), "utf8")).toBe(
        `output from step ${n}\n`
      );
    }
    const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(failure).toContain(join(root, "scratch/fixtures/2.routes"));
    expect(failure).toContain("Is a directory");
    expect(existsSync(join(out, "step-2.verdict"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  }
);

for (const [name, routeDamage, reason] of [
  ["missing", "missing", "No such file or directory"],
  ["malformed", "{", "Expecting property name"],
] as const) {
  stepGate.test(`stops only the step with a ${name} route`, async () => {
    const { exitCode, root, remote } = await runJobSteps({ routeDamage });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).step_exit_codes).toEqual([
      0,
      null,
      0,
    ]);
    const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(failure).toContain(join(root, "scratch/fixtures/2.routes"));
    expect(failure).toContain(reason);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  });
}
