import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";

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
