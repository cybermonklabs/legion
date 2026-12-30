import { isDeepStrictEqual } from "node:util";
import type { SourceEvent } from "../kinds/registry.ts";
import { activePrincipleLines } from "./active-principles.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { ATTRIBUTION } from "./judge-model.ts";
import {
  dispatchActTime,
  isCompletedRepairAlias,
  matchesConfirmedDispatchAnswer,
  matchesRepairedDispatchAnswer,
  sourceConfirmedDispatchRepair,
} from "./learning-confirmation.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { decisionAction } from "./learning-types.ts";

export { activePrincipleLines } from "./active-principles.ts";
export { matchesConfirmedDispatchAnswer } from "./learning-confirmation.ts";

type Trigger = "direct" | "correction" | "sampled_disagreement";
type LearningRecord = Pick<ProxyEntry, "type" | "kind" | "id" | "at"> & Record<string, unknown>;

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

function dispatchAnswerText(value: unknown): string | undefined {
  const parts = answerText(value)?.replace(/\r\n?/g, "\n").split("\n\n");
  if (!parts) return;
  for (let last = parts.at(-1)?.trim(); last; last = parts.at(-1)?.trim()) {
    if (last !== ATTRIBUTION && !proxyAnswerFooter.test(last)) break;
    parts.pop();
  }
  return answerText(parts.join("\n\n"));
}

function sameDispatchAnswer(
  answer: Record<string, unknown>,
  prior: Record<string, unknown>,
  compareSelectedText = true
): boolean | undefined {
  const selected = labels(answer.selected);
  const previous = labels(prior.selected);
  if (!selected || !previous) return undefined;
  if (!isDeepStrictEqual(selected, previous)) return false;
  if (selected.length && !compareSelectedText) return true;
  const actual = dispatchAnswerText(answer.text);
  const earlier = dispatchAnswerText(prior.text);
  if (!compareSelectedText && (!actual || !earlier)) return undefined;
  return selected.length || actual || earlier ? actual === earlier : undefined;
}

function comparedDecision(
  kind: string,
  answer: Record<string, unknown>,
  verdict?: LearningRecord
): boolean | undefined {
  if (verdict?.verdict !== "act") return undefined;
  if (kind === "questions")
    return sameDispatchAnswer(
      answer,
      { selected: verdict.selected, text: verdict.act_text },
      false
    );
  const selected = labels(answer.selected);
  if (!selected) return undefined;
  const option = selected.length === 1 && selected[0];
  const intended = answerText(verdict.action);
  if (!option || !intended) return undefined;
  const selectedAction = decisionAction(option);
  const intendedAction = decisionAction(intended);
  const comparable = ["approved", "changes_requested"];
  if (!comparable.includes(selectedAction) || !comparable.includes(intendedAction))
    return undefined;
  return selectedAction === intendedAction;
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
      isDeepStrictEqual(entry.revision, event.item.revision) &&
      dispatchActTime(entry, entry.at) <= at
  );
  const verdict = previous.findLast((entry) => entry.type === "verdict");
  const actIds = new Set(
    previous
      .filter((entry) => ["confirmed", "sending", "sent", "unknown"].includes(entry.type))
      .map((entry) => entry.id)
  );
  const confirmed = new Map(
    previous.filter((entry) => entry.type === "confirmed").map((entry) => [entry.id, entry])
  );
  const byId = new Map(records.map((entry) => [entry.id, entry]));
  const checkpoints = records.filter((entry) => {
    if (typeof entry.repair_of !== "string" || typeof entry.attempt_id !== "string") return false;
    const original = confirmed.get(entry.repair_of);
    return (
      original !== undefined &&
      original.project === event.item.project &&
      sourceConfirmedDispatchRepair(entry, original, byId.get(entry.attempt_id)) &&
      dispatchActTime(entry, entry.at) < at
    );
  });
  const checkpointIds = new Set(checkpoints.map((entry) => entry.id));
  const sent = records
    .filter(
      (entry) =>
        actIds.has(entry.id) ||
        checkpointIds.has(entry.id) ||
        (entry.type === "review_repaired" &&
          typeof entry.entry_id === "string" &&
          confirmed.has(entry.entry_id) &&
          dispatchActTime(entry, entry.at) <= at)
    )
    .reduce<LearningRecord | undefined>(
      (latest, entry) =>
        !latest || dispatchActTime(entry, entry.at) >= dispatchActTime(latest, latest.at)
          ? entry
          : latest,
      undefined
    );
  const checkpoint =
    sent?.type === "review_repaired"
      ? records.findLast(
          (entry) =>
            entry.type === "review_repair_attempt" &&
            entry.stage === "repaired" &&
            entry.repair_of === sent.entry_id &&
            typeof entry.correction_id === "string" &&
            entry.correction_id === sent.correction_id
        )
      : undefined;
  if (
    sent &&
    checkpoint &&
    (!checkpointIds.has(checkpoint.id) || !isCompletedRepairAlias(sent, checkpoint))
  )
    return;
  const source = checkpoint ?? sent;
  const priorAnswer = asObject(event.previousAnswer);
  let trigger: Trigger = "direct";
  let corrects: string | undefined;
  if (source || asObject(priorAnswer?.act)) {
    if (
      !source ||
      !priorAnswer ||
      !(
        (source.type === "confirmed" &&
          matchesConfirmedDispatchAnswer(source, priorAnswer, event.id)) ||
        ((source.type === "review_repaired" || checkpointIds.has(source.id)) &&
          matchesRepairedDispatchAnswer(source, priorAnswer, event.id, ref, owner))
      ) ||
      sameDispatchAnswer(answer, priorAnswer) !== false
    )
      return;
    trigger = "correction";
    corrects = source.id;
  } else if (verdict?.sample === true) {
    if (comparedDecision(kind, answer, verdict) !== false) return;
    trigger = "sampled_disagreement";
    corrects = verdict.id;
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
