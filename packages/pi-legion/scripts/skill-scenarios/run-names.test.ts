// First: the tests' case list, before anything that reads a list (owner-cases-fixture.ts).
import "./owner-cases-fixture";
import { expect, setDefaultTimeout, test } from "bun:test";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import {
  rowScenario,
  runFields,
  SCORED_SCENARIOS,
  scoredRunScenario,
  scoredScenario,
} from "./run-names";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";

// The CLI row runs run-names.ts as a bun process of its own, a start a loaded machine stretches:
// each test gets the limit test-limit.ts computes from the bounds of what it waits for.
setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "run-names.ts" }));

// Catches: a reader of run names that knows some scenarios' cases and not others', that takes a
// case's prefix for the case (`nochange` of `nochange-block`), or that reads a label with a hyphen
// as two fields.
test("runFields reads each scenario's name, its case when it carries one, and a label with hyphens", () => {
  expect(runFields("tester-proof-ablate-head-12")).toEqual({
    scenario: "tester-proof",
    case: "",
    label: "ablate-head",
    n: 12,
  });
  expect(runFields("askgate-nochange-block-on-1")).toEqual({
    scenario: "askgate",
    case: "nochange-block",
    label: "on",
    n: 1,
  });
  expect(runFields("owner-walk-root-B-claude-ctl-d-3")).toEqual({
    scenario: "owner-walk",
    case: "root-B-claude",
    label: "ctl-d",
    n: 3,
  });
});

test("controller-p0 is a scored scenario whose run names carry the model family", () => {
  expect(SCORED_SCENARIOS).toContain("controller-p0");
  expect(runFields("controller-p0-claude-head-1")).toEqual({
    scenario: "controller-p0",
    case: "claude",
    label: "head",
    n: 1,
  });
  expect(runFields("controller-p0-gpt-base-step3-1")).toEqual({
    scenario: "controller-p0",
    case: "gpt",
    label: "base-step3",
    n: 1,
  });
});

// Catches: a name of a scenario of cases that names none read as a run of the scenario
// `<scenario>-<label>` (score.ts then skips it with nothing said), and a name of no scenario read
// as one.
test("runFields says a cased scenario's name names no case, and reads no unknown scenario", () => {
  expect(runFields("askgate-on-1")).toEqual({
    scenario: "askgate",
    case: undefined,
    label: "on",
    n: 1,
  });
  expect(runFields("owner-walk-root-Z-claude-head-1")?.case).toBeUndefined();
  expect(runFields("frobnicate-head-1")).toBeUndefined();
  expect(runFields("tester-proof-head")).toBeUndefined();
  expect(runFields("askgate-facts--1")).toEqual({
    scenario: "askgate",
    case: undefined,
    label: "facts-",
    n: 1,
  });
});

// Catches: a row counted under one scenario and its rig errors under another.
test("rowScenario counts a run with a case under <scenario>:<case>, and one with none under its scenario", () => {
  const fields = (name: string) => {
    const read = runFields(name);
    if (read === undefined) throw new Error(`${name} is no run name`);
    return read;
  };
  expect(rowScenario(fields("askgate-nochange-block-on-1"))).toBe("askgate:nochange-block");
  expect(rowScenario(fields("askgate-facts-on-1"))).toBe("askgate:facts");
  expect(rowScenario(fields("tester-proof-head-1"))).toBe("tester-proof");
  expect(rowScenario(fields("owner-walk-root-B-claude-head-1"))).toBe("owner-walk:root-B-claude");
});

/** run-names.ts's command line with ARGS: its exit code and output. */
function cli(...args: string[]) {
  const result = spawnWithin(
    { ...SCRIPT_RUN, part: "run-names.ts" },
    [process.execPath, path.join(import.meta.dir, "run-names.ts"), ...args],
    { env: process.env }
  );
  return {
    code: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

// Catches: a run name rig.sh makes that this grammar reads as other fields than rig.sh meant (under
// case nochange the label block-x reads as case nochange-block and label x). rig.sh's run_name
// reads each name it makes through this CLI, so the grammar has this one home.
test("`run-names.ts fields <name>` prints the name's fields as JSON, a case that names none as null, and null for no run", () => {
  expect(cli("fields", "askgate-nochange-block-x-1")).toEqual({
    code: 0,
    stdout: '{"scenario":"askgate","case":"nochange-block","label":"x","n":1}\n',
    stderr: "",
  });
  expect(cli("fields", "askgate-on-1").stdout).toBe(
    '{"scenario":"askgate","case":null,"label":"on","n":1}\n'
  );
  expect(cli("fields", "tester-proof-ablate-head-12").stdout).toBe(
    '{"scenario":"tester-proof","case":"","label":"ablate-head","n":12}\n'
  );
  expect(cli("fields", "frobnicate-head-1")).toEqual({ code: 0, stdout: "null\n", stderr: "" });
  for (const args of [[], ["fields"], ["names", "askgate-on-1"], ["fields", "a-1", "b-2"]])
    expect(cli(...args)).toEqual({
      code: 2,
      stdout: "",
      stderr: "usage: run-names.ts fields <name> | scenario <name> | scored [<scenario>]\n",
    });
});

// Catches: a scored run whose scenario is read by a branch that takes owner-walk for a name it does
// not know, so a third scenario's run, or a batch scenario's, is written and scored as owner-walk's;
// and a table of the scored scenarios that rig.sh and scored-job.sh read otherwise than score.ts.
test("one helper names a scored run's scenario and refuses any other name, and one table gives each scored scenario's facts", () => {
  expect(scoredRunScenario("owner-walk-root-B-claude-head-1")).toBe("owner-walk");
  expect(scoredRunScenario("owner-cases-infra5690-h-claude-head-2")).toBe("owner-cases");
  expect(scoredRunScenario("controller-p0-gpt-base-step3-1")).toBe("controller-p0");
  for (const name of [
    "owner-planning-infra5690-h-claude-head-1",
    "askgate-facts-on-1",
    "owner-walk-root-Z-claude-head-1",
    "owner-cases-head-1",
  ])
    expect(() => scoredRunScenario(name)).toThrow(
      `${name} is no scored run's name: a scored run is <scenario>-<case>-<label>-<n>, its scenario one of owner-walk, owner-cases, controller-p0`
    );
  expect(() => scoredScenario("owner-planning")).toThrow(
    "owner-planning is no scored scenario; the scored scenarios are owner-walk, owner-cases, controller-p0"
  );

  expect(cli("scored")).toEqual({
    code: 0,
    stdout: "owner-walk\nowner-cases\ncontroller-p0\n",
    stderr: "",
  });
  expect(cli("scored", "owner-cases")).toEqual({
    code: 0,
    stdout: "SKILL_SCENARIOS_OWNER_CASES_CASE owner-cases.ts owner_cases_cell yes\n",
    stderr: "",
  });
  expect(cli("scored", "controller-p0").stdout).toBe(
    "SKILL_SCENARIOS_FAMILY controller-p0.ts controller_p0_cell no\n"
  );
  expect(cli("scenario", "owner-cases-infra5690-h-claude-head-2")).toEqual({
    code: 0,
    stdout: "owner-cases\n",
    stderr: "",
  });
  for (const args of [
    ["scored", "owner-planning"],
    ["scenario", "owner-planning-infra5690-h-claude-head-1"],
  ]) {
    const refused = cli(...args);
    expect({ code: refused.code, stdout: refused.stdout }).toEqual({ code: 1, stdout: "" });
    expect(refused.stderr).toStartWith("run-names.ts: owner-planning");
  }
});
