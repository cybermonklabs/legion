import path from "node:path";

export const OWNER_CASES_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases.json");
export const OWNER_CASES_B3_FIXTURE = path.join(import.meta.dir, "testdata", "owner-cases-b3.json");
export const OWNER_CASES_SPLIT_FIXTURE = path.join(
  import.meta.dir,
  "testdata",
  "owner-cases-split.json"
);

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

export const RUN_FEATURES_FIXTURE = {
  ...LABEL_FEATURES_FIXTURE,
  sourceFeatures: LABEL_FEATURES_FIXTURE,
};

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
