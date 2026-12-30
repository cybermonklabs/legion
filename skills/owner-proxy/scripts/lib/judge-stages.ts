import { hashVerdict } from "./entry.ts";
import { asObject } from "./json.ts";

export const REVISION_PROMPT =
  "The first verdict is fixed. Use the same JSON fields. If the argument reveals a mandatory hold or a matching always_ask entry, return that hold and quote the triggering evidence. For any other change, describe the new fact in new_fact and put an exact contiguous excerpt from the argument supporting it in new_fact_span. In a revised question answer, selected may contain the exact labels of offered options.";

export interface Evidence {
  link: string;
  quote: string;
}

export type JudgeVerdict = { evidence: Evidence[] } & (
  | { verdict: "act"; act_text: string; action?: string; selected?: string[] }
  | { verdict: "hold"; hold_reason: string }
  | { verdict: "cannot_judge"; cannot_judge_reason: string }
);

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
  final: (
    argument: string,
    before: JudgeVerdict
  ) => Promise<{ verdict: JudgeVerdict; new_fact?: string; new_fact_span?: string }>;
  verifyNewFact: (proposal: ProposedRevision) => Promise<unknown>;
  initialReads?: () => string;
  now?: () => Date;
  resume?: FixedVerdict;
}

export async function judgeInStages(stages: Stages) {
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

  const argument = await stages.readArgument();
  const revised = argument.trim() === "" ? null : await stages.final(argument, before);
  const lateHold = before.verdict !== "hold" && revised?.verdict.verdict === "hold";
  const fact = revised?.new_fact?.trim();
  const span = revised?.new_fact_span?.trim();
  const candidate =
    revised &&
    before.verdict !== "hold" &&
    !lateHold &&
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
    verdict_before: before,
    verdict_before_at: at,
    verdict_before_hash: hash,
    verdict: revised && (lateHold || changed) ? revised.verdict : before,
    ...(changed && fact && span ? { new_fact: fact, new_fact_span: span } : {}),
  };
}
