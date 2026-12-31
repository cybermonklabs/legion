import {
  type OpenedSample,
  type SampleAnswer,
  type SampleJournalRecord,
  sampleChoice,
} from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import type { RoundKind } from "./policy-round";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import { readShadowJournal } from "./shadow-sample";

interface SampleRoundCase {
  input: {
    caseId: string;
    facts: { item: { item: string; kind: RoundKind; revision: unknown } };
  };
  label: {
    answerRef?: string;
    answeredAt: string;
    sampled?: boolean;
    options: string[];
    words?: string;
  };
}

export interface AnsweredRoundDraw {
  sample: OpenedSample;
  answer: SampleAnswer;
}

export function answeredRoundDraws(
  records: readonly SampleJournalRecord[],
  owner: string,
  from: string,
  through?: string
): AnsweredRoundDraw[] {
  if (
    replayNanoseconds(from) === null ||
    (through !== undefined && !(compareReplayTimes(from, through) <= 0))
  ) {
    throw new Error("The sample window needs valid, ordered UTC times");
  }
  const { opened, ownerAnswers } = readShadowJournal(records, owner);
  const draws: AnsweredRoundDraw[] = [];
  for (const { sample } of opened) {
    const answer = ownerAnswers.get(sample.ask);
    if (
      !answer ||
      sample.item.mode !== "decide" ||
      (sample.item.kind !== "approvals" && sample.item.kind !== "questions") ||
      compareReplayTimes(answer.at, from) < 0 ||
      (through && compareReplayTimes(answer.at, through) > 0)
    )
      continue;
    draws.push({ sample, answer });
  }
  return draws;
}

export function verifyRoundSamples(
  cases: readonly SampleRoundCase[],
  records: readonly SampleJournalRecord[],
  owner: string,
  from: string,
  through?: string
): void {
  const sampled = new Set<string>();
  for (const { sample, answer } of answeredRoundDraws(records, owner, from, through)) {
    const matches = cases.filter(
      ({ label }) =>
        label.answerRef?.split("#", 1)[0] === sample.ask &&
        compareReplayTimes(label.answeredAt, answer.at) === 0
    );
    if (
      matches.length !== 1 ||
      matches[0].input.facts.item.item !== sample.item.key ||
      matches[0].input.facts.item.kind !== sample.item.kind ||
      JSON.stringify(matches[0].input.facts.item.revision) !== sample.item.revision ||
      sampleChoice(matches[0].label.options, matches[0].label.words ?? null) !== answer.choice
    ) {
      throw new Error(
        `The round needs one sealed case for answered draw ${sample.ask} at ${answer.at}`
      );
    }
    sampled.add(matches[0].input.caseId);
  }
  for (const { input, label } of cases) {
    if (label.sampled && !sampled.has(input.caseId)) {
      throw new Error(`No matching answered draw for ${input.caseId}`);
    }
    if (sampled.has(input.caseId)) label.sampled = true;
  }
}
