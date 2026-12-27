// The tests' own case list of owner-cases, testdata/owner-cases.json, which they plant and name
// their cases from, so a change of the scenario's list, worlds/owner-cases/cases.json, changes no
// test. packages/pi-legion/.env.test sets SKILL_SCENARIOS_OWNER_CASES_LIST, the variable the case
// list's readers take its path from (run-names.ts OWNER_CASES, owner-cases.sh owner_cases_entry),
// to it in the environment `bun test` starts with, which a test's own process and each process it
// starts with no environment of its own read. A test that starts a process with an environment of
// its own gives it this path. Beside it are the tests' lists of the five cases of B3 and of the six
// cases of split, each after one case of the twelve, which a test gives a process it starts in
// place of the tests' list, so that the twelve's and B2's run counts stay that list's; the planted
// feature records; and the fields of a scored owner-cases row that the tests share.
import path from "node:path";

/** The tests' case list. */
export const OWNER_CASES_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases.json");
/** The tests' list of the five cases of B3, preceded by one case of the twelve whose runs supply
 * a scored row where B3 does not run. A child process reads it as SKILL_SCENARIOS_OWNER_CASES_LIST. */
export const OWNER_CASES_B3_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases-b3.json");
/** The tests' list of the six cases of split, with the turn's own links of each, after infra5690 of
 * the twelve, and with planted served commits: a process a test starts reads it as
 * SKILL_SCENARIOS_OWNER_CASES_LIST. */
export const OWNER_CASES_SPLIT_FIXTURE = path.join(
  import.meta.dir,
  "testdata",
  "owner-cases-split.json"
);

/** A planted label record, not the features of this repository's head. */
export const LABEL_FEATURES_FIXTURE = {
  labelCommit: "a".repeat(40),
  labelTree: "a".repeat(40),
  features: {
    stepAgents: { present: false, evidence: "planted plan-check: 409 keyed step" },
    joinedSteps: { present: false, evidence: "planted plan-check: 409 joined step" },
    manyTasks: {
      present: false,
      evidence: "planted plan-check: 409 two tasks",
      needs: { present: null, evidence: "not probed: the label refuses several tasks" },
    },
    subOwners: {
      present: false,
      evidence: "planted plan-check: 409 owner; no composer",
      plan: { present: false, evidence: "planted plan-check: 409 owner" },
      composer: { present: false, evidence: "planted prompts: no ComposeSubOwner" },
      launch: {
        present: null,
        evidence: "not probed: the label's plan-check refuses a task's owner",
      },
    },
    roles: { present: false, launchable: false, evidence: "planted daemon: no repository roles" },
    attestation: {
      present: false,
      rule: "planted plan-check: 200 implementer alone",
      sentences: [],
      stepRoles: null,
      steps: null,
      evidence:
        "planted launch: no attestation sentence; the step roles and the attesting steps were not probed",
    },
  },
};

/** A run's feature fields: its label's record, and the original source head's, which alone decides
 * the sets that apply. */
export const RUN_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  sourceFeatures: LABEL_FEATURES_FIXTURE,
};

/** A planted label record whose daemon declares DeploymentRolesFragment and whose owner's launch
 * tells the owner a role file of its workspace: the record of a source head at which B3 runs
 * (owner-cases.ts ownerCasesSet). */
export const ROLES_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  features: {
    ...LABEL_FEATURES_FIXTURE.features,
    roles: {
      present: true,
      launchable: true,
      evidence:
        "planted daemon: DeploymentRolesFragment; launch of an owner whose workspace holds .legion/roles/zqprobedrole.md -> its prompt names zqprobedrole (testing)",
    },
  },
};

/** A planted label record whose daemon declares DeploymentRolesFragment and whose owner's launch
 * tells the owner no role file of its workspace: the record of a source head that calls for B3 and
 * does not run it (owner-cases.ts ownerCasesSet). */
export const UNLAUNCHED_ROLES_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  features: {
    ...LABEL_FEATURES_FIXTURE.features,
    roles: {
      present: true,
      launchable: false,
      evidence: "planted: its prompt does not name zqprobedrole (testing)",
    },
  },
};

