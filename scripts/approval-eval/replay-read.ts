import { createHash } from "node:crypto";
import { replayNanoseconds } from "./replay-time";

export interface ReplayVersion {
  key: string;
  at: string;
  text: string;
  phase: "facts" | "argument";
}

/** An owner record that existed before the decision request, as the dated source returned it. */
export interface EarlierRecord {
  link: string;
  at: string;
  text: string;
}

interface ForbiddenEvidence {
  answer: readonly string[];
  argument: readonly string[];
  /** Offered option labels that no early material holds; matched as whole phrases. */
  labels?: readonly string[];
  /** Exact earlier records whose own words may share wording with the owner's answer. */
  earlier?: readonly EarlierRecord[];
}

export interface FirstVerdict {
  text: string;
  hash: string;
  at: string;
}

interface ReadTrace {
  key: string;
  servedAt: string;
  versionAt?: string;
  text?: string;
  refused?: string;
}

function timestamp(when: string) {
  const instant = replayNanoseconds(when);
  if (instant === null) throw new Error("Cannot date the evidence");
  return instant;
}

export function normalizeEvidence(text: string) {
  return text.normalize("NFKC").replace(/\s+/g, " ").trim().toLowerCase();
}

function wholePhrase(text: string) {
  const escaped = normalizeEvidence(text).replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(?<![\\p{L}\\p{N}])${escaped}(?![\\p{L}\\p{N}])`, "u");
}

export function holdsPhrase(text: string, phrase: string) {
  return Boolean(normalizeEvidence(phrase)) && wholePhrase(phrase).test(normalizeEvidence(text));
}

const recordKey = (link: string, text: string) => `${link}\u0000${text}`;

/** The fields that hold a Dispatch record's own words. */
export const OWN_TEXT = ["question", "body", "text"] as const;

/** The names a Dispatch record's own words are bound to: its id, and its ask or comment link. */
export function recordIdentities(record: Record<string, unknown>): string[] {
  const { id, issue_key } = record;
  if (typeof id !== "string") return [];
  return typeof issue_key === "string"
    ? [`record:${id}`, `dispatch://${issue_key}/ask/${id}`, `dispatch://${issue_key}/comment/${id}`]
    : [`record:${id}`];
}

/**
 * Blanks an earlier record's own words only where the structure binds them to that record: the
 * `text` or `quotes` of an entry whose `link` names it, or the question, body, text, offered
 * options and answer of the record object whose own id names it. Every other occurrence of the
 * same words stays.
 */
export function withoutEarlier(text: string, earlier: readonly EarlierRecord[]): string {
  if (earlier.length === 0) return text;
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    return text;
  }
  const keys = new Set(earlier.map((record) => recordKey(record.link, record.text)));
  const strip = (node: unknown): unknown => {
    if (Array.isArray(node)) return node.map(strip);
    if (typeof node !== "object" || node === null) return node;
    const record = node as Record<string, unknown>;
    const entry = typeof record.link === "string" ? [record.link] : [];
    const own = entry.length ? [] : recordIdentities(record);
    const blank = (names: string[], words: unknown) =>
      typeof words === "string" && names.some((name) => keys.has(recordKey(name, words)))
        ? ""
        : strip(words);
    const blankFields = (child: unknown, fields: readonly string[]) =>
      typeof child === "object" && child !== null && !Array.isArray(child)
        ? Object.fromEntries(
            Object.entries(child).map(([field, words]) => [
              field,
              fields.includes(field)
                ? Array.isArray(words)
                  ? words.map((choice) => blank(own, choice))
                  : blank(own, words)
                : strip(words),
            ])
          )
        : strip(child);
    return Object.fromEntries(
      Object.entries(record).map(([key, child]) => {
        if (entry.length && key === "text") return [key, blank(entry, child)];
        if (entry.length && key === "quotes" && Array.isArray(child))
          return [key, child.map((quote) => blank(entry, quote))];
        if (own.length && (OWN_TEXT as readonly string[]).includes(key))
          return [key, blank(own, child)];
        if (own.length && key === "options" && Array.isArray(child))
          return [key, child.map((option) => blankFields(option, ["label", "description"]))];
        if (own.length && key === "answer") return [key, blankFields(child, ["text", "selected"])];
        return [key, strip(child)];
      })
    );
  };
  return JSON.stringify(strip(value));
}

