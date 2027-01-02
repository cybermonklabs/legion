import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { hostToolsBin } from "@legion/test-fixtures/host-tools-bin";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { OWN_CONTRACT, plantLabel } from "./daemon-standin-harness";
import {
  attestPlan,
  FEATURE_PLANS,
  readLabelFeatures,
  subOwnerPlan,
  UNATTESTED_PLAN,
} from "./label-features";

const fresh = temporaryDirectories("label-features");
const HOST_TOOLS = {
  git: hostTool("git"),
  go: hostTool("go"),
  jq: hostTool("jq"),
  bash: hostTool("bash"),
};
const hostBin = hostToolsBin("label-features-tools", HOST_TOOLS);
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
const refused = (reasons: PlanReason[]) => ({
  status: 409,
  body: JSON.stringify({ code: "PLAN_REFUSED", error: "planted feature refusal", reasons }),
});
const UNATTESTED: PlanReason = {
  task: "rig-a",
  reason: "task rig-a has an implementation step that no step attests.",
};
const PLAN_ROLES = ["planner", "implementer", "tester", "reviewer", "acceptance"];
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
        expect(record.features.roles.launchable).toBe(on);
        expect(record.features.roles.evidence).toContain(
          `its prompt ${on ? "names" : "does not name"} zqprobedrole (testing)`
        );
      }
      if (feature === "attestation")
        expect(record.features.attestation.sentences).toEqual(
          on ? ["The owner must attest each implementation task."] : []
        );
    }
  });
}
