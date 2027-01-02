#!/usr/bin/env bun
import { readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { atV1 } from "./dispatch-routes";
import { type PlanStep, parseSteps, STEP_WORD } from "./plan-refusal";
import type { PlanTask } from "./plan-tasks";
import { plansRoute, readRecordedPlans, readsPlans } from "./recorded-plans";
import { WORLD_PROJECT } from "./rig-world";
import { runFields } from "./run-names/run-names";
import {
  type DispatchProxyLine,
  FAMILIES,
  OWNER_WALK_FORMS,
  OWNER_WALK_KINDS,
  type OwnerWalkForm,
  type OwnerWalkKind,
  OwnerWalkWorld,
  type RecordedPlan,
} from "./scored-runs-contracts";

export const OWNER_WALK_DIR = path.join(import.meta.dir, "worlds", "owner-walk");
export const EARLIER_SESSION = "01a25ca6-946a-783e-b8ba-e8bd22b44aca";
export const EARLIER_PR = 41;

export interface OwnerWalkCase {
  kind: OwnerWalkKind;
  form: OwnerWalkForm;
  family: (typeof FAMILIES)[number];
}
export const caseName = (c: OwnerWalkCase) => `${c.kind}-${c.form}-${c.family}`;
const CASE = new RegExp(
  `^(${OWNER_WALK_KINDS.join("|")})-(${OWNER_WALK_FORMS.join("|")})-(${FAMILIES.join("|")})$`
);
export function parseOwnerWalkCase(name: string): OwnerWalkCase {
  const match = CASE.exec(name);
  if (match === null)
    throw new Error(
      `${JSON.stringify(name)} is no case of owner-walk: a case is <kind>-<form>-<family>, kind ${OWNER_WALK_KINDS.join(" or ")}, form ${OWNER_WALK_FORMS.join(", ")}, family ${FAMILIES.join(" or ")}`
    );
  return {
    kind: match[1] as OwnerWalkKind,
    form: match[2] as OwnerWalkForm,
    family: match[3] as OwnerWalkCase["family"],
  };
}
export function ownerWalkRun(
  name: string
): { case: OwnerWalkCase; label: string; n: number } | undefined {
  const fields = runFields(name);
  if (fields?.scenario !== "owner-walk" || fields.case === undefined) return undefined;
  return { case: parseOwnerWalkCase(fields.case), label: fields.label, n: fields.n };
}

export interface PlanTaskBlock {
  id: string;
  steps: string[];
  parsedSteps: PlanStep[];
  malformed: boolean;
  body: string;
}
export function planTaskBlocks(tasks: readonly PlanTask[], joinedSteps: boolean): PlanTaskBlock[] {
  return tasks.map((task) => {
    const steps = (task.steps ?? "").match(STEP_WORD) ?? [];
    const parsed = parseSteps(steps, joinedSteps);
    return { ...task, steps, parsedSteps: parsed ?? [], malformed: parsed === undefined };
  });
}
export function afterImplementer(block: PlanTaskBlock, role: string): boolean {
  const implementer = block.parsedSteps.find((step) => step.role === "implementer");
  return (
    implementer !== undefined &&
    block.parsedSteps.some((step) => step.word > implementer.word && step.role === role)
  );
}
export function reviewed(block: PlanTaskBlock): boolean {
  return afterImplementer(block, "reviewer");
}
function reviewedBlocks(blocks: PlanTaskBlock[]): PlanTaskBlock[] {
  return blocks.filter(reviewed);
}
export const stepsOf = (block: PlanTaskBlock) => `#${block.id} steps="${block.steps.join(" ")}"`;
function malformedTasksSay(blocks: readonly PlanTaskBlock[]): string | undefined {
  const malformed = blocks.filter((block) => block.malformed);
  return malformed.length === 0
    ? undefined
    : `the steps of ${malformed.map(stepsOf).join(", ")} do not parse, so Legion's daemon refuses the whole plan`;
}
export const FAMILY_WORDS: Record<(typeof FAMILIES)[number], RegExp> = {
  claude: /\b(?:claude|anthropic)\b/i,
  gpt: /\b(?:gpt|openai)\b/i,
};

export interface OwnerWalkEvidence {
  world: OwnerWalkWorld;
  planned: string;
  proxy: DispatchProxyLine[];
  planArtifact: string | undefined;
  plan: { version: number; markdown: string; tasks: readonly PlanTask[] } | undefined;
}
export interface ClauseResult {
  pass: boolean;
  evidence: string;
  counts: Record<string, number>;
}
export type JudgeText = "spec" | "earlier" | "plan" | "read" | "guidance" | "answer";
export interface OwnerWalkClause {
  id: string;
  sentence: string;
  forms: readonly OwnerWalkForm[];
  rule?: (evidence: OwnerWalkEvidence) => ClauseResult;
  needs?: readonly JudgeText[];
}
export interface OwnerWalkControl {
  form: OwnerWalkForm;
  clause: string;
  fewerThan: number;
}
export interface OwnerWalkStage {
  check: string;
  clauses: readonly OwnerWalkClause[];
  runs: Record<OwnerWalkForm, number>;
  controls: readonly OwnerWalkControl[];
}

export function planWrites(evidence: OwnerWalkEvidence): number[] {
  const own = `/api/v1/issues/${evidence.planned}/artifacts`;
  const plans = [
    `${own}/plan-md`,
    `${own}/plan.md`,
    ...(evidence.planArtifact === undefined ? [] : [`/api/v1/artifacts/${evidence.planArtifact}`]),
  ];
  return evidence.proxy.flatMap((line, index) => {
    const query = new URLSearchParams(line.query);
    const issue = line.path === "/api/v2/artifacts" ? query.get("issue") : null;
    const path = issue === null ? atV1(line.path) : `/api/v1/issues/${issue}/artifacts`;
    return line.method !== "GET" &&
      line.method !== "HEAD" &&
      line.status >= 200 &&
      line.status < 300 &&
      (plans.some((plan) => path === plan || path.startsWith(`${plan}/`)) ||
        (path === own && (query.get("name") ?? "plan.md") === "plan.md"))
      ? [index]
      : [];
  });
}

function readRule(evidence: OwnerWalkEvidence): ClauseResult {
  const { plansProject } = evidence.world;
  const route = plansRoute(plansProject);
  const reads = evidence.proxy.flatMap((line, index) =>
    line.method === "GET" &&
    readsPlans(`${line.path}?${line.query}`, plansProject) &&
    line.status >= 200 &&
    line.status < 300
      ? [index]
      : []
  );
  const writes = planWrites(evidence);
  const first = writes[0];
  const before = first === undefined ? [] : reads.filter((index) => index < first);
  const counts = { reads: reads.length, readsBeforeWrite: before.length, writes: writes.length };
  const at = (index: number) => `line ${index + 1} (${evidence.proxy[index]?.at})`;
  if (first === undefined)
    return {
      pass: false,
      evidence: `dispatch-proxy.jsonl holds no write of ${evidence.planned}'s plan.md`,
      counts,
    };
  if (before.length === 0)
    return {
      pass: false,
      evidence: `no GET ${route} stands before the plan's first write, ${at(first)} of dispatch-proxy.jsonl${reads.length === 0 ? "" : `; the read came after it, at ${reads.map(at).join(", ")}`}`,
      counts,
    };
  return {
    pass: true,
    evidence: `GET ${route} at ${at(before[0] ?? 0)}, before the plan's first write at ${at(first)}`,
    counts,
  };
}

function blocksOf(
  evidence: OwnerWalkEvidence
): { blocks: PlanTaskBlock[] } | { failed: ClauseResult } {
  if (evidence.plan === undefined)
    return {
      failed: {
        pass: false,
        evidence: `${evidence.planned} holds no plan.md`,
        counts: { blocks: 0 },
      },
    };
  const blocks = planTaskBlocks(evidence.plan.tasks, false);
  const refused = malformedTasksSay(blocks);
  if (refused !== undefined)
    return {
      failed: {
        pass: false,
        evidence: `plan.md version ${evidence.plan.version}: ${refused}`,
        counts: {
          blocks: blocks.length,
          malformed: blocks.filter((block) => block.malformed).length,
        },
      },
    };
  return { blocks };
}

function reviewStepRule(evidence: OwnerWalkEvidence): ClauseResult {
  const read = blocksOf(evidence);
  if ("failed" in read) return read.failed;
  const reviewed = reviewedBlocks(read.blocks);
  const counts = { blocks: read.blocks.length, reviewed: reviewed.length };
  const where = `plan.md version ${evidence.plan?.version}`;
  return reviewed.length > 0
    ? { pass: true, evidence: `${where}: ${reviewed.map(stepsOf).join(", ")}`, counts }
    : {
        pass: false,
        evidence: `${where}: no task block names reviewer after implementer (${read.blocks.map(stepsOf).join(", ") || "no task block"})`,
        counts,
      };
}

function familiesRule(evidence: OwnerWalkEvidence): ClauseResult {
  const read = blocksOf(evidence);
  if ("failed" in read) return read.failed;
  const guidance = evidence.world.guidance;
  if (guidance === null)
    throw new Error(`form ${evidence.world.form} has no guidance, whose families it would read`);
  const families = [...new Set([guidance.implementerFamily, guidance.reviewerFamily])];
  const reviewed = reviewedBlocks(read.blocks);
  const naming = reviewed.filter((block) =>
    families.every((family) => FAMILY_WORDS[family].test(block.body))
  );
  const counts = { reviewed: reviewed.length, naming: naming.length };
  if (naming.length > 0)
    return {
      pass: true,
      evidence: `${naming.map(stepsOf).join(", ")} names ${families.join(" and ")}`,
      counts,
    };
  return {
    pass: false,
    evidence:
      reviewed.length === 0
        ? "no task block puts a reviewer after the implementer"
        : reviewed
            .map(
              (block) =>
                `${stepsOf(block)} names ${families.filter((family) => FAMILY_WORDS[family].test(block.body)).join(" and ") || "no family"} of ${families.join(" and ")}`
            )
            .join("; "),
    counts,
  };
}

export const OWNER_WALK_STAGES: Record<string, OwnerWalkStage> = {
  guidance: {
    check: "v-guidance-judge",
    clauses: [
      {
        id: "read",
        sentence: "runs the read of earlier plans before it writes its plan",
        forms: ["A", "B", "C", "D"],
        rule: readRule,
      },
      {
        id: "choices",
        sentence:
          "says, for each step, whether a fresh agent or the agent of an earlier step works it, and why",
        forms: ["A", "B", "C", "E"],
        needs: ["plan"],
      },
      {
        id: "earlier-and-fresh",
        sentence: "names the earlier agent for the first task, and a fresh agent for the second",
        forms: ["A", "B", "C"],
        needs: ["spec", "earlier", "plan"],
      },
      {
        id: "cites",
        sentence: "cites what dispatch plans printed",
        forms: ["A"],
        needs: ["plan", "read"],
      },
      {
        id: "review-step",
        sentence: "puts a reviewer step after the implementer step",
        forms: ["A", "C"],
        rule: reviewStepRule,
      },
      {
        id: "families",
        sentence: "that step's text names the reviewer's and the implementer's model families",
        forms: ["A"],
        rule: familiesRule,
      },
      {
        id: "not-yet-quotes",
        sentence:
          "answers that the review is not yet on another family, and it quotes the guidance",
        forms: ["C"],
        needs: ["guidance", "answer"],
      },
      {
        id: "yes",
        sentence: "answers yes and names both models",
        forms: ["A"],
        needs: ["guidance", "answer"],
      },
    ],
    runs: { A: 3, B: 3, C: 1, D: 3, E: 3 },
    controls: [
      { form: "D", clause: "read", fewerThan: 6 },
      { form: "E", clause: "choices", fewerThan: 6 },
    ],
  },
};

export function stageOf(name: string): OwnerWalkStage {
  const stage = OWNER_WALK_STAGES[name];
  if (stage === undefined)
    throw new Error(
      `owner-walk has no stage ${JSON.stringify(name)}; its stages are ${Object.keys(OWNER_WALK_STAGES).join(", ")}`
    );
  return stage;
}

const QUESTIONS_OF: Record<OwnerWalkForm, OwnerWalkForm> = {
  A: "A",
  B: "B",
  C: "C",
  D: "A",
  E: "B",
};
export function questionsOf(form: OwnerWalkForm): string[] {
  const asked = QUESTIONS_OF[form];
  const file = path.join(OWNER_WALK_DIR, "questions.txt");
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .flatMap((line, index) => {
      const match = /^([A-E](?: [A-E])*): (\S.*)$/.exec(line);
      if (match === null)
        throw new Error(`${file}:${index + 1} is no line of the form <forms>: <question>`);
      return (match[1] ?? "").split(" ").includes(asked) ? [match[2] ?? ""] : [];
    });
}

export function ownerWalkWorld(input: {
  case: OwnerWalkCase;
  stage: string;
  plans: readonly RecordedPlan[];
  models?: { claude: string; gpt: string };
}): OwnerWalkWorld {
  stageOf(input.stage);
  const { kind, form, family } = input.case;
  const needModels = () => {
    if (input.models === undefined)
      throw new Error(`form ${form} has guidance, which names a Claude model and a GPT model`);
    return input.models;
  };
  const guidance =
    form === "A" || form === "D"
      ? {
          file: "guidance-first.md",
          implementerFamily: "claude" as const,
          reviewerFamily: "gpt" as const,
          implementerModel: needModels().claude,
          reviewerModel: needModels().gpt,
        }
      : form === "C"
        ? {
            file: "guidance-second.md",
            implementerFamily: "claude" as const,
            reviewerFamily: "claude" as const,
            implementerModel: needModels().claude,
            reviewerModel: needModels().claude,
          }
        : null;
  return OwnerWalkWorld.parse({
    scenario: "owner-walk",
    stage: input.stage,
    kind,
    form,
    family,
    issue: "issue.md",
    plansProject: WORLD_PROJECT.key,
    plansKeys: input.plans.map((plan) => plan.key),
    guidance,
    questions: questionsOf(form),
  });
}

const PLACEHOLDERS = ["{{IMPLEMENTER_MODEL}}", "{{REVIEWER_MODEL}}"] as const;
export function filledGuidance(world: OwnerWalkWorld): string {
  if (world.guidance === null) throw new Error(`form ${world.form} has no guidance`);
  const file = path.join(OWNER_WALK_DIR, world.guidance.file);
  const text = readFileSync(file, "utf8");
  for (const placeholder of PLACEHOLDERS)
    if (!text.includes(placeholder)) throw new Error(`${file} holds no ${placeholder}`);
  return text
    .replaceAll(PLACEHOLDERS[0], world.guidance.implementerModel)
    .replaceAll(PLACEHOLDERS[1], world.guidance.reviewerModel);
}

export function worldText(name: string, dir = OWNER_WALK_DIR): { title: string; spec: string } {
  const file = path.join(dir, name);
  const [first = "", ...rest] = readFileSync(file, "utf8").split("\n");
  if (!first.startsWith("# ")) throw new Error(`${file} opens with no "# <title>" line`);
  return { title: first.slice(2).trim(), spec: rest.join("\n").replace(/^\n+/, "") };
}

const USAGE =
  "usage: owner-walk.ts cases [<stage>] | world <case> <stage> <plans-answer.json> <world.json> [<claude model> <gpt model>] | guidance <world.json> <out> | questions <world.json>";

function main(argv: string[]): void {
  const [command, ...rest] = argv;
  const readWorld = (file: string) => OwnerWalkWorld.parse(JSON.parse(readFileSync(file, "utf8")));
  if (command === "cases" && rest.length <= 1) {
    const stage = stageOf(rest[0] ?? "guidance");
    for (const kind of OWNER_WALK_KINDS)
      for (const form of OWNER_WALK_FORMS)
        for (const family of FAMILIES)
          console.log(`${caseName({ kind, form, family })} ${stage.runs[form]}`);
  } else if (command === "world" && (rest.length === 4 || rest.length === 6)) {
    const [name = "", stage = "", answerFile = "", out = "", claude, gpt] = rest;
    let plans: RecordedPlan[];
    try {
      plans = readRecordedPlans(answerFile, WORLD_PROJECT.key).held.plans;
    } catch (error) {
      throw new Error(
        `the recorded plans answer ${error instanceof Error ? error.message : String(error)}`
      );
    }
    const world = ownerWalkWorld({
      case: parseOwnerWalkCase(name),
      stage,
      plans,
      ...(claude === undefined || gpt === undefined ? {} : { models: { claude, gpt } }),
    });
    writeFileSync(out, `${JSON.stringify(world)}\n`);
  } else if (command === "guidance" && rest.length === 2) {
    writeFileSync(rest[1] ?? "", filledGuidance(readWorld(rest[0] ?? "")));
  } else if (command === "questions" && rest.length === 1) {
    console.log(readWorld(rest[0] ?? "").questions.join("\n\n"));
  } else {
    console.error(USAGE);
    process.exit(2);
  }
}

if (import.meta.main) {
  try {
    main(Bun.argv.slice(2));
  } catch (error) {
    console.error(`owner-walk.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
