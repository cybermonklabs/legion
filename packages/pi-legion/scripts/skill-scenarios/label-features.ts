#!/usr/bin/env bun
/** Reads a built label through its own entry; only the two declaration questions use go/ast.
 * `label-features.ts <checkout> <cache>` prints the cached LabelFeatures file's absolute path.
 * The caller builds label-texts.sh first and supplies RIG_TEXTS_BIN. No case starts here. */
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
import { z } from "zod";
import { parsedJson } from "./json-text";
import { LabelFeatures } from "./label-features-contracts";
import type { Environment } from "./rebuild";
import { LaunchAnswer, LaunchRequest, PlanAnswer, PlanRequest } from "./scored-runs-contracts";

const ENTRY = "packages/pi-legion/scripts/skill-scenarios/label-texts.sh";
const ARTIFACT = "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80";
const task = (id: string, attributes: Record<string, string> = {}) => ({
  id,
  type: "plan_task",
  attributes: { steps: "implementer reviewer", ...attributes },
  text: "Build the feature probe's widget.",
});
/** Each request differs from a supported one-task plan only in the feature being asked about. */
export const FEATURE_PLANS = {
  stepAgents: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [task("rig-a", { steps: "implementer reviewer:rig-agent" })],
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
  subOwners: PlanRequest.parse({
    artifactId: ARTIFACT,
    version: 2,
    latestVersion: 2,
    blocks: [{ ...task("rig-a"), attributes: { owner: "architect" } }],
  }),
};

/** The reason with which plan.Supported refuses each probed capability, as packages/daemon's
 * plan/validate.go writes it (stepReasons' stepKey, Supported's manyTasks, taskReasons' taskNeeds
 * and taskOwner); quoted() writes a short key as the bare word. Only such a reason proves absence. */
const CAPABILITY_REFUSALS = {
  stepAgents: /^step 2 of task rig-a names the key rig-agent\./,
  manyTasks:
    /^the plan has 2 tasks \(rig-a, rig-b\), and this release runs one task for each issue\./,
  needs: /^task rig-b needs rig-a\./,
  subOwners: /^task rig-a names owner\./,
};
/** Supported's own limits on two tasks that no task needs (manySinks) and on two that merge
 * (manyMerges). The two-task probe has no needs, so a head that takes several chained tasks still
 * refuses it with these alone: they limit independent tasks, never the count of tasks. */
const INDEPENDENT_TASK_LIMITS = [
  /^the plan has 2 tasks that no task needs \(rig-a, rig-b\), and this release allows only one such task\./,
  /^the plan has 2 tasks that merge \(rig-a, rig-b\), and this release merges one task of an issue\./,
];

function command(label: string, argv: string[], env: Environment) {
  const result = Bun.spawnSync(argv, { cwd: label, env, stdout: "pipe", stderr: "pipe" });
  if (result.exitCode !== 0)
    throw new Error(`${argv.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
  return result.stdout.toString().trimEnd();
}
/** label-texts.sh's tree_key, step for step, including the shell's removal of trailing newlines:
 * each git step and hash is checked, since bash runs a command substitution without set -e, so a
 * failed one fails the key and no record is written or reused under another tree's key. */
export function labelTree(label: string, env: Environment = process.env): string {
  return command(
    label,
    [
      "bash",
      "-c",
      `
set -euo pipefail
commit=$(git rev-parse --verify -q HEAD) || exit 1
changes=$(git status --porcelain --untracked-files=all) || exit 1
if [ -z "$changes" ]; then printf '%s\\n' "$commit"; exit; fi
digest=$(git diff HEAD --binary || exit 1; git ls-files -z --others --exclude-standard | xargs -0 -r sha256sum -- || exit 1) || exit 1
digest=$(printf '%s' "$digest" | sha256sum) || exit 1
printf '%s-%s\\n' "$commit" "\${digest:0:12}"
`,
    ],
    env
  );
}

/** Reads once; the caller keeps the result by commit and tree digest. Errors are never absence. */
export function readLabelFeatures(label: string, env: Environment = process.env): LabelFeatures {
  const tree = labelTree(label, env);
  const scratch = mkdtempSync(path.join(os.tmpdir(), "label-features-"));
  try {
    let serial = 0;
    const entry = (verb: "launch" | "plan-check", request: unknown) => {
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
    const plan = (feature: keyof typeof FEATURE_PLANS) => {
      const request = FEATURE_PLANS[feature];
      const got = entry("plan-check", request);
      if (got.status !== 0)
        throw new Error(`label-texts.sh plan-check exited ${got.status}: ${got.log}`);
      const answer = PlanAnswer.parse(JSON.parse(readFileSync(got.answer, "utf8")));
      const evidence = `plan-check ${JSON.stringify(request)} -> ${answer.status} ${answer.body}`;
      if (answer.status === 200) return { present: true, evidence };
      const refusal = z
        .object({
          code: z.literal("PLAN_REFUSED"),
          reasons: z.array(z.object({ reason: z.string() })).min(1),
        })
        .safeParse(answer.status === 409 ? parsedJson(answer.body) : null);
      const reasons = refusal.success ? refusal.data.reasons.map(({ reason }) => reason) : [];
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
    const declarations = z
      .record(
        z.string(),
        z.array(
          z.strictObject({ name: z.string(), file: z.string(), line: z.number().int().positive() })
        )
      )
      .parse(
        JSON.parse(
          command(label, ["go", "run", path.join(import.meta.dir, "label-features.go"), label], env)
        )
      );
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
      envoyTokenFile: file("envoy-token", "rig-feature-token"),
      natsUrls: ["nats://127.0.0.1:4222"],
      bootTokenFile: file("boot-token", "rig-feature-boot"),
      ghToken: "rig-feature-gh",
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
    // Both owner compositions are label code. No deployment instructions or guidance can plant a feature.
    const prompts = [
      launch(request),
      launch({ ...request, claim: { tree: "RIG-1", issue: "RIG-2", role: "architect" } }),
    ];
    const sentences = [
      ...new Set(
        prompts.flatMap((text) =>
          text
            .split(/(?<=[.!?])\s+|\n+/)
            .map((sentence) => sentence.trim())
            .filter((sentence) => /\battest/i.test(sentence))
        )
      ),
    ];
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
    const subPlan = plan("subOwners"),
      composer = declared("prompts", "ComposeSubOwner");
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
        manyTasks: { ...manyTasks, needs },
        subOwners: {
          present: subPlan.present,
          plan: subPlan,
          composer,
          launchable: "not probed",
          evidence: `${subPlan.evidence}; ${composer.evidence}; ${subPlan.present && !composer.present ? "incomplete: missing ComposeSubOwner; " : ""}sub-owner launch not probed in this slice`,
        },
        roles: {
          present: roles.present,
          launchable,
          evidence: `${roles.evidence}; ${launchEvidence}`,
        },
        attestation: {
          present: sentences.length > 0,
          sentences,
          evidence: `launch root and child architect -> exit 0; ${sentences.length === 0 ? "no sentence matches /\\battest/i" : sentences.join(" | ")}`,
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
