import { expect, test } from "bun:test";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { timeLeft } from "@legion/test-fixtures/wait";
import { OWNER_CASES_ARMS, OwnerCases } from "../owner-cases-contracts";
import {
  FAMILIES,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
  SEPARATE_POD_KINDS,
} from "../scored-runs-contracts";
import { SCORED_SCENARIOS } from "../scored-scenarios";
import { SCRIPT_RUN } from "../test-limit";
import { OWNER_CASE_NAMES, ownerCaseNames } from "./run-fields";
import {
  BATCH_SCENARIOS,
  FORWARD_WORLDS,
  OWNER_CASES,
  runFields,
  scoredRunScenario,
} from "./run-names";

test("run-fields.ts reads the owner cases that the contracts read, and loads only the run-name tables", () => {
  expect(OWNER_CASE_NAMES).toEqual(OWNER_CASES.map((kase) => kase.case));
  const loaded = spawnWithin(
    { part: "run-fields.ts", boundMs: Math.min(SCRIPT_RUN.boundMs, Math.floor(timeLeft())) },
    [
      process.execPath,
      "-e",
      `import ${JSON.stringify(path.join(import.meta.dir, "run-fields.ts"))}; console.log(JSON.stringify(Object.keys(require.cache)));`,
    ],
    { env: process.env }
  );
  expect(loaded.stderr.toString()).toBe("");
  expect(
    (JSON.parse(loaded.stdout.toString()) as string[]).map((file) => path.basename(file)).toSorted()
  ).toEqual(["run-fields.ts", "run-name-parts.ts", "scored-scenarios.ts"]);
}, 5_000);

test("run-fields.ts refuses each owner case list whose names the contracts refuse", () => {
  const valid = OWNER_CASES[0];
  const malformedIssue = valid.issue.replace("-", "");
  expect(ownerCaseNames("valid", [valid])).toEqual([valid.case]);
  for (const list of [
    {},
    [],
    [valid, valid],
    [null],
    [{ ...valid, case: undefined }],
    [{ ...valid, case: "" }],
    [{ ...valid, case: "made-up" }],
    [{ ...valid, case: "Madeup" }],
    [{ ...valid, case: "9lives" }],
    [{ ...valid, case: "different" }],
    [{ ...valid, issue: malformedIssue, plans: [malformedIssue, ...valid.plans.slice(1)] }],
    [{ ...valid, set: "unrecognized" }],
  ]) {
    expect(() => OwnerCases.parse(list)).toThrow();
    expect(() => ownerCaseNames("refused", list)).toThrow("refused");
  }
  const b3 = { issue: "INFRA-493", set: "b3" };
  expect(() => ownerCaseNames("refused", [{ ...b3, case: "different" }])).toThrow(
    "the case of INFRA-493 in b3 is named infra493b3"
  );
  expect(ownerCaseNames("valid", [{ ...b3, case: "infra493b3" }])).toEqual(["infra493b3"]);
}, 5_000);

test("runFields reads back the parts of each name that the scenario and case tables make, and refuses the rest", () => {
  const tables: Record<string, readonly string[]> = {
    "owner-walk": OWNER_WALK_KINDS.flatMap((kind) =>
      OWNER_WALK_FORMS.flatMap((form) => FAMILIES.map((family) => `${kind}-${form}-${family}`))
    ),
    "owner-cases": OWNER_CASES.flatMap((kase) =>
      OWNER_CASES_ARMS.flatMap((arm) => FAMILIES.map((family) => `${kase.case}-${arm}-${family}`))
    ),
    "separate-pod": SEPARATE_POD_KINDS,
    "controller-p0": FAMILIES,
    ...FORWARD_WORLDS,
  };
  let names = 0;
  for (const scenario of [...BATCH_SCENARIOS, ...SCORED_SCENARIOS]) {
    expect(runFields(`${scenario}-ctl`)).toBeUndefined();
    expect(runFields(`frobnicate-${scenario}-ctl-7`)).toBeUndefined();
    const cases = tables[scenario];
    if (cases === undefined) {
      expect(runFields(`${scenario}-ctl-x-7`)).toEqual({
        scenario,
        case: "",
        label: "ctl-x",
        n: 7,
      });
      continue;
    }
    expect(runFields(`${scenario}-nocase-ctl-7`)).toEqual({
      scenario,
      case: undefined,
      label: "nocase-ctl",
      n: 7,
    });
    for (const kase of cases) {
      expect(runFields(`${scenario}-${kase}-ctl-x-7`)).toEqual({
        scenario,
        case: kase,
        label: "ctl-x",
        n: 7,
      });
      expect(runFields(`${scenario}-${kase}-7`)).toEqual({
        scenario,
        case: undefined,
        label: kase,
        n: 7,
      });
      names += 1;
    }
  }
  expect(names).toBeGreaterThan(OWNER_CASES.length);
}, 5_000);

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
test("forward run names carry the selected world", () => {
  expect(runFields("forward-only-retro-defect-ctl-main-texts-3")).toEqual({
    scenario: "forward-only",
    case: "retro-defect",
    label: "ctl-main-texts",
    n: 3,
  });
  expect(runFields("forward-only-word-test-new-ctl-review-return-25")).toEqual({
    scenario: "forward-only",
    case: "word-test-new",
    label: "ctl-review-return",
    n: 25,
  });
  const archived = "forward-owner-request-after-signoff-ctl-main-texts-1";
  expect(scoredRunScenario(archived)).toBe("forward-owner");
  expect(runFields(archived)?.case).toBe("request-after-signoff");
  expect(FORWARD_WORLDS["forward-owner"]).toEqual([]);
  for (const [scenario, worlds] of Object.entries(FORWARD_WORLDS))
    for (const world of worlds)
      expect(runFields(`${scenario}-${world}-ctl-word-tests-1`)).toEqual({
        scenario,
        case: world,
        label: "ctl-word-tests",
        n: 1,
      });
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
    { part: "run-names.ts", boundMs: Math.min(SCRIPT_RUN.boundMs, Math.floor(timeLeft())) },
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
      stderr:
        "usage: run-names.ts fields <name> | scenario <name> | forward-world <scenario> <world>\n",
    });
});

test("forward-world accepts active fixtures and refuses retired ones", () => {
  expect(cli("forward-world", "forward-only", "retro-defect").code).toBe(0);
  expect(cli("forward-world", "forward-only", "merge-defect").code).toBe(1);
  expect(cli("forward-world", "forward-owner", "request-after-signoff").code).toBe(1);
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
