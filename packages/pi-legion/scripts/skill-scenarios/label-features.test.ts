import { expect, test } from "bun:test";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { OWN_CONTRACT, plantLabel } from "./daemon-standin-harness";
import {
  attestPlan,
  FEATURE_PLANS,
  keptLabelFeatures,
  labelFeaturesCommand,
  labelTree,
  readLabelFeatures,
  subOwnerPlan,
  UNATTESTED_PLAN,
} from "./label-features";
import type { LabelFeatures } from "./label-features-contracts";
import { ownerCasesSet } from "./owner-cases";
import { OWNER_CASES_SETS } from "./owner-cases-contracts";
import { OWNER_CASES_ROW_FIXTURE } from "./owner-cases-fixture";
import { ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { PlanRequest, RunRow } from "./scored-runs-contracts";
import { failingStep, hostToolsBin, KEY_STEPS, realGit } from "./tree-key-fixtures";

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
/** The same refusal worded as unattested, a word that names attestation too. */
const UNATTESTED_WORD: PlanReason = { task: "rig-a", reason: "task rig-a is unattested." };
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

/** Replaces the planted answer to FEATURE's plan request with ANSWER. */
function plantAnswer(entryDir: string, feature: keyof typeof FEATURE_PLANS, answer: unknown) {
  plantAnswerOf(entryDir, FEATURE_PLANS[feature], answer);
}
/** Replaces the planted answer to the plan request REQUEST with ANSWER. */
function plantAnswerOf(entryDir: string, request: unknown, answer: unknown) {
  const file = path.join(entryDir, "planted-feature-answers.json");
  const answers = JSON.parse(readFileSync(file, "utf8"));
  answers.plans.find(
    (entry: { request: unknown }) => JSON.stringify(entry.request) === JSON.stringify(request)
  ).answer = answer;
  writeFileSync(file, JSON.stringify(answers));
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

test("subOwners preserves admission with a missing composer; declarations in comments, strings and tests do not count", () => {
  for (const [route, composer] of [
    [true, false],
    [false, true],
  ] as const) {
    const fixture = planted({ on: route, declaration: composer });
    const { subOwners } = readLabelFeatures(fixture.label, fixture.env).features;
    expect(subOwners).toMatchObject({
      present: route,
      plan: { present: route },
      composer: { present: composer },
      launch: { present: route ? false : null },
    });
    if (route && !composer)
      expect(subOwners.evidence).toContain("incomplete: missing ComposeSubOwner");
  }
});

test("joinedSteps records absence for grammar and Supported refusals when the unjoined baseline is taken", () => {
  for (const reasons of [
    REFUSALS.joinedSteps,
    [{ task: "rig-a", reason: "the joined step is not carried out by this release" }],
  ]) {
    const fixture = planted({ on: false });
    plantAnswer(fixture.entryDir, "joinedSteps", refused(reasons));
    const feature = readLabelFeatures(fixture.label, fixture.env).features.joinedSteps;
    expect(feature.present).toBe(false);
    expect(feature.evidence).toContain(JSON.stringify(FEATURE_PLANS.joinedSteps));
    expect(feature.evidence).toContain(JSON.stringify(FEATURE_PLANS.unjoinedSteps));
    const reason = reasons[0]?.reason;
    expect(reason).toBeTruthy();
    expect(feature.evidence).toContain(JSON.stringify(reason ?? "").slice(1, -1));
  }
});

test("joinedSteps treats an unknown answer or a refused unjoined baseline as a rig error", () => {
  for (const [feature, answer] of [
    ["joinedSteps", { status: 400, body: '{"code":"BAD_REQUEST"}' }],
    ["joinedSteps", { status: 500, body: refused(REFUSALS.joinedSteps).body }],
    ["joinedSteps", { status: 409, body: '{"code":"PLAN_REFUSED","reasons":[]}' }],
    ["unjoinedSteps", refused(REFUSALS.joinedSteps)],
  ] as const) {
    const fixture = planted({ on: true });
    plantAnswer(fixture.entryDir, feature, answer);
    expect(() => readLabelFeatures(fixture.label, fixture.env)).toThrow(
      "the label did not answer the joinedSteps capability probe"
    );
  }
});

test("a cached feature record without joinedSteps, or with an unrecognized feature, fails explicitly", () => {
  const fixture = planted({ on: false });
  const cache = fresh("cache");
  const target = keptLabelFeatures(fixture.label, cache, fixture.env);
  const record = JSON.parse(readFileSync(target, "utf8"));
  const { joinedSteps: _joinedSteps, ...old } = record.features;
  for (const features of [old, { ...record.features, unrecognized: true }]) {
    writeFileSync(target, JSON.stringify({ ...record, features }));
    expect(() => keptLabelFeatures(fixture.label, cache, fixture.env)).toThrow();
  }
});

// Catches: a cached record whose attestation holds no answer of the attestation capability probe
// reused rather than refused. Such a record read attestation from a prompt's sentence: here it
// says attestation present, with the step roles and the steps a probe of them found, at a head
// whose prompt names attestation and whose plan-check takes an implementation task that no step
// attests. The reader's own record of that head is reused, and once the refused record is removed
// the head is read again, attestation absent.
test("a cached feature record whose attestation holds no rule, as one read from a prompt's sentence, fails explicitly until it is removed", () => {
  const fixture = planted({ on: false, sentence: true });
  const cache = fresh("cache");
  const target = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(keptLabelFeatures(fixture.label, cache, fixture.env)).toBe(target);
  const record = JSON.parse(readFileSync(target, "utf8"));
  const { rule: _rule, ...attestation } = record.features.attestation;
  const old = {
    ...attestation,
    present: true,
    stepRoles: PLAN_ROLES,
    steps: ["tester", "reviewer"],
  };
  writeFileSync(
    target,
    JSON.stringify({ ...record, features: { ...record.features, attestation: old } })
  );
  expect(() => keptLabelFeatures(fixture.label, cache, fixture.env)).toThrow();
  rmSync(target);
  const again = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(JSON.parse(readFileSync(again, "utf8")).features.attestation.present).toBe(false);
});

/** The owner's attestation sentence of a planted label of `sentence`. */
const OWNER_SENTENCE = "The owner must attest each implementation task.";
/** Each launch request of a sub-owner's claim the planted entry was given: the role its task names
 * as its owner. */
const subOwnerLaunches = (entryDir: string) =>
  requestsSeen(entryDir).flatMap((request) => {
    const asked = request as {
      claim?: { role?: string; task?: string };
      plan?: { blocks: { id: string; attributes: Record<string, string> }[] };
    };
    return asked.claim?.role === "sub-owner"
      ? asked.plan?.blocks
          .filter((block) => block.id === asked.claim?.task)
          .map((block) => block.attributes.owner)
      : [];
  });

// Catches: a sub-owner's launch recorded without asking the label's own launch, a label that
// refuses a sub-owner's claim read as one that composes it (or the reverse), a refusal of any
// other kind read as absence rather than the rig's error, a probe sent where the plan-check
// refuses a task's owner, and a sub-owner of a role whose plan the label takes that its launch does
// not compose taken as absent. The control of the first row: the same head whose launch takes no
// sub-owner's claim records it absent, with the refusal's line.
test("subOwners.launch reads the label's own launch of a sub-owner's claim, and only where the plan-check takes a task's owner", () => {
  const composes = planted({
    on: true,
    subOwners: { architect: "Write the parts.", tester: "Test the parts." },
  });
  const launched = readLabelFeatures(composes.label, composes.env).features.subOwners;
  expect(launched.launch).toEqual({
    present: true,
    evidence:
      "launch of the sub-owner of task rig-a, owner architect -> exit 0, LaunchAnswer with a task",
  });
  // The architect's, then each step role's whose plan the plan-check takes: the tester's alone.
  expect(subOwnerLaunches(composes.entryDir)).toEqual(["architect", "tester"]);

  const refuses = planted({ on: true });
  const refused = readLabelFeatures(refuses.label, refuses.env).features.subOwners;
  expect(refused.launch).toEqual({
    present: false,
    evidence:
      'launch of the sub-owner of task rig-a, owner architect -> exit 1: rig_launch_test.go:56: the launch request: json: unknown field "task"',
  });
  expect(refused.evidence).toContain('unknown field "task"');

  const unadmitted = planted({ on: false, subOwners: { architect: "Write the parts." } });
  expect(readLabelFeatures(unadmitted.label, unadmitted.env).features.subOwners.launch).toEqual({
    present: null,
    evidence: "not probed: the label's plan-check refuses a task's owner",
  });
  expect(subOwnerLaunches(unadmitted.entryDir)).toEqual([]);

  // A launch that fails otherwise than by refusing the claim's fields is the rig's error: the
  // architect's, and a tester's whose plan the plan-check takes.
  for (const [subOwners, takesTester, error] of [
    [
      { tester: "Test the parts." },
      false,
      "the launch of the sub-owner of task rig-a, owner architect exited",
    ],
    [
      { architect: "Write the parts." },
      true,
      "the launch of the sub-owner of task rig-a, owner tester exited",
    ],
  ] as const) {
    const broken = planted({ on: true, subOwners: { ...subOwners } });
    if (takesTester) plantAnswerOf(broken.entryDir, subOwnerPlan("tester"), TAKEN);
    expect(() => readLabelFeatures(broken.label, broken.env)).toThrow(error);
  }
});

// Catches: arm a's sentences read from the owner's prompts alone where the label launches
// sub-owners, so a sentence that names attestation in a sub-owner's prompt stays in arm a's
// prompts, or read from a sub-owner whose plan the label refuses, which no run starts, or a
// sentence that names attestation as unattested left out of them. The control: the same head
// whose launch composes no sub-owner lists the owner's sentence alone.
test("attestation's sentences are those of the owner's prompts and of each sub-owner's the label launches", () => {
  const prompts = {
    architect: "Write the parts. A sub-owner attests nothing it wrote.",
    tester: "A tester sub-owner's part attests its task. No task stays unattested.",
  };
  const withSubOwners = planted({ on: true, subOwners: prompts });
  const { attestation } = readLabelFeatures(withSubOwners.label, withSubOwners.env).features;
  expect(attestation.sentences).toEqual([
    OWNER_SENTENCE,
    "A sub-owner attests nothing it wrote.",
    "A tester sub-owner's part attests its task.",
    "No task stays unattested.",
  ]);
  expect(attestation.evidence).toContain(
    "launch root and child architect and the sub-owner of architect, tester -> exit 0; no sub-owner of planner:"
  );
  const owners = planted({ on: true });
  expect(readLabelFeatures(owners.label, owners.env).features.attestation.sentences).toEqual([
    OWNER_SENTENCE,
  ]);
});

// Catches: attesting steps written by hand (a tester and a reviewer whatever the head says), read
// from a cause's name rather than the head's own answer, probed over a list of the rig's own rather
// than the step roles the head's code declares, or with the implementer itself or a bare
// `acceptance` among them. The planted head declares this repository's five step roles, takes
// `implementer tester` alone and refuses every other role's plan, naming attestation, so the
// record lists tester alone, and each probe's request and answer are its evidence; a head that
// declares other roles is probed over those.
test("attestation's steps are the head's own step roles whose probe its plan-check takes, the implementer left out", () => {
  const fixture = planted({ on: true, attests: ["tester"] });
  const { attestation } = readLabelFeatures(fixture.label, fixture.env).features;
  expect({
    present: attestation.present,
    stepRoles: attestation.stepRoles,
    steps: attestation.steps,
  }).toEqual({ present: true, stepRoles: PLAN_ROLES, steps: ["tester"] });
  // Each one-task plan-check request the entry was given whose steps are an implementer and one
  // role, bare or with the key `owner`: the attestation probes, in the order they were sent.
  const probed = requestsSeen(fixture.entryDir).flatMap((seen) => {
    const request = PlanRequest.safeParse(seen);
    const steps =
      request.success && request.data.blocks.length === 1
        ? request.data.blocks[0]?.attributes.steps
        : undefined;
    return steps !== undefined && /^implementer [a-z][a-z0-9-]*(:owner)?$/.test(steps)
      ? [steps]
      : [];
  });
  expect(probed).toEqual([
    "implementer planner",
    "implementer tester",
    "implementer reviewer",
    "implementer acceptance:owner",
  ]);
  expect(attestation.evidence).toContain(
    "packages/daemon/internal/plan/roles.go:8: builtinRoles planner, implementer, tester, reviewer, acceptance"
  );
  expect(attestation.evidence).toContain(
    `plan-check ${JSON.stringify(attestPlan("planner"))} -> ${refused([UNATTESTED]).status} ${refused([UNATTESTED]).body}`
  );
  expect(attestation.evidence).toContain(
    `plan-check ${JSON.stringify(attestPlan("tester"))} -> 200 ${TAKEN.body}`
  );

  const renamed = planted({
    on: true,
    stepRoles: ["implementer", "checker", "acceptance"],
    attests: ["checker", "acceptance"],
  });
  const read = readLabelFeatures(renamed.label, renamed.env).features.attestation;
  expect({ stepRoles: read.stepRoles, steps: read.steps }).toEqual({
    stepRoles: ["implementer", "checker", "acceptance"],
    steps: ["checker", "acceptance"],
  });
  for (const role of ["planner", "tester", "reviewer"])
    expect(requestsSeen(renamed.entryDir)).not.toContainEqual(attestPlan(role));
});

// Catches: an answer to an attestation probe that is neither a 200 nor a refusal naming attestation
// read as a step that does not attest, which would make the attestation item fail every plan for
// a reason of the rig's own; and the same answer to the probe of an implementation task that no
// step attests (UNATTESTED_PLAN) read as attestation present or absent, which would make split
// required, or not, for a reason of the rig's own.
test("an attestation probe answered with another refusal, or another status, is a rig error that names the probe", () => {
  for (const [request, probe, reason] of [
    [
      attestPlan("planner"),
      "attestation probe of the step planner",
      "step 2 of task rig-a names planner after the implementer.",
    ],
    [UNATTESTED_PLAN, "attestation capability probe", "task rig-a has no step reviewer."],
  ] as const)
    for (const answer of [
      refused([{ task: "rig-a", reason }]),
      { status: 400, body: '{"code":"BAD_REQUEST","error":"planted"}' },
    ]) {
      const fixture = planted({ on: true, attests: ["tester"] });
      plantAnswerOf(fixture.entryDir, request, answer);
      expect(() => readLabelFeatures(fixture.label, fixture.env)).toThrow(
        `the label did not answer the ${probe}: plan-check ${JSON.stringify(request)} -> ${answer.status} ${answer.body}`
      );
    }
});

// Catches: a list of roles of the rig's own standing in for a head whose step roles cannot be read:
// one with no plan package, none of whose non-test Go declares builtinRoles, or whose builtinRoles
// is no []RoleDef literal of string names. Each is a rig error that names what is missing.
test("a head whose step roles cannot be read from its builtinRoles is a rig error that names what is missing", () => {
  for (const [stepRoles, plan, error] of [
    [null, undefined, "the label's step roles (builtinRoles of packages/daemon/internal/plan):"],
    [
      PLAN_ROLES,
      "package plan\n\ntype RoleDef struct{ Name string }\n",
      "the non-test Go of packages/daemon/internal/plan declares no var builtinRoles, the label's step roles",
    ],
    [
      PLAN_ROLES,
      "package plan\n\ntype RoleDef struct{ Name string }\n\nvar builtinRoles = rolesOf()\n",
      "packages/daemon/internal/plan/roles.go:5: builtinRoles is no composite literal",
    ],
    [
      PLAN_ROLES,
      'package plan\n\ntype RoleDef struct{ Name string }\n\nvar name = "planner"\n\nvar builtinRoles = []RoleDef{{Name: name}}\n',
      "packages/daemon/internal/plan/roles.go:7: builtinRoles element 1 names no Name as a string literal",
    ],
  ] as const) {
    const fixture = planted({ on: true, stepRoles, plan });
    expect(() => readLabelFeatures(fixture.label, fixture.env)).toThrow(error);
  }
});

// Catches: attestation read from the composed prompts rather than from the head's plan-check: the
// planted head's prompts name no attestation, and its plan-check refuses an implementation task
// that no step attests (UNATTESTED_PLAN), naming attestation, so the record reads it present, with
// the step roles the head declares, each probed but the implementer, and that refusal as its rule.
// Also a refusal that names attestation as unattested, of that plan or of a step's, read as one
// that does not name it, which fails the read as a rig error.
test("a label whose plan-check refuses an implementation task that no step attests reads attestation present, though no prompt names it, whether its reason says attests or unattested", () => {
  for (const reason of [UNATTESTED, UNATTESTED_WORD]) {
    const fixture = planted({ on: false });
    plantAnswerOf(fixture.entryDir, UNATTESTED_PLAN, refused([reason]));
    for (const role of ["planner", "acceptance"])
      plantAnswerOf(fixture.entryDir, attestPlan(role), refused([reason]));
    const { attestation } = readLabelFeatures(fixture.label, fixture.env).features;
    expect({
      present: attestation.present,
      sentences: attestation.sentences,
      stepRoles: attestation.stepRoles,
      steps: attestation.steps,
    }).toEqual({
      present: true,
      sentences: [],
      stepRoles: PLAN_ROLES,
      steps: ["tester", "reviewer"],
    });
    const answer = `plan-check ${JSON.stringify(UNATTESTED_PLAN)} -> 409 ${refused([reason]).body}`;
    expect(attestation.rule).toBe(answer);
    expect(attestation.evidence).toContain(answer);
    const seen = requestsSeen(fixture.entryDir);
    for (const role of ["planner", "tester", "reviewer", "acceptance"])
      expect(seen).toContainEqual(attestPlan(role));
  }
});

// Catches: attestation read from a prompt's sentence that names it, at a head whose plan-check
// takes an implementation task that no step attests and so holds no such rule; and steps probed,
// or recorded as none, at such a head, which would read a head without the rule as one whose steps
// attest nothing. The sentence stays in the record, since arm a's control takes it out. The step
// roles are not read either: the planted head declares none, and the read still succeeds.
test("a label whose plan-check takes an implementation task that no step attests reads attestation absent though its prompt names it, and probes no step", () => {
  const fixture = planted({ on: false, sentence: true, stepRoles: null });
  const { attestation } = readLabelFeatures(fixture.label, fixture.env).features;
  expect({
    present: attestation.present,
    sentences: attestation.sentences,
    stepRoles: attestation.stepRoles,
    steps: attestation.steps,
  }).toEqual({ present: false, sentences: [OWNER_SENTENCE], stepRoles: null, steps: null });
  expect(attestation.evidence).toContain(
    `plan-check ${JSON.stringify(UNATTESTED_PLAN)} -> 200 ${TAKEN.body}`
  );
  const seen = requestsSeen(fixture.entryDir);
  for (const role of PLAN_ROLES) expect(seen).not.toContainEqual(attestPlan(role));
});

// labelTree keys a tree with label-texts.sh's own tree_key (its `key` verb), which checks each git
// step and the hash, so a failed one fails the key: no record is written, and none is reused,
// neither the clean commit's nor one held under the partial key `<commit>-`. The tree has a
// changed tracked file and untracked ones, so the diff and the listing both count.
test("features are cached by commit and tree digest, including an untracked source, and a failed git step or hash writes and reuses no record", () => {
  const fixture = planted({ on: false });
  const cache = fresh("cache");
  const first = keptLabelFeatures(fixture.label, cache, fixture.env);
  const requests = readFileSync(path.join(fixture.entryDir, "feature-requests.jsonl"), "utf8");
  const second = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(first).toBe(second);
  expect(readFileSync(path.join(fixture.entryDir, "feature-requests.jsonl"), "utf8")).toBe(
    requests
  );
  writeFileSync(
    path.join(fixture.label, "packages/daemon/internal/daemon/extra.go"),
    "package daemon\nfunc DeploymentRolesFragment() {}\n"
  );
  expect(labelTree(fixture.label, fixture.env)).toContain("-");
  const changed = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(changed).not.toBe(first);
  expect(JSON.parse(readFileSync(changed, "utf8")).features.roles.present).toBe(true);
  expect(readdirSync(cache).length).toBe(2);
  appendFileSync(
    path.join(fixture.label, "packages/daemon/internal/daemon/features.go"),
    "// changed\n"
  );
  writeFileSync(
    path.join(fixture.label, "packages/daemon/internal/daemon/third.go"),
    "package daemon\n"
  );
  const commit = path.basename(first, ".json");
  writeFileSync(
    path.join(cache, `${commit}-.json`),
    JSON.stringify({ ...JSON.parse(readFileSync(first, "utf8")), labelTree: `${commit}-` })
  );
  const held = readdirSync(cache).sort();
  expect(held).toHaveLength(3);
  for (const step of KEY_STEPS) {
    const failed = {
      ...fixture.env,
      PATH: `${failingStep(fresh, step)}:${fixture.env.PATH ?? ""}`,
    };
    expect(() => keptLabelFeatures(fixture.label, cache, failed)).toThrow(
      `${step}: planted failure`
    );
    expect({ step, cache: readdirSync(cache).sort() }).toEqual({ step, cache: held });
  }
  const whole = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(path.basename(whole, ".json")).toMatch(new RegExp(`^${commit}-[0-9a-f]{12}$`));
  expect(readdirSync(cache)).toHaveLength(4);
});

// Catches: a cache fill that keys its record by the tree it read first and stores the record of the
// tree readLabelFeatures read next. The git stand-in adds an untracked file at the second tree read,
// readLabelFeatures' first, so the label is clean for the key and dirty for the features, and stays
// so to the end of the read. The fill must refuse before it writes any record; the same fill with
// no change keeps the record under the tree it records.
test("a tree that changes between the cache's key and the features read writes no record", () => {
  const fixture = planted({ on: false });
  if (realGit === null) throw new Error("label-features.test.ts needs git on this host's PATH");
  const cache = fresh("cache");
  const stand = fresh("tree-moves");
  const reads = path.join(stand, "reads");
  const moved = path.join(fixture.label, "packages/daemon/internal/daemon/moved.go");
  writeFileSync(
    path.join(stand, "git"),
    `#!/bin/sh\nfor word in "$@"; do\n  if [ "$word" = rev-parse ]; then\n    n=$(($(cat '${reads}' 2>/dev/null || echo 0) + 1))\n    echo "$n" >'${reads}'\n    if [ "$n" = 2 ]; then printf 'package daemon\\n' >'${moved}'; fi\n  fi\ndone\nexec '${realGit}' "$@"\n`,
    { mode: 0o755 }
  );
  const clean = labelTree(fixture.label, fixture.env);
  const moving = { ...fixture.env, PATH: `${stand}:${fixture.env.PATH ?? ""}` };
  expect(() => keptLabelFeatures(fixture.label, cache, moving)).toThrow(
    `the label's tree changed while its features were read: ${clean} became ${clean}-`
  );
  expect(existsSync(moved)).toBe(true);
  expect(readdirSync(cache)).toEqual([]);
  const tree = labelTree(fixture.label, fixture.env);
  const kept = keptLabelFeatures(fixture.label, cache, fixture.env);
  expect(readdirSync(cache)).toEqual([`${tree}.json`]);
  expect(JSON.parse(readFileSync(kept, "utf8")).labelTree).toBe(tree);
});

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

test("scored rows that disagree on the source head's record are refused", () => {
  const fixture = planted({ on: false });
  const label = readLabelFeatures(fixture.label, fixture.env);
  const other = {
    ...label,
    features: { ...label.features, roles: { ...label.features.roles, present: true } },
  };
  const runs = scoredFeatureRun(label, label);
  expect(ownerCasesCells(runs).some((cell) => cell.cell.startsWith("set:"))).toBe(false);
  scoredFeatureRun(label, other, "e", runs);
  expect(() => ownerCasesCells(runs)).toThrow(
    "scored rows disagree on the original source head's feature record"
  );
});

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

// The source head takes every probe but a task's owner, so it holds no sub-owner and runs its sets;
// the same head that takes a task's owner as well holds sub-owners, and where its launch composes
// no sub-owner's it runs none (owner-cases.ts ownerCasesSet), each with the reason and the probe's
// line, in the cells too. The control: the same head whose launch composes a sub-owner's runs each
// set as its own features say.
test("a control's removed enabling sentences do not disable the source head's sets, and a head that holds sub-owners and launches none runs none", () => {
  const sourceFixture = planted({ on: true });
  plantAnswer(sourceFixture.entryDir, "subOwners", refused(REFUSALS.subOwners));
  const source = readLabelFeatures(sourceFixture.label, sourceFixture.env);
  const controlFixture = planted({ on: false });
  const control = readLabelFeatures(controlFixture.label, controlFixture.env);
  expect(source.features.subOwners.present).toBe(false);
  expect(ownerCasesSet(control.features, "split").outcome).toBe("not run");
  expect(ownerCasesSet(source.features, "split")).toMatchObject({ required: true, outcome: "run" });
  expect(ownerCasesSet(source.features, "b3")).toMatchObject({ required: true, outcome: "run" });
  expect(ownerCasesSet(source.features, "twelve")).toMatchObject({
    required: true,
    outcome: "run",
  });
  const runs = scoredFeatureRun(control, source, "e");
  const cells = ownerCasesCells(runs);
  expect(cells.find((cell) => cell.cell === "set:b3")).toMatchObject({
    verdict: "UNKNOWN",
    count: 20,
  });
  expect(cells.find((cell) => cell.cell === "set:split")).toMatchObject({
    verdict: "UNKNOWN",
    count: 24,
  });
  expect(cells.some((cell) => cell.cell === "set:twelve" || cell.cell === "set:b2")).toBe(false);

  const subOwnedFixture = planted({ on: true });
  const subOwned = readLabelFeatures(subOwnedFixture.label, subOwnedFixture.env);
  expect(subOwned.features.subOwners.present).toBe(true);
  for (const set of OWNER_CASES_SETS)
    expect(ownerCasesSet(subOwned.features, set)).toMatchObject({
      required: true,
      outcome: "not run",
      reason: expect.stringContaining("sub-owners present"),
    });
  const unrun = ownerCasesCells(fresh("runs"), undefined, subOwned).filter((cell) =>
    cell.cell.startsWith("set:")
  );
  expect(unrun.map((cell) => [cell.cell, cell.label, cell.verdict])).toEqual([
    ["set:twelve", "head", "UNKNOWN"],
    ["set:twelve", "ctl-d", "UNKNOWN"],
    ["set:twelve", "ctl-e", "UNKNOWN"],
    ["set:b2", "head", "UNKNOWN"],
    ["set:b2", "ctl-e", "UNKNOWN"],
    ["set:b3", "head", "UNKNOWN"],
    ["set:split", "head", "UNKNOWN"],
  ]);
  expect(unrun.every((cell) => cell.notRun?.startsWith("sub-owners present"))).toBe(true);
  expect(unrun.every((cell) => cell.notRun?.includes('unknown field "task"'))).toBe(true);

  const launchedFixture = planted({
    on: true,
    subOwners: { architect: "Write the parts.", tester: "Test the parts." },
  });
  const launched = readLabelFeatures(launchedFixture.label, launchedFixture.env);
  expect(launched.features.subOwners).toMatchObject({ present: true, launch: { present: true } });
  for (const set of OWNER_CASES_SETS)
    expect(ownerCasesSet(launched.features, set)).toMatchObject({ required: true, outcome: "run" });
  const launchedUnrun = ownerCasesCells(fresh("runs"), undefined, launched).filter((cell) =>
    cell.cell.startsWith("set:")
  );
  expect(launchedUnrun.some((cell) => cell.cell === "set:twelve" || cell.cell === "set:b2")).toBe(
    false
  );
  expect(launchedUnrun.some((cell) => cell.notRun?.includes("sub-owners"))).toBe(false);
});

test("an unrelated 409 or a refusal of needs is a rig error, never an absent feature", () => {
  for (const reasons of [[{ task: "", reason: "the issue is already running" }], [NEEDS]]) {
    const fixture = planted({ on: false });
    plantAnswer(fixture.entryDir, "manyTasks", refused(reasons));
    expect(() => readLabelFeatures(fixture.label, fixture.env)).toThrow(
      "did not answer the manyTasks capability probe"
    );
    expect(FEATURE_PLANS.manyTasks.blocks.every((block) => !("needs" in block.attributes))).toBe(
      true
    );
  }
});

// Supported reports manyTasks, manySinks and manyMerges apart, and the two-task probe has no needs,
// so both its tasks are sinks. A head that takes several chained tasks but still limits independent
// ones answers with those limits alone: the task count is taken, the limits stay in the evidence,
// and needs is probed on its own, whose refusal leaves the task count taken. The controls: the
// explicit task-count refusal beside the same limits stays absence and probes no needs, and an
// unrelated reason beside the limits stays a rig error.
test("a head that takes chained tasks but limits independent ones records the task count and probes needs", () => {
  for (const [limits, needs, taken] of [
    [INDEPENDENT_LIMITS, TAKEN, true],
    [INDEPENDENT_LIMITS.slice(0, 1), refused([NEEDS]), false],
  ] as const) {
    const fixture = planted({ on: false });
    plantAnswer(fixture.entryDir, "manyTasks", refused([...limits]));
    plantAnswer(fixture.entryDir, "needs", needs);
    const { manyTasks } = readLabelFeatures(fixture.label, fixture.env).features;
    expect(manyTasks).toMatchObject({ present: true, needs: { present: taken } });
    expect(manyTasks.evidence).toContain("2 tasks that no task needs (rig-a, rig-b)");
    expect(manyTasks.evidence).toContain("only the limits on independent tasks refuse this probe");
    expect(requestsSeen(fixture.entryDir)).toContainEqual(FEATURE_PLANS.needs);
  }
  const control = planted({ on: false });
  plantAnswer(control.entryDir, "needs", TAKEN);
  expect(readLabelFeatures(control.label, control.env).features.manyTasks).toMatchObject({
    present: false,
    needs: { present: null },
  });
  expect(requestsSeen(control.entryDir)).not.toContainEqual(FEATURE_PLANS.needs);
  const unrelated = planted({ on: false });
  plantAnswer(
    unrelated.entryDir,
    "manyTasks",
    refused([...INDEPENDENT_LIMITS, { task: "", reason: "the issue is already running" }])
  );
  expect(() => readLabelFeatures(unrelated.label, unrelated.env)).toThrow(
    "did not answer the manyTasks capability probe"
  );
});

// The second planted head's owner prompt names attestation, and the plan-check of each takes an
// implementation task that no step attests, so neither holds attestation: split is neither run nor
// required, for the plan-check's reason.
test("absent roles and attestation add no required B3 or split cell", () => {
  for (const sentence of [false, true]) {
    const fixture = planted({ on: false, sentence });
    const label = readLabelFeatures(fixture.label, fixture.env);
    const cells = ownerCasesCells(scoredFeatureRun(label, label));
    expect(cells.some((cell) => cell.cell === "set:b3" || cell.cell === "set:split")).toBe(false);
    expect(ownerCasesSet(label.features, "b3")).toMatchObject({
      required: false,
      outcome: "not run",
    });
    expect(ownerCasesSet(label.features, "split")).toEqual({
      required: false,
      outcome: "not run",
      reason:
        "attestation absent: the head's plan-check takes an implementation task that no step attests",
    });
  }
});

// Catches: split read as not required, or as run, where attestation is present but several tasks,
// or needs, cannot run. The plan-check of each planted head refuses an implementation task that no
// step attests, naming attestation, and the head of the pass whose plan-check refuses several tasks
// composes no prompt that names attestation: a reader that took attestation from the prompts'
// sentences, not from that refusal, reads it absent there, and that pass fails.
test("attestation keeps split required when either several tasks or needs cannot run", () => {
  for (const manyTasks of [true, false]) {
    const fixture = planted({ on: manyTasks });
    plantAnswerOf(fixture.entryDir, UNATTESTED_PLAN, refused([UNATTESTED]));
    plantAnswer(fixture.entryDir, "needs", refused([NEEDS]));
    const label = readLabelFeatures(fixture.label, fixture.env);
    expect(label.features.manyTasks.present).toBe(manyTasks);
    expect(label.features.manyTasks.needs.present).toBe(manyTasks ? false : null);
    expect(ownerCasesSet(label.features, "split")).toMatchObject({
      required: true,
      outcome: "not run",
    });
    expect(
      ownerCasesCells(scoredFeatureRun(label, label)).find((cell) => cell.cell === "set:split")
    ).toMatchObject({ verdict: "UNKNOWN", count: 24 });
  }
});

/** A Go program that prints `word`. */
const goSays = (word: string) =>
  `package main\n\nimport "fmt"\n\nfunc main() { fmt.Println(${JSON.stringify(word)}) }\n`;

/** This process's environment with HOST_TOOLS first on PATH, and without the Go variables the
 * rows below set or leave to Go's own configuration, so the host's values decide none of them. */
function goEnvironment(extra: Record<string, string> = {}) {
  const { GOFLAGS: _flags, GOENV: _goenv, GOWORK: _work, ...inherited } = process.env;
  return { ...inherited, PATH: `${hostBin}:${process.env.PATH ?? ""}`, ...extra };
}

/** What `argv` prints in `cwd` under `env`, trimmed. */
function printedBy(argv: readonly string[], cwd: string, env: Record<string, string | undefined>) {
  const got = Bun.spawnSync([...argv], { cwd, env, stdout: "pipe", stderr: "pipe" });
  if (got.exitCode !== 0) throw new Error(`${argv.join(" ")}: ${got.stderr.toString()}`);
  return got.stdout.toString().trim();
}

// Catches: a kept build that a later call runs after the program's source changed, so a read runs
// the program as it was; a source built again at every call; or a build kept under an overlay.
test("the label-features program is built again in one process when its source changes, kept while it does not, and run by go run under an overlay", () => {
  requireHostTools("go");
  const dir = fresh("program");
  const source = path.join(dir, "main.go");
  const env = goEnvironment();
  writeFileSync(source, goSays("one"));
  const first = labelFeaturesCommand(dir, env, source);
  expect(printedBy(first, dir, env)).toBe("one");
  expect(labelFeaturesCommand(dir, env, source)).toEqual(first);
  writeFileSync(source, goSays("two"));
  const second = labelFeaturesCommand(dir, env, source);
  expect(second).not.toEqual(first);
  expect(printedBy(second, dir, env)).toBe("two");
  const overlay = { ...env, GOFLAGS: `-overlay=${path.join(dir, "overlay.json")}` };
  expect(labelFeaturesCommand(dir, overlay, source)).toEqual(["go", "run", source]);
});

// Catches: a build kept where Go's own configuration file names an overlay, which `go env` reports
// and the process's GOFLAGS does not, so a read runs the program as the overlay stood at the build.
test("the label-features program runs by go run where a GOENV file names an overlay, and follows the overlay's bytes between two calls in one process", () => {
  requireHostTools("go");
  const dir = fresh("program-goenv");
  const source = path.join(dir, "main.go");
  const replacement = path.join(dir, "replacement.go");
  const overlay = path.join(dir, "overlay.json");
  const goenv = path.join(dir, "go.env");
  writeFileSync(source, goSays("source"));
  writeFileSync(overlay, JSON.stringify({ Replace: { [source]: replacement } }));
  writeFileSync(goenv, `GOFLAGS=-overlay=${overlay}\n`);
  const env = goEnvironment({ GOENV: goenv });
  writeFileSync(replacement, goSays("overlay A"));
  const first = labelFeaturesCommand(dir, env, source);
  expect(first).toEqual(["go", "run", source]);
  expect(printedBy(first, dir, env)).toBe("overlay A");
  writeFileSync(replacement, goSays("overlay B"));
  expect(printedBy(labelFeaturesCommand(dir, env, source), dir, env)).toBe("overlay B");
});

// Catches: a build kept across labels whose Go configuration differs, where `go run` read each
// label's own go.work; or a build kept after a label's go.work changed.
test("the label-features program is built again for a label whose go.work changes Go's configuration, and kept for a label whose configuration is the same", () => {
  requireHostTools("go");
  const source = path.join(fresh("program-source"), "main.go");
  writeFileSync(source, goSays("one"));
  const env = goEnvironment();
  const plain = labelFeaturesCommand(fresh("label-plain"), env, source);
  expect(labelFeaturesCommand(fresh("label-plain"), env, source)).toEqual(plain);
  const workspace = fresh("label-workspace");
  writeFileSync(path.join(workspace, "go.mod"), "module example.com/label\n\ngo 1.21\n");
  writeFileSync(path.join(workspace, "go.work"), "go 1.21\n\nuse .\n");
  const inWorkspace = labelFeaturesCommand(workspace, env, source);
  expect(inWorkspace).not.toEqual(plain);
  expect(printedBy(inWorkspace, workspace, env)).toBe("one");
  writeFileSync(path.join(workspace, "go.work"), "go 1.21\n\nuse .\n\n// another line\n");
  expect(labelFeaturesCommand(workspace, env, source)).not.toEqual(inWorkspace);
});
