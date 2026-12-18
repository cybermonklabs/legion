#!/usr/bin/env bun
/** Reads a built label through its own entry; only the declaration questions use go/ast.
 * Where the plan-check takes a task's owner, it also asks the label's launch for a sub-owner's
 * launch (subOwnerLaunch). Where the plan-check refuses an implementation task that no step attests
 * (UNATTESTED_PLAN), or the label launches a sub-owner, it also reads the step roles the label's
 * daemon declares (label-features.go -step-roles). Where the plan-check refuses that task, it asks
 * which of those roles attest an implementation task as the step after it (attestPlan).
 * `label-features.ts <checkout> <cache>` prints the cached LabelFeatures file's absolute path.
 * The caller builds label-texts.sh first and supplies RIG_TEXTS_BIN. No case starts here. */
import { createHash } from "node:crypto";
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
import { z } from "zod";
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
/** A supported one-task plan whose one task, rig-a, names ROLE as its sub-owner (`owner`) and so no
 * steps: the plan the sub-owner probes give the plan-check and the label's launch. */
export function subOwnerPlan(role: string): PlanRequest {
  return PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [{ ...task("rig-a"), attributes: { owner: role } }],
  });
}
/** Each request differs from a supported one-task plan only in the feature being asked about. */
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
/** The attestation capability probe: a supported one-task plan whose steps are `implementer`
 * alone, so that no step after the implementer's attests its implementation. Attestation is the
 * rule that Legion refuses such a task, so only a refusal of this plan that names attestation
 * shows it: a prompt's sentence that names attestation is no rule. */
export const UNATTESTED_PLAN = PlanRequest.parse({
  artifactId: ARTIFACT,
  version: 2,
  latestVersion: 2,
  blocks: [task("rig-a", { steps: "implementer" })],
});
/** The key a step role takes in the attestation probe's step word: acceptance's, the one key this
 * release carries out for that role (packages/daemon's plan/validate_steps.go stepReasons refuses
 * acceptance with no key, and plan.go's movesBack walks it as `acceptance:owner`), the word the
 * project's default steps use. Every other role is probed by its bare name. */
const ROLE_KEYS: Readonly<Record<string, string>> = { acceptance: "owner" };
/** Where the head's plan-check refuses UNATTESTED_PLAN: for ROLE, a step role the head declares
 * (not the implementer), a supported one-task plan whose steps are `implementer <role>`, with
 * ROLE's key where ROLE_KEYS gives one, which differs from the others only in the step after the
 * implementer's. The head's plan-check takes it where that step attests the implementation step,
 * and refuses it, naming attestation, where it does not. */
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
/** The step roles the head's daemon declares, as label-features.go -step-roles reads them from its
 * plan package's builtinRoles: where, and each role's name in their order. */
const StepRoles = z.strictObject({
  file: z.string(),
  line: positive,
  names: z.array(stepRole).min(1),
});

/** Supported's capability-specific absence reasons for the probes other than joinedSteps.
 * The joined grammar uses a paired plan-check probe, not a reason-specific gate. */
const CAPABILITY_REFUSALS = {
  stepAgents: /^step 2 of task rig-a names the key rig-agent\./,
  manyTasks:
    /^the plan has 2 tasks \(rig-a, rig-b\), and this release runs one task for each issue\./,
  needs: /^task rig-b needs rig-a\./,
  subOwners: /^task rig-a names owner\./,
};
/** Names attestation, in a plan-check's reason or a prompt's sentence, in any of its words,
 * unattested included. */
const NAMES_ATTESTATION = /\b(?:un)?attest/i;
/** Supported's own limits on two tasks that no task needs (manySinks) and on two that merge
 * (manyMerges). The two-task probe has no needs, so a head that takes several chained tasks still
 * refuses it with these alone: they limit independent tasks, never the count of tasks. */
