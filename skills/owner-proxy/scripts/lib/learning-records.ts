import { isDeepStrictEqual } from "node:util";
import type { SourceEvent } from "../kinds/registry.ts";
import { activePrincipleLines } from "./active-principles.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { ATTRIBUTION } from "./judge-model.ts";
import {
  isCompletedRepairAlias,
  isRepairCheckpoint,
  dispatchActTime,
  latestDispatchAct,
  type LearningRecord,
  matchesConfirmedDispatchAnswer,
  matchesRepairedDispatchAnswer,
  sourceConfirmedDispatchRepair,
} from "./learning-confirmation.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";

export { activePrincipleLines } from "./active-principles.ts";
export { matchesConfirmedDispatchAnswer } from "./learning-confirmation.ts";

export function answerText(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

function labels(value: unknown): string[] | undefined {
  if (value == null) return [];
  if (!Array.isArray(value) || !value.every((entry) => typeof entry === "string")) return undefined;
  return [...new Set<string>(value)].sort();
}

const proxyAnswerFooter =
  /^(?:<!-- owner-proxy-repair:[\w-]+ -->|Owner proxy act [0-7][0-9A-HJKMNP-TV-Z]{25} \(judge [^\n]+\)\.)$/;

export function dispatchAnswerText(value: unknown): string | undefined {
  const parts = answerText(value)?.replace(/\r\n?/g, "\n").split("\n\n");
  if (!parts) return;
  for (let last = parts.at(-1)?.trim(); last; last = parts.at(-1)?.trim()) {
    if (last !== ATTRIBUTION && !proxyAnswerFooter.test(last)) break;
    parts.pop();
  }
  return answerText(parts.join("\n\n"));
}

export function sameDispatchAnswer(
  answer: { selected?: unknown; text?: unknown },
  prior: { selected?: unknown; text?: unknown }
): boolean | undefined {
  const selected = labels(answer.selected);
  const previous = labels(prior.selected);
  if (!selected || !previous) return undefined;
  if (!isDeepStrictEqual(selected, previous)) return false;
  const actual = dispatchAnswerText(answer.text);
  const earlier = dispatchAnswerText(prior.text);
  return selected.length || actual || earlier ? actual === earlier : undefined;
}

export function dispatchLesson(
  event: SourceEvent,
  kind: string,
  owner: string,
  records: readonly LearningRecord[],
  recoveringEntry?: string
) {
  const answer = asObject(event.ownerAnswer);
  if (
    event.state !== "closed" ||
    !answer ||
    answer.act ||
    answerText(answer.user)?.toLowerCase() !== owner.toLowerCase()
  )
    return;
  const content = answerText(answer.text) ?? labels(answer.selected)?.join(", ");
  if (!content) return;
  const at = Date.parse(answerText(answer.at) ?? event.at);
  if (!Number.isFinite(at))
    throw new Error(`The owner answer on ${event.item.item} has no valid time`);
  const answeredAt = new Date(at).toISOString();
  const ref = event.item.item;
  const ask = kind === "questions" ? reviewAskId(ref) : undefined;
  if (
    records.some(
      (entry) =>
        (entry.type === "owner_answer" &&
          entry.id !== recoveringEntry &&
          admitsDispatchRepairCorrection(entry, records, owner) &&
          (entry.event_id === event.id ||
            (entry.source === "dispatch" &&
              entry.trigger === "correction" &&
              entry.answer_event_id === String(event.id)))) ||
        (ask !== undefined && learningReviewAskId(entry) === ask)
    )
  )
    return;
  const previous = records.filter(
    (entry) =>
      entry.item === ref &&
      entry.kind === kind &&
      entry.project === event.item.project &&
      isDeepStrictEqual(entry.revision, event.item.revision) &&
      dispatchActTime(entry, entry.at) <= at
  );
  const source = latestDispatchAct(records, previous, at);
  if (source === null) return;
  const priorAnswer = asObject(event.previousAnswer);
  let trigger: "direct" | "correction" = "direct";
  let corrects: string | undefined;
  if (source || asObject(priorAnswer?.act)) {
    if (
      !source ||
      !priorAnswer ||
      !(
        (source.type === "confirmed" &&
          matchesConfirmedDispatchAnswer(source, priorAnswer, event.id)) ||
        matchesRepairedDispatchAnswer(source, priorAnswer, event.id, ref, owner)
      ) ||
      sameDispatchAnswer(answer, priorAnswer) !== false
    )
      return;
    trigger = "correction";
    corrects = source.id;
  } else if (previous.some((entry) => entry.type === "verdict" && entry.sample === true)) {
    return;
  }
  const block = answerText(answer.id);
  const link = block && /^[a-z0-9-]+$/i.test(block) ? `${ref}#b-${block}` : ref;
  return {
    type: "owner_answer",
    kind,
    actor: `person:${owner.toLowerCase()}`,
    item: ref,
    project: event.item.project,
    ...(trigger === "correction" &&
      answer.repository !== undefined && { repository: answer.repository }),
    revision: event.item.revision,
    event_id: event.id,
    ...(trigger === "correction" && { answer_event_id: String(event.id) }),
    source: "dispatch",
    answered_at: answeredAt,
    answer: content,
    selected: labels(answer.selected),
    previous_answer: priorAnswer ?? undefined,
    link,
    trigger,
    ...(corrects && { feedback: "disagree", corrects }),
  };
}

export function learningAnswer(entry: ProxyEntry, owner: string): boolean {
  return (
    entry.type === "owner_answer" &&
    entry.actor.toLowerCase() === `person:${owner.toLowerCase()}` &&
    ["direct", "correction", "sampled_disagreement"].includes(String(entry.trigger)) &&
    Boolean(
      answerText(entry.answer) &&
        answerText(entry.link) &&
        answerText(entry.answered_at ?? entry.observed_at) &&
        entry.item &&
        entry.project
    )
  );
}

export function reportablePrinciples(records: readonly ProxyEntry[]) {
  return activePrincipleLines(records).filter((entry) => entry.destination === "report");
}
export function admitsDispatchRepairCorrection(
  answer: LearningRecord,
  records: readonly LearningRecord[],
  owner: string
) {
  if (answer.trigger !== "correction" || answer.source !== "dispatch") return true;
  const source = records.find(({ id }) => id === answer.corrects);
  if (!source || (source.type !== "review_repaired" && !isRepairCheckpoint(source))) return true;
  const checkpoint = isRepairCheckpoint(source)
    ? source
    : records.find((row) => isRepairCheckpoint(row) && isCompletedRepairAlias(source, row));
  if (!checkpoint) return false;
  const original = records.find(({ id, type }) => id === checkpoint.repair_of && type === "confirmed");
  const prior = asObject(answer.previous_answer);
  const event = Number(answer.answer_event_id ?? answer.event_id);
  return Boolean(
    original && prior && typeof answer.item === "string" &&
    answer.item === original.item && answer.kind === original.kind && answer.project === original.project &&
    isDeepStrictEqual(answer.revision, original.revision) && Number.isSafeInteger(event) &&
    sourceConfirmedDispatchRepair(checkpoint, original, records.find(({ id }) => id === checkpoint.attempt_id)) &&
    matchesRepairedDispatchAnswer(checkpoint, prior, event, answer.item, owner)
  );
}
