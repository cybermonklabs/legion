import { expect, test } from "bun:test";
import { chmodSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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
import type { LabelFeatures } from "./label-features-contracts";
import { ownerCasesSet } from "./owner-cases";
import { OWNER_CASES_ROW_FIXTURE } from "./owner-cases-fixture";
import { ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { RunRow } from "./scored-runs-contracts";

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

test("a B3 set with roles present whose launch tells no role file is not run and its cell is UNKNOWN", () => {
  const fixture = planted({ on: false, declaration: true, roles: false });
  const label = readLabelFeatures(fixture.label, fixture.env);
  const reason =
    "roles present, but the owner's launch tells it no role of its workspace's role files";
  expect(ownerCasesSet(label.features, "b3")).toMatchObject({
    required: true,
    outcome: "not run",
    reason,
  });
  const runs = scoredFeatureRun(label, label);
  expect(ownerCasesCells(runs).find((cell) => cell.cell === "set:b3")).toMatchObject({
    verdict: "UNKNOWN",
    count: 20,
    scored: 0,
    notRun: expect.stringContaining(reason),
  });
  const lines = ownerCasesArmLines(runs);
  expect(lines.map((line) => line.split(",")[0])).toEqual(["arm h", "arm n", "arm d", "arm e"]);
  expect(lines[0]).toContain(
    "set b3: not run: roles present, but the owner's launch tells it no role of its workspace's role files; verdict UNKNOWN"
  );
  expect(
    lines.slice(1).filter((line) => line.includes("set b3") || line.includes("set split"))
  ).toEqual([]);
});

const KEY_STEPS = ["rev-parse", "status", "diff", "ls-files", "sha256sum"] as const;
type Environment = Record<string, string | undefined>;

function failingStep(step: (typeof KEY_STEPS)[number]): string {
  const dir = fresh(`fails-${step}`);
  if (step === "sha256sum") {
    writeFileSync(
      path.join(dir, step),
      `#!/bin/sh\necho '${step}: planted failure' >&2\nexit 1\n`,
      { mode: 0o755 }
    );
    return dir;
  }
  const realGit = HOST_TOOLS.git;
  if (realGit === null) throw new Error("a failing step of tree_key needs git on this host's PATH");
  writeFileSync(
    path.join(dir, "git"),
    `#!/bin/sh\nfor word in "$@"; do\n  if [ "$word" = ${step} ]; then echo 'git ${step}: planted failure' >&2; exit 1; fi\ndone\nexec '${realGit}' "$@"\n`,
    { mode: 0o755 }
  );
  return dir;
}

function plantKeyTree(tree: string, env: Environment): string {
  const git = (...argv: string[]) => {
    const ran = Bun.spawnSync(["git", ...argv], { cwd: tree, env, stdout: "pipe", stderr: "pipe" });
    if (ran.exitCode !== 0) throw new Error(`git ${argv.join(" ")}: ${ran.stderr.toString()}`);
  };
  for (const dir of ["rubrics", "controls"]) {
    mkdirSync(path.join(tree, dir), { recursive: true });
    writeFileSync(path.join(tree, dir, "kept.md"), `the ${dir} a run must not read\n`);
  }
  writeFileSync(path.join(tree, "README.md"), "the label\n");
  git("init", "-q", "-b", "main");
  git("add", "-A");
  git("-c", "user.name=Key Test", "-c", "user.email=key@example.invalid", "commit", "-qm", "tree");
  writeFileSync(path.join(tree, "README.md"), "the label, changed\n");
  writeFileSync(path.join(tree, "untracked.txt"), "a file git does not track\n");
  return tree;
}

function takeDirectories(tree: string, unreadable: boolean): () => void {
  rmSync(path.join(tree, "controls"), { recursive: true });
  const rubrics = path.join(tree, "rubrics");
  if (unreadable) chmodSync(rubrics, 0o000);
  return () => chmodSync(rubrics, 0o755);
}

function treeKey(
  tree: string,
  env: Environment
): { code: number; key: string; stderr: string } {
  const ran = Bun.spawnSync(["bash", path.join(import.meta.dir, "label-texts.sh"), "key", tree], {
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  return { code: ran.exitCode, key: ran.stdout.toString().trim(), stderr: ran.stderr.toString() };
}

function keyEnvironment() {
  requireHostTools("git", "bash");
  return {
    ...process.env,
    ...versionControlEnvironment(fresh("key-home")),
    PATH: `${hostBin}:${process.env.PATH ?? ""}`,
  };
}

function takenTrees() {
  const env = keyEnvironment();
  const listed = plantKeyTree(fresh("listed-tree"), env);
  const unlisted = plantKeyTree(fresh("unlisted-tree"), env);
  const recorded = treeKey(listed, env);
  const before = treeKey(unlisted, env);
  const map = path.join(fresh("key-map"), "tree-keys");
  writeFileSync(map, `${recorded.key} ${listed}\n`);
  const giveBack = takeDirectories(listed, true);
  takeDirectories(unlisted, false);
  const mapped = { ...env, RIG_TEXTS_TREE_KEYS: map };
  return { env, mapped, listed, unlisted, recorded, before, giveBack };
}

test("a tree the key map lists answers its recorded key once its directories are taken; an unlisted tree works out its key as before", () => {
  const { env, mapped, listed, unlisted, recorded, before, giveBack } = takenTrees();
  try {
    expect(
      [recorded, before].map(({ code, key, stderr }) => ({
        code,
        digest: /^[0-9a-f]{40}-[0-9a-f]{12}$/.test(key),
        stderr,
      }))
    ).toEqual([
      { code: 0, digest: true, stderr: "" },
      { code: 0, digest: true, stderr: "" },
    ]);
    expect(treeKey(listed, mapped)).toEqual(recorded);
    expect(treeKey(listed, env).key).not.toBe(recorded.key);
    const worked = treeKey(unlisted, mapped);
    expect(worked).toEqual(treeKey(unlisted, env));
    expect({ code: worked.code, changed: worked.key !== before.key }).toEqual({
      code: 0,
      changed: true,
    });
  } finally {
    giveBack();
  }
});

test("a tree the key map lists answers its recorded key with no step of its own, so a failing step refuses only an unlisted tree's key, as before", () => {
  const { env, mapped, listed, unlisted, recorded, giveBack } = takenTrees();
  try {
    for (const step of KEY_STEPS) {
      const failing = failingStep(step);
      const at = (base: typeof env) => ({ ...base, PATH: `${failing}:${env.PATH}` });
      const refused = treeKey(unlisted, at(mapped));
      expect({ step, listed: treeKey(listed, at(mapped)), refused }).toEqual({
        step,
        listed: recorded,
        refused: treeKey(unlisted, at(env)),
      });
      expect({ step, code: refused.code }).toEqual({ step, code: 1 });
    }
  } finally {
    giveBack();
  }
});

test("a key map that cannot be read, or holds a line of no '<key> <tree>' form, is refused, and no key is worked out", () => {
  const env = keyEnvironment();
  const tree = plantKeyTree(fresh("refused-tree"), env);
  const absent = path.join(fresh("no-map"), "tree-keys");
  expect(treeKey(tree, { ...env, RIG_TEXTS_TREE_KEYS: absent })).toEqual({
    code: 1,
    key: "",
    stderr: `label-texts: the key map ${absent} (RIG_TEXTS_TREE_KEYS) is no file this user can read\n`,
  });
  const malformed = path.join(fresh("bad-map"), "tree-keys");
  writeFileSync(malformed, `not-a-key ${tree}\n`);
  expect(treeKey(tree, { ...env, RIG_TEXTS_TREE_KEYS: malformed })).toEqual({
    code: 1,
    key: "",
    stderr: `label-texts: the key map ${malformed} holds the line 'not-a-key ${tree}', which is no '<key> <absolute tree path>' line\n`,
  });
});
