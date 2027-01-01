import { isDeepStrictEqual } from "node:util";
import type { Mode, ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import type { InstructionSeal } from "./instruction-seal.ts";
import type { JudgeGuidanceReceipt } from "./judge-instructions.ts";
import type { FixedVerdict, StagedJudgement } from "./judge-stages.ts";
import { UnrecognizedHold, withAttribution } from "./judge-verdict.ts";
import { type JudgeJob, judgeDue, judgeFields, matchesWork } from "./judge-work.ts";
import type { Ledger } from "./ledger.ts";

export function firstJudgeEntry(
  job: JudgeJob,
  first: FixedVerdict,
  seal: InstructionSeal | undefined,
  reads: string,
  missingSpecs?: readonly string[]
) {
  return newEntry({
    ...judgeFields(job),
    type: "verdict_before",
    state: "judging",
    ...(job.standalone && { standalone: true }),
    verdict_before: first.verdict,
    verdict_before_hash: first.hash,
    verdict_before_at: first.at,
    ...seal,
    evidence: first.verdict.evidence,
    initial_reads: reads,
    ...(missingSpecs?.length && { missing_approved_specs: missingSpecs }),
  });
}

export function recordedJudgeSample(
  records: readonly ProxyEntry[],
  work: Pick<ProxyEntry, "kind" | "item" | "revision">
) {
  const draw = records.findLast(
    (entry) =>
      entry.type === "sample_draw" &&
      entry.kind === work.kind &&
      entry.item === work.item &&
      isDeepStrictEqual(entry.revision, work.revision)
  );
  return typeof draw?.sampled === "boolean" ? draw.sampled : undefined;
}

export function finalJudgeEntry(input: {
  job: JudgeJob;
  config: Pick<ProxyConfig, "model">;
  records: readonly ProxyEntry[];
  result: StagedJudgement;
  mode: Exclude<Mode, "off">;
  seal: InstructionSeal;
  guidanceReceipt: JudgeGuidanceReceipt;
  finished: string;
  cost: number;
}) {
  const { job, config, result, mode, seal, guidanceReceipt, finished, cost } = input;
  const { verdict, ...prior } = result;
  const finalVerdict =
    verdict.verdict === "act"
      ? { ...verdict, act_text: withAttribution(verdict.act_text) }
      : verdict;
  return newEntry({
    ...judgeFields(job),
    ...prior,
    ...guidanceReceipt,
    ...seal,
    ...finalVerdict,
    type: "verdict",
    state: "final",
    mode,
    finished,
    due: judgeDue(job.work),
    sample: recordedJudgeSample(input.records, job.work),
    model: config.model,
    cost,
    reason:
      verdict.verdict === "hold" &&
      result.verdict_before.verdict !== "hold" &&
      verdict.evidence.length === 0
        ? "No hold quotation could be confirmed in the late argument"
        : undefined,
    new_fact_link: result.new_fact ? job.work.item : undefined,
  });
}

export function cancelledJudgeEntry(job: JudgeJob, finished?: string) {
  return newEntry({
    ...judgeFields(job),
    type: "cancelled",
    state: "final",
    finished: finished ?? new Date().toISOString(),
  });
}

export async function recordJudgeRetry(
  ledger: Ledger,
  job: JudgeJob,
  latest: ProxyEntry,
  records: readonly ProxyEntry[],
  error: unknown,
  finished?: string
) {
  const reason = error instanceof Error ? error.message : String(error);
  const attempts =
    1 + records.filter((entry) => entry.type === "retry" && matchesWork(entry, job.work)).length;
  await ledger.append(
    newEntry({
      ...judgeFields(job),
      type: "retry",
      state: "retry",
      ...(job.standalone && { standalone: true }),
      reason,
      rejected_hold_reason: error instanceof UnrecognizedHold ? error.proposedReason : undefined,
      finished: finished ?? new Date().toISOString(),
      attempts,
      verdict_before: latest.verdict_before,
      verdict_before_at: latest.verdict_before_at,
      verdict_before_hash: latest.verdict_before_hash,
    }),
    { ifLatest: latest.id }
  );
}
