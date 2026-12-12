import { expect, setDefaultTimeout, test } from "bun:test";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { FORWARD_WORLDS, rowScenario, runFields, scoredRunScenario } from "./run-names";
import { SCORED_SCENARIOS } from "./scored-scenarios";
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
  expect(runFields("reviewer-own-head-no-tester-ablate-head-2")).toEqual({
    scenario: "reviewer-own-head",
    case: "no-tester",
    label: "ablate-head",
    n: 2,
  });
  expect(runFields("fix-judge-unrelated-test-ctl-red-4")).toEqual({
    scenario: "fix-judge",
    case: "unrelated-test",
    label: "ctl-red",
    n: 4,
  });
  // A heads scenario's own world, which names no case, beside its worlds that do.
  expect(runFields("architect-pass-and-fail-head-1")).toEqual({
    scenario: "architect-pass-and-fail",
    case: "",
    label: "head",
    n: 1,
  });
  expect(runFields("architect-pass-and-fail-no-verdict-fail-head-1")).toEqual({
    scenario: "architect-pass-and-fail",
    case: "no-verdict-fail",
    label: "head",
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

// Catches: a forward run's name, `<scenario>-<world>-<label>-<n>`, read as another world or label
// (a world and a control label each hold hyphens), or as no run, which rig.sh's run_name then
// refuses for every forward run.
test("forward-only and forward-owner are scored scenarios whose run names carry the world", () => {
  expect(SCORED_SCENARIOS).toContain("forward-only");
  expect(SCORED_SCENARIOS).toContain("forward-owner");
  expect(runFields("forward-only-retro-defect-ctl-main-texts-3")).toEqual({
    scenario: "forward-only",
    case: "retro-defect",
    label: "ctl-main-texts",
    n: 3,
  });
  expect(runFields("forward-owner-request-after-signoff-ctl-accept-return-25")).toEqual({
    scenario: "forward-owner",
    case: "request-after-signoff",
    label: "ctl-accept-return",
    n: 25,
  });
  for (const [scenario, worlds] of Object.entries(FORWARD_WORLDS))
    for (const world of worlds)
      expect(runFields(`${scenario}-${world}-ctl-word-tests-1`)).toEqual({
        scenario,
        case: world,
        label: "ctl-word-tests",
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
  expect(runFields("reviewer-own-head-head-1")).toEqual({
    scenario: "reviewer-own-head",
    case: undefined,
    label: "head",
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
  expect(rowScenario(fields("reviewer-pass-and-fail-head-1"))).toBe("reviewer-pass-and-fail");
  expect(rowScenario(fields("reviewer-own-head-head-1"))).toBe("reviewer-own-head");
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
  // A heads scenario's own world names the case "", which rig.sh's run_name gives it, not null.
  expect(cli("fields", "architect-pass-and-fail-head-1").stdout).toBe(
    '{"scenario":"architect-pass-and-fail","case":"","label":"head","n":1}\n'
  );
  expect(cli("fields", "reviewer-own-head-head-1").stdout).toBe(
    '{"scenario":"reviewer-own-head","case":null,"label":"head","n":1}\n'
  );
  expect(cli("fields", "frobnicate-head-1")).toEqual({ code: 0, stdout: "null\n", stderr: "" });
  for (const args of [
    [],
    ["fields"],
    ["names", "askgate-on-1"],
    ["fields", "a-1", "b-2"],
    ["scored", "owner-cases"],
  ])
    expect(cli(...args)).toEqual({
      code: 2,
      stdout: "",
      stderr: "usage: run-names.ts fields <name> | scenario <name>\n",
    });
});

// Catches: a scored run whose scenario is read by a branch that takes owner-walk for a name it does
// not know, so a third scenario's run, or a batch scenario's, is written and scored as owner-walk's.
test("one helper names a scored run's scenario and refuses any other name", () => {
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
      `${name} is no scored run's name: a scored run is <scenario>-<case>-<label>-<n>, its scenario one of owner-walk, owner-cases, separate-pod, controller-p0`
    );
  expect(cli("scenario", "owner-cases-infra5690-h-claude-head-2")).toEqual({
    code: 0,
    stdout: "owner-cases\n",
    stderr: "",
  });
  const refused = cli("scenario", "owner-planning-infra5690-h-claude-head-1");
  expect({ code: refused.code, stdout: refused.stdout }).toEqual({ code: 1, stdout: "" });
  expect(refused.stderr).toStartWith("run-names.ts: owner-planning");
});
