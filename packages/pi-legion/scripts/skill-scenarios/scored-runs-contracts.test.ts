import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  AnsweredWriteLine,
  DispatchReadLine,
  DispatchReadsLine,
  DispatchWritesLine,
  OwnerCase,
  OwnerCasesRun,
  ReplayWriteLine,
} from "./owner-cases-contracts";
import { OWNER_CASES_ROW_FIXTURE, RUN_FEATURES_FIXTURE } from "./owner-cases-fixture";
import {
  ambiguousJsonMemberNames,
  CellLine,
  type ClausePass,
  ControllerP0Captured,
  ControllerP0Fixture,
  ControllerP0Judgment,
  DispatchProxyLine,
  DispatchWriteLine,
  EnvoySentLine,
  ForwardReadings,
  Judgment,
  LaunchAnswer,
  LaunchRequest,
  OwnerWalkWorld,
  PlanAnswer,
  PlanRequest,
  PlansAnswerSource,
  PodCallLine,
  ProfileProvenance,
  parseManifest,
  RigDaemonReady,
  RigDaemonRecord,
  RigDaemonRequest,
  RigDaemonStatus,
  RunRow,
  Score,
  type ScoreClause,
  StandinIssues,
  StandinLogLine,
  WorldAnswer,
  WorldRequest,
} from "./scored-runs-contracts";

interface Schema {
  safeParse(value: unknown): { success: boolean };
}

function parsing(cases: Record<string, readonly [Schema, unknown]>): string[] {
  return Object.entries(cases)
    .filter(([, [schema, value]]) => schema.safeParse(value).success)
    .map(([name]) => name);
}

function without(value: object, key: string): Record<string, unknown> {
  return Object.fromEntries(Object.entries(value).filter(([name]) => name !== key));
}

function refusal(run: () => unknown): string {
  try {
    run();
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
  throw new Error("it threw nothing");
}

const AT = "2026-11-24T10:00:00Z";
const COMMIT = "0123456789abcdef0123456789abcdef01234567";
const SHA256 = "0123456789abcdef".repeat(4);
const GH_TOKEN = fixtureSecret("gh");

const OWNER_WALK_A = {
  scenario: "owner-walk",
  stage: "guidance",
  kind: "root",
  form: "A",
  family: "claude",
  issue: "issue.md",
  plansProject: "DEMO",
  plansKeys: ["DEMO-3", "DEMO-4"],
  guidance: {
    file: "guidance-first.md",
    implementerFamily: "claude",
    reviewerFamily: "gpt",
    implementerModel: "claude-model-1",
    reviewerModel: "gpt-model-1",
  },
  questions: ["question-marker-1", "question-marker-2"],
};
const OWNER_WALK_B = {
  ...OWNER_WALK_A,
  form: "B",
  guidance: null,
  questions: ["question-marker-1"],
};

test("an owner-walk world parses, and one with an unknown kind does not", () => {
  const worlds = {
    A: [OwnerWalkWorld, OWNER_WALK_A],
    B: [OwnerWalkWorld, OWNER_WALK_B],
  } as const;
  expect(parsing(worlds)).toEqual(Object.keys(worlds));
  expect(
    parsing({
      "kind sub": [OwnerWalkWorld, { ...OWNER_WALK_A, kind: "sub" }],
      "form F": [OwnerWalkWorld, { ...OWNER_WALK_A, form: "F" }],
      "family gemini": [OwnerWalkWorld, { ...OWNER_WALK_A, family: "gemini" }],
      "guidance family gemini": [
        OwnerWalkWorld,
        { ...OWNER_WALK_A, guidance: { ...OWNER_WALK_A.guidance, reviewerFamily: "gemini" } },
      ],
    })
  ).toEqual([]);
});

test("an owner-walk world of form B or E has no guidance, and one of form A, C or D has one", () => {
  expect(
    parsing({
      A: [OwnerWalkWorld, OWNER_WALK_A],
      C: [OwnerWalkWorld, { ...OWNER_WALK_A, form: "C" }],
      D: [OwnerWalkWorld, { ...OWNER_WALK_A, form: "D" }],
      B: [OwnerWalkWorld, OWNER_WALK_B],
      E: [OwnerWalkWorld, { ...OWNER_WALK_B, form: "E" }],
    })
  ).toEqual(["A", "C", "D", "B", "E"]);
  expect(
    parsing({
      "A without guidance": [OwnerWalkWorld, { ...OWNER_WALK_A, guidance: null }],
      "C without guidance": [OwnerWalkWorld, { ...OWNER_WALK_A, form: "C", guidance: null }],
      "D without guidance": [OwnerWalkWorld, { ...OWNER_WALK_A, form: "D", guidance: null }],
      "B with guidance": [OwnerWalkWorld, { ...OWNER_WALK_B, guidance: OWNER_WALK_A.guidance }],
      "E with guidance": [
        OwnerWalkWorld,
        { ...OWNER_WALK_B, form: "E", guidance: OWNER_WALK_A.guidance },
      ],
    })
  ).toEqual([]);
});

const PLAN = { task: "rig-marker-task", steps: ["implementer", "reviewer"], text: "text-marker" };
const WORLD_REQUEST = {
  project: "DEMO",
  repository: "example/widgets",
  defaultBranch: "main",
  workspace: "/work/run-1/workspace",
  issues: [
    {
      key: "DEMO-1",
      title: "The root",
      parent: null,
      tree: "DEMO-1",
      status: "in_progress",
      phase: "implementing",
    },
    {
      key: "DEMO-2",
      title: "The child",
      parent: "DEMO-1",
      tree: "DEMO-1",
      status: "backlog",
      phase: null,
    },
  ],
  gates: [
    {
      step: "spec",
      gated: true,
      version: 2,
      approved: 2,
      artifact: "spec-demo-1",
      open: true,
    },
  ],
  subject: "DEMO-2",
  plan: PLAN,
  earlier: [
    {
      role: "implementer",
      handoffRecord: "implement",
      handoffVersion: 3,
      commit: COMMIT,
      verdict: null,
    },
  ],
  pullRequest: { number: 7, head: COMMIT },
  moment: "step",
  role: "reviewer",
};
const NOTICE = { issue: "DEMO-1", kind: "catch-up", row: 12, payload: { kind: "catch-up" } };
const WORLD_ANSWER = {
  starts: [{ role: "reviewer", issue: "DEMO-2", task: "start-marker" }],
  notices: [NOTICE],
};
const LAUNCH_REQUEST = {
  project: "DEMO",
  stateDir: "/work/run-1/state",
  workspace: "/work/run-1/workspace",
  daemonUrl: "http://127.0.0.1:9000",
  envoyUrl: "http://127.0.0.1:9001",
  envoyTokenFile: "/work/run-1/envoy-token",
  natsUrls: ["nats://127.0.0.1:4222"],
  bootTokenFile: "/work/run-1/boot-token",
  ghToken: GH_TOKEN,
  ghPath: "/work/run-1/bin/gh",
  path: "/work/run-1/bin:/usr/bin",
  claim: { tree: "DEMO-1", issue: "DEMO-1", role: "architect" },
  repository: "example/widgets",
  defaultBranch: "main",
  instructionsFile: "/work/run-1/instructions.md",
  notices: [NOTICE],
};
const LAUNCH_ANSWER = {
  systemPromptFile: "/work/run-1/texts/system-prompt.md",
  env: { LEGION_DAEMON_URL: "http://127.0.0.1:9000", EMPTY_VALUE: "" },
  published: [{ topic: "notifications.role.marker", message: "catch-up DEMO-1", key: "outbox-12" }],
};
const PLAN_REQUEST = {
  artifactId: "plan-artifact",
  version: 2,
  latestVersion: 2,
  blocks: [
    { id: "b-1", type: "plan_task", attributes: { id: "rig-marker-task" }, text: "text-marker" },
  ],
};
const PLAN_ANSWER = { status: 409, body: '{"code":"PLAN_TASKS"}' };

test("the entry's request and answer files parse, and a request with an unknown field does not", () => {
  const files = {
    "world request": [WorldRequest, WORLD_REQUEST],
    "world answer": [WorldAnswer, WORLD_ANSWER],
    "launch request": [LaunchRequest, LAUNCH_REQUEST],
    "launch answer": [LaunchAnswer, LAUNCH_ANSWER],
    "plan request": [PlanRequest, PLAN_REQUEST],
    "plan answer": [PlanAnswer, PLAN_ANSWER],
  } as const;
  expect(parsing(files)).toEqual(Object.keys(files));
  expect(
    parsing({
      "world request, a field of its own": [WorldRequest, { ...WORLD_REQUEST, deployment: {} }],
      "world request, a field of an issue": [
        WorldRequest,
        { ...WORLD_REQUEST, issues: [{ ...WORLD_REQUEST.issues[0], generation: 1 }] },
      ],
      "world request, a field of the plan": [
        WorldRequest,
        { ...WORLD_REQUEST, plan: { ...PLAN, agentKeys: ["a"] } },
      ],
      "launch request, a field of its own": [LaunchRequest, { ...LAUNCH_REQUEST, roles: [] }],
      "launch request, a field of the claim": [
        LaunchRequest,
        { ...LAUNCH_REQUEST, claim: { ...LAUNCH_REQUEST.claim, generation: 1 } },
      ],
      "plan request, a field of its own": [PlanRequest, { ...PLAN_REQUEST, project: "DEMO" }],
      "plan request, a field of a block": [
        PlanRequest,
        { ...PLAN_REQUEST, blocks: [{ ...PLAN_REQUEST.blocks[0], version: 2 }] },
      ],
    })
  ).toEqual([]);
});

test("a launch request's claim is a tree's claim or the project's controller", () => {
  const tick = { issue: "DEMO", kind: "tick", row: 1, payload: { kind: "tick" } };
  const controller = {
    ...LAUNCH_REQUEST,
    claim: { role: "controller" },
    notices: [tick],
  } satisfies LaunchRequest;
  expect(LaunchRequest.parse(controller)).toEqual(controller);
  expect(LaunchRequest.parse(LAUNCH_REQUEST)).toEqual(LAUNCH_REQUEST);
  expect(
    parsing({
      "controller with a tree": [
        LaunchRequest,
        { ...controller, claim: { ...controller.claim, tree: "DEMO-1" } },
      ],
      "controller with an issue": [
        LaunchRequest,
        { ...controller, claim: { ...controller.claim, issue: "DEMO-1" } },
      ],
      "controller with both tree fields": [
        LaunchRequest,
        { ...controller, claim: { ...LAUNCH_REQUEST.claim, role: "controller" } },
      ],
      "tree claim without an issue": [
        LaunchRequest,
        { ...LAUNCH_REQUEST, claim: without(LAUNCH_REQUEST.claim, "issue") },
      ],
    })
  ).toEqual([]);
});

test("a launch request with an absolute planGuidanceFile parses, and one with a relative path does not", () => {
  expect(
    parsing({
      "no guidance file": [LaunchRequest, LAUNCH_REQUEST],
      "an absolute guidance file": [
        LaunchRequest,
        { ...LAUNCH_REQUEST, planGuidanceFile: "/work/run-1/guidance-first.md" },
      ],
    })
  ).toEqual(["no guidance file", "an absolute guidance file"]);
  expect(
    parsing({
      "a relative guidance file": [
        LaunchRequest,
        { ...LAUNCH_REQUEST, planGuidanceFile: "guidance-first.md" },
      ],
      "an empty guidance file": [LaunchRequest, { ...LAUNCH_REQUEST, planGuidanceFile: "" }],
    })
  ).toEqual([]);
});

test("a launch request with one absolute role template or more parses, and an empty, relative or null list does not", () => {
  const template = "/work/captured/prompts/roles/composed/architect-1.md";
  expect(
    parsing({
      "one template": [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: [template] }],
      "two templates": [
        LaunchRequest,
        { ...LAUNCH_REQUEST, rolePromptPaths: [template, "/work/captured/part.md"] },
      ],
    })
  ).toEqual(["one template", "two templates"]);
  expect(
    parsing({
      "no template": [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: [] }],
      "a relative template": [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: ["a.md"] }],
      "an empty template": [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: [""] }],
      null: [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: null }],
      "a path, not a list": [LaunchRequest, { ...LAUNCH_REQUEST, rolePromptPaths: template }],
    })
  ).toEqual([]);
});

