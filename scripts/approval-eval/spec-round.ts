import type { SpecVersionSet } from "../../skills/owner-proxy/scripts/lib/spec-round-receipt.ts";
import type { RoundKind } from "./policy-round";
import { compareReplayTimes } from "./replay-time";

export type { SpecVersionSet } from "../../skills/owner-proxy/scripts/lib/spec-round-receipt.ts";
export type SpecArm = "previous" | "current";

export type SpecReadSource =
  | { source: "operator-read-tape"; sha256: string }
  | { source: "native-dated-dispatch" };

export interface SpecEditReceipt {
  source: string;
  answerAt?: string;
  ask: string;
  option: string;
  version: number;
  block: string;
}

export interface SpecExclusion {
  caseId: string;
  kind: RoundKind;
  source: string;
  answerAt?: string;
  edit: string;
  option: string;
}

export interface SpecComparisonEvidence {
  arm: SpecArm;
  previous: SpecVersionSet;
  current: SpecVersionSet;
  previousAt?: string;
  currentAt?: string;
  previousReadSource: SpecReadSource;
  currentReadSource: SpecReadSource;
  scheduledAt: string;
  excluded: SpecExclusion[];
}

interface RoundCandidate {
  input: { caseId: string; facts: { item: { item: string; kind: RoundKind; project: string } } };
  label: { answerRef?: string; answeredAt?: string };
}

function askRef(ref: string): string {
  return ref.split("#", 1)[0];
}

export function excludeLearningAnswers<T extends RoundCandidate>(
  cases: readonly T[],
  learned: readonly SpecEditReceipt[],
  population: readonly T[] = cases
) {
  const matching = (receipt: SpecEditReceipt, { input, label }: RoundCandidate) => {
    const source = label.answerRef ?? input.facts.item.item;
    return receipt.answerAt === undefined
      ? receipt.source === source
      : askRef(receipt.source) === askRef(source) &&
          compareReplayTimes(receipt.answerAt, label.answeredAt) === 0;
  };
  for (const receipt of learned) {
    if (
      /\/ask\/[^/#]+$/.test(receipt.source) &&
      receipt.answerAt === undefined &&
      cases.some(
        ({ input, label }) => askRef(label.answerRef ?? input.facts.item.item) === receipt.source
      )
    )
      throw new Error(`The learned source ${receipt.source} needs an exact recorded answer`);
    if (population.filter((candidate) => matching(receipt, candidate)).length > 1)
      throw new Error(`${receipt.source}: the learned source names more than one answer`);
  }
  const excluded: SpecExclusion[] = [];
  const selected = cases.filter((candidate) => {
    const { input, label } = candidate;
    const { item, kind } = input.facts.item;
    const ref = label.answerRef ?? item;
    const proof = learned.find((receipt) => matching(receipt, candidate));
    if (!proof) {
      if (
        ref === askRef(ref) &&
        learned.some(({ source, answerAt }) => answerAt === undefined && askRef(source) === ref)
      ) {
        throw new Error(`${input.caseId}: the learned answer needs an exact recorded source link`);
      }
      return true;
    }
    excluded.push({
      caseId: input.caseId,
      kind,
      source: proof.source,
      ...(proof.answerAt && { answerAt: proof.answerAt }),
      edit: proof.ask,
      option: proof.option,
    });
    return false;
  });
  return { selected, excluded };
}
