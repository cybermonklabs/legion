import {
  fixSample,
  type OpenedSample,
  type SampleAnswer,
  type ShadowKind,
} from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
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
  openSample,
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

export async function scoreShadow(
  samples: readonly OpenedSample[],
  answers: readonly SampleAnswer[],
  kind: ShadowKind,
  owner: string,
  agrees: (sample: OpenedSample, answer: SampleAnswer) => Promise<boolean>,
  order: "timestamp" | "journal" = "timestamp"
) {
  if (!owner) throw new Error("An owner identity is required for attribution");
  const who = owner.toLowerCase();
  const sampleRows = samples.filter((sample) => sample.item.kind === kind);
  const sampleAsks = new Set<string>();
  const answeredCases = [];
  const unansweredAsks = [];
  for (const sample of sampleRows) {
    if (
      !sample.ask ||
      sampleAsks.has(sample.ask) ||
      fixSample(sample.item, sample.fixedAt).hash !== sample.hash ||
      replayNanoseconds(sample.openedAt) === null ||
      (order === "timestamp" && !(compareReplayTimes(sample.fixedAt, sample.openedAt) < 0))
    ) {
      throw new Error(`Invalid or duplicated shadow commitment for ${sample.item.key}`);
    }
    sampleAsks.add(sample.ask);
    const own = answers.filter(
      (response) =>
        response.ask === sample.ask &&
        response.actor.kind === "user" &&
        response.actor.act == null &&
        response.actor.id.toLowerCase() === who &&
        response.user.toLowerCase() === who &&
        compareReplayTimes(sample.openedAt, response.at) < 0
    );
    own.sort((a, b) => compareReplayTimes(a.at, b.at));
    const answer = own[0];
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