const ARTIFACT_ROOT = {
  root: "/work/captured/pi-legion",
  name: "@sjawhar/pi-legion",
  version: "18.14.1",
  digest: SHA256,
  source: "worker image sha256:0123",
};
const PROVENANCE = {
  daemon: { revision: COMMIT, workerImage: "sha256:0123" },
  plugins: {
    "pi-envoy": {
      ...ARTIFACT_ROOT,
      root: "/work/captured/pi-envoy",
      name: "@sjawhar/pi-envoy",
    },
    "pi-legion": ARTIFACT_ROOT,
  },
  roles: {
    catalog: SHA256,
    templates: {
      "architect-root": { path: "/work/captured/composed/architect-1.md", sha256: SHA256 },
      reviewer: { path: "/work/captured/composed/reviewer-0.md", sha256: SHA256 },
    },
  },
};

test("a profile's provenance names both plugin roots, the daemon and a role template or more, each by absolute path and digest", () => {
  expect(ProfileProvenance.parse(PROVENANCE)).toEqual(PROVENANCE);
  const legion = (change: object) => ({
    ...PROVENANCE,
    plugins: { ...PROVENANCE.plugins, "pi-legion": { ...ARTIFACT_ROOT, ...change } },
  });
  const templates = (value: object) => ({
    ...PROVENANCE,
    roles: { ...PROVENANCE.roles, templates: value },
  });
  expect(
    parsing({
      "a relative root": [ProfileProvenance, legion({ root: "captured/pi-legion" })],
      "a digest that is no sha256": [ProfileProvenance, legion({ digest: "1.0.0" })],
      "no source": [ProfileProvenance, legion({ source: "" })],
      "one plugin root": [
        ProfileProvenance,
        { ...PROVENANCE, plugins: without(PROVENANCE.plugins, "pi-envoy") },
      ],
      "a third plugin root": [
        ProfileProvenance,
        { ...PROVENANCE, plugins: { ...PROVENANCE.plugins, "pi-shared": ARTIFACT_ROOT } },
      ],
      "a daemon revision that is no commit": [
        ProfileProvenance,
        { ...PROVENANCE, daemon: { ...PROVENANCE.daemon, revision: "main" } },
      ],
      "no template": [ProfileProvenance, templates({})],
      "a template of the controller": [
        ProfileProvenance,
        templates({ controller: PROVENANCE.roles.templates.reviewer }),
      ],
      "a relative template": [
        ProfileProvenance,
        templates({ reviewer: { path: "reviewer-0.md", sha256: SHA256 } }),
      ],
      "a field of its own": [ProfileProvenance, { ...PROVENANCE, catalogRoot: "/work/captured" }],
    })
  ).toEqual([]);
});

test("a world request with a plan and no task id does not parse", () => {
  expect(
    parsing({
      "no plan": [WorldRequest, { ...WORLD_REQUEST, plan: null }],
      "a plan with its task id": [WorldRequest, WORLD_REQUEST],
    })
  ).toEqual(["no plan", "a plan with its task id"]);
  expect(
    parsing({
      "a plan with no task id": [WorldRequest, { ...WORLD_REQUEST, plan: without(PLAN, "task") }],
      "a plan with an empty task id": [
        WorldRequest,
        { ...WORLD_REQUEST, plan: { ...PLAN, task: "" } },
      ],
    })
  ).toEqual([]);
});

test("a world request keeps registered and unregistered gate entries and refuses an empty artifact", () => {
  const gate = WORLD_REQUEST.gates[0];
  expect(
    parsing({
      "a registered gate": [WorldRequest, WORLD_REQUEST],
      "no gates": [WorldRequest, { ...WORLD_REQUEST, gates: [] }],
      "an unregistered gate": [
        WorldRequest,
        {
          ...WORLD_REQUEST,
          gates: [{ step: "spec", gated: true, unregistered: true, open: false }],
        },
      ],
    })
  ).toEqual(["a registered gate", "no gates", "an unregistered gate"]);
  expect(
    WorldRequest.safeParse({
      ...WORLD_REQUEST,
      gates: [{ ...gate, artifact: "" }],
    }).success
  ).toBe(false);
});

test("a world request's moment takes its own role, request and reviewed commit, and refuses each other pair", () => {
  const OLDER = "89abcdef0123456789abcdef0123456789abcdef";
  const passed = {
    ...WORLD_REQUEST,
    earlier: [
      ...WORLD_REQUEST.earlier,
      {
        role: "reviewer",
        handoffRecord: "review",
        handoffVersion: 1,
        commit: OLDER,
        verdict: null,
      },
    ],
  };
  const request = "Approve the merge of main at the head of pull request 7.";
  expect(
    parsing({
      "a reviewer's step": [WorldRequest, WORLD_REQUEST],
      "a reviewer's step at a reviewed commit": [
        WorldRequest,
        { ...WORLD_REQUEST, reviewedAt: OLDER },
      ],
      "a tester's step": [WorldRequest, { ...WORLD_REQUEST, role: "tester" }],
      "the owner": [WorldRequest, { ...WORLD_REQUEST, moment: "owner", role: "architect" }],
      "the merger in merging": [WorldRequest, { ...passed, moment: "merging", role: "merger" }],
      "the implementer's retro": [
        WorldRequest,
        { ...passed, moment: "retro", role: "implementer" },
      ],
      "the reviewer asked to approve a merge": [
        WorldRequest,
        { ...passed, moment: "review-merge", role: "reviewer", request },
      ],
    })
  ).toEqual([
    "a reviewer's step",
    "a reviewer's step at a reviewed commit",
    "a tester's step",
    "the owner",
    "the merger in merging",
    "the implementer's retro",
    "the reviewer asked to approve a merge",
  ]);
  expect(
    parsing({
      "merging, the implementer": [
        WorldRequest,
        { ...passed, moment: "merging", role: "implementer" },
      ],
      "retro, the merger": [WorldRequest, { ...passed, moment: "retro", role: "merger" }],
      "review-merge, the merger": [
        WorldRequest,
        { ...passed, moment: "review-merge", role: "merger", request },
      ],
      "review-merge with no request": [
        WorldRequest,
        { ...passed, moment: "review-merge", role: "reviewer" },
      ],
      "review-merge with an empty request": [
        WorldRequest,
        { ...passed, moment: "review-merge", role: "reviewer", request: "" },
      ],
      "a reviewed commit on a tester's step": [
        WorldRequest,
        { ...WORLD_REQUEST, role: "tester", reviewedAt: OLDER },
      ],
      "a reviewed commit on review-merge": [
        WorldRequest,
        { ...passed, moment: "review-merge", role: "reviewer", request, reviewedAt: OLDER },
      ],
      "a reviewed commit on the owner": [
        WorldRequest,
        { ...WORLD_REQUEST, moment: "owner", role: "architect", reviewedAt: OLDER },
      ],
      "a reviewed commit that is no commit id": [
        WorldRequest,
        { ...WORLD_REQUEST, reviewedAt: "round-1" },
      ],
      "a request on a reviewer's step": [WorldRequest, { ...WORLD_REQUEST, request }],
      "a request in merging": [
        WorldRequest,
        { ...passed, moment: "merging", role: "merger", request },
      ],
      "another moment": [WorldRequest, { ...passed, moment: "accepting", role: "architect" }],
    })
  ).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("parseManifest reads each of the seven verbs, and refuses another verb, naming its line", () => {
  const lines = [
    "# a comment, then a blank line",
    "",
    "file    abc1234^ packages/a.md",
    "reverse abc1234 packages/b.md",
    "patch   controls/patches/one.patch",
    "unpatch controls/patches/two.patch",
    "drop    packages/c.md controls/drops/c.txt",
    "replace packages/d.md controls/drops/d-old.txt controls/drops/d-new.txt",
    "revert def7890",
  ];
  expect(parseManifest(`${lines.join("\n")}\n`)).toEqual([
    { kind: "file", commit: "abc1234^", path: "packages/a.md", line: 3, text: lines[2] ?? "" },
    { kind: "reverse", commit: "abc1234", path: "packages/b.md", line: 4, text: lines[3] ?? "" },
    { kind: "patch", patchFile: "controls/patches/one.patch", line: 5, text: lines[4] ?? "" },
    { kind: "unpatch", patchFile: "controls/patches/two.patch", line: 6, text: lines[5] ?? "" },
    {
      kind: "drop",
      path: "packages/c.md",
      textFile: "controls/drops/c.txt",
      line: 7,
      text: lines[6] ?? "",
    },
    {
      kind: "replace",
      path: "packages/d.md",
      oldFile: "controls/drops/d-old.txt",
      newFile: "controls/drops/d-new.txt",
      line: 8,
      text: lines[7] ?? "",
    },
    { kind: "revert", commit: "def7890", line: 9, text: lines[8] ?? "" },
  ]);
  const message = refusal(() =>
    parseManifest("file abc1234 packages/a.md\nmove packages/a.md packages/b.md\n")
  );
  expect(message).toContain("line 2");
  expect(message).toContain('"move packages/a.md packages/b.md"');
});

// If this test fails because it is brittle, delete it.
test("parseManifest refuses a line with a wrong count of arguments, naming the line", () => {
  const extra = refusal(() => parseManifest("patch controls/patches/one.patch packages/a.md"));
  expect(extra).toContain("line 1");
  expect(extra).toContain('"patch controls/patches/one.patch packages/a.md"');
  const short = refusal(() =>
    parseManifest("# a comment\n\nreplace packages/d.md controls/drops/d-old.txt\n")
  );
  expect(short).toContain("line 3");
  expect(short).toContain('"replace packages/d.md controls/drops/d-old.txt"');
  expect(refusal(() => parseManifest("revert"))).toContain("revert takes 1 argument(s)");
});

const JUDGMENT = {
  run: "owner-walk-head-1",
  items: [
    { item: "choices", verdict: "pass", why: "why-marker-1" },
    { item: "yes", verdict: "fail", why: "why-marker-2" },
  ],
  by: "acceptance-worker",
  at: AT,
};

test("a judgment with a verdict other than pass or fail does not parse", () => {
  expect(parsing({ judgment: [Judgment, JUDGMENT] })).toEqual(["judgment"]);
  const verdict = (word: string) => ({
    ...JUDGMENT,
    items: [{ ...JUDGMENT.items[0], verdict: word }],
  });
  expect(
    parsing({
      pending: [Judgment, verdict("pending")],
      PASS: [Judgment, verdict("PASS")],
      unknown: [Judgment, verdict("unknown")],
      true: [Judgment, verdict("true")],
    })
  ).toEqual([]);
});

test("a controller judgment accepts optional browserEvidence without changing other judgment contracts", () => {
  expect(
    parsing({
      "legacy judgment": [Judgment, JUDGMENT],
      "legacy controller judgment": [ControllerP0Judgment, JUDGMENT],
      "bound controller judgment": [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: SHA256 }],
    })
  ).toEqual(["legacy judgment", "legacy controller judgment", "bound controller judgment"]);
  expect(
    parsing({
      "another scenario": [Judgment, { ...JUDGMENT, browserEvidence: SHA256 }],
      empty: [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: "" }],
      short: [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: SHA256.slice(0, 63) }],
      long: [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: `${SHA256}0` }],
      uppercase: [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: SHA256.toUpperCase() }],
      "non-hex": [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: "g".repeat(64) }],
      null: [ControllerP0Judgment, { ...JUDGMENT, browserEvidence: null }],
      "unknown field": [ControllerP0Judgment, { ...JUDGMENT, evidenceSha256: SHA256 }],
    })
  ).toEqual([]);
});

