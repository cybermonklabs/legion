import { expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { SCORED, SCORED_SCENARIOS, scoredScenario } from "./scored-scenarios";
import { SCRIPT_RUN } from "./test-limit";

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
    "owner-planning is no scored scenario; the scored scenarios are owner-walk, owner-cases, separate-pod, controller-p0, forward-only, forward-owner"
  );
  expect(cli()).toEqual({
    code: 0,
    stdout: "owner-walk\nowner-cases\nseparate-pod\ncontroller-p0\nforward-only\nforward-owner\n",
    stderr: "",
  });
  expect(cli("owner-cases", "caseVariable", "casesTool", "group", "job", "labelFeatures")).toEqual({
    code: 0,
    stdout: "SKILL_SCENARIOS_OWNER_CASES_CASE owner-cases.ts arm owner_cases yes\n",
    stderr: "",
  });
  expect(cli("controller-p0", "gateway429", "group", "arms", "cell", "run", "quota").stdout).toBe(
    "no - no controller_p0_cell run_controller_p0 eligible\n"
  );
  for (const scenario of ["forward-only", "forward-owner"])
    expect(cli(scenario, "caseVariable", "casesTool", "cell", "job", "run").stdout).toBe(
      "SKILL_SCENARIOS_FORWARD_WORLD - - - run_forward\n"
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

// Catches: a row that names a case reader, a run function, a cell command or a cases tool the rig
// does not have, or a Job whose steps of a scenario are missing, so the scenario would take no
// steps or another's.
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
      ...[row.caseReader, row.run, row.cell ?? "cmd_forward_cell"].filter(
        (name) => !defined(rig, name)
      ),
      ...(row.job === null ? ["forward_job"] : steps.map((step) => `${row.job}_${step}`)).filter(
        (name) => !defined(job, name)
      ),
      ...(existsSync(path.join(here, row.casesTool ?? "case-world.ts"))
        ? []
        : [row.casesTool ?? "case-world.ts"]),
    ];
    expect({ scenario, missing }).toEqual({ scenario, missing: [] });
  }
});

// Catches: a row whose quota names a way of counting a cell's runs the rig has none of, which the
// batch and the store's check would count by whichever way their branch fell to, and a rig that
// reads such a row rather than refusing it.
test("each row names a way the rig counts its quota by, and the rig refuses a row that names none", () => {
  const rig = scriptFunctions(path.join(here, "rig.sh"));
  /** rig.sh's scored_scenario of SCENARIO, with STUB above the call, then the quota it read. */
  const quota = (scenario: string, stub = "") =>
    run(
      [
        "bash",
        "-c",
        [
          rig("fail"),
          rig("scored_scenario"),
          stub,
          "here=$1 bun_bin=$3",
          'scored_scenario "$2"',
          'printf "%s\\n" "$quota"',
        ].join("\n"),
        "-",
        here,
        scenario,
        // scored_scenario starts `$bun_bin`, which rig.sh sets at its top and this script does not
        // run: the Bun that runs this file, or the stand-in `bun` above the call where one is given.
        stub === "" ? process.execPath : "bun",
      ],
      "rig.sh scored_scenario"
    );
  for (const scenario of SCORED_SCENARIOS)
    expect({ scenario, ...quota(scenario) }).toEqual({
      scenario,
      code: 0,
      stdout: `${SCORED[scoredScenario(scenario)].quota}\n`,
      stderr: "",
    });
  // A table whose row names another word, the facts scored_scenario asks for in its order.
  const other = quota(
    "owner-walk",
    'bun() { echo "SKILL_SCENARIOS_OWNER_WALK_CASE owner_walk_case run_owner_walk owner_walk_cell outcome no no no"; }'
  );
  expect(other).toEqual({
    code: 1,
    stdout: "",
    stderr:
      "skill-scenarios: owner-walk's row of scored-scenarios.ts counts its quota by 'outcome', which is neither scored nor eligible\n",
  });
});

// Catches: a Job that takes a scenario's steps from its name rather than from its row, or that
// starts a scenario the table has no row of.
test("scored-job.sh runs each scored scenario's own steps, from its row, and refuses a scenario that is none", () => {
  const job = (...args: string[]) =>
    run(["bash", path.join(here, "scored-job.sh"), ...args], "scored-job.sh");
  for (const [scenario, groups] of [
    ["owner-walk", "the label group 'nogroup' is none of head and controls"],
    ["owner-cases", "the label group 'nogroup' is none of head, controls and all"],
    ["separate-pod", "the label group 'nogroup' is none of head and controls"],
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
