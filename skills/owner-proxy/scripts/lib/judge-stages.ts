import type { DailyReviewEvidence } from "./daily-review-evidence.ts";
import { hashVerdict } from "./entry.ts";
import { asObject } from "./json.ts";

export const REVISION_PROMPT =
  "The first verdict is fixed. Use the same JSON fields. When revising an act, preserve its review field. If the argument reveals a mandatory hold or a matching always_ask entry, return that hold and quote the triggering evidence. For any other change, describe the new fact in new_fact and put an exact contiguous excerpt from the argument supporting it in new_fact_span. In a revised question answer, selected may contain the exact labels of offered options.";

export interface Evidence {
  link: string;
  quote: string;
}

export type JudgeVerdict = { evidence: Evidence[] } & (
  | {
      verdict: "act";
      act_text: string;
      action?: string;
      reason?: string;
      selected?: string[];
      review?: DailyReviewEvidence;
    }
  | { verdict: "hold"; hold_reason: string }
  | { verdict: "cannot_judge"; cannot_judge_reason: string }
);

export type UnreadableVerdict = Extract<JudgeVerdict, { verdict: "cannot_judge" }>;

export class LateStageUnavailable extends Error {}

export interface LateJudgement {
  verdict: JudgeVerdict;
  new_fact?: string;
  new_fact_span?: string;
}

export interface StagedJudgement extends LateJudgement {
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
  verifyNewFact: (proposal: ProposedRevision) => Promise<unknown>;
  initialReads?: () => string;
  now?: () => Date;
  resume?: FixedVerdict;
  unreadableFact?: string;
  unreadableLateVerdict?: (fallback: UnreadableVerdict, before: JudgeVerdict) => JudgeVerdict;
  finishAfterFirst?: () => boolean;
  skipEmptyLateArgument?: boolean;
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
  const cannotJudge = (reason: string): StagedJudgement => {
    const fallback: UnreadableVerdict = {
      verdict: "cannot_judge",
      cannot_judge_reason: reason,
      evidence: [],
    };
    return {
      ...recorded,
      verdict: stages.unreadableLateVerdict?.(fallback, before) ?? fallback,
    };
  };
  if (stages.finishAfterFirst?.()) return { ...recorded, verdict: before };
  if (stages.resume && stages.unreadableFact) return cannotJudge(stages.unreadableFact);
  if (before.verdict !== "act") return { ...recorded, verdict: before };

  let argument: string;
  let revised: LateJudgement;
  try {
    argument = await stages.readArgument();
    if (stages.skipEmptyLateArgument && argument.trim() === "") {
      return { ...recorded, verdict: before };
    }
    revised = await stages.final(argument, before);
  } catch (error) {
    if (!(error instanceof LateStageUnavailable)) throw error;
    return cannotJudge(error.message);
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
  if (!candidate) return { ...recorded, verdict: before };

  let reply: unknown;
  try {
    reply = await stages.verifyNewFact({ fact, span, firstReads, before, after: revised.verdict });
  } catch (error) {
    throw new Error(
      error instanceof SyntaxError
        ? "Late fact verification returned invalid JSON"
        : "Late fact verification did not complete",
      { cause: error }
    );
  }
  const verification = asObject(reply);
  if (!verification) throw new Error("The late verifier did not return a JSON object");

  const { supported, novel, explains_revision } = verification;
  if (verification.span !== span)
    throw new Error("The late fact verification response did not echo the quoted excerpt");
  if (
    typeof supported !== "boolean" ||
    typeof novel !== "boolean" ||
    typeof explains_revision !== "boolean"
  )
    throw new Error("The late verifier did not return all three boolean assessments");

  if (!supported || !novel || !explains_revision) return { ...recorded, verdict: before };
  const verdict =
    revised.verdict.review || !before.review
      ? revised.verdict
      : { ...revised.verdict, review: before.review };
  return { ...recorded, verdict, new_fact: fact, new_fact_span: span };
}
