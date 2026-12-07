import { beforeAll, expect, test } from "bun:test";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { OWN_CONTRACT, plantLabel } from "./daemon-standin-harness";
import { FEATURE_PLANS, keptLabelFeatures, labelTree, readLabelFeatures } from "./label-features";
import type { LabelFeatures } from "./label-features-contracts";
import { ownerCasesSet } from "./owner-cases";
import { OWNER_CASES_ROW_FIXTURE } from "./owner-cases-fixture";
import { ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { RunRow } from "./scored-runs-contracts";
import { failingStep, KEY_STEPS, realGit } from "./tree-key-fixtures";

const fresh = temporaryDirectories("label-features");
/** The host's own git, go, jq and bash, read here, before any directory of a row's own goes first
 * on a child's PATH (docs/testing/bun-tests.md, hostTool): every child of this file runs under a
 * HOME of its own (versionControlEnvironment), where a mise shim of one of them finds no
 * configuration it trusts and exits before the program runs. */
const HOST_TOOLS = { git: realGit, go: hostTool("go"), jq: hostTool("jq"), bash: hostTool("bash") };
/** A directory of a link to each of HOST_TOOLS, first on each child's PATH. */
const hostBin = temporaryDirectory("label-features-tools");
beforeAll(() => {
  for (const [name, tool] of Object.entries(HOST_TOOLS))
    if (tool !== null) symlinkSync(tool, path.join(hostBin, name));
});
// The reasons plan.Supported gives these probes, word for word (packages/daemon/internal/plan
// validate.go): quoted() writes a short key as the bare word, and Supported names every reason that
// applies, so the two-task probe, whose tasks are both sinks, gets three.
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
const REFUSALS: Record<keyof typeof FEATURE_PLANS, PlanReason[]> = {
  stepAgents: [{ task: "rig-a", reason: `step 2 of task rig-a names the key rig-agent.${YET}` }],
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

/** A built label whose planted entry takes every feature probe when `on` and refuses each with its
 * capability's reason otherwise (with `only`, it takes that probe alone, and the needs probe beside
 * manyTasks), whose non-test Go declares DeploymentRolesFragment and ComposeSubOwner when
 * `declaration`, and whose launch takes the field `roles` when `roles`; both default to `on`. */
function planted({
  on,
  declaration = on,
  roles = on,
  only,
}: {
  on: boolean;
  declaration?: boolean;
  roles?: boolean;
  only?: keyof typeof FEATURE_PLANS;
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
  writeFileSync(
    path.join(entryDir, "planted-feature-answers.json"),
    JSON.stringify({
      plans: Object.entries(FEATURE_PLANS).map(([name, request]) => {
        const enabled =
          on && (only === undefined || name === only || (only === "manyTasks" && name === "needs"));
        return {
          request,
          answer: enabled ? TAKEN : refused(REFUSALS[name as keyof typeof FEATURE_PLANS]),
        };
      }),
      prompt: on
        ? "The owner must attest each implementation task.\nKeep the plan."
        : "Keep the plan.",
      roles,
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
  const file = path.join(entryDir, "planted-feature-answers.json");
  const answers = JSON.parse(readFileSync(file, "utf8"));
  answers.plans.find(
    (entry: { request: unknown }) =>
      JSON.stringify(entry.request) === JSON.stringify(FEATURE_PLANS[feature])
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

for (const feature of ["stepAgents", "manyTasks", "subOwners", "roles", "attestation"] as const) {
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
      if (feature === "stepAgents" || feature === "manyTasks") {
        expect(seen).toContainEqual(FEATURE_PLANS[feature]);
        expect(record.features[feature].evidence).toContain(on ? "200" : "409");
        if (!on) {
          expect(record.features[feature].evidence).toContain("planted feature refusal");
          expect(record.features[feature].evidence).toContain(REFUSALS[feature][0]?.reason);
        }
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
      launchable: "not probed",
    });
    if (route && !composer)
      expect(subOwners.evidence).toContain("incomplete: missing ComposeSubOwner");
  }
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
// the same head that takes a task's owner as well holds sub-owners, and runs none (owner-cases.ts
// ownerCasesSet), each with the reason, in the cells too.
test("a control's removed enabling sentences do not disable the source head's sets, and a head that holds sub-owners runs none", () => {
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
  for (const set of ["twelve", "b2", "b3", "split"] as const)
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

test("absent roles and attestation add no required B3 or split cell", () => {
  const fixture = planted({ on: false });
  const label = readLabelFeatures(fixture.label, fixture.env);
  const cells = ownerCasesCells(scoredFeatureRun(label, label));
  expect(cells.some((cell) => cell.cell === "set:b3" || cell.cell === "set:split")).toBe(false);
  expect(ownerCasesSet(label.features, "b3")).toMatchObject({
    required: false,
    outcome: "not run",
  });
  expect(ownerCasesSet(label.features, "split")).toMatchObject({
    required: false,
    outcome: "not run",
  });
});

test("attestation keeps split required when either several tasks or needs cannot run", () => {
  for (const manyTasks of [true, false]) {
    const fixture = planted({ on: manyTasks });
    const file = path.join(fixture.entryDir, "planted-feature-answers.json");
    const answers = JSON.parse(readFileSync(file, "utf8"));
    answers.prompt = "The owner must attest each implementation task.";
    writeFileSync(file, JSON.stringify(answers));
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