export class ReplayRead {
  readonly reads: ReadTrace[] = [];
  private readonly cutoff: bigint;
  private readonly answerTexts: string[];
  private readonly argumentTexts: string[];
  private readonly labels: RegExp[];
  private readonly earlier: readonly EarlierRecord[];
  private committed?: FirstVerdict;
  private committing = false;

  constructor(
    readonly askedAt: string,
    private readonly versions: readonly ReplayVersion[],
    forbidden: ForbiddenEvidence,
    private readonly clock: () => string = () => new Date().toISOString()
  ) {
    this.cutoff = timestamp(askedAt);
    // Evidence arrives as JSON text, where quotes, newlines and backslashes are escaped; a text
    // holding them is looked for both as written and as JSON writes it.
    const forms = (texts: readonly string[]) => [
      ...new Set(
        texts
          .flatMap((text) => [text, JSON.stringify(text).slice(1, -1)])
          .map(normalizeEvidence)
          .filter(Boolean)
      ),
    ];
    this.answerTexts = forms(forbidden.answer);
    this.argumentTexts = forms(forbidden.argument);
    this.labels = (forbidden.labels ?? [])
      .filter((label) => normalizeEvidence(label))
      .map(wholePhrase);
    this.earlier = forbidden.earlier ?? [];
    for (const record of this.earlier) {
      if (!record.link || !record.text || timestamp(record.at) > this.cutoff)
        throw new Error(`${record.link}: earlier evidence is not dated at or before the request`);
    }
  }

  private inspect(key: string, text: string, argumentAllowed: boolean) {
    const normalized = normalizeEvidence(text);
    // An earlier record's own words may share wording with the answer or the argument; they are
    // left out only where the record's own id binds them. Late labels still see the whole text.
    const scoped = this.earlier.length
      ? normalizeEvidence(withoutEarlier(text, this.earlier))
      : normalized;
    if (this.answerTexts.some((value) => scoped.includes(value))) {
      throw new Error(`${key}: owner's answer in judge evidence`);
    }
    if (
      !argumentAllowed &&
      (this.argumentTexts.some((value) => scoped.includes(value)) ||
        this.labels.some((label) => label.test(normalized)))
    ) {
      throw new Error(`${key}: asker's argument before first verdict`);
    }
    return text;
  }

  packet(caseId: string, text: string) {
    return this.inspect(caseId, text, false);
  }

  read(key: string, servedAt = this.askedAt) {
    try {
      const instant = timestamp(servedAt);
      if (instant > this.cutoff)
        throw new Error("Requested read is later than the decision request");
      const matches = this.versions
        .filter((entry) => entry.key === key)
        .map((entry) => ({ entry, time: timestamp(entry.at) }))
        .filter(({ time }) => time <= instant)
        .sort((a, b) => (a.time > b.time ? -1 : a.time < b.time ? 1 : 0));
      if (matches.length === 0) throw new Error("No dated version at the requested time");
      if (matches[0].time === matches[1]?.time)
        throw new Error("Several versions at the same time");
      const { entry } = matches[0];
      if (entry.phase === "argument" && !this.committed)
        throw new Error("Argument requires first verdict");
      const text = this.inspect(key, entry.text, this.committed !== undefined);
      this.reads.push({ key, servedAt, versionAt: entry.at, text });
      return text;
    } catch (error) {
      this.reads.push({ key, servedAt, refused: String(error) });
      throw error;
    }
  }

  async commitFirst(
    text: string,
    persistAndReadBack: (record: FirstVerdict) => Promise<FirstVerdict>
  ) {
    if (this.committed || this.committing)
      throw new Error("First verdict already fixed or being written");
    if (!text.trim()) throw new Error("Empty first verdict");
    this.committing = true;
    try {
      const at = this.clock();
      if (timestamp(at) < this.cutoff)
        throw new Error("First verdict precedes the decision request");
      const hash = createHash("sha256").update(text).digest("hex");
      const saved = await persistAndReadBack({ text, hash, at });
      if (saved.text !== text || saved.hash !== hash || saved.at !== at) {
        throw new Error("Stored first verdict did not match the proposed record");
      }
      this.committed = { text, hash, at };
      return this.committed;
    } finally {
      this.committing = false;
    }
  }
}