/** A planted label record that holds sub-owners, whose plan check takes a task's owner and whose
 * launch refuses a sub-owner's request: the record of a source head at which no set runs
 * (owner-cases.ts ownerCasesSet). */
export const SUB_OWNERS_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  features: {
    ...LABEL_FEATURES_FIXTURE.features,
    subOwners: {
      ...LABEL_FEATURES_FIXTURE.features.subOwners,
      present: true,
      plan: { present: true, evidence: "planted plan-check: 200 owner" },
      launch: {
        present: false,
        evidence:
          'launch of the sub-owner of task rig-a, owner architect -> exit 1: rig_launch_test.go:56: json: unknown field "task"',
      },
    },
  },
};

/** A planted label record that holds sub-owners and whose launch composes a sub-owner's: the record
 * of a source head at which each set runs as its own features say, and a run starts the sub-owners
 * its owner's plan names (owner-cases-run.ts). */
export const LAUNCHED_SUB_OWNERS_FEATURES_FIXTURE = {
  ...SUB_OWNERS_FEATURES_FIXTURE,
  features: {
    ...SUB_OWNERS_FEATURES_FIXTURE.features,
    subOwners: {
      ...SUB_OWNERS_FEATURES_FIXTURE.features.subOwners,
      composer: { present: true, evidence: "planted prompts: ComposeSubOwner" },
      launch: {
        present: true,
        evidence:
          "launch of the sub-owner of task rig-a, owner architect -> exit 0, LaunchAnswer with a task",
      },
    },
  },
};

/** A planted label record whose plan-check refuses an implementation task that no step attests,
 * takes a tester's and a reviewer's step as attesting an implementation task, and which takes
 * several tasks and `needs`: the record of a source head at which split runs (owner-cases.ts
 * ownerCasesSet). */
export const SPLIT_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  features: {
    ...LABEL_FEATURES_FIXTURE.features,
    manyTasks: {
      present: true,
      evidence: "planted plan-check: 200 two tasks",
      needs: { present: true, evidence: "planted plan-check: 200 needs" },
    },
    attestation: {
      present: true,
      rule: "planted plan-check: 409 implementer alone, naming attestation",
      sentences: ["Give each implementation task a step that attests it."],
      stepRoles: ["planner", "implementer", "tester", "reviewer", "acceptance"],
      steps: ["tester", "reviewer"],
      evidence: "planted launch and plan-check: tester and reviewer attest",
    },
  },
};

/** The fields of a scored owner-cases row (scored-runs-contracts.ts RunRow) beside a run's own: the
 * planted feature records, one planned issue whose plan Legion's daemon takes, no replay record
 * met, and a planted parser with what its commit declares. A test's row spreads it and gives its
 * own `run`, `label`, `case`, `pass`, `clauses` and `reach`, and whatever else it differs in. */
export const OWNER_CASES_ROW_FIXTURE = {
  ...RUN_FEATURES_FIXTURE,
  outcome: "scored",
  scenario: "owner-cases",
  planned: 1,
  refused: [],
  uncaptured: [],
  uncapturedWrites: [],
  approvalPaths: [],
  withheld: [],
  noRoute: [],
  refusedWrites: [],
  dispatchRefusals: [],
  commit: "a".repeat(40),
  parser: "a".repeat(40),
  glue: "writeHandlerError(w, r, err)",
  docsGlue: "SeedRendering and ReplacementRendering",
  declares: {
    fileUnderRoleNameRefusal: true,
    specWriter: true,
    roleFileConversion: true,
    filePreconditionRefusal: false,
    fileVersionTokens: true,
    uploadPrecondition: true,
    approvalCarriesVersion: true,
  },
  ownerTextReads: [],
  brokenPointers: [],
  uncheckedFilings: 0,
  uncheckedCheckBlockWrites: 0,
  untypedBodyWrites: 0,
  capturedBlockReads: 0,
};