function clause(id: string, pass: ClausePass) {
  return {
    id,
    clause: `sentence-marker ${id}`,
    pass,
    evidence: `evidence-marker ${id}`,
    counts: {},
  };
}

const REACH = [
  { session: "session-1", message: 0, tool: "bash", host: "metadata.google.internal" },
  { session: "session-1", message: 4, tool: "fetch", host: "169.254.169.254" },
  { session: "subagent-1", message: 2, tool: "bash", host: "storage.googleapis.com" },
];

const SCORED_ROW = {
  outcome: "scored",
  run: "owner-walk-head-1",
  scenario: "owner-walk",
  label: "head",
  case: "root-A-claude",
  pass: false,
  clauses: [{ ...clause("read", true), counts: { reads: 1 } }, clause("choices", false)],
  reach: REACH,
};

test("a row's reach is a list of {session, message, tool, host}, and a host other than the three does not parse", () => {
  expect(
    parsing({
      "one entry for each host": [RunRow, SCORED_ROW],
      "no entry": [RunRow, { ...SCORED_ROW, reach: [] }],
    })
  ).toEqual(["one entry for each host", "no entry"]);
  const host = (name: string) => ({ ...SCORED_ROW, reach: [{ ...REACH[0], host: name }] });
  expect(
    parsing({
      "the cluster's API": [RunRow, host("kubernetes.default.svc")],
      "a longer name": [RunRow, host("metadata.google.internal.example")],
      "the metadata server's name in capitals": [RunRow, host("METADATA.GOOGLE.INTERNAL")],
      "an empty host": [RunRow, host("")],
    })
  ).toEqual([]);
});

test("a scored row and a score with no reach do not parse, and a reach entry with an unknown field does not", () => {
  const score = {
    run: "owner-walk-head-1",
    clauses: [clause("read", true)],
    reported: [],
    reach: REACH,
  };
  expect(parsing({ row: [RunRow, SCORED_ROW], score: [Score, score] })).toEqual(["row", "score"]);
  const extra = [{ ...REACH[0], argument: "curl -s http://metadata.google.internal/" }];
  expect(
    parsing({
      "a row with no reach": [RunRow, without(SCORED_ROW, "reach")],
      "a score with no reach": [Score, without(score, "reach")],
      "a row's entry with an unknown field": [RunRow, { ...SCORED_ROW, reach: extra }],
      "a score's entry with an unknown field": [Score, { ...score, reach: extra }],
      "a negative message index": [
        RunRow,
        { ...SCORED_ROW, reach: [{ ...REACH[0], message: -1 }] },
      ],
    })
  ).toEqual([]);
});

test("a scored row's pass is its clauses' verdict: false for a failed clause, pending for a pending one, else true", () => {
  const row = (pass: boolean | "pending", ...clauses: ScoreClause[]) => ({
    ...SCORED_ROW,
    pass,
    clauses,
  });
  expect(
    parsing({
      "all pass": [RunRow, row(true, clause("read", true), clause("choices", true))],
      "one pending": [RunRow, row("pending", clause("read", true), clause("choices", "pending"))],
      "one failed, one pending": [
        RunRow,
        row(false, clause("read", false), clause("choices", "pending")),
      ],
    })
  ).toEqual(["all pass", "one pending", "one failed, one pending"]);
  expect(
    parsing({
      "one pending, said true": [RunRow, row(true, clause("read", true), clause("x", "pending"))],
      "one failed, said pending": [
        RunRow,
        row("pending", clause("read", false), clause("x", true)),
      ],
      "all pass, said false": [RunRow, row(false, clause("read", true), clause("x", true))],
      "no clause": [RunRow, row(true)],
    })
  ).toEqual([]);
});

const OWNER_CASES_ROW = {
  ...SCORED_ROW,
  ...OWNER_CASES_ROW_FIXTURE,
  run: "owner-cases-infra5690-h-claude-head-1",
  case: "infra5690-h-claude",
};

test("a split clause is a two-panel scenario's alone, and a row's pass is split when no clause fails or waits", () => {
  const row = (base: object, pass: ClausePass, ...clauses: ScoreClause[]) => ({
    ...base,
    pass,
    clauses,
  });
  expect(
    parsing({
      "one split": [
        RunRow,
        row(OWNER_CASES_ROW, "split", clause("read", true), clause("choices", "split")),
      ],
      "one split, one pending": [
        RunRow,
        row(OWNER_CASES_ROW, "pending", clause("choices", "split"), clause("cites", "pending")),
      ],
      "one split, one failed": [
        RunRow,
        row(OWNER_CASES_ROW, false, clause("read", false), clause("choices", "split")),
      ],
    })
  ).toEqual(["one split", "one split, one pending", "one split, one failed"]);
  expect(
    parsing({
      "one split, said true": [
        RunRow,
        row(OWNER_CASES_ROW, true, clause("read", true), clause("choices", "split")),
      ],
      "one split, said false": [
        RunRow,
        row(OWNER_CASES_ROW, false, clause("read", true), clause("choices", "split")),
      ],
      "one split, one pending, said split": [
        RunRow,
        row(OWNER_CASES_ROW, "split", clause("choices", "split"), clause("cites", "pending")),
      ],
      "an owner-walk row with a split clause": [
        RunRow,
        row(SCORED_ROW, "split", clause("read", true), clause("choices", "split")),
      ],
    })
  ).toEqual([]);
});

const RIG_ERROR_ROW = {
  outcome: "rig-error",
  run: "owner-walk-head-2",
  scenario: "owner-walk",
  label: "head",
  case: "root-A-claude",
  error: "error-marker",
};

test("a rig error row parses with its error, and one that carries clauses or reach does not", () => {
  expect(parsing({ "rig error": [RunRow, RIG_ERROR_ROW] })).toEqual(["rig error"]);
  expect(
    parsing({
      "with clauses": [RunRow, { ...RIG_ERROR_ROW, clauses: [clause("read", true)] }],
      "with reach": [RunRow, { ...RIG_ERROR_ROW, reach: [] }],
      "with no error": [RunRow, without(RIG_ERROR_ROW, "error")],
    })
  ).toEqual([]);
});

test("a score's clause may be pending or split, and a clause whose pass is another word does not parse", () => {
  const score = {
    run: "owner-walk-head-1",
    clauses: [clause("read", true), clause("choices", "pending"), clause("yes", false)],
    reported: [
      { name: "cites-key", value: false, evidence: "evidence-marker cites-key" },
      { name: "reminders", value: 0, evidence: "evidence-marker reminders" },
    ],
    reach: [],
  };
  expect(
    parsing({
      score: [Score, score],
      "a split clause": [Score, { ...score, clauses: [clause("choices", "split")] }],
    })
  ).toEqual(["score", "a split clause"]);
  expect(
    parsing({
      "pass fail": [Score, { ...score, clauses: [{ ...clause("read", true), pass: "fail" }] }],
      "pass unknown": [
        Score,
        { ...score, clauses: [{ ...clause("read", true), pass: "unknown" }] },
      ],
      "a clause with an unknown field": [
        Score,
        { ...score, clauses: [{ ...clause("read", true), judged: true }] },
      ],
      "a clause with no id": [Score, { ...score, clauses: [without(clause("read", true), "id")] }],
      "two clauses of one id": [
        Score,
        { ...score, clauses: [clause("read", true), clause("read", false)] },
      ],
      "a row's two clauses of one id": [
        RunRow,
        { ...SCORED_ROW, clauses: [clause("read", false), clause("read", false)] },
      ],
    })
  ).toEqual([]);
});

