import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { SCORED, SCORED_SCENARIOS, scoredScenario } from "./scored-scenarios";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// The CLI rows run scored-scenarios.ts and scored-job.sh as processes of their own, a start a
// loaded machine stretches: each test gets the limit test-limit.ts computes from the bounds of
// what it waits for.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "scored-scenarios.ts" }));

const here = import.meta.dir;
/** ARGV, a program and its arguments, run within WAIT's bound with the caller's PATH and bun's
 * directory on it: its exit code and output. */
function run(argv: string[], wait = "scored-scenarios.ts") {
  const result = spawnWithin({ ...SCRIPT_RUN, part: wait }, argv, {
    env: { PATH: `${path.dirname(process.execPath)}:${process.env.PATH ?? ""}` },
  });
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}
const cli = (...args: string[]) =>
  run([process.execPath, path.join(here, "scored-scenarios.ts"), ...args]);

// Catches: a scenario that is none taken for a scored one, and a row whose facts the shell reads in
// another order than it names them, or under another word than `yes`, `no` or `-`.
test("the table refuses a scenario that is none, and its command line prints the facts the shell names, in its order", () => {
  expect(() => scoredScenario("owner-planning")).toThrow(
    "owner-planning is no scored scenario; the scored scenarios are owner-walk, owner-cases, controller-p0"
  );
  expect(cli()).toEqual({
    code: 0,
    stdout: "owner-walk\nowner-cases\ncontroller-p0\n",
    stderr: "",
  });
  expect(cli("owner-cases", "caseVariable", "casesTool", "group", "job")).toEqual({
    code: 0,
    stdout: "SKILL_SCENARIOS_OWNER_CASES_CASE owner-cases.ts arm owner_cases\n",
    stderr: "",
  });
  expect(cli("controller-p0", "gateway429", "group", "arms", "cell").stdout).toBe(
    "no - no controller_p0_cell\n"
  );
  const unknown = cli("owner-planning", "job");
  expect({ code: unknown.code, stdout: unknown.stdout }).toEqual({ code: 1, stdout: "" });
  expect(unknown.stderr).toStartWith(
    "scored-scenarios.ts: owner-planning is no scored scenario; the scored scenarios are"
  );
  for (const args of [["owner-cases"], ["owner-cases", "panels"]]) {
    const refused = cli(...args);
    expect({ args, code: refused.code, stdout: refused.stdout }).toEqual({
      args,
      code: 2,
      stdout: "",
    });
    expect(refused.stderr).toStartWith("usage: scored-scenarios.ts [<scenario> <fact>...]");
  }
});

// Catches: a row that names a case reader, a cell command or a cases tool the rig does not have,
// or a Job whose steps of a scenario are missing, so the scenario would take no steps or another's.
test("each function and tool a row names is where the rig and the Job read it", () => {
  const shell = (file: string) => readFileSync(path.join(here, file), "utf8");
  const defined = (text: string, name: string) => new RegExp(`^${name}\\(\\) \\{`, "m").test(text);
  const rig = `${shell("rig.sh")}\n${shell("owner-cases.sh")}`;
  const job = shell("scored-job.sh");
  const steps = /^job_steps=\(([^)]*)\)$/m.exec(job)?.[1]?.split(" ") ?? [];
  expect(steps.length).toBeGreaterThan(0);
  for (const scenario of SCORED_SCENARIOS) {
    const row = SCORED[scoredScenario(scenario)];
    const missing = [
      ...[row.caseReader, row.cell].filter((name) => !defined(rig, name)),
      ...steps.map((step) => `${row.job}_${step}`).filter((name) => !defined(job, name)),
      ...(existsSync(path.join(here, row.casesTool)) ? [] : [row.casesTool]),
    ];
    expect({ scenario, missing }).toEqual({ scenario, missing: [] });
  }
});

// Catches: a Job that takes a scenario's steps from its name rather than from its row, or that
// starts a scenario the table has no row of.
test("scored-job.sh runs each scored scenario's own steps, from its row, and refuses a scenario that is none", () => {
  const job = (...args: string[]) =>
    run(["bash", path.join(here, "scored-job.sh"), ...args], "scored-job.sh");
  for (const [scenario, groups] of [
    ["owner-walk", "the label group 'nogroup' is none of head, controls and strict"],
    ["owner-cases", "the label group 'nogroup' is none of head, controls and all"],
    ["controller-p0", "controller-p0 runs the label group pair, not 'nogroup'"],
  ] as const)
    expect({ scenario, ...job(scenario, "nogroup") }).toEqual({
      scenario,
      code: 2,
      stdout: "",
      stderr: `scored-job: ${groups}\n`,
    });
  const none = job("owner-planning", "head");
  expect({ code: none.code, stdout: none.stdout }).toEqual({ code: 2, stdout: "" });
  expect(none.stderr).toStartWith(
    "scored-job: owner-planning is no scenario a Job runs: scored-scenarios.ts: owner-planning is no scored scenario"
  );
});
