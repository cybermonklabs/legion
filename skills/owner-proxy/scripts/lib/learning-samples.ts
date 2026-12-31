import { isDeepStrictEqual } from "node:util";
import type { JsonValue } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { proxySession } from "./failure-report.ts";
import { isStrings } from "./json.ts";
import { answerText, dispatchAnswerText, sameDispatchAnswer } from "./learning-records.ts";
import { reviewAskId } from "./learning-review-ref.ts";
import { type Ledger, LedgerConflictError } from "./ledger.ts";
import {
  readSampleJournal,
  type SampleAnswer,
  type SampleItem,
  sampleChoice,
  sampleIdentityKey,
} from "./sample-draw.ts";
import { readSampleSnapshot } from "./sample-journal-file.ts";
import { stableRevision } from "./wake-state.ts";

interface SampleLesson {
  verdict: ProxyEntry;
  answer: SampleAnswer;
}

export interface LearningSamples {
  asks: ReadonlySet<string>;
  selected: ReadonlySet<string>;
  lessons: ReadonlyMap<string, SampleLesson>;
}

const choices: Record<string, string> = {
  approve: "Approve",
  request_changes: "Request changes",
  reject: "Reject",
};

function originalSelection(verdict: ProxyEntry, item: SampleItem) {
  if (verdict.verdict !== "act") return [];
  if (item.kind === "questions") {
    const selected = verdict.selected ?? [];
    if (verdict.action === "answer" && isStrings(selected)) return selected;
  } else if (typeof verdict.action === "string" && choices[verdict.action]) {
    return [choices[verdict.action]];
  }
}

function sampleDisagrees(lesson: SampleLesson, item: SampleItem) {
  const { answer, verdict } = lesson;
  const selected = originalSelection(verdict, item);
  const category = item.verdict.category;
  const text = category === "act" ? verdict.act_text : verdict[`${category}_reason`];
  if (
    !selected ||
    typeof text !== "string" ||
    text !== item.verdict.text ||
    category !== verdict.verdict ||
    (category === "act" ? sampleChoice(selected, text) : category) !== item.verdict.choice
  )
    return false;
  if (answer.selected !== undefined && answer.text !== undefined) {
    return sameDispatchAnswer(answer, { selected, text }) === false;
  }
  const choice = dispatchAnswerText(answer.choice);
  return (
    choice !== undefined &&
    choice !== dispatchAnswerText(item.verdict.choice) &&
    choice !== dispatchAnswerText(sampleChoice(selected, text))
  );
}

export async function readLearningSamples(
  config: ProxyConfig,
  records: readonly ProxyEntry[]
): Promise<LearningSamples> {
  const snapshot = await readSampleSnapshot(config.path);
  const journal = readSampleJournal(snapshot.records);
  const asks = new Set(snapshot.receiptedAsks.map(reviewAskId).filter((id) => id !== undefined));
  const selected = new Set(
    [...journal.selections.values()].flatMap((rows) => rows.map(sampleIdentityKey))
  );
  const draws = new Map(journal.opened.map((draw) => [draw.sample.ask, draw]));
  const lessons = new Map<string, SampleLesson>();
  for (const ask of draws.keys()) {
    const id = reviewAskId(ask);
    if (id) asks.add(id);
  }
  for (const answer of journal.answers) {
    const draw = draws.get(answer.ask);
    const item = draw?.sample.item;
    if (
      !draw ||
      !item ||
      isGeneratedSampleAsk({ asks }, item.key) ||
      answer.user.toLowerCase() !== config.owner.email.toLowerCase()
    )
      continue;
    const entries = records.filter(({ id }) => id === item.verdictEntry);
    const [verdict] = entries;
    if (
      entries.length !== 1 ||
      !verdict ||
      verdict.type !== "verdict" ||
      verdict.item !== item.key ||
      verdict.kind !== item.kind ||
      !verdict.project ||
      (item.project !== undefined && item.project !== verdict.project) ||
      verdict.revision === undefined ||
      stableRevision(verdict.revision as JsonValue) !== item.revision ||
      typeof verdict.judge_session !== "string" ||
      !verdict.judge_session.trim() ||
      item.judgeSession !== verdict.judge_session ||
      !(Date.parse(verdict.at) <= Date.parse(draw.sample.fixedAt))
    )
      continue;
    const lesson = { verdict, answer };
    if (sampleDisagrees(lesson, item)) lessons.set(answer.ask, lesson);
  }
  return { asks, selected, lessons };
}

