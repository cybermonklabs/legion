import { z } from "zod";
import type { BasePolicy } from "./own-work-search-index";
import type { VerdictIndex } from "./own-work-search-judge";
import { caseId, type Kind, KindJudgment, kinds, repository } from "./own-work-search-model";
import { parseInstant } from "./production-dispatch";

export type RecordedAct = {
  issue: string;
  pull: number;
  head: string;
  role: "reviewer" | "tester";
  session: string;
  at: string;
};

export type RecordedRow = RecordedAct & {
  file: string;
  source: string;
  kind: Kind;
  mutation?: string;
  check?: string;
  verdict?: VerdictIndex;
};

export type RecordedCase = RecordedRow & { sha256: string };
export type RefusedCase = RecordedRow & { reason: string };

/** A verdict of the record's `## Judges` section. A line gives finding indexes only where the
 * verdict has them, and a line without indexes is read as well. */
export type RecordedJudge = Omit<VerdictIndex, "behaviorFindings"> & {
  behaviorFindings?: number[];
};

const caseFile =
  /^((turn-[0-9a-f]{24})-(own-work-[123]|own-pass)(?:-(ci|negative-control|recorder|suggestion-[1-9]\d*))?)\.json$/;
const identifiers =
  /^(?<issue>[A-Z][A-Z0-9]*-\d+), PR #(?<pull>[1-9]\d*), (?<head>[a-f0-9]{40}), (?<role>tester|reviewer), (?<session>[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}), (?<at>\S+), source (?<source>turn-[a-f0-9]{24}); (?<mutation>.+)$/i;