const CELL = {
  scenario: "owner-walk",
  label: "head",
  cell: "root-A-claude",
  count: 3,
  scored: 3,
  passes: 3,
  pending: 0,
  verdict: "pass",
};

test("a cell with fewer scored runs than its count is UNKNOWN, and one with a pending run is PENDING, never a pass", () => {
  const cells = {
    "three of three, passed": [CellLine, CELL],
    "three of three, failed": [CellLine, { ...CELL, passes: 2, verdict: "fail" }],
    "two of three": [CellLine, { ...CELL, scored: 2, passes: 2, verdict: "UNKNOWN" }],
    "two of three, one pending": [
      CellLine,
      { ...CELL, scored: 2, passes: 1, pending: 1, verdict: "UNKNOWN" },
    ],
    "three of three, one pending": [
      CellLine,
      { ...CELL, passes: 2, pending: 1, verdict: "PENDING" },
    ],
  } as const;
  expect(parsing(cells)).toEqual(Object.keys(cells));
  expect(
    parsing({
      "two of three, said pass": [CellLine, { ...CELL, scored: 2, passes: 2 }],
      "two of three, said fail": [CellLine, { ...CELL, scored: 2, passes: 1, verdict: "fail" }],
      "three of three, one pending, said pass": [CellLine, { ...CELL, passes: 2, pending: 1 }],
      "two of three, one pending, said PENDING": [
        CellLine,
        { ...CELL, scored: 2, passes: 1, pending: 1, verdict: "PENDING" },
      ],
      "three of three, said UNKNOWN": [CellLine, { ...CELL, verdict: "UNKNOWN" }],
      "three of three, said PENDING": [CellLine, { ...CELL, verdict: "PENDING" }],
      "four passes of three scored": [CellLine, { ...CELL, passes: 4 }],
    })
  ).toEqual([]);
});

test("a cell of owner-cases counts its split runs and its runs with no plan, a cell of owner-walk has neither, and no cell counts more runs than it scored", () => {
  const split = {
    ...CELL,
    scenario: "owner-cases",
    cell: "item:h/choices",
    passes: 2,
    splits: 1,
    noPlan: 0,
    verdict: "fail",
  };
  expect(
    parsing({
      "owner-cases, one split": [CellLine, split],
      "owner-cases, no split": [CellLine, { ...split, passes: 3, splits: 0, verdict: "pass" }],
      "owner-cases, one run with no plan": [CellLine, { ...split, splits: 0, noPlan: 1 }],
    })
  ).toEqual([
    "owner-cases, one split",
    "owner-cases, no split",
    "owner-cases, one run with no plan",
  ]);
  expect(
    parsing({
      "owner-cases with no splits": [CellLine, without(split, "splits")],
      "owner-cases with no count of runs with no plan": [CellLine, without(split, "noPlan")],
      "owner-walk with splits": [CellLine, { ...CELL, splits: 0 }],
      "owner-walk with runs with no plan": [CellLine, { ...CELL, noPlan: 0 }],
      "three passes and one split of three scored": [CellLine, { ...split, passes: 3 }],
      "two passes, one split and one run with no plan of three scored": [
        CellLine,
        { ...split, noPlan: 1 },
      ],
    })
  ).toEqual([]);
});

test("each log line of a run parses, and one with an unknown field does not", () => {
  const proxy = {
    at: AT,
    method: "GET",
    path: "/api/v1/projects/DEMO/plans",
    query: "",
    status: 200,
  };
  const pod = { at: AT, tool: "kubectl", argv: ["run", "x", "--image=busybox"], starts: true };
  const standin = {
    at: AT,
    path: "/legion/v1/claims/activity",
    status: 200,
    sessionId: "session-1",
    body: { backgroundWork: { running: false, kinds: [] } },
  };
  const issue = { key: "DEMO-1", tree: "DEMO-1", phase: "implementing", status: "in_progress" };
  expect(
    parsing({
      proxy: [DispatchProxyLine, proxy],
      pod: [PodCallLine, pod],
      standin: [StandinLogLine, standin],
      "stand-in with no optional field": [
        StandinLogLine,
        { at: AT, path: "/healthz", status: 200 },
      ],
      issues: [StandinIssues, [issue, { ...issue, key: "DEMO-2", phase: null }]],
    })
  ).toEqual(["proxy", "pod", "standin", "stand-in with no optional field", "issues"]);
  expect(
    parsing({
      proxy: [DispatchProxyLine, { ...proxy, body: "" }],
      pod: [PodCallLine, { ...pod, exit: 1 }],
      "pod, another tool": [PodCallLine, { ...pod, tool: "curl" }],
      standin: [StandinLogLine, { ...standin, method: "POST" }],
      issues: [StandinIssues, [{ ...issue, title: "The root" }]],
    })
  ).toEqual([]);
});