export function isGeneratedSampleAsk(samples: Pick<LearningSamples, "asks">, ref: unknown) {
  const ask = reviewAskId(typeof ref === "string" ? ref.split("#")[0] : ref);
  return ask !== undefined && samples.asks.has(ask);
}

export function isSelectedSample(
  samples: LearningSamples,
  kind: string,
  item: string,
  revision: JsonValue
) {
  return samples.selected.has(JSON.stringify([kind, item, stableRevision(revision)]));
}

export function sampleLearningFields(lesson: SampleLesson) {
  const { answer, verdict } = lesson;
  return {
    kind: verdict.kind,
    item: verdict.item,
    project: verdict.project,
    revision: verdict.revision,
    actor: `person:${answer.user.toLowerCase()}`,
    answered_at: answer.at,
    answer: dispatchAnswerText(answer.text) ?? answerText(answer.choice) ?? answer.choice,
    selected: answer.selected,
    link: answer.ask,
    corrects: verdict.id,
    sample_judge_session: verdict.judge_session,
    source: "sample",
    trigger: "sampled_disagreement",
    feedback: "disagree",
  };
}

function matchesSample(entry: ProxyEntry, lesson: SampleLesson) {
  const { answered_at, ...fields } = sampleLearningFields(lesson);
  const recordedAt = entry.answered_at;
  return (
    entry.type === "owner_answer" &&
    (recordedAt === answered_at || recordedAt === new Date(answered_at).toISOString()) &&
    Object.entries(fields).every(([field, value]) => isDeepStrictEqual(entry[field], value))
  );
}

export function admitsLearningSample(
  entry: ProxyEntry,
  samples: LearningSamples,
  records: readonly ProxyEntry[]
) {
  if (entry.trigger === "sampled_disagreement") {
    const lesson = typeof entry.link === "string" ? samples.lessons.get(entry.link) : undefined;
    return (
      lesson !== undefined &&
      matchesSample(entry, lesson) &&
      records.find((row) => matchesSample(row, lesson))?.id === entry.id
    );
  }
  if (
    entry.source === "sample" ||
    isGeneratedSampleAsk(samples, entry.item) ||
    isGeneratedSampleAsk(samples, entry.link)
  )
    return false;
  if (entry.trigger !== "direct" || !entry.item || entry.revision === undefined) return true;
  return !isSelectedSample(samples, entry.kind, entry.item, entry.revision as JsonValue);
}

export async function recordSampleLearning(
  config: ProxyConfig,
  ledger: Ledger,
  samples: LearningSamples,
  records: ProxyEntry[]
) {
  for (const lesson of samples.lessons.values()) {
    const { verdict } = lesson;
    const kind = verdict.kind as SampleItem["kind"];
    for (let retry = 0; retry < 5; retry++) {
      if (records.some((row) => matchesSample(row, lesson))) break;
      const mode = effectiveMode(config, records, kind, verdict.project);
      if (mode === "off") break;
      const latest = records.findLast(
        (row) =>
          row.item === verdict.item &&
          row.kind === kind &&
          isDeepStrictEqual(row.revision, verdict.revision)
      );
      try {
        const session = proxySession();
        records.push(
          await ledger.append(
            newEntry({
              ...sampleLearningFields(lesson),
              type: "owner_answer",
              state: "final",
              mode,
              session,
            }),
            { ifLatest: latest?.id ?? null, ifRunning: true }
          )
        );
        break;
      } catch (error) {
        if (!(error instanceof LedgerConflictError) || retry === 4) throw error;
        records.splice(0, records.length, ...(await ledger.readDays()));
      }
    }
  }
}
