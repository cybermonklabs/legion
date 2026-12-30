import type { JudgedDeploymentJob } from "../kinds/deployments/rule.ts";
import { hashVerdict } from "./entry.ts";
import { asObject } from "./json.ts";

export const REVISION_PROMPT =
  "The first verdict is fixed. Use the same JSON fields. If the argument reveals a mandatory hold or a matching always_ask entry, return that hold and quote the triggering evidence. For any other change, describe the new fact in new_fact and put an exact contiguous excerpt from the argument supporting it in new_fact_span. In a revised question answer, selected may contain the exact labels of offered options.";

export interface Evidence {
  link: string;
  quote: string;
}

export type JudgeVerdict = { evidence: Evidence[]; judged_job?: JudgedDeploymentJob } & (
  | { verdict: "act"; act_text: string; action?: string; selected?: string[] }
  | { verdict: "hold"; hold_reason: string }
  | { verdict: "cannot_judge"; cannot_judge_reason: string }
);

export class LateStageUnavailable extends Error {}

export interface LateJudgement {
  verdict: JudgeVerdict;
  new_fact?: string;
  new_fact_span?: string;
}

interface StagedJudgement extends LateJudgement {
  verdict_before: JudgeVerdict;
  verdict_before_at: string;
  verdict_before_hash: string;
}

export interface FixedVerdict {
  verdict: JudgeVerdict;
  hash: string;
  at: string;
}

export interface ProposedRevision {
  fact: string;
  span: string;
  firstReads: string;
  before: JudgeVerdict;
  after: JudgeVerdict;
}

interface Stages {
  initial: () => Promise<JudgeVerdict>;
  persistBefore: (verdict: JudgeVerdict, hash: string, at: string) => Promise<void>;
  readArgument: () => Promise<string>;
  final: (argument: string, before: JudgeVerdict) => Promise<LateJudgement>;
  skipEmptyArgument?: boolean;
  verifyNewFact: (proposal: ProposedRevision) => Promise<unknown>;
  initialReads?: () => string;
  now?: () => Date;
  resume?: FixedVerdict;
}

export async function judgeInStages(stages: Stages): Promise<StagedJudgement> {
  const before = stages.resume?.verdict ?? (await stages.initial());
  const firstReads = `${stages.initialReads?.() ?? ""}\n${JSON.stringify(before)}`;
  const at = stages.resume?.at ?? (stages.now?.() ?? new Date()).toISOString();
  const hash = hashVerdict(before);
  if (stages.resume) {
    if (hash !== stages.resume.hash)
      throw new Error("The first verdict does not match its recorded hash");
  } else {
    await stages.persistBefore(before, hash, at);
  }

  const recorded = {
    verdict_before: before,
    verdict_before_at: at,
    verdict_before_hash: hash,
  };
  if (before.verdict !== "act") return { ...recorded, verdict: before };

  let argument: string;
  let revised: LateJudgement;
  try {
    argument = await stages.readArgument();
    if (stages.skipEmptyArgument && !argument.trim()) return { ...recorded, verdict: before };
    revised = await stages.final(argument, before);
  } catch (error) {
    if (!(error instanceof LateStageUnavailable)) throw error;
    const verdict: JudgeVerdict = {
      verdict: "cannot_judge",
      cannot_judge_reason: error.message,
      evidence: [],
      ...(before.judged_job && { judged_job: before.judged_job }),
    };
    return { ...recorded, verdict };
  }
  if (revised.verdict.verdict !== "act") return { ...recorded, verdict: revised.verdict };

  const fact = revised.new_fact?.trim();
  const span = revised.new_fact_span?.trim();
  const candidate =
    fact &&
    span &&
    argument.includes(span) &&
    [fact, span].every(
      (text) =>
        !firstReads.includes(text) && !firstReads.includes(JSON.stringify(text).slice(1, -1))
    );
  const verification = candidate
    ? asObject(
        await stages
          .verifyNewFact({ fact, span, firstReads, before, after: revised.verdict })
          .catch(() => null)
      )
    : null;
  const changed =
    verification?.span === span &&
    verification?.supported === true &&
    verification.novel === true &&
    verification.explains_revision === true;
  return {
    ...recorded,
    verdict: changed ? revised.verdict : before,
    ...(changed && fact && span ? { new_fact: fact, new_fact_span: span } : {}),
  };
}
