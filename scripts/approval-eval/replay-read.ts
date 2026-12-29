import { createHash } from "node:crypto";

export interface ReplayVersion {
  key: string;
  at: string;
  text: string;
  phase: "facts" | "argument";
}

interface ForbiddenEvidence {
  answer: readonly string[];
  argument: readonly string[];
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
  if (!/T.*(?:Z|[+-]\d{2}:\d{2})$/.test(when) || !Number.isFinite(Date.parse(when))) {
    throw new Error("Cannot date the evidence");
  }
  return Date.parse(when);
}

export function normalizeEvidence(text: string) {
  return text.normalize("NFKC").replace(/\s+/g, " ").trim().toLowerCase();
}

export class ReplayRead {
  readonly reads: ReadTrace[] = [];
  private readonly cutoff: number;
  private readonly answerTexts: string[];
  private readonly argumentTexts: string[];
  private committed?: FirstVerdict;
  private committing = false;

  constructor(
    readonly askedAt: string,
    private readonly versions: readonly ReplayVersion[],
    forbidden: ForbiddenEvidence,
    private readonly clock: () => string = () => new Date().toISOString()
  ) {
    this.cutoff = timestamp(askedAt);
    this.answerTexts = forbidden.answer.map(normalizeEvidence).filter(Boolean);
    this.argumentTexts = forbidden.argument.map(normalizeEvidence).filter(Boolean);
  }

  private inspect(key: string, text: string, argumentAllowed: boolean) {
    const normalized = normalizeEvidence(text);
    if (this.answerTexts.some((value) => normalized.includes(value))) {
      throw new Error(`${key}: owner's answer in judge evidence`);
    }
    if (!argumentAllowed && this.argumentTexts.some((value) => normalized.includes(value))) {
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
        .sort((a, b) => b.time - a.time);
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
