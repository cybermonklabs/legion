import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { OWN_CONTRACT, plantLabel } from "./daemon-standin-harness";
import {
  attestPlan,
  FEATURE_PLANS,
  labelFeaturesCommand,
  readLabelFeatures,
  subOwnerPlan,
  UNATTESTED_PLAN,
} from "./label-features";
import type { LabelFeatures } from "./label-features-contracts";
import { ownerCasesSet } from "./owner-cases";
import { OWNER_CASES_ROW_FIXTURE } from "./owner-cases-fixture";
import { ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { RunRow } from "./scored-runs-contracts";
import { hostToolsBin, realGit } from "./tree-key-fixtures";

const fresh = temporaryDirectories("label-features");
/** The host's own git, go, jq and bash, read here, before any directory of a row's own goes first
 * on a child's PATH (docs/testing/bun-tests.md, hostTool): every child of this file runs under a
 * HOME of its own (versionControlEnvironment), where a mise shim of one of them finds no
 * configuration it trusts and exits before the program runs. */
const HOST_TOOLS = { git: realGit, go: hostTool("go"), jq: hostTool("jq"), bash: hostTool("bash") };
/** A directory of a link to each of HOST_TOOLS, first on each child's PATH. */
const hostBin = hostToolsBin("label-features-tools", HOST_TOOLS);
// The reasons plan.Supported gives these probes, word for word (packages/daemon/internal/plan
// validate.go and validate_steps.go): quoted() writes a short key as the bare word, and Supported
// names every reason that applies, so the two-task probe, whose tasks are both sinks, gets three.
const YET = " This release of Legion does not carry it out yet.";
type PlanReason = { task: string; reason: string };
const TASK_COUNT: PlanReason = {
  task: "",
  reason: `the plan has 2 tasks (rig-a, rig-b), and this release runs one task for each issue.${YET}`,
};
const INDEPENDENT_LIMITS: PlanReason[] = [
  {
    task: "",
    reason: `the plan has 2 tasks that no task needs (rig-a, rig-b), and this release allows only one such task.${YET}`,
  },
  {
    task: "",
    reason: `the plan has 2 tasks that merge (rig-a, rig-b), and this release merges one task of an issue.${YET}`,
  },
];
const NEEDS: PlanReason = { task: "rig-b", reason: `task rig-b needs rig-a.${YET}` };
const REFUSALS: Record<Exclude<keyof typeof FEATURE_PLANS, "unjoinedSteps">, PlanReason[]> = {
  stepAgents: [{ task: "rig-a", reason: `step 2 of task rig-a names the key rig-agent.${YET}` }],
  joinedSteps: [
    {
      task: "",
      reason:
        'task rig-a: the step "tester+reviewer" is neither a role nor a role:key, where each matches [a-z][a-z0-9-]*.',
    },
  ],
  manyTasks: [TASK_COUNT, ...INDEPENDENT_LIMITS],
  needs: [NEEDS],
  subOwners: [{ task: "rig-a", reason: `task rig-a names owner.${YET}` }],
};
const TAKEN = { status: 200, body: '{"taken":true}' };
/** The route's 409 PLAN_REFUSED with REASONS; its error marks the body as the planted one. */
const refused = (reasons: PlanReason[]) => ({
  status: 409,
  body: JSON.stringify({ code: "PLAN_REFUSED", error: "planted feature refusal", reasons }),
});
/** A planted head's refusal of an implementation task that no step attests, in the planted
 * label's own words: the reader takes any reason that names attestation. */
const UNATTESTED: PlanReason = {
  task: "rig-a",
  reason: "task rig-a has an implementation step that no step attests.",
};
/** The step roles this repository's daemon declares (packages/daemon/internal/plan plan.go
 * builtinRoles), which a planted label declares unless a row gives it others. */
const PLAN_ROLES = ["planner", "implementer", "tester", "reviewer", "acceptance"];
/** A plan package whose non-test Go declares ROLES as builtinRoles, as plan.go does, beside a
 * comment and a string that name the declaration. */
const planGo = (roles: readonly string[]) =>
  [
    "package plan",
    "",
    "type RoleDef struct{ Name, Type string }",
    "",
    '// var builtinRoles = []RoleDef{{Name: "commented"}} is no declaration.',
    'var note = `var builtinRoles = []RoleDef{{Name: "quoted"}}`',
    "",
    "var builtinRoles = []RoleDef{",
    ...roles.map((role) => `\t{Name: ${JSON.stringify(role)}, Type: "planted"},`),
    "}",
    "",
  ].join("\n");

/** A built label whose planted entry takes every feature probe when `on` and refuses each with its
 * capability's reason otherwise (with `only`, it takes that probe alone, and the needs probe beside
 * manyTasks), whose non-test Go declares DeploymentRolesFragment and ComposeSubOwner when
 * `declaration`, and whose launch takes the field `roles` when `roles`; both default to `on`. Its
 * plan package declares `stepRoles` as builtinRoles (planGo, or `plan` as written where given; no
 * plan package where `stepRoles` is null), and a test file declares another builtinRoles. Its
 * plan-check refuses an implementation task that no step attests (UNATTESTED_PLAN) as unattested
 * (UNATTESTED) when `on`, whatever `only` is, and takes it otherwise; its composed owner prompts
 * name attestation (OWNER_SENTENCE) when `sentence`, which defaults to `on`. Its plan-check takes
 * the attestation probe (attestPlan) of each role of `attests` and refuses every other role's but
 * the implementer's as unattested, whichever `on` is: only a head whose plan-check refuses
 * UNATTESTED_PLAN has those probes sent. Its launch refuses a sub-owner's claim as a field it does
 * not know unless `subOwners` maps roles to prompts; then it composes the sub-owner of each role
 * the map names with that prompt, and its plan-check takes the plan of a task that names such a
 * role as its owner (subOwnerPlan) and refuses that of each other step role. */
function planted({
  on,
  declaration = on,
  roles = on,
  only,
  stepRoles = PLAN_ROLES,
  plan,
  attests = ["tester", "reviewer"],
  sentence = on,
  subOwners = false,
}: {
  on: boolean;
  declaration?: boolean;
  roles?: boolean;
  only?: keyof typeof FEATURE_PLANS;
  stepRoles?: readonly string[] | null;
  plan?: string;
  attests?: readonly string[];
  sentence?: boolean;
  subOwners?: false | Record<string, string>;
}) {
  requireHostTools("go", "bash", "git", "jq");
  const { label, entryDir } = plantLabel(fresh("label"), OWN_CONTRACT);
  writeFileSync(path.join(label, ".gitignore"), "feature-requests.jsonl\nprompt.txt\n");
  const env = {
    ...process.env,
    ...versionControlEnvironment(fresh("home")),
    PATH: `${hostBin}:${process.env.PATH ?? ""}`,
  };
  const git = (...argv: string[]) => {
    const got = Bun.spawnSync(["git", ...argv], {
      cwd: label,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (got.exitCode !== 0) throw new Error(got.stderr.toString());
    return got.stdout.toString().trim();
  };
  for (const pkg of ["daemon", "prompts"]) {
    const dir = path.join(label, "packages/daemon/internal", pkg);
    mkdirSync(dir, { recursive: true });
    const name = pkg === "daemon" ? "DeploymentRolesFragment" : "ComposeSubOwner";
    const signature =
      pkg === "prompts"
        ? "func (*Composer) ComposeSubOwner() {}"
        : "func DeploymentRolesFragment() {}";
    writeFileSync(
      path.join(dir, "features.go"),
      `package ${pkg}\ntype Composer struct{}\n// func ${name}() {}\nvar text = \`func ${name}() {}\`\n${declaration ? signature : ""}\n`
    );
    writeFileSync(path.join(dir, "ignored_test.go"), `package ${pkg}\nfunc ${name}() {}\n`);
  }
  if (stepRoles !== null) {
    const dir = path.join(label, "packages/daemon/internal/plan");
    mkdirSync(dir, { recursive: true });
    writeFileSync(path.join(dir, "roles.go"), plan ?? planGo(stepRoles));
    writeFileSync(
      path.join(dir, "roles_test.go"),
      'package plan\n\nvar builtinRoles = []RoleDef{{Name: "test-only"}}\n'
    );
  }
  writeFileSync(
    path.join(entryDir, "planted-feature-answers.json"),
    JSON.stringify({
      plans: [
        ...Object.entries(FEATURE_PLANS).map(([name, request]) => {
          if (name === "unjoinedSteps") return { request, answer: TAKEN };
          const enabled =
            on &&
            (only === undefined || name === only || (only === "manyTasks" && name === "needs"));
          return {
            request,
            answer: enabled ? TAKEN : refused(REFUSALS[name as keyof typeof REFUSALS]),
          };
        }),
        { request: UNATTESTED_PLAN, answer: on ? refused([UNATTESTED]) : TAKEN },
        ...(stepRoles ?? [])
          .filter((role) => role !== "implementer")
          .map((role) => ({
            request: attestPlan(role),
            answer: attests.includes(role) ? TAKEN : refused([UNATTESTED]),
          })),
        ...(subOwners === false ? [] : (stepRoles ?? [])).map((role) => ({
          request: subOwnerPlan(role),
          answer:
            subOwners !== false && role in subOwners
              ? TAKEN
              : refused([
                  {
                    task: "rig-a",
                    reason: `task rig-a names the role ${role} as its owner, which this label gives no sub-owner.`,
                  },
                ]),
        })),
      ],
      prompt: sentence
        ? "The owner must attest each implementation task.\nKeep the plan."
        : "Keep the plan.",
      roles,
      subOwners,
    })
  );
  // The commit's identity is the fixture's own, as label-texts.test.ts gives it: the git config is
  // /dev/null, and no inherited GIT_AUTHOR_* or GIT_COMMITTER_* is needed.
  git("init", "-q", "-b", "main");
  git("add", "-A");
  git(
    "-c",
    "user.name=Label Test",
    "-c",
    "user.email=label@example.invalid",
    "commit",
    "-qm",
    "planted label"
  );
  return { label, entryDir, env, git };
}

/** Each request the planted entry was given. */
function requestsSeen(entryDir: string): unknown[] {
  return readFileSync(path.join(entryDir, "feature-requests.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

for (const feature of [
  "stepAgents",
  "joinedSteps",
  "manyTasks",
  "subOwners",
  "roles",
  "attestation",
] as const) {
  test(`feature ${feature} reads the planted answer, not a cause name`, () => {
    for (const on of [true, false]) {
      const fixture = planted({
        on,
        only: feature === "roles" || feature === "attestation" ? undefined : feature,
      });
      const record = readLabelFeatures(fixture.label, fixture.env);
      expect(record.features[feature].present).toBe(on);
      expect(record.features[feature].evidence.length).toBeGreaterThan(0);
      const seen = requestsSeen(fixture.entryDir);
      if (feature === "stepAgents" || feature === "joinedSteps" || feature === "manyTasks") {
        expect(seen).toContainEqual(FEATURE_PLANS[feature]);
        expect(record.features[feature].evidence).toContain(on ? "200" : "409");
        if (!on) {
          expect(record.features[feature].evidence).toContain("planted feature refusal");
          const reason = REFUSALS[feature][0]?.reason;
          expect(reason).toBeTruthy();
          expect(record.features[feature].evidence).toContain(
            JSON.stringify(reason ?? "").slice(1, -1)
          );
        }
      }
      if (feature === "joinedSteps") {
        expect(seen).toContainEqual(FEATURE_PLANS.unjoinedSteps);
        expect(record.features.joinedSteps.evidence).toContain(
          `plan-check ${JSON.stringify(FEATURE_PLANS.unjoinedSteps)} -> 200 ${TAKEN.body}`
        );
      }
      if (feature === "subOwners") {
        expect(seen).toContainEqual(FEATURE_PLANS.subOwners);
        expect(record.features.subOwners.plan.present).toBe(on);
        expect(record.features.subOwners.composer.present).toBe(on);
      }
      if (feature === "roles") {
        expect(
          seen.some(
            (request) =>
              typeof request === "object" &&
              request !== null &&
              "roles" in request &&
              Array.isArray(request.roles)
          )
        ).toBe(true);
        expect(record.features.roles.launchable).toBe(on);
        if (!on) expect(record.features.roles.evidence).toContain('unknown field "roles"');
      }
      if (feature === "attestation")
        expect(record.features.attestation.sentences).toEqual(
          on ? ["The owner must attest each implementation task."] : []
        );
    }
  });
}

function scoredFeatureRun(
  label: LabelFeatures,
  source: LabelFeatures,
  arm: "h" | "e" = "h",
  runs = fresh("runs")
) {
  const name = `owner-cases-infra5690-${arm}-claude-${arm === "h" ? "head" : "ctl-e"}-1`;
  mkdirSync(path.join(runs, name));
  const row = RunRow.parse({
    ...OWNER_CASES_ROW_FIXTURE,
    ...label,
    sourceFeatures: source,
    run: name,
    label: arm === "h" ? "head" : "ctl-e",
    case: `infra5690-${arm}-claude`,
    pass: true,
    clauses: [{ id: "read", clause: "read", pass: true, evidence: "planted", counts: {} }],
    reach: [],
    planned: 0,
    declares: {
      fileUnderRoleNameRefusal: false,
      specWriter: false,
      roleFileConversion: false,
      filePreconditionRefusal: false,
      fileVersionTokens: false,
      uploadPrecondition: false,
      approvalCarriesVersion: false,
    },
  });
  writeFileSync(path.join(runs, name, "row.json"), JSON.stringify(row));
  return runs;
}

// Only arm h takes runs of B3 (owner-cases.ts ARMS), so only its line names the set: the lines of
// n, d and e, which take none of its runs, name nothing of it.
test("a B3 set with roles present but no launch field is not run and its cell is UNKNOWN", () => {
  const fixture = planted({ on: false, declaration: true, roles: false });
  const label = readLabelFeatures(fixture.label, fixture.env);
  expect(ownerCasesSet(label.features, "b3")).toMatchObject({
    required: true,
    outcome: "not run",
    reason: expect.stringContaining('"roles"'),
  });
  const runs = scoredFeatureRun(label, label);
  expect(ownerCasesCells(runs).find((cell) => cell.cell === "set:b3")).toMatchObject({
    verdict: "UNKNOWN",
    count: 20,
    scored: 0,
    notRun: expect.stringContaining('"roles"'),
  });
  const lines = ownerCasesArmLines(runs);
  expect(lines.map((line) => line.split(",")[0])).toEqual(["arm h", "arm n", "arm d", "arm e"]);
  expect(lines[0]).toContain(
    'set b3: not run: roles present, but launch refuses the field "roles"; verdict UNKNOWN'
  );
  expect(
    lines.slice(1).filter((line) => line.includes("set b3") || line.includes("set split"))
  ).toEqual([]);
});

// Catches: a read that runs `go run` where the run names Bazel's build of label-features.go, one
// that runs a build where the run names none, or a named build that does not exist taken as unset.
test("label-features.go runs as the build SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM names, by go run where it names none, and a named build that does not exist is refused", () => {
  const restore = captureEnvironment(["SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM"]);
  try {
    delete process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM;
    expect(labelFeaturesCommand()).toEqual([
      "go",
      "run",
      path.join(import.meta.dir, "label-features.go"),
    ]);
    const built = path.join(fresh("label-features-build"), "label_features");
    writeFileSync(built, "");
    process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM = built;
    expect(labelFeaturesCommand()).toEqual([built]);
    process.env.SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM = `${built}-missing`;
    expect(() => labelFeaturesCommand()).toThrow(
      `SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM names ${JSON.stringify(`${built}-missing`)}, which does not exist`
    );
  } finally {
    restore();
  }
});