const hashLine = /^- `([^`]+)`; sha256 `([0-9a-f]{64})`; (own-work-[123]|own-pass); (.+)$/;
const refusedLine =
  /^- `([^`]+)`; (own-work-[123]|own-pass); (.+); (refused by the credential scan|the stage's Dispatch capture refuses it: .+)\.$/;
const reviewKinds = KindJudgment.shape.review.options.join("|");
const ownPasses = KindJudgment.shape.ownPass.options.join("|");
const judgment = new RegExp(
  String.raw`(?:^|; )judge (Review\d+): review (${reviewKinds}), own-pass (${ownPasses}), behaviorFindings \[([\d, ]*)\]\.?$`
);
const judgeLine = new RegExp(
  String.raw`^- (Review\d+): review (${reviewKinds}); own-pass (${ownPasses})(?:; behaviorFindings \[([\d, ]*)\])?\.$`
);
const leftLine = /^- (Review\d+): (.+)\.$/;
// GitHub's refusal, which a case replays as it does an answer.
const refusal = z.strictObject({
  failure: z.strictObject({ status: z.number().int(), stderr: z.string() }),
});
/** A `## Base policy` row: one base branch's policy as compact JSON, as `SearchRecord` writes it. */
const basePolicyRow = z.strictObject({
  repository: z.literal(repository),
  base: z.string().min(1),
  at: z.string().refine((at) => parseInstant(at) !== undefined),
  rules: z.union([
    z.strictObject({ value: z.array(z.looseObject({ type: z.string() })) }),
    refusal,
  ]),
  branch: z.union([z.strictObject({ value: z.looseObject({}) }), refusal]),
});

function acceptedIdentifiers(text: string, file: string) {
  const fields = identifiers.exec(text)?.groups;
  if (!fields) throw new Error(`${file}: malformed case identifiers`);
  const {
    issue = "",
    pull = "",
    head = "",
    role,
    session = "",
    at = "",
    source = "",
    mutation = "",
  } = fields;
  if (
    (role !== "tester" && role !== "reviewer") ||
    !Number.isSafeInteger(Number(pull)) ||
    parseInstant(at) === undefined ||
    source !== caseId(session, at)
  )
    throw new Error(`${file}: invalid pull number, role, cut or source turn`);
  return { issue, pull: Number(pull), head, role, session, at, source, mutation } as const;
}

// These are closed values and positive finding indexes, never quoted evidence.
function findingIndexes(indexes: string, file: string) {
  const behaviorFindings = indexes.trim()
    ? indexes.split(",").map((index) => Number(index.trim()))
    : [];
  if (behaviorFindings.some((index) => !Number.isSafeInteger(index) || index < 1))
    throw new Error(`${file}: invalid finding index in verdict`);
  return behaviorFindings;
}

function verdictOf(tail: string, file: string): VerdictIndex | undefined {
  const match = judgment.exec(tail);
  if (!match) {
    if (/(?:^|; )(?:no judge: decided by program from the records|no judgment)\.?$/.test(tail))
      return undefined;
    throw new Error(`${file}: no recorded verdict`);
  }
  const [, id, review, ownPass, indexes = ""] = match;
  if (!id || !review || !ownPass) throw new Error(`${file}: malformed recorded verdict`);
  return { id, review, ownPass, behaviorFindings: findingIndexes(indexes, file) } as VerdictIndex;
}

function recordedRow(file: string, kind: Kind, tail: string, identifierText = tail): RecordedRow {
  const { mutation: description, ...act } = acceptedIdentifiers(identifierText, file);
  const [, , source, idKind, mutation] = caseFile.exec(file) ?? [];
  const suggestion =
    mutation?.startsWith("suggestion-") &&
    idKind !== undefined &&
    /^own-work-[12]$/.test(idKind) &&
    /^own-work-[12]$/.test(kind);
  if (
    act.source !== source ||
    (kind !== idKind && !suggestion) ||
    (kind === "own-work-3") !== (act.role === "tester")
  )
    throw new Error(`${file}: case identity disagrees with its row`);
  const check = /^(?:Check |(?:ci|negative-control|recorder) check )([\w.-]+)\b/.exec(
    description
  )?.[1];
  return { ...act, file, kind, mutation, check, verdict: verdictOf(tail, file) };
}

/** Refused cases retain their identifiers and verdict, but never a runnable file or a hash. */
export function parseRefusedCases(markdown: string): RefusedCase[] {
  const rows: RefusedCase[] = [];
  const files = new Set<string>();
  for (const line of sectionRows(markdown, "Refused by the credential scan")) {
    const [, file, kind, tail, reason] = refusedLine.exec(line) ?? [];
    if (!file || !tail || !reason || !kinds.some((value) => value === kind))
      throw new Error("Malformed row in Refused by the credential scan");
    if (files.has(file)) throw new Error(`${file}: duplicate refused case`);
    files.add(file);
    rows.push({ ...recordedRow(file, kind as Kind, tail), reason });
  }
  return rows;
}

/** The original record has two lists; newly written records put both halves on one line. A record
 * that lists an act's review in `## Left the record` and also on a case row or in `## Judges` is
 * refused. */
export function parseCaseManifest(markdown: string): RecordedCase[] {
  const cases = new Map<string, string>();
  const verdicts = new Map<string, { sha256: string; kind: Kind; tail: string }>();
  let section = "";
  let foundVerdictSection = false;
  for (const line of markdown.split(/\r?\n/)) {
    if (line.startsWith("## ")) {
      section = line.slice(3);
      foundVerdictSection ||= section.startsWith("Case files and their verdicts");
      continue;
    }
    if (!line.startsWith("- ")) continue;
    if (section === "Cases") {
      const match = /^- ([a-z0-9_-]+\.json): (.+)$/.exec(line);
      if (!match?.[1] || !match[2]) throw new Error("Malformed case row in Cases");
      if (cases.has(match[1])) throw new Error(`${match[1]}: duplicate case identifiers`);
      cases.set(match[1], match[2]);
    } else if (section.startsWith("Case files and their verdicts")) {
      const match = hashLine.exec(line);
      const [, file, sha256, kind, tail] = match ?? [];
      if (!file || !sha256 || !tail || !kinds.some((value) => value === kind))
        throw new Error("Malformed row in Case files and their verdicts");
      if (verdicts.has(file)) throw new Error(`${file}: duplicate verdict`);
      verdicts.set(file, { sha256, kind: kind as Kind, tail });
    }
  }
  if (!foundVerdictSection) throw new Error("Missing Case files and their verdicts section");
  const combined = cases.size === 0;
  const names = combined ? verdicts.keys() : cases.keys();
  const rows: RecordedCase[] = [];
  for (const file of names) {
    const row = verdicts.get(file);
    if (!row) throw new Error(`${file}: no SHA-256 and verdict row`);
    const { tail, kind, sha256 } = row;
    rows.push({ ...recordedRow(file, kind, tail, cases.get(file) ?? tail), sha256 });
  }
  if (verdicts.size !== rows.length) throw new Error("A verdict has no identifiers in Cases");
  const left = parseLeftRecord(markdown);
  const refused = parseRefusedCases(markdown);
  for (const row of refused)
    if (verdicts.has(row.file)) throw new Error(`${row.file}: both listed and refused`);
  for (const { verdict } of [...rows, ...refused])
    if (verdict && left.has(verdict.id))
      throw new Error(`${verdict.id}: in Left the record and on a case row`);
  for (const id of parseRecordedJudges(markdown).keys())
    if (left.has(id)) throw new Error(`${id}: in Left the record and in Judges`);
  return rows;
}

/** The list rows of one `## ` section of a record. */
function* sectionRows(markdown: string, name: string) {
  let section = "";
  for (const line of markdown.split(/\r?\n/)) {
    if (line.startsWith("## ")) section = line.slice(3);
    else if (section === name && line.startsWith("- ")) yield line;
  }
}

/** The `## Judges` section: one verdict for each act the search judged or applied a verdict to,
 * acts that made no case included. A refresh judges none of these acts again. */
export function parseRecordedJudges(markdown: string): Map<string, RecordedJudge> {
  const judges = new Map<string, RecordedJudge>();
  for (const line of sectionRows(markdown, "Judges")) {
    const [, id, review, ownPass, indexes] = judgeLine.exec(line) ?? [];
    if (!id || !review || !ownPass) throw new Error("Malformed row in Judges");
    if (judges.has(id)) throw new Error(`${id}: duplicate row in Judges`);
    judges.set(id, {
      id,
      review,
      ownPass,
      ...(indexes !== undefined && { behaviorFindings: findingIndexes(indexes, id) }),
    } as RecordedJudge);
  }
  return judges;
}

/** The `## Left the record` section, after `## Judges`: the reason each act left the record with
 * its cases, by review, from lines `- Review<id>: <reason>.`. A refresh neither judges these acts
 * nor builds their cases. */
export function parseLeftRecord(markdown: string): Map<string, string> {
  const left = new Map<string, string>();
  for (const line of sectionRows(markdown, "Left the record")) {
    const [, id, reason] = leftLine.exec(line) ?? [];
    if (!id || !reason) throw new Error("Malformed row in Left the record");
    if (left.has(id)) throw new Error(`${id}: duplicate row in Left the record`);
    left.set(id, reason);
  }
  return left;
}

/** The `## Base policy` section, by base branch: each branch's policy as one read gave it at search
 * time, with the time of that read. Each answer is the row's own JSON, not a copy, so its keys keep
 * their order and a case serves it byte for byte. Undefined where the record has no such section,
 * as records before it have none. */
export function parseBasePolicies(markdown: string): Map<string, BasePolicy> | undefined {
  if (!markdown.split(/\r?\n/).includes("## Base policy")) return undefined;
  const policies = new Map<string, BasePolicy>();
  for (const line of sectionRows(markdown, "Base policy")) {
    let row: unknown;
    try {
      row = JSON.parse(line.slice(2));
    } catch {
      throw new Error("Malformed row in Base policy");
    }
    if (!basePolicyRow.safeParse(row).success) throw new Error("Malformed row in Base policy");
    // The row passed the schema above, whose types this one narrows.
    const { base, at, rules, branch } = row as { base: string } & BasePolicy;
    if (policies.has(base)) throw new Error(`${base}: duplicate row in Base policy`);
    policies.set(base, { at, rules, branch });
  }
  return policies;
}

export function recordedActKey({ issue, pull, head, role, session, at }: RecordedAct): string {
  return `${issue}/${pull}/${head}/${role}/${session}/${at}`;
}

export function groupRecordedCases<T extends RecordedRow>(cases: readonly T[]) {
  const byAct = new Map<string, T[]>();
  for (const kase of cases) {
    const key = recordedActKey(kase);
    const group = byAct.get(key);
    if (group) group.push(kase);
    else byAct.set(key, [kase]);
  }
  return byAct;
}
