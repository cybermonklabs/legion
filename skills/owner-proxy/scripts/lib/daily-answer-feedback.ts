import { isDeepStrictEqual } from "node:util";
import { isDispatchEventId } from "./dispatch-answer-receipt.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field } from "./json.ts";

export function selectionLabels(value: unknown) {
  if (!Array.isArray(value) || !value.every((label) => typeof label === "string")) return undefined;
  return [...value].sort();
}

export function personalDecision(entry: ProxyEntry, email: string) {
  if (entry.type !== "owner_answer" || entry.source === "daily_review") return;
  const answer = asObject(entry.owner_answer);
  if (answer) {
    if (
      answer.act != null ||
      typeof answer.user !== "string" ||
      answer.user.toLowerCase() !== email.toLowerCase()
    )
      return;
  } else if (entry.actor.toLowerCase() !== `person:${email.toLowerCase()}`) return;
  const text = answer?.text ?? entry.answer;
  const at = answer?.at ?? entry.answered_at ?? entry.at;
  const selected = selectionLabels(answer?.selected ?? entry.selected) ?? [];
  return {
    text: typeof text === "string" ? text : "",
    at: typeof at === "string" ? at : entry.at,
    selected,
  };
}

export function matchesPersonalDecision(
  owner: NonNullable<ReturnType<typeof personalDecision>>,
  script: string,
  selected: unknown
) {
  const labels = selectionLabels(selected);
  if (owner.selected.length || labels?.length) return isDeepStrictEqual(owner.selected, labels);
  return owner.text.trim() === script.replace(/\s*The owner's proxy wrote this\.$/, "").trim();
}

export function matchesConfirmedAnswer(entry: ProxyEntry, previous: Record<string, unknown>) {
  const receipt = asObject(entry.receipt);
  const answer = asObject(asObject(entry.read_back)?.answer ?? receipt?.answer ?? entry.answer);
  const sourceId = answer?.id ?? (entry.source_id_kind === "native" ? entry.source_id : undefined);
  const sameReceipt = typeof previous.id === "string" && previous.id === sourceId;
  if (typeof entry.token_id !== "string" || !entry.token_id) return sameReceipt;
  if (typeof previous.id === "string" && typeof sourceId === "string" && !sameReceipt) return false;
  const act = asObject(previous.act);
  return (
    typeof entry.judge_session === "string" &&
    (typeof entry.acted_at !== "string" || previous.at === entry.acted_at) &&
    act?.session === entry.judge_session &&
    act.token_id === entry.token_id
  );
}

export function ownerDispatchRepairSender(checkpoint: ProxyEntry, attempt: ProxyEntry | undefined) {
  if (
    attempt?.type !== "review_repair_attempt" ||
    attempt.stage !== "repair" ||
    field(attempt.write_request, "source") !== "dispatch" ||
    field(attempt.write_request, "authority") !== "owner" ||
    typeof checkpoint.repair_of !== "string" ||
    attempt.repair_of !== checkpoint.repair_of ||
    typeof checkpoint.correction_id !== "string" ||
    attempt.correction_id !== checkpoint.correction_id ||
    !sameFeedbackItem(attempt, checkpoint) ||
    attempt.session !== checkpoint.judge_session ||
    typeof checkpoint.token_id !== "string" ||
    !checkpoint.token_id
  )
    return;
  return { session: attempt.session, tokenId: checkpoint.token_id };
}

interface DispatchRepairAnswer {
  entry: ProxyEntry;
  original: ProxyEntry;
  askId: string;
  id: string;
  at: string;
  eventId: number;
  session: string;
  tokenId: string;
}

export function dispatchRepairAnswers(records: readonly ProxyEntry[]) {
  const byId = new Map(records.map((row) => [row.id, row]));
  const checkpoints = new Map<number, { row: ProxyEntry; session: string; tokenId: string }>();
  for (const row of records) {
    if (row.type !== "review_repair_attempt" || row.stage !== "repaired") continue;
    const eventId = field(row.receipt, "source_event_id");
    const attempt = typeof row.attempt_id === "string" ? byId.get(row.attempt_id) : undefined;
    const sender = ownerDispatchRepairSender(row, attempt);
    if (isDispatchEventId(eventId) && sender) checkpoints.set(eventId, { row, ...sender });
  }
  const repairs = new Map<string, DispatchRepairAnswer>();
  const seenEvents = new Set<number>();
  for (const entry of records) {
    if (entry.type !== "review_repaired" || typeof entry.entry_id !== "string") continue;
    const original = byId.get(entry.entry_id);
    const repair = asObject(entry.repair);
    if (
      original?.type !== "confirmed" ||
      (original.kind !== "questions" && original.kind !== "approvals") ||
      original.kind !== entry.kind ||
      !original.item ||
      typeof repair?.id !== "string" ||
      !repair.id ||
      typeof repair.at !== "string" ||
      !Number.isFinite(Date.parse(repair.at)) ||
      !isDispatchEventId(repair.source_event_id) ||
      seenEvents.has(repair.source_event_id)
    )
      continue;
    const checkpoint = checkpoints.get(repair.source_event_id);
    if (
      !checkpoint ||
      checkpoint.row.repair_of !== original.id ||
      checkpoint.row.correction_id !== entry.correction_id ||
      !sameFeedbackItem(checkpoint.row, original) ||
      field(checkpoint.row.receipt, "id") !== repair.id ||
      field(checkpoint.row.receipt, "at") !== repair.at ||
      field(checkpoint.row.receipt, "link") !== repair.link
    )
      continue;
    let askId: string;
    try {
      askId = dispatchAskTarget(original.item).id;
    } catch {
      continue;
    }
    seenEvents.add(repair.source_event_id);
    repairs.set(entry.id, {
      entry,
      original,
      askId,
      id: repair.id,
      at: repair.at,
      eventId: repair.source_event_id,
      session: checkpoint.session,
      tokenId: checkpoint.tokenId,
    });
  }
  return repairs;
}

export function sameFeedbackItem(left: ProxyEntry, right: ProxyEntry) {
  return (
    left.kind === right.kind &&
    left.item === right.item &&
    left.project === right.project &&
    isDeepStrictEqual(left.revision, right.revision)
  );
}

export function matchesRepairAnswer(
  repair: DispatchRepairAnswer,
  previous: Record<string, unknown>,
  eventId: unknown,
  answeredAt: string,
  owner: string
) {
  const act = asObject(previous.act);
  return (
    isDispatchEventId(eventId) &&
    eventId > repair.eventId &&
    Date.parse(answeredAt) > Date.parse(repair.at) &&
    previous.at === repair.at &&
    (previous.id ?? `${repair.askId}:${previous.at}`) === repair.id &&
    (previous.source_event_id === undefined || previous.source_event_id === repair.eventId) &&
    typeof previous.user === "string" &&
    previous.user.toLowerCase() === owner.toLowerCase() &&
    act?.session === repair.session &&
    act.token_id === repair.tokenId
  );
}

export function answerChanged(answer: Record<string, unknown>, previous: Record<string, unknown>) {
  const from = selectionLabels(previous.selected);
  const to = selectionLabels(answer.selected);
  if (from && to && (from.length || to.length)) return !isDeepStrictEqual(from, to);
  if (typeof previous.text !== "string" || typeof answer.text !== "string") return false;
  const clean = (text: string) =>
    text
      .trim()
      .replace(/\s*The owner's proxy wrote this\.$/, "")
      .trim();
  return clean(previous.text) !== clean(answer.text);
}
