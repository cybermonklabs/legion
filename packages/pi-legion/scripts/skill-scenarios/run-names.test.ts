import { expect, setDefaultTimeout, test } from "bun:test";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { FORWARD_WORLDS, runFields, scoredRunScenario } from "./run-names";
import { fileRowLimit, SCRIPT_RUN } from "./test-limit";
import { TOOL_GUIDANCE_CASES, toolGuidanceRunName } from "./tool-guidance-contracts";

setDefaultTimeout(fileRowLimit({ ...SCRIPT_RUN, part: "run-names.ts" }));

test("runFields reads each scenario's name, its case when it carries one, and a label with hyphens", () => {
  expect(runFields("tester-proof-ablate-head-12")).toEqual({
    scenario: "tester-proof",
    case: "",
    label: "ablate-head",
    n: 12,
  });
  expect(runFields("owner-walk-root-B-claude-ctl-d-3")).toEqual({
    scenario: "owner-walk",
    case: "root-B-claude",
    label: "ctl-d",
    n: 3,
  });
});

// If this test fails because it is brittle, delete it.
test("controller-p0 is a scored scenario whose run names carry the model family", () => {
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

// If this test fails because it is brittle, delete it.
test("forward-only and forward-owner are scored scenarios whose run names carry the world", () => {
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

test("tool-guidance is a scored scenario whose run names carry the case, in the contracts' name form", () => {
  expect(runFields("tool-guidance-c3rev-head-1")).toEqual({
    scenario: "tool-guidance",
    case: "c3rev",
    label: "head",
    n: 1,
  });
  for (const kase of TOOL_GUIDANCE_CASES)
    expect(runFields(toolGuidanceRunName(kase, "ctl-c3rev", 5))).toEqual({
      scenario: "tool-guidance",
      case: kase,
      label: "ctl-c3rev",
      n: 5,
    });
  expect(runFields("tool-guidance-c9x-head-1")?.case).toBeUndefined();
  expect(scoredRunScenario("tool-guidance-c5approve-base-2")).toBe("tool-guidance");
});

test("runFields says a cased scenario's name names no case, and reads no unknown scenario", () => {
  expect(runFields("controller-p0-head-1")).toEqual({
    scenario: "controller-p0",
    case: undefined,
    label: "head",
    n: 1,
  });
  expect(runFields("owner-walk-root-Z-claude-head-1")?.case).toBeUndefined();
  expect(runFields("frobnicate-head-1")).toBeUndefined();
  expect(runFields("tester-proof-head")).toBeUndefined();
  expect(runFields("controller-p0-claude--1")).toEqual({
    scenario: "controller-p0",
    case: undefined,
    label: "claude-",
    n: 1,
  });
});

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

// If this test fails because it is brittle, delete it.
test("`run-names.ts fields <name>` prints the name's fields as JSON, a case that names none as null, and null for no run", () => {
  expect(cli("fields", "controller-p0-claude-x-1")).toEqual({
    code: 0,
    stdout: '{"scenario":"controller-p0","case":"claude","label":"x","n":1}\n',
    stderr: "",
  });
  expect(cli("fields", "controller-p0-head-1").stdout).toBe(
    '{"scenario":"controller-p0","case":null,"label":"head","n":1}\n'
  );
  expect(cli("fields", "tester-proof-ablate-head-12").stdout).toBe(
    '{"scenario":"tester-proof","case":"","label":"ablate-head","n":12}\n'
  );
  expect(cli("fields", "frobnicate-head-1")).toEqual({ code: 0, stdout: "null\n", stderr: "" });
  for (const args of [
    [],
    ["fields"],
    ["names", "controller-p0-head-1"],
    ["fields", "a-1", "b-2"],
    ["scored", "owner-cases"],
  ])
    expect(cli(...args)).toEqual({
      code: 2,
      stdout: "",
      stderr: "usage: run-names.ts fields <name> | scenario <name>\n",
    });
});

test("one helper names a scored run's scenario and refuses any other name", () => {
  expect(scoredRunScenario("owner-walk-root-B-claude-head-1")).toBe("owner-walk");
  expect(scoredRunScenario("owner-cases-infra5690-h-claude-head-2")).toBe("owner-cases");
  expect(scoredRunScenario("controller-p0-gpt-base-step3-1")).toBe("controller-p0");
  for (const name of [
    "owner-planning-infra5690-h-claude-head-1",
    "tester-proof-head-1",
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