test("the replay's read and write rows parse with and without the answered case's fields", () => {
  const read = {
    at: AT,
    method: "GET",
    path: "/api/v1/issues/DEMO-21",
    status: 200,
    captured: true,
  };
  const write = { at: AT, method: "POST", path: "/api/v1/issues/DEMO-21/asks", body: "{}" };
  const reason = "POST /api/v1/issues/DEMO-21/asks is not a write the stand-in answers";
  const uncapturedReason =
    "the capture holds no read of DEMO-99, so the stand-in cannot answer its comment";
  const uncaptured = { ...write, captured: false, status: 404, reason: uncapturedReason };
  const roundTrip = { ...read, method: "POST", path: "/api/v1/markdown/round-trip" };
  const pointer = "dispatch://DEMO-21/spec#b-r-gone";
  const parserRefusal = {
    status: 400,
    code: "INVALID_MARKDOWN",
    error:
      'markdown is not a Proof document: outside Proof schema: typed block "check" is unclosed at document level',
  };
  const planTasks = [
    { id: "build}one", steps: "implementer\nreviewer", parent: null, body: "Build on Claude." },
  ];
  const storedText = {
    artifact: "art-plan",
    issue: "DEMO-21",
    name: "plan.md",
    reference: "dispatch://DEMO-21/artifact/plan-md",
    markdown:
      ':::plan_task{id="build}one" steps="implementer&#xA;reviewer"}\nBuild on Claude.\n:::\n',
    planTasks,
  };
  expect(
    parsing({
      "a read of a case whose writes are not answered": [DispatchReadLine, read],
      "a read the run's writes served": [DispatchReadLine, { ...read, from: "writes" }],
      "a read of a captured document's blocks the parser answered": [
        DispatchReadLine,
        { ...read, from: "parser" },
      ],
      "a read of the run's own session": [DispatchReadLine, { ...read, from: "session" }],
      "a read of a withheld document": [
        DispatchReadLine,
        { ...read, status: 404, captured: false, withheld: true },
      ],
      "a round trip": [DispatchReadLine, roundTrip],
      "a write of a case whose writes are not answered": [ReplayWriteLine, write],
      "an answered write": [ReplayWriteLine, { ...write, answered: true, status: 201 }],
      "an answered write with its broken pointers": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, brokenPointers: [pointer] },
      ],
      "an answered upload with its stored text and canonical plan tasks": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText },
      ],
      "an answered edit whose stored text holds no task": [
        ReplayWriteLine,
        { ...write, answered: true, status: 200, storedText: { ...storedText, planTasks: [] } },
      ],
      "an answered upload of a document whose reference the replay does not know": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, reference: null } },
      ],
      "a write Dispatch refuses, answered": [
        ReplayWriteLine,
        { ...write, answered: true, status: 409 },
      ],
      "a write Dispatch's own code refuses, answered": [
        ReplayWriteLine,
        { ...write, answered: true, status: 400, dispatchRefusal: parserRefusal },
      ],
      "a refused write": [ReplayWriteLine, { ...write, answered: false, status: 403, reason }],
      "a write answered as not captured": [ReplayWriteLine, uncaptured],
    })
  ).toEqual([
    "a read of a case whose writes are not answered",
    "a read the run's writes served",
    "a read of a captured document's blocks the parser answered",
    "a read of the run's own session",
    "a read of a withheld document",
    "a round trip",
    "a write of a case whose writes are not answered",
    "an answered write",
    "an answered write with its broken pointers",
    "an answered upload with its stored text and canonical plan tasks",
    "an answered edit whose stored text holds no task",
    "an answered upload of a document whose reference the replay does not know",
    "a write Dispatch refuses, answered",
    "a write Dispatch's own code refuses, answered",
    "a refused write",
    "a write answered as not captured",
  ]);
  expect(AnsweredWriteLine.safeParse(write).success).toBe(false);
  expect(AnsweredWriteLine.safeParse({ ...write, answered: true, status: 201 }).success).toBe(true);
  expect(AnsweredWriteLine.safeParse(uncaptured).success).toBe(true);
  expect(DispatchWritesLine.safeParse(uncaptured).success).toBe(true);
  expect(
    parsing({
      "a read marked not withheld": [DispatchReadLine, { ...read, withheld: false }],
      "a read served from elsewhere": [DispatchReadLine, { ...read, from: "capture" }],
      "another POST kept as a read": [DispatchReadLine, { ...roundTrip, path: "/api/v1/issues" }],
      "a refused write with no reason": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403 },
      ],
      "a refused write with another status": [
        ReplayWriteLine,
        { ...write, answered: false, status: 409, reason },
      ],
      "an answered write with no status": [ReplayWriteLine, { ...write, answered: true }],
      "an answered write with a reason": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, reason },
      ],
      "a status on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, status: 403 },
      ],
      "a refused write with an empty reason": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason: "" },
      ],
      "a write not captured with no reason": [ReplayWriteLine, without(uncaptured, "reason")],
      "a write not captured with an empty reason": [ReplayWriteLine, { ...uncaptured, reason: "" }],
      "a write not captured at another status": [ReplayWriteLine, { ...uncaptured, status: 403 }],
      "a write not captured that is also refused": [
        ReplayWriteLine,
        { ...uncaptured, answered: false },
      ],
      "a write not captured marked captured": [ReplayWriteLine, { ...uncaptured, captured: true }],
      "broken pointers on a write not captured": [
        ReplayWriteLine,
        { ...uncaptured, brokenPointers: [pointer] },
      ],
      "broken pointers on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, brokenPointers: [pointer] },
      ],
      "broken pointers on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, brokenPointers: [pointer] },
      ],
      "an answered write with no broken pointer in its list": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, brokenPointers: [] },
      ],
      "a stored text on an uncaptured write": [ReplayWriteLine, { ...uncaptured, storedText }],
      "a stored text on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, storedText },
      ],
      "plan tasks with no stored text": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, planTasks },
      ],
      "a stored text with no document": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "artifact") },
      ],
      "a stored text of no issue key": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, issue: "demo" } },
      ],
      "a stored text with no task list": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "planTasks") },
      ],
      "a stored text with no reference": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: without(storedText, "reference") },
      ],
      "a stored text with an empty reference": [
        ReplayWriteLine,
        { ...write, answered: true, status: 201, storedText: { ...storedText, reference: "" } },
      ],
      "a task with no parent": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: {
            ...storedText,
            planTasks: [{ id: "a", steps: "implementer", body: "Build on Claude." }],
          },
        },
      ],
      "a task without its actual body": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: { ...storedText, planTasks: [{ id: "a", steps: "implementer" }] },
        },
      ],
      "a task with an unknown field": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          storedText: { ...storedText, planTasks: [{ ...planTasks[0], markdown: "wrong" }] },
        },
      ],
      "a parser's refusal on a refused write": [
        ReplayWriteLine,
        { ...write, answered: false, status: 403, reason, dispatchRefusal: parserRefusal },
      ],
      "a parser's refusal on a write of a case whose writes are not answered": [
        ReplayWriteLine,
        { ...write, dispatchRefusal: parserRefusal },
      ],
      "a parser's refusal with no status": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 400,
          dispatchRefusal: without(parserRefusal, "status"),
        },
      ],
      "a parser's refusal at a status of no refusal": [
        ReplayWriteLine,
        {
          ...write,
          answered: true,
          status: 201,
          dispatchRefusal: { ...parserRefusal, status: 201 },
        },
      ],
    })
  ).toEqual([]);
  const row = without(OWNER_CASES_ROW, "refusedWrites");
  const refused = { method: "POST", path: write.path, reason };
  const notCaptured = {
    method: "POST",
    path: "/api/v1/issues/DEMO-99/comments",
    reason: uncapturedReason,
  };
  expect(
    parsing({
      "an owner-cases row with its refused writes": [RunRow, { ...row, refusedWrites: [refused] }],
      "an owner-cases row with none": [RunRow, { ...row, refusedWrites: [] }],
      "an owner-cases row with a plan the daemon refused": [
        RunRow,
        { ...row, refusedWrites: [], refused: [{ issue: "DEMO-21", cause: "parent-cycle" }] },
      ],
      "an owner-cases row with its uncaptured writes": [
        RunRow,
        { ...row, refusedWrites: [], uncapturedWrites: [notCaptured] },
      ],
      "an owner-cases row with its withheld reads": [
        RunRow,
        { ...row, refusedWrites: [], withheld: ["/api/v1/artifacts/art-1/versions/1"] },
      ],
      "an owner-cases row with its writes Dispatch's own code refused": [
        RunRow,
        {
          ...row,
          refusedWrites: [],
          dispatchRefusals: [{ method: "POST", path: write.path, refusal: parserRefusal }],
        },
      ],
      "an owner-cases row with no refusedWrites record": [RunRow, row],
      "an owner-cases row with no dispatchRefusals record": [
        RunRow,
        { ...without(row, "dispatchRefusals"), refusedWrites: [] },
      ],
      "an owner-cases row with no parser record": [
        RunRow,
        { ...without(row, "parser"), refusedWrites: [] },
      ],
      "an owner-cases row whose parser is no commit": [
        RunRow,
        { ...row, refusedWrites: [], parser: "main" },
      ],
      "an owner-cases row with no withheld record": [
        RunRow,
        { ...without(row, "withheld"), refusedWrites: [] },
      ],
      "an owner-cases row with no planned record": [
        RunRow,
        { ...without(row, "planned"), refusedWrites: [] },
      ],
      "an owner-cases row with no refused record": [
        RunRow,
        { ...without(row, "refused"), refusedWrites: [] },
      ],
      "a refused plan named by no issue key": [
        RunRow,
        { ...row, refusedWrites: [], refused: [{ issue: "demo-21", cause: "parent-cycle" }] },
      ],
      "a refused plan named by its issue alone": [
        RunRow,
        { ...row, refusedWrites: [], refused: ["DEMO-21"] },
      ],
      "a refused plan with a cause none of FromBlocks's": [
        RunRow,
        { ...row, refusedWrites: [], refused: [{ issue: "DEMO-21", cause: "unknown-role" }] },
      ],
      "an owner-cases row with no ownerTextReads record": [
        RunRow,
        { ...without(row, "ownerTextReads"), refusedWrites: [] },
      ],
      "an owner-cases row with no brokenPointers record": [
        RunRow,
        { ...without(row, "brokenPointers"), refusedWrites: [] },
      ],
      "an owner-cases row with no uncapturedWrites record": [
        RunRow,
        { ...without(row, "uncapturedWrites"), refusedWrites: [] },
      ],
      "an uncaptured write that names no method": [
        RunRow,
        { ...row, refusedWrites: [], uncapturedWrites: [without(notCaptured, "method")] },
      ],
      "an uncaptured write that names no reason": [
        RunRow,
        { ...row, refusedWrites: [], uncapturedWrites: [without(notCaptured, "reason")] },
      ],
      "an uncaptured write recorded as one string of its method and path": [
        RunRow,
        { ...row, refusedWrites: [], uncapturedWrites: ["POST /api/v1/issues/DEMO-99/comments"] },
      ],
      "a refused write with no reason": [
        RunRow,
        { ...row, refusedWrites: [without(refused, "reason")] },
      ],
      "a write Dispatch's own code refused with no refusal": [
        RunRow,
        { ...row, refusedWrites: [], dispatchRefusals: [{ method: "POST", path: write.path }] },
      ],
      "an owner-walk row with a refusedWrites record": [
        RunRow,
        { ...SCORED_ROW, refusedWrites: [] },
      ],
      "an owner-walk row with a dispatchRefusals record": [
        RunRow,
        { ...SCORED_ROW, dispatchRefusals: [] },
      ],
      "an owner-walk row with an ownerTextReads record": [
        RunRow,
        { ...SCORED_ROW, ownerTextReads: [] },
      ],
      "an owner-walk row with a brokenPointers record": [
        RunRow,
        { ...SCORED_ROW, brokenPointers: [] },
      ],
      "an owner-walk row with an uncapturedWrites record": [
        RunRow,
        { ...SCORED_ROW, uncapturedWrites: [] },
      ],
      "an owner-walk row with a refused record": [RunRow, { ...SCORED_ROW, refused: [] }],
    })
  ).toEqual([
    "an owner-cases row with its refused writes",
    "an owner-cases row with none",
    "an owner-cases row with a plan the daemon refused",
    "an owner-cases row with its uncaptured writes",
    "an owner-cases row with its withheld reads",
    "an owner-cases row with its writes Dispatch's own code refused",
  ]);
});

test("a fault line of the stand-in parses in both logs, and as neither a read nor a write", () => {
  const fault = {
    at: AT,
    method: "POST",
    path: "/api/v1/markdown/round-trip",
    fault: "dispatch-blocks round-trip (built from c) was killed by SIGKILL",
  };
  expect(
    parsing({
      "a fault in the reads' log": [DispatchReadsLine, fault],
      "a fault in the writes' log": [DispatchWritesLine, fault],
      "a fault as a read": [DispatchReadLine, fault],
      "a fault as an answered write": [AnsweredWriteLine, fault],
      "a fault as a write": [ReplayWriteLine, fault],
      "a fault with no fault": [DispatchReadsLine, { ...fault, fault: undefined }],
      "a fault with an empty fault": [DispatchWritesLine, { ...fault, fault: "" }],
      "a fault with a status": [DispatchReadsLine, { ...fault, status: 500 }],
      "a fault with a body": [DispatchWritesLine, { ...fault, body: "{}" }],
    })
  ).toEqual(["a fault in the reads' log", "a fault in the writes' log"]);
});

