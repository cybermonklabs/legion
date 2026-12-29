import { isDeepStrictEqual } from "node:util";
import type { Kind } from "./config.ts";
import { matchesConfirmedAnswer } from "./daily-answer-feedback.ts";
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
    const act = acts.get(answer.corrects);
    if (
      !act ||
      act.item !== answer.item ||
      act.project !== answer.project ||
      !isDeepStrictEqual(act.revision, answer.revision)
    )
      continue;
    if (answer.source === "dispatch") {
      const previous = asObject(answer.previous_answer);
      if (!previous || !matchesConfirmedAnswer(act, previous)) continue;
    }
    const time = Date.parse(answer.answered_at);
    if (time >= now - WEEK && time <= now && time >= Date.parse(actTime(act)))
      pairs.push({ act, answer, time, scope: recordedRoundScope(act) });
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
