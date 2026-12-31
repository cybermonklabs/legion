import { PROJECT_KEY, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { getLearning, learningEvents } from "./learning-daily-events.ts";
import { followupID } from "./learning-daily-followups-entries.ts";
import { DailyReadFailure, dailyFactReader } from "./learning-daily-history-read.ts";
import { pendingSourceApprovals } from "./learning-daily-source-approvals.ts";
import { verifyDailySourceCoverage } from "./learning-daily-source-coverage.ts";
import { dailySourceThrough, type NativeSourceEvent } from "./learning-daily-store.ts";
import { proxyAnswerEvents } from "./learning-daily-store-identity.ts";
import { nativeDailyWords, type OwnerWords, sourceTime } from "./learning-daily-store-native.ts";
import { learningAnswer } from "./learning-records.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { withinDailyCut } from "./learning-run-input.ts";
import {
  admitsLearningSample,
  isGeneratedSampleAsk,
  readLearningSamples,
  sampleLearningFields,
} from "./learning-samples.ts";

export { uuid } from "./learning-daily-store-identity.ts";
export type { OwnerWords } from "./learning-daily-store-native.ts";
export { getLearning };

const githubSourceLink = /^https:\/\/github\.com\/[\w@./#?=&%-]+$/;

export function dailySourceRead(config: ProxyConfig, cursor: number | undefined, from: Date) {
  return dailyFactReader(config, {
    kind: "proxy",
    item: "dispatch://owner-proxy/daily-learning",
    project: "",
    revision: cursor ?? from.toISOString(),
    arrived: null,
  });
}

export async function ownerWords(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  from: Date,
  cursor: number | undefined,
  head: number | undefined,
  seen: ReadonlySet<string>,
  unavailable: (project: string, ref: string, error: unknown) => void,
  pending: {
    ids: ReadonlySet<string>;
    unreadableRoots?: readonly string[];
    possiblyOwnAsk?: (ref: string) => boolean | Promise<boolean>;
  },
  window: { storeFrom?: Date; storeTo?: Date } = {}
) {
  const owner = config.owner.email.toLowerCase();
  const words = new Map<string, OwnerWords>();
  const consumed = new Map<string, string>();
  const after = cursor ?? 0;
  const storeFrom = window.storeFrom ?? new Date(`${from.toISOString().slice(0, 10)}T00:00:00Z`);
  const storeTo = window.storeTo ?? new Date(+storeFrom + 24 * 60 * 60_000);
  const lower = new Date(Math.min(+from, +storeFrom));
  const events: NativeSourceEvent[] = [];
  let enumerationFailure: DailyReadFailure | undefined;
  let through = cursor;
  let verifiedEvents: typeof events = [];
  let complete = false;
  if (head !== undefined) {
    try {
      const read = dailySourceRead(config, cursor, storeFrom);
      for await (const event of learningEvents(head, cursor, lower, read)) events.push(event);
    } catch (error) {
      if (!(error instanceof DailyReadFailure)) throw error;
      enumerationFailure = error;
      unavailable(error.project, error.item, error);
    }
    if (!enumerationFailure) {
      const coverage = await verifyDailySourceCoverage(
        config,
        events,
        { from: storeFrom, to: storeTo, owner, after, head },
        unavailable
      );
      verifiedEvents = events.filter(({ id }) => !coverage.skipped.has(id));
      complete = coverage.complete;
      if (complete) through = dailySourceThrough(events, storeTo, head, cursor);
    }
  }
  const proxyAnswers = proxyAnswerEvents(records);
  const sourceReceipts = records.filter(
    ({ type }) => type !== "owner_answer" && type !== "review_comment_done"
  );
  const known = new Set(records.map(learningReviewAskId).filter((id) => id !== undefined));
  const followupReceipts = new Set<string>();
  for (const row of records) {
    if (
      row.type !== "learning_spec_followup" ||
      (row.state !== "receipt" && row.state !== "delivered") ||
      typeof row.receipt_id !== "string" ||
      !followupID.test(row.receipt_id)
    )
      continue;
    const id = row.receipt_id.toLowerCase();
    followupReceipts.add(id);
    if (row.write_operation !== "learning_daily_notice") known.add(id);
  }
  const isPendingApproval = pendingSourceApprovals(config, owner, records, known);
  const samples = await readLearningSamples(config, records);
  function ownAsk(value: unknown) {
    const ref = typeof value === "string" ? value.split("#")[0].toLowerCase() : "";
    const id = reviewAskId(ref);
    return (
      id !== undefined &&
      (known.has(id) ||
        pending.ids.has(id) ||
        pending.unreadableRoots?.some((root) => ref.startsWith(`${root}/ask/`)) === true)
    );
  }
  const excluded = {
    ask: (ref: string) => ownAsk(ref) || isGeneratedSampleAsk(samples, ref),
    possiblyOwnAsk: pending.possiblyOwnAsk,
    seen,
    answers: proxyAnswers,
  };
  for (const row of records) {
    if (
      row.source !== "github" ||
      row.trigger === "sampled_disagreement" ||
      !learningAnswer(row, owner) ||
      !admitsLearningSample(row, samples, records) ||
      ownAsk(row.item) ||
      ownAsk(row.link) ||
      !row.project ||
      !PROJECT_KEY.test(row.project) ||
      typeof row.link !== "string" ||
      !githubSourceLink.test(row.link) ||
      typeof row.answer !== "string"
    )
      continue;
    const observed = row.answered_at ?? row.observed_at;
    if (typeof observed !== "string" || !withinDailyCut(observed, storeTo)) continue;
    const at = sourceTime(observed);
    if (!at) continue;
    const key = row.link;
    if (seen.has(key)) continue;
    if (cursor === undefined && Date.parse(at) < +lower) {
      consumed.set(key, row.project);
      continue;
    }
    const decision = {
      link: row.link,
      project: row.project,
      text: row.answer,
      at,
      context: row.item,
      selected: isStrings(row.selected) ? row.selected : undefined,
    };
    consumed.set(key, row.project);
    words.set(key, decision);
  }
  for (const lesson of samples.lessons.values()) {
    const { answered_at: at, ...sample } = sampleLearningFields(lesson);
    if (
      !sample.project ||
      !PROJECT_KEY.test(sample.project) ||
      seen.has(sample.link) ||
      consumed.has(sample.link) ||
      Date.parse(at) < +lower ||
      !withinDailyCut(at, storeTo)
    )
      continue;
    words.set(sample.link, {
      project: sample.project,
      link: sample.link,
      text: sample.answer,
      at,
      context: sample.item,
      selected: sample.selected,
    });
    consumed.set(sample.link, sample.project);
  }
  for (const event of verifiedEvents) {
    const { id, project, issue_key } = event;
    if (!withinDailyCut(event.created_at, storeTo)) continue;
    const key = `event:${id}`;
    if (seen.has(key) || typeof project !== "string" || !PROJECT_KEY.test(project)) continue;
    const receiptId = asObject(event.payload)?.id;
    if (typeof receiptId === "string" && followupReceipts.has(receiptId.toLowerCase())) continue;
    try {
      if (await isPendingApproval(event, project)) continue;
      const word = await nativeDailyWords(event, config, sourceReceipts, samples, excluded);
      if (!word) continue;
      const receipt =
        event.type === "ask.answered" || event.type === "artifact.changes_requested"
          ? key
          : word.link;
      if (seen.has(receipt) || words.has(receipt)) continue;
      words.set(receipt, word);
      consumed.set(receipt, project);
    } catch (error) {
      if (error instanceof DailyReadFailure && error.terminal) consumed.set(key, project);
      const scope = typeof issue_key === "string" ? issue_key : project;
      unavailable(project, `dispatch://${scope}`, error);
    }
  }
  return {
    words: [...words.values()].sort(
      (a, b) =>
        Date.parse(a.at ?? "") - Date.parse(b.at ?? "") ||
        (a.eventId ?? 0) - (b.eventId ?? 0) ||
        a.link.localeCompare(b.link)
    ),
    consumed,
    through,
    events: verifiedEvents,
    complete,
    enumerationFailure,
  };
}
