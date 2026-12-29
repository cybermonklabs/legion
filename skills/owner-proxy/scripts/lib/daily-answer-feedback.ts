import { isDeepStrictEqual } from "node:util";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";

export function selectionLabels(value: unknown) {
  if (!Array.isArray(value) || !value.every((label) => typeof label === "string")) return undefined;
  return [...value].sort();
}

export function matchesConfirmedAnswer(entry: ProxyEntry, previous: Record<string, unknown>) {
  const receipt = asObject(entry.receipt);
  const answer = asObject(receipt?.answer) ?? asObject(entry.answer);
  if (typeof previous.id === "string" && typeof answer?.id === "string")
    return previous.id === answer.id;
  const act = asObject(previous.act);
  return (
    typeof entry.judge_session === "string" &&
    act?.session_proven === true &&
    act.session === entry.judge_session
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
