import type { ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { withJudgeRead } from "./judge-read-failures.ts";
import type { DecisionEvidence } from "./judge-reader-tools.ts";
import { type DailyFactRead, getDailyFact } from "./learning-daily-history-read.ts";
import { pendingDailyAsks } from "./learning-daily-schedule.ts";
import { learningReviewAskId, reviewAskId } from "./learning-review-ref.ts";
import { readLearningSamples } from "./learning-samples.ts";
import type { RequestBinding } from "./request-binding.ts";
import { type SampleAnswer, sampleChoice } from "./sample-draw.ts";
import { timestampMicros } from "./timestamp.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

type EvidenceReply = Pick<SampleAnswer, "user" | "at" | "selected" | "text"> & { choice?: string };

export interface DecisionQualification {
  generated: string[];
  disagreements: Record<string, EvidenceReply>;
  unreadable?: string;
}

export async function decisionQualification(
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  work?: RequestBinding & { revision_arrived?: string }
): Promise<DecisionQualification> {
  const generated = new Set(records.flatMap((row) => learningReviewAskId(row) ?? []));
  const limits: string[] = [];
  const read: DailyFactRead | undefined = work
    ? (path, decode) =>
        withJudgeRead(
          config,
          work,
          path,
          async () => decode(await getDailyFact(path)),
          undefined,
          (error) => !(error instanceof WakeDeadlineExceeded)
        )
    : undefined;
  try {
    for await (const pending of pendingDailyAsks(
      records,
      config.owner.email.toLowerCase(),
      undefined,
      undefined,
      read
    )) {
      if ("error" in pending) {
        if (work) throw pending.error;
        limits.push(`${pending.roots[0]}: ${String(pending.error)}`);
      } else {
        generated.add(pending.id);
      }
    }
    const samples = work
      ? await withJudgeRead(config, work, "owner learning sample journal", () =>
          readLearningSamples(config, records)
        )
      : await readLearningSamples(config, records);
    return {
      generated: [...new Set([...generated, ...samples.asks])],
      disagreements: Object.fromEntries(
        [...samples.lessons].flatMap(([ref, { answer }]) => {
          const id = reviewAskId(ref);
          if (!id) return [];
          const { at, user, choice, selected, text } = answer;
          return [[id, { at, user, choice, selected, text }]];
        })
      ),
      ...(limits.length ? { unreadable: limits.join("\n") } : {}),
    };
  } catch (error) {
    if (work) throw error;
    return {
      generated: [...generated],
      disagreements: {},
      unreadable: [...limits, String(error)].join("\n"),
    };
  }
}

function askId(record: Record<string, unknown>): string | undefined {
  const nested = asObject(record.ask);
  const arrow = stringField(record.reply_block, "node").match(/^ask\/([^#]+)#/)?.[1];
  const value = record.ask_id ?? nested?.id ?? arrow ?? record.id;
  return typeof value === "string" && /^[a-f\d-]{36}$/u.test(value) ? value : undefined;
}

function withinCut(date: string, cut: string): boolean {
  const observed = timestampMicros(date);
  const maximum = timestampMicros(cut);
  return observed !== undefined && maximum !== undefined && observed <= maximum;
}

function matchesReply(
  answer: Record<string, unknown>,
  reply: EvidenceReply | undefined,
  cut: string
) {
  const selected = answer.selected ?? [];
  const text = answer.text ?? null;
  if (!reply || !isStrings(selected) || (text !== null && typeof text !== "string")) return false;
  const observed = stringField(answer, "at");
  if (
    !withinCut(observed, cut) ||
    timestampMicros(observed) !== timestampMicros(reply.at) ||
    stringField(answer, "user").toLowerCase() !== reply.user.toLowerCase() ||
    answer.act != null
  )
    return false;
  if (reply.selected === undefined && reply.text === undefined) {
    return sampleChoice(selected, text) === reply.choice;
  }
  return JSON.stringify(selected) === JSON.stringify(reply.selected) && text === reply.text;
}

function qualifier(qualification: DecisionQualification | undefined, cut: string) {
  const generated = new Set(qualification?.generated);
  return function eligible(value: unknown): unknown {
    if (Array.isArray(value)) return value.map((row) => eligible(row) ?? { withheld: true });
    const record = asObject(value);
    if (!record) return value;
    const answer =
      asObject(record.answer ?? field(record.ask, "answer")) ??
      (typeof record.user === "string" && typeof record.at === "string" ? record : undefined);
    if (
      record.act != null ||
      field(record.actor, "act") != null ||
      answer?.act != null ||
      field(record.review, "act") != null
    )
      return;
    const id = askId(record);
    const dated = stringField(answer, "at");
    if (dated && !withinCut(dated, cut)) return;
    if (id && qualification?.unreadable && (answer || record.kind === "ask")) return;
    if (
      id &&
      generated.has(id) &&
      (!answer || !matchesReply(answer, qualification?.disagreements[id], cut))
    )
      return;
    return Object.fromEntries(
      Object.entries(record).flatMap(([key, entry]) => {
        const kept = eligible(entry);
        return kept === undefined ? [] : [[key, kept]];
      })
    );
  };
}

export function filterDecisionRead(
  value: unknown,
  qualification: DecisionQualification | undefined,
  cut: string
): unknown {
  return qualifier(qualification, cut)(value) ?? { withheld: true };
}

export function qualifiedDecisionEvidence(
  evidence: DecisionEvidence,
  qualification: DecisionQualification | undefined,
  cut: string
): boolean {
  if (!withinCut(evidence.date, cut)) return false;
  const id = reviewAskId(evidence.link.split("#")[0]);
  if (!id) return true;
  if (qualification?.unreadable) return false;
  if (!qualification?.generated.includes(id)) return true;
  const reply = qualification.disagreements[id];
  if (!reply || timestampMicros(reply.at) !== timestampMicros(evidence.date)) return false;
  const words = new Set([...(reply.selected ?? []), reply.text, reply.choice].filter(Boolean));
  return evidence.quotes.every((quote) => words.has(quote));
}