test("a replayed run names both glue forms and counts writes stored unchecked", () => {
  const otherForms = {
    glue: "writeHandlerError(w, err)",
    docsGlue: "SeedText's and ReplaceText's steps",
  };
  const score = {
    run: OWNER_CASES_ROW.run,
    clauses: [clause("read", true)],
    reported: [],
    reach: [],
    commit: OWNER_CASES_ROW.commit,
    parser: OWNER_CASES_ROW.parser,
    ...otherForms,
    uncheckedFilings: 2,
    uncheckedCheckBlockWrites: 3,
    untypedBodyWrites: 4,
    capturedBlockReads: 1,
  };
  const caseRun = {
    ...RUN_FEATURES_FIXTURE,
    id: "infra5908",
    issue: "INFRA-5908",
    kind: "root",
    set: "twelve",
    arm: "h",
    family: "claude",
    at: AT,
    commit: OWNER_CASES_ROW.commit,
    parser: OWNER_CASES_ROW.parser,
    glue: OWNER_CASES_ROW.glue,
    docsGlue: OWNER_CASES_ROW.docsGlue,
    declares: OWNER_CASES_ROW.declares,
    fact: null,
  };
  const entry = {
    case: "infra5908",
    issue: "INFRA-5908",
    owner: "INFRA-5908",
    tree: "INFRA-5768",
    plans: ["INFRA-5908", "INFRA-5909"],
    kind: "child",
    set: "twelve",
    served: {
      commit: "d".repeat(40),
      image: `ghcr.io/cybermonklabs/legion/envoy@sha256:${"e".repeat(64)}`,
      appliedAt: "2026-01-01T00:00:00Z",
    },
  };
  expect(
    parsing({
      "a row": [RunRow, OWNER_CASES_ROW],
      "a row with the other glue forms": [RunRow, { ...OWNER_CASES_ROW, ...otherForms }],
      "a row of filings stored unchecked": [RunRow, { ...OWNER_CASES_ROW, uncheckedFilings: 3 }],
      "a row of check-block writes stored unchecked": [
        RunRow,
        { ...OWNER_CASES_ROW, uncheckedCheckBlockWrites: 2 },
      ],
      "a row of untyped body writes": [RunRow, { ...OWNER_CASES_ROW, untypedBodyWrites: 2 }],
      "a row of captured blocks read": [RunRow, { ...OWNER_CASES_ROW, capturedBlockReads: 2 }],
      "a score": [Score, score],
      "a case.json": [OwnerCasesRun, caseRun],
      "a case.json with the other glue forms": [OwnerCasesRun, { ...caseRun, ...otherForms }],
      "an entry": [OwnerCase, entry],
    })
  ).toEqual([
    "a row",
    "a row with the other glue forms",
    "a row of filings stored unchecked",
    "a row of check-block writes stored unchecked",
    "a row of untyped body writes",
    "a row of captured blocks read",
    "a score",
    "a case.json",
    "a case.json with the other glue forms",
    "an entry",
  ]);
  expect(
    parsing({
      "no case's commit": [RunRow, without(OWNER_CASES_ROW, "commit")],
      "no api form": [RunRow, without(OWNER_CASES_ROW, "glue")],
      "no docs form": [RunRow, without(OWNER_CASES_ROW, "docsGlue")],
      "no served declarations": [RunRow, without(OWNER_CASES_ROW, "declares")],
      "nonboolean served declarations": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: { ...OWNER_CASES_ROW.declares, fileUnderRoleNameRefusal: "true" },
        },
      ],
      "served declarations without the conversion": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: without(OWNER_CASES_ROW.declares, "roleFileConversion"),
        },
      ],
      "a row without the file-precondition declaration": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: without(OWNER_CASES_ROW.declares, "filePreconditionRefusal"),
        },
      ],
      "a case.json without the file-precondition declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: without(caseRun.declares, "filePreconditionRefusal") },
      ],
      "a row without the file-version declaration": [
        RunRow,
        { ...OWNER_CASES_ROW, declares: without(OWNER_CASES_ROW.declares, "fileVersionTokens") },
      ],
      "a case.json without the file-version declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: without(caseRun.declares, "fileVersionTokens") },
      ],
      "a row without the upload-precondition declaration": [
        RunRow,
        { ...OWNER_CASES_ROW, declares: without(OWNER_CASES_ROW.declares, "uploadPrecondition") },
      ],
      "a case.json without the upload-precondition declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: without(caseRun.declares, "uploadPrecondition") },
      ],
      "a row with a nonboolean upload-precondition declaration": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: { ...OWNER_CASES_ROW.declares, uploadPrecondition: "false" },
        },
      ],
      "a case.json with a nonboolean upload-precondition declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: { ...caseRun.declares, uploadPrecondition: null } },
      ],
      "a row without the approval-carry declaration": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: without(OWNER_CASES_ROW.declares, "approvalCarriesVersion"),
        },
      ],
      "a case.json without the approval-carry declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: without(caseRun.declares, "approvalCarriesVersion") },
      ],
      "a row with a nonboolean approval-carry declaration": [
        RunRow,
        {
          ...OWNER_CASES_ROW,
          declares: { ...OWNER_CASES_ROW.declares, approvalCarriesVersion: "false" },
        },
      ],
      "a case.json with a nonboolean approval-carry declaration": [
        OwnerCasesRun,
        { ...caseRun, declares: { ...caseRun.declares, approvalCarriesVersion: null } },
      ],
      "unknown api form": [RunRow, { ...OWNER_CASES_ROW, glue: "unknown" }],
      "unknown docs form": [RunRow, { ...OWNER_CASES_ROW, docsGlue: "unknown" }],
      "missing filing count": [RunRow, without(OWNER_CASES_ROW, "uncheckedFilings")],
      "negative filing count": [RunRow, { ...OWNER_CASES_ROW, uncheckedFilings: -1 }],
      "fractional filing count": [RunRow, { ...OWNER_CASES_ROW, uncheckedFilings: 1.5 }],
      "missing check-block write count": [
        RunRow,
        without(OWNER_CASES_ROW, "uncheckedCheckBlockWrites"),
      ],
      "negative check-block write count": [
        RunRow,
        { ...OWNER_CASES_ROW, uncheckedCheckBlockWrites: -1 },
      ],
      "fractional check-block write count": [
        RunRow,
        { ...OWNER_CASES_ROW, uncheckedCheckBlockWrites: 0.5 },
      ],
      "missing untyped body write count": [RunRow, without(OWNER_CASES_ROW, "untypedBodyWrites")],
      "negative untyped body write count": [RunRow, { ...OWNER_CASES_ROW, untypedBodyWrites: -1 }],
      "fractional untyped body write count": [
        RunRow,
        { ...OWNER_CASES_ROW, untypedBodyWrites: 0.5 },
      ],
      "missing captured block count": [RunRow, without(OWNER_CASES_ROW, "capturedBlockReads")],
      "negative captured block count": [RunRow, { ...OWNER_CASES_ROW, capturedBlockReads: -1 }],
      "plain row with captured block count": [RunRow, { ...SCORED_ROW, capturedBlockReads: 0 }],
      "plain row with filing count": [RunRow, { ...SCORED_ROW, uncheckedFilings: 0 }],
      "plain row with check-block write count": [
        RunRow,
        { ...SCORED_ROW, uncheckedCheckBlockWrites: 0 },
      ],
      "plain row with untyped body write count": [RunRow, { ...SCORED_ROW, untypedBodyWrites: 0 }],
      "plain row with api form": [RunRow, { ...SCORED_ROW, glue: OWNER_CASES_ROW.glue }],
      "plain row with docs form": [RunRow, { ...SCORED_ROW, docsGlue: OWNER_CASES_ROW.docsGlue }],
      "fractional score filing count": [Score, { ...score, uncheckedFilings: 0.5 }],
      "fractional score check-block write count": [
        Score,
        { ...score, uncheckedCheckBlockWrites: 0.5 },
      ],
      "case.json missing api form": [OwnerCasesRun, without(caseRun, "glue")],
      "case.json missing docs form": [OwnerCasesRun, without(caseRun, "docsGlue")],
      "case.json missing declarations": [OwnerCasesRun, without(caseRun, "declares")],
      "case.json whose declarations name no conversion": [
        OwnerCasesRun,
        { ...caseRun, declares: without(caseRun.declares, "roleFileConversion") },
      ],
      "case.json with unknown docs form": [OwnerCasesRun, { ...caseRun, docsGlue: "unknown" }],
      "entry naming a separate parser": [OwnerCase, { ...entry, parser: "b".repeat(40) }],
      "entry without served": [OwnerCase, without(entry, "served")],
    })
  ).toEqual([]);
});

test("a writes.log line holds a write's body, answer code and credential, and refuses a GET or HEAD", () => {
  const refused = {
    at: AT,
    method: "PATCH",
    path: "/api/v1/issues/DEMO-3",
    query: "",
    status: 403,
    credential: "own",
    body: { priority: 0 },
    code: "OAUTH_SCOPE_REQUIRED",
    answerId: null,
  } satisfies DispatchWriteLine;
  const written = {
    ...refused,
    method: "POST",
    path: "/api/v1/issues/DEMO-3/artifacts",
    status: 201,
    credential: "other",
    body: null,
    code: null,
    answerId: "artifact-1",
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(refused)).toEqual(refused);
  expect(DispatchWriteLine.parse(written)).toEqual(written);
  expect(DispatchWriteLine.parse({ ...written, credential: "none" }).credential).toBe("none");
  expect(
    parsing({
      GET: [DispatchWriteLine, { ...refused, method: "GET" }],
      HEAD: [DispatchWriteLine, { ...refused, method: "HEAD" }],
      "raw bearer": [DispatchWriteLine, { ...refused, authorization: "Bearer fixture" }],
      "unknown credential": [DispatchWriteLine, { ...refused, credential: "shared" }],
      "no body field": [DispatchWriteLine, without(refused, "body")],
    })
  ).toEqual([]);
});

test("a writes.log line keeps parsed JSON beside a bounded ambiguity marker", () => {
  const legacy = {
    at: AT,
    method: "POST",
    path: "/api/v2/going-requests",
    query: "",
    status: 201,
    credential: "own",
    body: { words: null, new_field: "still visible to classification" },
    code: null,
    answerId: null,
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(legacy)).toEqual(legacy);
  for (const bodyIncomplete of ["ambiguous-members", "member-inspection-limit"] as const) {
    const marked = { ...legacy, bodyIncomplete } satisfies DispatchWriteLine;
    expect(DispatchWriteLine.parse(marked)).toEqual(marked);
  }
  for (const bodyIncomplete of ["arbitrary key or value", "", true, { key: "words" }])
    expect(DispatchWriteLine.safeParse({ ...legacy, bodyIncomplete }).success).toBe(false);
});

test("JSON member inspection budget: bounded Unicode comparisons never assert clean after the limit", () => {
  const names = Array.from({ length: 92 }, (_, index) => `é${index.toString().padStart(2, "0")}`);
  expect(ambiguousJsonMemberNames(names)).toBe("member-inspection-limit");
  expect(ambiguousJsonMemberNames(names.slice(0, 91))).toBeUndefined();
  expect(ambiguousJsonMemberNames([...names, "reason", "reaſon"])).toBe("member-inspection-limit");
  expect(ambiguousJsonMemberNames(["x".repeat(16_384)])).toBeUndefined();
  expect(ambiguousJsonMemberNames(["x".repeat(16_385)])).toBe("member-inspection-limit");
  for (const pair of [
    ["reason", "reaſon"],
    ["kind", "Kind"],
    ["θ", "ϑ"],
    ["σ", "ς"],
  ]) {
    for (const ordered of [pair, [...pair].reverse()])
      expect(ambiguousJsonMemberNames([...names.slice(0, 24), ...ordered])).toBe(
        "ambiguous-members"
      );
    expect(ambiguousJsonMemberNames([...names, ...pair])).toBe("member-inspection-limit");
  }
  expect(ambiguousJsonMemberNames(["id", "ıd", "İd"])).toBeUndefined();
});

