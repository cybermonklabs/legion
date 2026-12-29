#!/usr/bin/env bun
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { goOutputSync } from "@legion/test-fixtures/go-command";
import { z } from "zod";
import { prebuiltProgram } from "../../test/prebuilt";
import { parsedJson } from "./json-text";
import { LabelFeatures, stepRole } from "./label-features-contracts";
import type { Environment } from "./rebuild";
import {
  LaunchAnswer,
  LaunchRequest,
  PlanAnswer,
  PlanRefusalAnswer,
  PlanRequest,
  positive,
} from "./scored-runs-contracts";
import { SubOwnerLaunchAnswer, SubOwnerLaunchRequest } from "./sub-owner-launch";

const ENTRY = "packages/pi-legion/scripts/skill-scenarios/label-texts.sh";
const ARTIFACT = "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80";
const task = (id: string, attributes: Record<string, string> = {}) => ({
  id,
  type: "plan_task",
  attributes: { steps: "implementer reviewer", ...attributes },
  text: "Build the feature probe's widget.",
});
export function subOwnerPlan(role: string): PlanRequest {
  return PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [{ ...task("rig-a"), attributes: { owner: role } }],
  });
}
export const FEATURE_PLANS = {
  stepAgents: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a", { steps: "implementer reviewer:rig-agent" })],
  }),
  joinedSteps: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a", { steps: "implementer tester+reviewer" })],
  }),
  unjoinedSteps: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a", { steps: "implementer tester reviewer" })],
  }),
  manyTasks: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a"), task("rig-b")],
  }),
  needs: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a", { merges: "false" }), task("rig-b", { needs: "rig-a" })],
  }),
  subOwners: subOwnerPlan("architect"),
};
export const UNATTESTED_PLAN = PlanRequest.parse({
  artifactId: ARTIFACT,
  version: 2,
  latestVersion: 2,
  blocks: [task("rig-a", { steps: "implementer" })],
});
const ROLE_KEYS: Readonly<Record<string, string>> = { acceptance: "owner" };
export function attestPlan(role: string): PlanRequest {
  const key = ROLE_KEYS[role];
  return PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [
      task("rig-a", { steps: `implementer ${key === undefined ? role : `${role}:${key}`}` }),
    ],
  });
}
const StepRoles = z.strictObject({
  file: z.string(),
  line: positive,
  names: z.array(stepRole).min(1),
});

