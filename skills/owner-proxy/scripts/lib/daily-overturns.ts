import type { Kind } from "./config.ts";
import {
  dispatchRepairAnswers,
  matchesConfirmedAnswer,
  matchesRepairAnswer,
  sameFeedbackItem,
} from "./daily-answer-feedback.ts";
import { actTime } from "./daily-report.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";

const WEEK = 7 * 24 * 60 * 60_000;

function recordedRoundScope(act: ProxyEntry) {
  if (act.mode_scope === "owner") return { known: true };
  if (act.mode_scope === "project" && act.project) return { known: true, project: act.project };
  return { known: false };
}

export function scopedOverturns(
  records: readonly ProxyEntry[],
  kind: Kind,
  owner: string,
  now: number
) {
  const acts = new Map(
    records
      .filter(
        (entry) => entry.kind === kind && entry.mode === "decide" && entry.type === "confirmed"
      )
      .map((entry) => [entry.id, entry])
  );
  const repairs = dispatchRepairAnswers(records);
  const heldRepairs = new Set<string>();
  for (const hold of records) {
    if (hold.type !== "mode_hold" || hold.kind !== kind || !Array.isArray(hold.overturn_ids))
      continue;
    for (const id of hold.overturn_ids) {
      const repair = typeof id === "string" ? repairs.get(id) : undefined;
      if (repair && recordedRoundScope(repair.original).project === hold.project) {
        heldRepairs.add(repair.checkpoint.id);
      }
    }
  }
  const pairs: Array<{
    act: ProxyEntry;
    answer: ProxyEntry;
    time: number;
    scope: ReturnType<typeof recordedRoundScope>;
  }> = [];
  const actor = `person:${owner.toLowerCase()}`;
  for (const answer of records) {
    if (
      answer.type !== "owner_answer" ||
      answer.kind !== kind ||
      answer.feedback !== "disagree" ||
      answer.trigger !== "correction" ||
      answer.actor.toLowerCase() !== actor ||
      typeof answer.corrects !== "string" ||
      typeof answer.answered_at !== "string"
    )
      continue;
    const repair = repairs.get(answer.corrects);
    const original = repair?.original ?? acts.get(answer.corrects);
    if (original?.mode !== "decide" || !sameFeedbackItem(original, answer)) continue;
    if (repair) {
      const previous = asObject(answer.previous_answer);
      if (
        heldRepairs.has(repair.checkpoint.id) ||
        answer.source !== "dispatch" ||
        typeof answer.answer_event_id !== "string" ||
        !previous ||
        !matchesRepairAnswer(
          repair,
          previous,
          Number(answer.answer_event_id),
          answer.answered_at,
          owner
        )
      )
        continue;
    } else if (answer.source === "dispatch") {
      const previous = asObject(answer.previous_answer);
      if (!previous || !matchesConfirmedAnswer(original, previous)) continue;
    }
    const time = Date.parse(answer.answered_at);
    if (time >= now - WEEK && time <= now && time >= Date.parse(repair?.at ?? actTime(original))) {
      pairs.push({
        act: repair?.checkpoint ?? original,
        answer,
        time,
        scope: recordedRoundScope(original),
      });
    }
  }
  pairs.sort((a, b) => a.time - b.time || a.act.id.localeCompare(b.act.id));
  const byScope = new Map<string | undefined, typeof pairs>();
  for (const pair of pairs) {
    const { project } = pair.scope;
    const scoped = byScope.get(project) ?? [];
    scoped.push(pair);
    byScope.set(project, scoped);
  }
  return byScope;
}
