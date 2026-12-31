import { asObject } from "./json.ts";
import { commitmentFits, requestFits, sampleRequestKey } from "./sample-commitment.ts";
import { answerFits, askRefFits, validTime } from "./sample-dispatch.ts";
import {
  checkShare,
  drawKey,
  drawStatus,
  indexSamplingRecords,
  nonEmpty,
  policyKey,
  sampleIdentityKey,
  validIdentity,
} from "./sample-population.ts";
import type {
  FixedSample,
  OpenedSampleDraw,
  SampleAnswer,
  SampleIdentity,
  SampleJournal,
  SampleJournalRecord,
  SamplePolicy,
  SampleRequest,
} from "./sample-types.ts";

const RECORD_TYPES: readonly unknown[] = [
  "population",
  "selection",
  "fixed",
  "opening",
  "opened",
  "answer",
  "voided",
  "landed",
  "refused",
];

function journalDraw(wakeId: unknown, identity: unknown): string | null {
  return nonEmpty(wakeId) && validIdentity(identity) ? drawKey(wakeId, identity) : null;
}

export function attemptKey(draw: string, attempt: number): string {
  return JSON.stringify([draw, attempt]);
}

export function readSampleJournal(records: readonly SampleJournalRecord[]): SampleJournal {
  for (const [index, record] of records.entries()) {
    if (!RECORD_TYPES.includes(asObject(record)?.type)) {
      throw new Error(`Unknown sample journal record at position ${index}`);
    }
  }
  const { sampling, populations, selections, selected } = indexSamplingRecords(records);

  const fixed = new Map<string, FixedSample>();
  const fixedPosition = new Map<string, number>();
  for (const [index, record] of records.entries()) {
    if (record.type !== "fixed") continue;
    const item =
      asObject(record.sample) && asObject(record.sample.item) ? record.sample.item : null;
    const key = journalDraw(record.wakeId, item);
    const row = key ? selected.get(key) : undefined;
    const wake = populations.get(record.wakeId);
    if (
      !key ||
      !row ||
      !wake ||
      fixed.has(key) ||
      !commitmentFits(record.sample, row, record.wakeId, wake.record.wokeAt)
    ) {
      throw new Error(`Invalid or duplicated sample commitment for ${item?.key}`);
    }
    fixed.set(key, record.sample);
    fixedPosition.set(key, index);
  }

  const openings = new Map<string, SampleRequest[]>();
  for (const [index, record] of records.entries()) {
    if (record.type !== "opening") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const sample = key ? fixed.get(key) : undefined;
    if (
      !key ||
      !sample ||
      sample.hash !== record.hash ||
      (fixedPosition.get(key) ?? index) >= index ||
      record.key !== sampleRequestKey(record.wakeId, record.identity) ||
      !Number.isSafeInteger(record.attempt) ||
      record.attempt < 1 ||
      !nonEmpty(record.session) ||
      !nonEmpty(record.authScope) ||
      !(Date.parse(sample.fixedAt) <= Date.parse(record.at)) ||
      !requestFits(record.request, sample.item) ||
      openings.get(key)?.some(({ attempt }) => attempt === record.attempt)
    ) {
      throw new Error(
        `Sample request for ${record.identity?.key} does not match its stored commitment`
      );
    }
    openings.set(key, [...(openings.get(key) ?? []), record]);
  }
  for (const attempts of openings.values()) {
    attempts.sort((left, right) => left.attempt - right.attempt);
    const [first] = attempts;
    if (
      attempts.some(
        (attempt, index) =>
          attempt.attempt !== index + 1 ||
          attempt.authScope !== first?.authScope ||
          attempt.request.issue !== first.request.issue ||
          attempt.request.asked_of !== first.request.asked_of
      )
    ) {
      throw new Error(`Sample requests for ${first?.identity.key} are not one numbered request`);
    }
  }

  const refusals = new Set<string>();
  for (const record of records) {
    if (record.type !== "refused") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const attempt = key
      ? openings
          .get(key)
          ?.find(({ attempt, key: sent }) => attempt === record.attempt && sent === record.key)
      : undefined;
    if (
      !key ||
      !attempt ||
      refusals.has(attemptKey(key, attempt.attempt)) ||
      !nonEmpty(record.reason)
    ) {
      throw new Error(`Refused sample request ${record.key} has no single recorded attempt`);
    }
    refusals.add(attemptKey(key, attempt.attempt));
  }
  const sent = (key: string) =>
    (openings.get(key) ?? []).filter(({ attempt }) => !refusals.has(attemptKey(key, attempt)));

  const opened: OpenedSampleDraw[] = [];
  const openedDraws = new Set<string>();
  const asks = new Map<string, OpenedSampleDraw>();
  for (const [index, record] of records.entries()) {
    if (record.type !== "opened") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const sample = key ? fixed.get(key) : undefined;
    const attempts = key ? sent(key) : [];
    const request = key ? openings.get(key)?.[0]?.request : undefined;
    if (
      !key ||
      !sample ||
      !request ||
      sample.hash !== record.hash ||
      !attempts.some(
        (attempt) => attempt.session === record.session && records.indexOf(attempt) < index
      ) ||
      openedDraws.has(key) ||
      asks.has(record.ask) ||
      !askRefFits(record.ask, request.issue) ||
      !validTime(record.openedAt) ||
      !Number.isSafeInteger(record.openedEventId) ||
      record.openedEventId <= 0
    ) {
      throw new Error(`Sample ask ${record.ask} has no matching stored commitment`);
    }
    const draw: OpenedSampleDraw = {
      wakeId: record.wakeId,
      sample: { ...sample, ask: record.ask, openedAt: record.openedAt },
      session: record.session,
      request,
      openedEventId: record.openedEventId,
    };
    openedDraws.add(key);
    asks.set(record.ask, draw);
    opened.push(draw);
  }

  const landed = new Set<string>();
  for (const record of records) {
    if (record.type !== "landed") continue;
    const key = journalDraw(record.wakeId, record.identity);
    const attempts = key ? (openings.get(key) ?? []) : [];
    const first = attempts[0];
    if (
      !key ||
      !first ||
      record.key !== first.key ||
      landed.has(key) ||
      openedDraws.has(key) ||
      record.attempt !== attempts.at(-1)?.attempt ||
      !sent(key).some(({ attempt }) => attempt === record.attempt)
    ) {
      throw new Error(`Landed sample request ${record.key} has no single unopened request`);
    }
    landed.add(key);
  }

  const answers: SampleAnswer[] = [];
  const settled = new Set<string>();
  for (const record of records) {
    if (record.type !== "answer" && record.type !== "voided") continue;
    const draw = asks.get(record.ask);
    if (
      !draw ||
      settled.has(record.ask) ||
      !(record.type === "voided" ? nonEmpty(record.reason) : answerFits(record.answer, draw))
    ) {
      throw new Error(`Sample ${record.type} for ${record.ask} has no single opened ask`);
    }
    settled.add(record.ask);
    if (record.type === "answer") answers.push(record.answer);
  }

  return {
    records: sampling,
    populations,
    selections,
    fixed,
    openings,
    opened,
    answers,
    settled,
    landed,
    refusals,
  };
}

/**
 * The decide gate. It releases an act (`unselected`) only for a revision drawn and not selected
 * under the policy that governs the act now. A revision selected under any policy stays
 * `selected`, so its existing ask governs.
 */
export function sampleDecision(
  records: readonly SampleJournalRecord[],
  identity: SampleIdentity,
  policy: SamplePolicy
): "undrawn" | "selected" | "unselected" {
  const journal = readSampleJournal(records);
  checkShare(policy?.share);
  if (policy.mode !== "shadow" && policy.mode !== "decide") {
    throw new Error("The decide gate needs the sampling mode that governs the act");
  }
  const status = drawStatus(
    journal,
    sampleIdentityKey(identity),
    policyKey(policy.mode, policy.share)
  );
  return status === "pending" ? "undrawn" : status;
}