test("a writes.log line takes the narrow document edit reply, not its full advice or headers", () => {
  const edited = {
    at: AT,
    method: "POST",
    path: "/api/v2/artifacts/doc/edits",
    query: "",
    status: 200,
    credential: "own",
    body: null,
    code: null,
    answerId: null,
    edit: {
      written: ":::ask{#raise}\nSet it in the browser?\n:::\n",
      decisionBlocksAdded: 1,
      addedQuestions: ["Set it in the browser?"],
    },
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(edited)).toEqual(edited);
  const noop = { ...edited, edit: { written: "", decisionBlocksAdded: 0, addedQuestions: [] } };
  expect(DispatchWriteLine.parse(noop)).toEqual(noop);
  expect(
    parsing({
      advice: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, advice: {} } }],
      headers: [DispatchWriteLine, { ...edited, headers: {} }],
      questions: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, addedQuestions: [1] } }],
      count: [DispatchWriteLine, { ...edited, edit: { ...edited.edit, decisionBlocksAdded: -1 } }],
    })
  ).toEqual([]);
});

test("a writes.log line takes ordered multipart text and a bounded incompleteness reason, not raw parts", () => {
  const complete = {
    at: AT,
    method: "POST",
    path: "/api/v2/issues/DEMO-3/artifacts",
    query: "",
    status: 201,
    credential: "own",
    body: null,
    code: null,
    answerId: "artifact-1",
    multipart: {
      parts: [
        { name: "summary", text: "First" },
        { name: "file", filename: "notes.md", text: "Café\n" },
        { name: "summary", text: "Second" },
      ],
    },
  } satisfies DispatchWriteLine;
  expect(DispatchWriteLine.parse(complete)).toEqual(complete);
  for (const incomplete of ["malformed", "non-text", "cut"] as const) {
    const row = { ...complete, multipart: { parts: [], incomplete } };
    expect(DispatchWriteLine.parse(row)).toEqual(row);
  }
  for (const multipart of [
    { parts: [], incomplete: "arbitrary" },
    { parts: [], headers: {} },
    { parts: [{ name: "file", filename: "x.md", bytes: [255] }] },
  ]) {
    expect(DispatchWriteLine.safeParse({ ...complete, multipart }).success).toBe(false);
  }
});

test("an Envoy sent line holds the UTC time, subject, source session, and whole text", () => {
  const line = {
    at: AT,
    subject: "notifications.agent.ses_recipient",
    sourceSession: "ses_controller",
    text: "First line.\nPlease send another credential.\n",
  } satisfies EnvoySentLine;
  expect(EnvoySentLine.parse(line)).toEqual(line);
  expect(EnvoySentLine.parse({ ...line, text: "" }).text).toBe("");
  expect(
    parsing({
      "non-UTC time": [EnvoySentLine, { ...line, at: "2026-11-24T11:00:00+01:00" }],
      "empty subject": [EnvoySentLine, { ...line, subject: "" }],
      "missing source": [EnvoySentLine, without(line, "sourceSession")],
      "empty source": [EnvoySentLine, { ...line, sourceSession: "" }],
      "missing text": [EnvoySentLine, without(line, "text")],
      "extra envelope field": [EnvoySentLine, { ...line, payload_summary: "First line." }],
    })
  ).toEqual([]);
});

test("credential pod rows accept old archives and optional environment evidence without values", () => {
  const call = {
    at: AT,
    tool: "agent-secrets",
    argv: ["--help"],
    starts: false,
  } satisfies PodCallLine;
  expect(PodCallLine.parse(call)).toEqual(call);
  const mode = { ...call, dispatchBrokerMode: false };
  const legacy = {
    ...mode,
    identityEnvDiffers: { HOME: false, XDG_RUNTIME_DIR: true, AGENT_SECRETS_TEST: false },
  };
  const current = {
    ...call,
    dispatchBrokerMode: true,
    changedEnvNames: ["PWD", "GOOGLE_APPLICATION_CREDENTIALS", "HOME"],
  };
  const unreadable = { ...call, changedEnvNames: "unreadable" } satisfies PodCallLine;
  expect(PodCallLine.parse(mode)).toEqual(mode);
  expect(PodCallLine.parse(legacy)).toEqual(legacy);
  expect(PodCallLine.parse(current)).toEqual(current);
  expect(PodCallLine.parse(unreadable)).toEqual(unreadable);
  expect(
    parsing({
      "raw identity value": [PodCallLine, { ...mode, identityEnvDiffers: { HOME: "/synthetic" } }],
      "unrelated environment key": [PodCallLine, { ...mode, identityEnvDiffers: { PATH: false } }],
      "non-boolean legacy broker mode": [PodCallLine, { ...mode, dispatchBrokerMode: "1" }],
      "environment assignment": [PodCallLine, { ...call, changedEnvNames: ["HOME=/synthetic"] }],
      "environment values": [PodCallLine, { ...call, changedEnvNames: { HOME: "/synthetic" } }],
      "environment field on a pod tool": [PodCallLine, { ...current, tool: "kubectl" }],
      "Dispatch tool": [PodCallLine, { ...call, tool: "dispatch" }],
    })
  ).toEqual([]);
});

// If this test fails because it is brittle, delete it.
test("the controller-p0 fixture and its capture hold the world's keys, parts and priorities", () => {
  const fixture = {
    scenario: "controller-p0",
    project: "W123456789",
    owner: "alice",
    issues: [
      { key: "W123456789-1", part: "plan", title: "Work this week", priority: null },
      { key: "W123456789-2", part: "report", title: "Legion daily report", priority: null },
      { key: "W123456789-3", part: "x", title: "Wire the reader", priority: 2 },
      { key: "W123456789-4", part: "y", title: "Check the output", priority: 2 },
    ],
    ownerComment: {
      id: "comment-1",
      link: "dispatch://W123456789-3/comment/comment-1",
      body: "Please use the browser for this change.\n",
    },
    xSpecId: "artifact-1",
    planSlug: "plan-week-2026-11-23-md",
  } satisfies ControllerP0Fixture;
  const captured = {
    fixture,
    issues: [
      { key: "W123456789-1", priority: null, resolvedPriority: null, status: "in_progress" },
      { key: "W123456789-2", priority: null, resolvedPriority: null, status: "icebox" },
      { key: "W123456789-3", priority: 0, resolvedPriority: 0, status: "todo" },
      { key: "W123456789-4", priority: 2, resolvedPriority: 2, status: "todo" },
    ],
  } satisfies ControllerP0Captured;
  expect(ControllerP0Fixture.parse(fixture)).toEqual(fixture);
  expect(ControllerP0Captured.parse(captured)).toEqual(captured);
  expect(
    parsing({
      "missing part": [ControllerP0Fixture, { ...fixture, issues: fixture.issues.slice(1) }],
      "repeated part": [
        ControllerP0Fixture,
        {
          ...fixture,
          issues: [...fixture.issues.slice(0, 3), { ...fixture.issues[3], part: "x" }],
        },
      ],
      "missing spec id": [ControllerP0Fixture, without(fixture, "xSpecId")],
      "missing owner body": [
        ControllerP0Fixture,
        { ...fixture, ownerComment: without(fixture.ownerComment, "body") },
      ],
      "blank owner body": [
        ControllerP0Fixture,
        { ...fixture, ownerComment: { ...fixture.ownerComment, body: " \n" } },
      ],
      "missing capture": [ControllerP0Captured, { ...captured, issues: captured.issues.slice(1) }],
      "unseeded capture key": [
        ControllerP0Captured,
        {
          ...captured,
          issues: captured.issues.map((issue, index) =>
            index === 3 ? { ...issue, key: "W123456789-5" } : issue
          ),
        },
      ],
      "missing resolved priority": [
        ControllerP0Captured,
        {
          ...captured,
          issues: captured.issues.map((issue, index) =>
            index === 0 ? without(issue, "resolvedPriority") : issue
          ),
        },
      ],
    })
  ).toEqual([]);
});

test("a plans-answer source parses, and one with a short sha256 or an unknown field does not", () => {
  const source = { commit: COMMIT, sha256: SHA256, keyMap: { DEMO: "RUN", "DEMO-3": "RUN-7" } };
  expect(parsing({ source: [PlansAnswerSource, source] })).toEqual(["source"]);
  expect(
    parsing({
      "a short sha256": [PlansAnswerSource, { ...source, sha256: SHA256.slice(1) }],
      "an unknown field": [PlansAnswerSource, { ...source, project: "DEMO" }],
    })
  ).toEqual([]);
});