const CAPABILITY_REFUSALS = {
  stepAgents: /^step 2 of task rig-a names the key rig-agent\./,
  manyTasks:
    /^the plan has 2 tasks \(rig-a, rig-b\), and this release runs one task for each issue\./,
  needs: /^task rig-b needs rig-a\./,
  subOwners: /^task rig-a names owner\./,
};
const NAMES_ATTESTATION = /\b(?:un)?attest/i;
const INDEPENDENT_TASK_LIMITS = [
  /^the plan has 2 tasks that no task needs \(rig-a, rig-b\), and this release allows only one such task\./,
  /^the plan has 2 tasks that merge \(rig-a, rig-b\), and this release merges one task of an issue\./,
];
export function checkLabelPlan(
  label: string,
  request: PlanRequest,
  env: Environment = process.env
): { request: PlanRequest; answer: PlanAnswer } {
  const scratch = mkdtempSync(path.join(os.tmpdir(), "label-plan-check-"));
  try {
    const input = path.join(scratch, "request.json");
    const output = path.join(scratch, "answer.json");
    writeFileSync(input, JSON.stringify(request));
    const result = Bun.spawnSync(["bash", path.join(label, ENTRY), "plan-check", input, output], {
      cwd: label,
      env,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) {
      const printed = `${result.stdout.toString()}${result.stderr.toString()}`;
      const rolesDir = printed
        .split("\n")
        .find((line) => line.includes('unknown field "rolesDir"'));
      throw new Error(
        rolesDir === undefined
          ? `label-texts.sh plan-check exited ${result.exitCode}: ${printed}`
          : `label-texts.sh plan-check refuses the request field rolesDir: ${rolesDir.trim()}`
      );
    }
    return { request, answer: PlanAnswer.parse(JSON.parse(readFileSync(output, "utf8"))) };
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

function command(label: string, argv: string[], env: Environment) {
  const result = Bun.spawnSync(argv, { cwd: label, env, stdout: "pipe", stderr: "pipe" });
  if (result.exitCode !== 0)
    throw new Error(`${argv.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  return result.stdout.toString().trimEnd();
}

const LABEL_FEATURES_GO = path.join(import.meta.dir, "label-features.go");

export function labelFeaturesCommand():
  | { readonly kind: "built"; readonly program: string }
  | { readonly kind: "go"; readonly args: readonly string[] } {
  const built = prebuiltProgram("SKILL_SCENARIOS_LABEL_FEATURES_PROGRAM");
  return built === undefined
    ? { kind: "go", args: ["run", LABEL_FEATURES_GO] }
    : { kind: "built", program: built };
}

function runLabelFeatures(label: string, args: string[], env: Environment): string {
  const run = labelFeaturesCommand();
  return run.kind === "go"
    ? goOutputSync([...run.args, ...args], { cwd: label, env })
    : command(label, [run.program, ...args], env);
}

export function labelTree(label: string, env: Environment = process.env): string {
  return command(label, ["bash", path.join(import.meta.dir, "label-texts.sh"), "key", label], env);
}

export function readLabelFeatures(label: string, env: Environment = process.env): LabelFeatures {
  const tree = labelTree(label, env);
  const scratch = mkdtempSync(path.join(os.tmpdir(), "label-features-"));
  try {
    let serial = 0;
    const entry = (verb: "launch", request: unknown) => {
      const prefix = path.join(scratch, String(serial++));
      const input = `${prefix}-request.json`,
        answer = `${prefix}-answer.json`;
      writeFileSync(input, JSON.stringify(request));
      const result = Bun.spawnSync(["bash", path.join(label, ENTRY), verb, input, answer], {
        cwd: label,
        env,
        stdout: "pipe",
        stderr: "pipe",
      });
      return {
        status: result.exitCode,
        log: `${result.stdout.toString()}${result.stderr.toString()}`,
        answer,
      };
    };
    const planCheck = (request: PlanRequest) => {
      const { answer } = checkLabelPlan(label, request, env);
      const refusal = PlanRefusalAnswer.safeParse(
        answer.status === 409 ? parsedJson(answer.body) : null
      );
      return {
        taken: answer.status === 200,
        reasons: refusal.success ? refusal.data.reasons.map(({ reason }) => reason) : [],
        evidence: `plan-check ${JSON.stringify(request)} -> ${answer.status} ${answer.body}`,
      };
    };
    const plan = (feature: keyof typeof CAPABILITY_REFUSALS) => {
      const { taken, reasons, evidence } = planCheck(FEATURE_PLANS[feature]);
      if (taken) return { present: true, evidence };
      if (reasons.some((reason) => CAPABILITY_REFUSALS[feature].test(reason)))
        return { present: false, evidence };
      if (
        feature === "manyTasks" &&
        reasons.length > 0 &&
        reasons.every((reason) => INDEPENDENT_TASK_LIMITS.some((limit) => limit.test(reason)))
      )
        return {
          present: true,
          evidence: `${evidence}; the task count is taken: only the limits on independent tasks refuse this probe`,
        };
      throw new Error(`the label did not answer the ${feature} capability probe: ${evidence}`);
    };
    const joinedSteps = () => {
      const joined = checkLabelPlan(label, FEATURE_PLANS.joinedSteps, env);
      const baseline = checkLabelPlan(label, FEATURE_PLANS.unjoinedSteps, env);
      const evidence = [joined, baseline]
        .map(
          ({ request, answer }) =>
            `plan-check ${JSON.stringify(request)} -> ${answer.status} ${answer.body}`
        )
        .join("; ");
      const refused =
        joined.answer.status === 409 &&
        PlanRefusalAnswer.safeParse(parsedJson(joined.answer.body)).success;
      if (baseline.answer.status !== 200 || (joined.answer.status !== 200 && !refused))
        throw new Error(`the label did not answer the joinedSteps capability probe: ${evidence}`);
      return { present: joined.answer.status === 200, evidence };
    };
    const attestationProbe = (request: PlanRequest, probe: string) => {
      const { taken, reasons, evidence } = planCheck(request);
      if (!taken && !reasons.some((reason) => NAMES_ATTESTATION.test(reason)))
        throw new Error(`the label did not answer the ${probe}: ${evidence}`);
      return { taken, evidence };
    };
    const declarations = z
      .record(
        z.string(),
        z.array(z.strictObject({ name: z.string(), file: z.string(), line: positive }))
      )
      .parse(JSON.parse(runLabelFeatures(label, [label], env)));
    const declared = (pkg: string, name: string) => {
      const found = (declarations[pkg] ?? []).filter((fn) => fn.name === name);
      return {
        present: found.length > 0,
        evidence:
          found.length === 0
            ? `go/ast packages/daemon/internal/${pkg}/*.go (non-test): no declaration of ${name}`
            : found.map((fn) => `${fn.file}:${fn.line}: declares ${name}`).join("; "),
      };
    };
    const file = (name: string, text: string, mode = 0o600) => {
      const target = path.join(scratch, name);
      writeFileSync(target, text, { mode });
      return target;
    };
    const request = LaunchRequest.parse({
      project: "RIG",
      stateDir: path.join(scratch, "state"),
      workspace: scratch,
      daemonUrl: "http://127.0.0.1:1",
      envoyUrl: "http://127.0.0.1:1",
      envoyTokenFile: file("envoy-token", fixtureSecret("envoy")),
      natsUrls: ["nats://127.0.0.1:4222"],
      bootTokenFile: file("boot-token", fixtureSecret("boot")),
      ghToken: fixtureSecret("gh"),
      ghPath: file("gh", "#!/bin/sh\nexit 0\n", 0o755),
      path: env.PATH ?? "/usr/bin:/bin",
      claim: { tree: "RIG-1", issue: "RIG-1", role: "architect" },
      repository: "rig-owner/rig-repo",
      defaultBranch: "main",
      instructionsFile: file("instructions.md", ""),
      notices: [],
    });
    const launch = (input: LaunchRequest) => {
      const got = entry("launch", input);
      if (got.status !== 0)
        throw new Error(`label-texts.sh launch exited ${got.status}: ${got.log}`);
      const answer = LaunchAnswer.parse(JSON.parse(readFileSync(got.answer, "utf8")));
      return readFileSync(answer.systemPromptFile, "utf8");
    };
    const subOwnerLaunch = (role: string) => {
      const asked = `launch of the sub-owner of task rig-a, owner ${role}`;
      const got = entry(
        "launch",
        SubOwnerLaunchRequest.parse({
          ...request,
          claim: { tree: "RIG-1", issue: "RIG-1", role: "sub-owner", task: "rig-a" },
          plan: subOwnerPlan(role),
        })
      );
      if (got.status === 0) {
        const answer = SubOwnerLaunchAnswer.parse(JSON.parse(readFileSync(got.answer, "utf8")));
        return {
          prompt: readFileSync(answer.systemPromptFile, "utf8"),
          evidence: `${asked} -> exit 0, LaunchAnswer ${answer.task === undefined ? "with no task" : "with a task"}`,
        };
      }
      const refusal = got.log.split("\n").find((line) => /unknown field "(task|plan)"/.test(line));
      if (refusal === undefined) throw new Error(`the ${asked} exited ${got.status}: ${got.log}`);
      return { prompt: undefined, evidence: `${asked} -> exit ${got.status}: ${refusal.trim()}` };
    };
    const attestationSentences = (texts: readonly string[]) => [
      ...new Set(
        texts.flatMap((text) =>
          text
            .split(/(?<=[.!?])\s+|\n+/)
            .map((sentence) => sentence.trim())
            .filter((sentence) => NAMES_ATTESTATION.test(sentence))
        )
      ),
    ];
    const ownerPrompts = [
      launch(request),
      launch({ ...request, claim: { tree: "RIG-1", issue: "RIG-2", role: "architect" } }),
    ];
    const ownerSentences = attestationSentences(ownerPrompts);
    const rule = attestationProbe(UNATTESTED_PLAN, "attestation capability probe");
    const attested = !rule.taken;
    const subPlan = plan("subOwners"),
      composer = declared("prompts", "ComposeSubOwner");
    const architectSubOwner = subPlan.present ? subOwnerLaunch("architect") : undefined;
    const subOwnerLaunched = architectSubOwner?.prompt !== undefined;
    const subLaunch = {
      present: architectSubOwner === undefined ? null : subOwnerLaunched,
      evidence:
        architectSubOwner?.evidence ?? "not probed: the label's plan-check refuses a task's owner",
    };
    const stepRoles =
      !attested && !subOwnerLaunched
        ? undefined
        : StepRoles.parse(JSON.parse(runLabelFeatures(label, ["-step-roles", label], env)));
    const subOwnerPrompts: { role: string; prompt: string }[] = [];
    const refusedSubOwners: string[] = [];
    if (architectSubOwner?.prompt !== undefined && stepRoles !== undefined) {
      subOwnerPrompts.push({ role: "architect", prompt: architectSubOwner.prompt });
      for (const role of stepRoles.names.filter((name) => name !== "architect")) {
        const checked = planCheck(subOwnerPlan(role));
        if (!checked.taken) {
          if (checked.reasons.length === 0)
            throw new Error(
              `the label did not answer the plan of a sub-owner of the role ${role}: ${checked.evidence}`
            );
          refusedSubOwners.push(`no sub-owner of ${role}: ${checked.evidence}`);
          continue;
        }
        const launched = subOwnerLaunch(role);
        if (launched.prompt === undefined)
          throw new Error(
            `the label launches the sub-owner of the role architect and not the sub-owner of the role ${role}, whose plan it takes: ${launched.evidence}`
          );
        subOwnerPrompts.push({ role, prompt: launched.prompt });
      }
    }
    const sentences = [
      ...new Set([
        ...ownerSentences,
        ...attestationSentences(subOwnerPrompts.map(({ prompt }) => prompt)),
      ]),
    ];
    const attesting = attested
      ? stepRoles?.names
          .filter((role) => role !== "implementer")
          .map((role) => ({
            role,
            ...attestationProbe(attestPlan(role), `attestation probe of the step ${role}`),
          }))
      : undefined;
    const composed = `launch root and child architect${
      subOwnerPrompts.length === 0
        ? ""
        : ` and the sub-owner of ${subOwnerPrompts.map(({ role }) => role).join(", ")}`
    } -> exit 0${refusedSubOwners.length === 0 ? "" : `; ${refusedSubOwners.join("; ")}`}`;
    const rolesRead =
      stepRoles === undefined
        ? "the step roles were not read"
        : `${stepRoles.file}:${stepRoles.line}: builtinRoles ${stepRoles.names.join(", ")}`;
    const roles = declared("daemon", "DeploymentRolesFragment");
    const planted = "zqprobedrole (testing)";
    mkdirSync(path.join(scratch, ".legion", "roles"), { recursive: true });
    file(".legion/roles/zqprobedrole.md", "---\ntype: testing\n---\n# Probed\n");
    const offered = entry("launch", request);
    if (offered.status !== 0)
      throw new Error(`roles launch probe exited ${offered.status}: ${offered.log}`);
    const told = readFileSync(
      LaunchAnswer.parse(JSON.parse(readFileSync(offered.answer, "utf8"))).systemPromptFile,
      "utf8"
    );
    const launchable = told.includes(planted);
    const launchEvidence = `launch of an owner whose workspace holds .legion/roles/zqprobedrole.md -> its prompt ${
      launchable ? "names" : "does not name"
    } ${planted}`;
    const manyTasks = plan("manyTasks");
    const needs = manyTasks.present
      ? plan("needs")
      : {
          present: null,
          evidence: "not probed: the label refuses several tasks",
        };
    const result = LabelFeatures.parse({
      labelCommit: tree.slice(0, 40),
      labelTree: tree,
      features: {
        stepAgents: plan("stepAgents"),
        joinedSteps: joinedSteps(),
        manyTasks: { ...manyTasks, needs },
        subOwners: {
          present: subPlan.present,
          plan: subPlan,
          composer,
          launch: subLaunch,
          evidence: `${subPlan.evidence}; ${composer.evidence}; ${subPlan.present && !composer.present ? "incomplete: missing ComposeSubOwner; " : ""}${subLaunch.evidence}`,
        },
        roles: {
          present: roles.present,
          launchable,
          evidence: `${roles.evidence}; ${launchEvidence}`,
        },
        attestation: {
          present: attested,
          rule: rule.evidence,
          sentences,
          stepRoles: attested ? (stepRoles?.names ?? null) : null,
          steps: attesting?.filter((probe) => probe.taken).map((probe) => probe.role) ?? null,
          evidence: `${rule.evidence}; ${composed}; ${
            sentences.length === 0
              ? `no sentence matches ${NAMES_ATTESTATION}`
              : sentences.join(" | ")
          }; ${rolesRead}; ${
            attesting === undefined
              ? "no step's attestation plan was probed"
              : attesting.map((probe) => probe.evidence).join("; ")
          }`,
        },
      },
    });
    if (labelTree(label, env) !== tree)
      throw new Error("the label's tree changed while its features were read");
    return result;
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}

export function keptLabelFeatures(
  label: string,
  cache: string,
  env: Environment = process.env
): string {
  const tree = labelTree(label, env);
  mkdirSync(cache, { recursive: true });
  const target = path.resolve(cache, `${tree}.json`);
  if (existsSync(target)) {
    const held = LabelFeatures.parse(JSON.parse(readFileSync(target, "utf8")));
    if (held.labelTree !== tree || held.labelCommit !== tree.slice(0, 40))
      throw new Error(`${target} records another label tree`);
  } else {
    const value = readLabelFeatures(label, env);
    if (value.labelTree !== tree)
      throw new Error(
        `the label's tree changed while its features were read: ${tree} became ${value.labelTree}`
      );
    const part = `${target}.${process.pid}`;
    writeFileSync(part, `${JSON.stringify(value)}\n`);
    renameSync(part, target);
  }
  return target;
}
if (import.meta.main) {
  try {
    const [label, cache, ...extra] = Bun.argv.slice(2);
    if (label === undefined || cache === undefined || extra.length !== 0)
      throw new Error("usage: label-features.ts <checkout> <cache>");
    console.log(keptLabelFeatures(path.resolve(label), path.resolve(cache)));
  } catch (error) {
    console.error(`label-features.ts: ${error instanceof Error ? error.message : error}`);
    process.exitCode = 1;
  }
}
