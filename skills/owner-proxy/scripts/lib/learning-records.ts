import { isDeepStrictEqual } from "node:util";
import type { SourceEvent } from "../kinds/registry.ts";
import { type ProxyEntry, registerEntryType, utcTime } from "./entry.ts";
import { asObject, field } from "./json.ts";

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

function sameDispatchAnswer(
  answer: Record<string, unknown>,
  prior: Record<string, unknown>
): boolean | undefined {
  const selected = labels(answer.selected);
  const previous = labels(prior.selected);
  if (!selected || !previous) return undefined;
  if (selected.length || previous.length) return isDeepStrictEqual(selected, previous);
  const actual = answerText(answer.text);
  const earlier = answerText(prior.text)
    ?.replace(/\s*The owner's proxy wrote this\.$/, "")
    .trim();
  return actual && earlier ? actual === earlier : undefined;
}

export function matchesConfirmedDispatchAnswer(
  confirmed: LearningRecord,
  previous: Record<string, unknown>
): boolean {
  const receipt = asObject(confirmed.receipt);
  const sourceAnswer = asObject(receipt?.answer) ?? asObject(confirmed.answer);
  const sourceId = answerText(sourceAnswer?.id);
  const previousId = answerText(previous.id);
  if (sourceId && previousId) return sourceId === previousId;
  const act = asObject(previous.act);
  return Boolean(
    answerText(confirmed.judge_session) &&
      act?.session_proven === true &&
      act.session === confirmed.judge_session
  );
}

function comparedDecision(
  kind: string,
  answer: Record<string, unknown>,
  verdict?: LearningRecord
): boolean | undefined {
  if (verdict?.verdict !== "act") return undefined;
  if (kind === "questions")
    return sameDispatchAnswer(answer, { selected: verdict.selected, text: verdict.act_text });
  const selected = labels(answer.selected);
  if (!selected) return undefined;
  const option = selected.length === 1 && selected[0]?.toLowerCase();
  const intended = answerText(verdict.action);
  const mapped =
    option === "approve" ? "approved" : option === "request changes" ? "changes_requested" : option;
  if (mapped !== "approved" && mapped !== "changes_requested") return undefined;
  if (intended !== "approved" && intended !== "approve" && intended !== "changes_requested")
    return undefined;
  return mapped === (intended === "approve" ? "approved" : intended);
}

export function dispatchLesson(
  event: SourceEvent,
  kind: string,
  owner: string,
  records: readonly LearningRecord[]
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
  if (
    records.some(
      (entry) =>
        (entry.event_id === event.id && entry.type === "owner_answer") ||
        (entry.type === "principle_update" && entry.review_ask === ref)
    )
  )
    return;
  const previous = records.filter(
    (entry) =>
      entry.item === ref &&
      entry.kind === kind &&
      isDeepStrictEqual(entry.revision, event.item.revision) &&
      Date.parse(entry.at) <= at
  );
  const verdict = previous.findLast((entry) => entry.type === "verdict");
  const sent = previous.findLast((entry) =>
    ["confirmed", "sending", "sent", "unknown"].includes(entry.type)
  );
  const priorAnswer = asObject(field(event, "previousAnswer"));
  let trigger: Trigger = "direct";
  let corrects: string | undefined;
  if (sent) {
    if (
      sent.type !== "confirmed" ||
      !priorAnswer ||
      !matchesConfirmedDispatchAnswer(sent, priorAnswer) ||
      sameDispatchAnswer(answer, priorAnswer) !== false
    )
      return;
    trigger = "correction";
    corrects = sent.id;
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
    revision: event.item.revision,
    event_id: event.id,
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
        answerText(entry.answered_at) &&
        entry.item &&
        entry.project
    )
  );
}

export function activePrincipleLines(records: readonly ProxyEntry[], asOf = Infinity) {
  const retired = new Set(
    records
      .filter((entry) => entry.type === "principle_retired" && Date.parse(entry.at) <= asOf)
      .map((entry) => entry.principle_id)
  );
  return records.filter(
    (entry) =>
      entry.type === "principle_line" && Date.parse(entry.at) <= asOf && !retired.has(entry.id)
  );
}

export function reportablePrinciples(records: readonly ProxyEntry[]) {
  return activePrincipleLines(records).filter((entry) => entry.destination === "report");
}

function fields(entry: ProxyEntry, names: string[]) {
  for (const name of names) {
    if (!answerText(entry[name])) throw new Error(`${entry.type} needs ${name}`);
  }
}

registerEntryType("owner_answer", (entry) => {
  if (entry.trigger === undefined) return;
  fields(entry, ["answer", "link", "source", "trigger", "project"]);
  utcTime(entry.answered_at, "answered_at");
});
registerEntryType("principle_line", (entry) => {
  fields(entry, ["line"]);
  if (entry.destination !== undefined || entry.answer_id !== undefined) {
    fields(entry, ["answer_id", "answer_link", "destination"]);
  }
  if (/[\r\n]/.test(String(entry.line))) throw new Error("A learned principle needs one line");
});
registerEntryType("principle_retired", (entry) => {
  if (entry.principle_id === undefined && answerText(entry.line_id)) return;
  fields(entry, ["principle_id", "reason"]);
});
registerEntryType("principle_update", (entry) => {
  fields(entry, ["principle_id", "destination", "link"]);
});
registerEntryType("learning_skipped", (entry) => {
  fields(entry, ["answer_id", "reason"]);
});