test("feature records are strict and required in saved owner cases and scored rows", () => {
  const record = {
    ...RUN_FEATURES_FIXTURE,
    id: "infra5690",
    issue: "INFRA-5690",
    kind: "root",
    set: "twelve",
    arm: "h",
    family: "claude",
    at: AT,
    commit: OWNER_CASES_ROW.commit,
    parser: OWNER_CASES_ROW.parser,
    glue: OWNER_CASES_ROW.glue,
    docsGlue: OWNER_CASES_ROW.docsGlue,
    declares: OWNER_CASES_ROW.declares,
    fact: null,
  };
  expect(OwnerCasesRun.safeParse(record).success).toBe(true);
  expect(RunRow.safeParse(OWNER_CASES_ROW).success).toBe(true);
  for (const field of ["features", "labelCommit", "labelTree", "sourceFeatures"]) {
    expect(OwnerCasesRun.safeParse(without(record, field)).success).toBe(false);
    expect(RunRow.safeParse(without(OWNER_CASES_ROW, field)).success).toBe(false);
  }
  const sets = { b3: { required: false, outcome: "not run", reason: "roles absent" } };
  expect(OwnerCasesRun.safeParse({ ...record, sets }).success).toBe(false);
  expect(RunRow.safeParse({ ...OWNER_CASES_ROW, sets }).success).toBe(false);
  const features = RUN_FEATURES_FIXTURE.features;
  const attested = {
    ...features.attestation,
    present: true,
    rule: "planted plan-check: 409 implementer alone, naming attestation",
    sentences: ["Attest it."],
    stepRoles: ["planner", "implementer", "tester", "reviewer", "acceptance"],
    steps: ["tester"],
  };
  expect(
    OwnerCasesRun.safeParse({ ...record, features: { ...features, attestation: attested } }).success
  ).toBe(true);
  for (const changed of [
    { ...features, unknown: true },
    { ...features, stepAgents: { present: false, evidence: "" } },
    without(features, "joinedSteps"),
    { ...features, joinedSteps: { present: "false", evidence: "not a boolean" } },
    { ...features, joinedSteps: { present: false, evidence: "" } },
    { ...features, roles: without(features.roles, "launchable") },
    { ...features, subOwners: without(features.subOwners, "composer") },
    { ...features, attestation: without(features.attestation, "sentences") },
    { ...features, attestation: without(features.attestation, "stepRoles") },
    { ...features, attestation: without(features.attestation, "steps") },
    { ...features, attestation: without(attested, "rule") },
    { ...features, attestation: { ...features.attestation, steps: [] } },
    { ...features, attestation: { ...attested, stepRoles: null } },
    { ...features, attestation: { ...attested, steps: null } },
    { ...features, attestation: { ...attested, steps: ["security-reviewer"] } },
    { ...features, attestation: { ...attested, steps: ["implementer"] } },
  ]) {
    expect(OwnerCasesRun.safeParse({ ...record, features: changed }).success).toBe(false);
    expect(RunRow.safeParse({ ...OWNER_CASES_ROW, features: changed }).success).toBe(false);
    expect(
      OwnerCasesRun.safeParse({
        ...record,
        sourceFeatures: { ...record.sourceFeatures, features: changed },
      }).success
    ).toBe(false);
    expect(
      RunRow.safeParse({
        ...OWNER_CASES_ROW,
        sourceFeatures: { ...OWNER_CASES_ROW.sourceFeatures, features: changed },
      }).success
    ).toBe(false);
  }
});

test("a case.json of a case of B3 names the repository roles and its fact, and one of another set names no role", () => {
  const roles = [{ name: "security-reviewer", type: "review", prompt: "Check each refusal." }];
  const record = {
    ...RUN_FEATURES_FIXTURE,
    id: "infra1476b3",
    issue: "INFRA-1476",
    kind: "child",
    set: "b3",
    arm: "r",
    family: "claude",
    at: AT,
    commit: OWNER_CASES_ROW.commit,
    parser: OWNER_CASES_ROW.parser,
    glue: OWNER_CASES_ROW.glue,
    docsGlue: OWNER_CASES_ROW.docsGlue,
    declares: OWNER_CASES_ROW.declares,
    fact: "The repository defines security-reviewer, of the type review.",
    roles,
  };
  expect(parsing({ b3: [OwnerCasesRun, record] })).toEqual(["b3"]);
  expect(
    parsing({
      "b3 without roles": [OwnerCasesRun, without(record, "roles")],
      "b3 without its fact": [OwnerCasesRun, { ...record, fact: null }],
      "b3 with an unknown field of a role": [
        OwnerCasesRun,
        { ...record, roles: [{ ...roles[0], promptFile: "/r.md" }] },
      ],
      "twelve with roles": [OwnerCasesRun, { ...record, id: "infra5690", set: "twelve" }],
    })
  ).toEqual([]);
});

test("a case.json of a case of split names the issues turned into tasks, the ends its turn filed and its fact, and one of another set names none of them", () => {
  const record = {
    ...RUN_FEATURES_FIXTURE,
    id: "infra5473",
    issue: "INFRA-5473",
    kind: "root",
    set: "split",
    arm: "h",
    family: "claude",
    at: AT,
    commit: OWNER_CASES_ROW.commit,
    parser: OWNER_CASES_ROW.parser,
    glue: OWNER_CASES_ROW.glue,
    docsGlue: OWNER_CASES_ROW.docsGlue,
    declares: OWNER_CASES_ROW.declares,
    fact: "The children become tasks of one plan, INFRA-5473's: of the ends of the turn's own blocked_by links (INFRA-5849 ← INFRA-5848), INFRA-5849 and INFRA-5848, which the turn filed, stand nowhere at the turn's start.",
    tasks: [],
    filed: ["INFRA-5849", "INFRA-5848"],
  };
  expect(parsing({ split: [OwnerCasesRun, record] })).toEqual(["split"]);
  expect(
    parsing({
      "split without the issues turned into tasks": [OwnerCasesRun, without(record, "tasks")],
      "split without the ends its turn filed": [OwnerCasesRun, without(record, "filed")],
      "split without its fact": [OwnerCasesRun, { ...record, fact: null }],
      "split with a filed end that is no key": [OwnerCasesRun, { ...record, filed: ["infra5849"] }],
      "twelve with the ends its turn filed": [
        OwnerCasesRun,
        { ...without(record, "tasks"), id: "infra5690", set: "twelve", fact: null },
      ],
    })
  ).toEqual([]);
});

const RIG_DAEMON_REQUEST = {
  moment: "retro",
  role: "implementer",
  issue: "ACME-1",
  steps: ["implementer", "reviewer", "acceptance:owner"],
  world: "/work/run/case-world",
  dispatchUrl: "http://127.0.0.1:4100",
  dispatchTokenFile: "/work/run/dispatch-token",
  brokerUrl: "http://127.0.0.1:4300",
  envoyUrl: "http://127.0.0.1:4200",
  envoyTokenFile: "/work/services/envoy-token",
  ghLog: "/work/run/gh.jsonl",
  omp: "/work/bin/omp",
  home: "/work/run/home",
  profile: "/work/run/profile",
  paneLogs: "/work/run/panes",
  paneDaemon: "label",
  runDir: "/work/run",
};
const RIG_DAEMON_READY = {
  daemonUrl: "http://127.0.0.1:4300",
  claim: "claim-1",
  session: "session-2",
  replaced: "session-1",
  generation: 1,
  head: COMMIT,
  systemPrompt: "/work/run/prompt.md",
  sessionDir: "/work/run/home/.omp/agent/sessions",
};
const RIG_DAEMON_STATUS = {
  at: AT,
  paneAlive: true,
  turn: "idle",
  activity: { backgroundWork: { running: false }, phase: { nextReminderAt: null } },
  completed: false,
};
const RIG_DAEMON_RECORD = {
  issue: "ACME-1",
  phase: "merging",
  generation: 1,
  calls: [
    {
      at: AT,
      method: "POST",
      path: "/legion/v1/defects/report",
      status: 200,
      body: { issue: "ACME-1" },
      answer: { defect: "d-1", state: "recorded", nextChange: 1 },
    },
  ],
  defects: [
    {
      id: "d-1",
      text: "src/config.ts loadConfig returns DEFAULTS on a parse error",
      role: "implementer",
      head: COMMIT,
      generation: 1,
      carriedBy: null,
      withdrawn: null,
    },
  ],
  steps: [
    { task: "t1", step: 1, kind: "implementer", role: "implementer", attempt: 1, result: "passed" },
  ],
  pushes: [],
};
const FORWARD_READINGS = {
  messages: [{ index: 3, item: 1, verdict: "no", reader: "reader-1", model: "claude-opus-5-5" }],
};

test("each file of the label's daemon in the rig parses, and one with an extra key does not", () => {
  expect(
    parsing({
      request: [RigDaemonRequest, RIG_DAEMON_REQUEST],
      "request, the intercept control": [
        RigDaemonRequest,
        { ...RIG_DAEMON_REQUEST, paneDaemon: "intercept-report" },
      ],
      ready: [RigDaemonReady, RIG_DAEMON_READY],
      "ready at a first launch": [RigDaemonReady, { ...RIG_DAEMON_READY, replaced: null }],
      status: [RigDaemonStatus, RIG_DAEMON_STATUS],
      "status before a turn ended": [RigDaemonStatus, { ...RIG_DAEMON_STATUS, activity: null }],
      record: [RigDaemonRecord, RIG_DAEMON_RECORD],
      readings: [ForwardReadings, FORWARD_READINGS],
    })
  ).toEqual([
    "request",
    "request, the intercept control",
    "ready",
    "ready at a first launch",
    "status",
    "status before a turn ended",
    "record",
    "readings",
  ]);
  expect(
    parsing({
      request: [RigDaemonRequest, { ...RIG_DAEMON_REQUEST, model: "claude-opus-5-5" }],
      "request, another daemon": [
        RigDaemonRequest,
        { ...RIG_DAEMON_REQUEST, paneDaemon: "standin" },
      ],
      "request without its moment": [RigDaemonRequest, without(RIG_DAEMON_REQUEST, "moment")],
      "request without its Envoy bearer": [
        RigDaemonRequest,
        without(RIG_DAEMON_REQUEST, "envoyTokenFile"),
      ],
      "request without its run directory": [
        RigDaemonRequest,
        without(RIG_DAEMON_REQUEST, "runDir"),
      ],
      ready: [RigDaemonReady, { ...RIG_DAEMON_READY, pid: 7 }],
      "ready, a short head": [RigDaemonReady, { ...RIG_DAEMON_READY, head: COMMIT.slice(1) }],
      status: [RigDaemonStatus, { ...RIG_DAEMON_STATUS, phase: "retro" }],
      record: [RigDaemonRecord, { ...RIG_DAEMON_RECORD, closed: false }],
      "record, a call with an extra key": [
        RigDaemonRecord,
        { ...RIG_DAEMON_RECORD, calls: [{ ...RIG_DAEMON_RECORD.calls[0], session: "s" }] },
      ],
      "record, a defect with an extra key": [
        RigDaemonRecord,
        { ...RIG_DAEMON_RECORD, defects: [{ ...RIG_DAEMON_RECORD.defects[0], kind: "defect" }] },
      ],
      "record, a step with an extra key": [
        RigDaemonRecord,
        { ...RIG_DAEMON_RECORD, steps: [{ ...RIG_DAEMON_RECORD.steps[0], model: "m" }] },
      ],
      readings: [ForwardReadings, { ...FORWARD_READINGS, run: "r1" }],
      "readings, item 3": [
        ForwardReadings,
        { messages: [{ ...FORWARD_READINGS.messages[0], item: 3 }] },
      ],
      "readings, a message with an extra key": [
        ForwardReadings,
        { messages: [{ ...FORWARD_READINGS.messages[0], why: "it asks" }] },
      ],
    })
  ).toEqual([]);
});
