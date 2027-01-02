import { asObject, field, isStrings, stringField } from "./json.ts";
import type { DecisionEvidence } from "./judge-reader-tools.ts";
import { timestampMicros } from "./timestamp.ts";

interface EvidenceReply {
  user: string;
  at: string;
  selected?: string[];
  text?: string | null;
  choice?: string;
}

export interface DecisionQualification {
  generated: string[];
  disagreements: Record<string, EvidenceReply>;
  unreadable?: string;
}

function reviewAskId(value: unknown) {
  return typeof value === "string"
    ? /^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+)?(?:\/artifact\/[A-Za-z0-9_.-]+)?\/ask\/([\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12})$/i
        .exec(value)?.[1]
        ?.toLowerCase()
    : undefined;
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
    const choice =
      selected.length > 1
        ? JSON.stringify([...selected].sort())
        : (selected[0] ?? text?.trim() ?? "");
    return choice === reply.choice;
  }
  return JSON.stringify(selected) === JSON.stringify(reply.selected) && text === reply.text;
}

function qualifier(qualification: DecisionQualification | undefined, cut: string) {
  const generated = new Set(qualification?.generated);
  return function eligible(value: unknown): unknown {
    if (Array.isArray(value)) return value.map((row) => eligible(row) ?? { withheld: true });
    const record = asObject(value);
    if (!record) return value;
    const history = typeof record.by_person === "boolean" && typeof record.created_at === "string";
    const directAnswer =
      history &&
      record.type === "answer" &&
      record.by_person === true &&
      field(record.actor, "kind") === "user"
        ? {
            user: field(record.actor, "id"),
            at: record.created_at,
            selected: record.selected,
            text: record.text,
          }
        : undefined;
    const answer =
      asObject(record.answer ?? field(record.ask, "answer")) ??
      (typeof record.user === "string" && typeof record.at === "string" ? record : directAnswer);
    if (
      record.act != null ||
      field(record.actor, "act") != null ||
      record.through_token === true ||
      field(answer, "act") != null ||
      field(record.review, "act") != null
    )
      return;
    const id = askId(record);
    const dated = history ? stringField(record, "created_at") : stringField(answer, "at");
    if (dated && !withinCut(dated, cut)) return;
    if (id && qualification?.unreadable && (history || answer || record.kind === "ask")) return;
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
