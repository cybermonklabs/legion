import {
  type OpenedSample,
  readSampleJournal,
  type SampleAnswer,
  type SampleJournalRecord,
  type ShadowKind,
} from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { clopperPearsonUpper, DEFAULT_CONFIDENCE } from "./stats";

export type {
  EligibleSample,
  FixedSample,
  OpenedSample,
  SampleAnswer,
  SampleIdentity,
  SampleItem,
  SamplingItem,
  SamplingPopulation,
  SamplingRecord,
  SamplingSelection,
  ShadowKind,
} from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";
export {
  chooseSamples,
  fixSample,
  recordSampleWake,
  SAMPLING_STRATA,
  SHADOW_KINDS,
  sampleIdentityKey,
  samplingPopulationIndex,
} from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";

export function shadowAgreementInterval(answered: number, matched: number) {
  if (answered === 0) return null;
  const twoSidedTail = (1 + DEFAULT_CONFIDENCE) / 2;
  return {
    confidence: DEFAULT_CONFIDENCE,
    lower: 1 - clopperPearsonUpper(answered - matched, answered, twoSidedTail),
    upper: clopperPearsonUpper(matched, answered, twoSidedTail),
  };
}

export function readShadowJournal(records: readonly SampleJournalRecord[], owner: string) {
  const journal = readSampleJournal(records);
  const populations = new Set<string>();
  const selections = new Set<string>();
  for (const record of records) {
    if (record.type === "population") {
      if (record.eligible.some(({ sourceObservedAt }) => sourceObservedAt === undefined)) {
        throw new Error(
          `Sampling wake ${record.wakeId} has no source observation for its age strata`
        );
      }
      populations.add(record.wakeId);
    }
    if (record.type === "selection") {
      if (!populations.has(record.wakeId))
        throw new Error(`Selection without a preceding population for ${record.wakeId}`);
      selections.add(record.wakeId);
    }
    if (record.type === "fixed" && !selections.has(record.wakeId))
      throw new Error(`Sample commitment without a preceding selection for ${record.wakeId}`);
  }
  if (!owner) throw new Error("An owner identity is required for attribution");
  const who = owner.toLowerCase();
  const ownerAnswers = new Map(
    journal.answers
      .filter((answer) => answer.user.toLowerCase() === who)
      .map((answer) => [answer.ask, answer] as const)
  );
  return { ...journal, ownerAnswers };
}

export async function scoreShadow(
  journal: readonly SampleJournalRecord[],
  kind: ShadowKind,
  owner: string,
  agrees: (sample: OpenedSample, answer: SampleAnswer) => Promise<boolean>
) {
  const { opened, ownerAnswers } = readShadowJournal(journal, owner);
  const sampleRows = opened.filter(({ sample }) => sample.item.kind === kind);
  const answeredCases = [];
  const unansweredAsks = [];
  for (const { sample } of sampleRows) {
    const answer = ownerAnswers.get(sample.ask);
    if (!answer) {
      unansweredAsks.push(sample.ask);
      continue;
    }
    answeredCases.push({
      item: sample.item.key,
      revision: sample.item.revision,
      ask: sample.ask,
      fixedAt: sample.fixedAt,
      openedAt: sample.openedAt,
      answeredAt: answer.at,
      hash: sample.hash,
      agreed: await agrees(sample, answer),
    });
  }
  const answered = answeredCases.length;
  const matched = answeredCases.filter((row) => row.agreed).length;
  return {
    kind,
    sampled: sampleRows.length,
    answered,
    matched,
    agreement: answered ? matched / answered : null,
    unanswered: unansweredAsks.length,
    unansweredAsks,
    answeredCases,
    interval: shadowAgreementInterval(answered, matched),
  };
}