const INDEPENDENT_TASK_LIMITS = [
  /^the plan has 2 tasks that no task needs \(rig-a, rig-b\), and this release allows only one such task\./,
  /^the plan has 2 tasks that merge \(rig-a, rig-b\), and this release merges one task of an issue\./,
];
/** Runs the label's register_plan entry and keeps its complete request and answer.
 * Execution and unreadable answers are rig errors, never refused plans. */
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
      const roles = printed.split("\n").find((line) => line.includes('unknown field "roles"'));
      throw new Error(
        roles === undefined
          ? `label-texts.sh plan-check exited ${result.exitCode}: ${printed}`
          : `label-texts.sh plan-check refuses the request field roles: ${roles.trim()}`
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

/** The program readLabelFeatures runs in each label. */
const LABEL_FEATURES_GO = path.join(import.meta.dir, "label-features.go");

/** Go's settings that change what `go build` makes of one source file in a directory, as `go env`
 * reports their effective values there: from the environment, from the GOENV file, or from the
 * directory's go.work and go.mod, whose bytes the key reads too. */
const GO_BUILD_SETTINGS = [
  "GOFLAGS",
  "GOTOOLCHAIN",
  "GOVERSION",
  "GOWORK",
  "GOENV",
  "GOMOD",
  "GOOS",
  "GOARCH",
  "CGO_ENABLED",
  "GOEXPERIMENT",
] as const;

/** This process's builds of a program, by the sha256 of its source and of its Go configuration. */
const programBuilds = new Map<string, string>();
let programDirectory: string | undefined;

/** GO_BUILD_SETTINGS as `go env -json` gives them in `label` under `env`; undefined where it
 * fails or answers no object. */
function goSettings(label: string, env: Environment): Record<string, string> | undefined {
  const result = Bun.spawnSync(["go", "env", "-json", ...GO_BUILD_SETTINGS], {
    cwd: label,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (result.exitCode !== 0) return undefined;
  try {
    const settings: unknown = JSON.parse(result.stdout.toString());
    return typeof settings === "object" && settings !== null
      ? (settings as Record<string, string>)
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * The command that runs the Go program `source` in `label` under `env`, as `go run <source>` ran
 * it there: a binary built from `source` in `label`, kept for a later call with the same bytes of
 * `source` and the same Go configuration, where `go run` loaded and linked the program again for
 * each read, most of a second each on a 4-CPU runner. The configuration is GO_BUILD_SETTINGS as
 * `go env` reports them in `label`, with the bytes of the go.work and go.mod they name. Where that
 * GOFLAGS names an overlay, whose files no key here reads, or `go env` fails, it is `go run`
 * itself. The builds' directory goes as the process exits.
 */
export function labelFeaturesCommand(
  label: string,
  env: Environment,
  source = LABEL_FEATURES_GO
): string[] {
  const settings = goSettings(label, env);
  if (settings === undefined || /(?:^|\s)--?overlay(?:[=\s]|$)/.test(settings.GOFLAGS ?? "")) {
    return ["go", "run", source];
  }
  const hash = createHash("sha256").update(readFileSync(source));
  for (const name of GO_BUILD_SETTINGS) hash.update(JSON.stringify([name, settings[name] ?? ""]));
  for (const file of [settings.GOWORK, settings.GOMOD]) {
    if (file && path.isAbsolute(file) && existsSync(file)) hash.update(readFileSync(file));
  }
  const key = hash.digest("hex");
  const built = programBuilds.get(key);
  if (built !== undefined) return [built];
  if (programDirectory === undefined) {
    const directory = mkdtempSync(path.join(os.tmpdir(), "label-features-program-"));
    process.once("exit", () => rmSync(directory, { recursive: true, force: true }));
    programDirectory = directory;
  }
  const binary = path.join(programDirectory, key);
  command(label, ["go", "build", "-o", binary, source], env);
  programBuilds.set(key, binary);
  return [binary];
}

/** The key of the label's tree, as the rig checkout's own label-texts.sh prints it (`key
 * <checkout>`, its tree_key), the one implementation of the key the label's binaries are built
 * under: it checks each git step and the hash, so a failed one fails the key and no record is
 * written or reused under another tree's key. A label whose own label-texts.sh has no `key` verb
 * still gets the key. */
export function labelTree(label: string, env: Environment = process.env): string {
  return command(label, ["bash", path.join(import.meta.dir, "label-texts.sh"), "key", label], env);
}

/** Reads once; the caller keeps the result by commit and tree digest. Errors are never absence. */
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
    /** The head's plan-check of REQUEST: whether it takes it, the reasons of its refusal (none
     * where it answers anything but a 409 PLAN_REFUSED), and the evidence, the request and the
     * answer. */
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
      // Supported names every reason that applies, so an explicit task-count refusal ends above.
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
    /** The paired grammar probe: a taken joined plan proves presence. A 409 PLAN_REFUSED for it,
     * beside a taken unjoined baseline, proves absence whatever reason the label gives. */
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
    /** Whether the head's plan-check takes REQUEST, an attestation probe that a rig error names as
     * PROBE: a 200 takes it, a refusal one of whose reasons names attestation refuses it, and any
     * other answer is a rig error. A refused UNATTESTED_PLAN says the head holds attestation, and
     * a taken attestPlan(role) says that role's step attests the implementer's. */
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
      .parse(JSON.parse(command(label, [...labelFeaturesCommand(label, env), label], env)));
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
    /** The label's launch of the sub-owner of task rig-a, whose block names ROLE as its owner
     * (subOwnerPlan): the prompt it composed, where it composes one; where it refuses a field of
     * the sub-owner's request as unknown, as a label whose launch takes no sub-owner's claim does,
     * no prompt and that refusal's line; any other answer is an error, never absence. */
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
    /** Each sentence of TEXTS that names attestation, once. */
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
    // Both owner compositions are label code. No deployment instructions or guidance can plant a feature.
    const ownerPrompts = [
      launch(request),
      launch({ ...request, claim: { tree: "RIG-1", issue: "RIG-2", role: "architect" } }),
    ];
    const ownerSentences = attestationSentences(ownerPrompts);
    const rule = attestationProbe(UNATTESTED_PLAN, "attestation capability probe");
    const attested = !rule.taken;
    const subPlan = plan("subOwners"),
      composer = declared("prompts", "ComposeSubOwner");
    // A sub-owner's launch is probed only where the plan-check takes a task's owner: first the
    // architect's, the probe plan's own.
    const architectSubOwner = subPlan.present ? subOwnerLaunch("architect") : undefined;
    const subOwnerLaunched = architectSubOwner?.prompt !== undefined;
    const subLaunch = {
      present: architectSubOwner === undefined ? null : subOwnerLaunched,
      evidence:
        architectSubOwner?.evidence ?? "not probed: the label's plan-check refuses a task's owner",
    };
    // The step roles the head's own code declares are read where its plan-check holds attestation,
    // for the attestation probes, or where the label launches a sub-owner, whose roles are the
    // architect and each of them. A head whose roles cannot be read fails the read, naming what is
    // missing.
    const stepRoles =
      !attested && !subOwnerLaunched
        ? undefined
        : StepRoles.parse(
            JSON.parse(
              command(label, [...labelFeaturesCommand(label, env), "-step-roles", label], env)
            )
          );
    // The prompt of each sub-owner a run can start: the architect's, then that of each step role
    // whose plan, a task that names the role as its owner, the plan-check takes. A refusal of that
    // plan means no plan of the label names such a sub-owner, so none starts; a taken one that the
    // launch does not compose is the label's fault, never absence.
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
    // Which steps attest is probed only where the head's plan-check holds attestation, over the
    // step roles its own code declares, the implementer itself left out.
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
    // The step roles' declaration as read, for the attestation probes or for the sub-owners'
    // launches alone, or that it was not read: reading it probes no plan.
    const rolesRead =
      stepRoles === undefined
        ? "the step roles were not read"
        : `${stepRoles.file}:${stepRoles.line}: builtinRoles ${stepRoles.names.join(", ")}`;
    const roles = declared("daemon", "DeploymentRolesFragment");
    const offered = entry("launch", { ...request, roles: [] });
    let launchable = false;
    let launchEvidence: string;
    if (offered.status === 0) {
      LaunchAnswer.parse(JSON.parse(readFileSync(offered.answer, "utf8")));
      launchable = true;
      launchEvidence = 'launch with "roles": [] -> exit 0, LaunchAnswer';
    } else {
      const refusal = offered.log.split("\n").find((line) => /unknown field "roles"/.test(line));
      if (refusal === undefined)
        throw new Error(`roles launch probe exited ${offered.status}: ${offered.log}`);
      launchEvidence = `launch with "roles": [] -> exit ${offered.status}: ${refusal.trim()}`;
    }
    const manyTasks = plan("manyTasks");
    // A taken task count, even one whose independent tasks are limited, gets the chained probe.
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

/** The cached record of the label's tree, read once: the target is keyed by the tree read first,
 * and a record of any other tree, cached or just read, is refused rather than kept under it. */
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
