import { shadowAskAct } from "./ask-marker.ts";
import {
  type GraphAct,
  type GraphEntry,
  GraphEntryError,
  type GraphVerdict,
  MAX_ID,
  parseJudgedAct,
  renderGraphEntry,
} from "./entry.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { answerOf } from "./judge.ts";

/** The searches and issue reads a judge may ask for, as its reference promises. */
const MAX_SEARCHES = 3;
const MAX_NEEDED_ISSUES = 5;
/**
 * The most UTF-8 bytes an entry the judge's text makes may take in the day's record document,
 * which Dispatch holds to 1 MiB: text a record's cited sources fed the judge reaches it, and a
 * backlog day holds a few hundred entries.
 */
const MAX_ENTRY_BYTES = 16_384;
/**
 * The fields of the entry that the judge's caller, not the judge, sets, each at its widest: so the
 * entry the caller writes is never larger than the one measured, and the backtest, which knows
 * none of them, refuses the same answers.
 */
const WIDEST: Omit<GraphEntry, "item" | "state" | "verdict" | "act" | "evidence" | "reason"> = {
  kind: "graph_items",
  id: "i".repeat(MAX_ID),
  at: new Date(0).toISOString(),
  session: "s".repeat(MAX_ID),
  revision: "0".repeat(64),
  roles: ["owner", "waiting_on"],
  mode: "shadow",
  sha_after: null,
  sha_expected: null,
  reverse: null,
};
/** One Dispatch search a judge asks for in its first round. */
export interface Search {
  query: string;
  project: string | null;
}

export type JudgeReading =
  /** The judge asked for more evidence and gave no verdict. */
  | { kind: "needs"; searches: Search[]; issues: string[] }
  /** The owner reversed the previous act. */
  | { kind: "reversed"; reason: string }
  /** No act fits, so the item is judged again later. */
  | { kind: "none"; reason: string }
  /** One act, normalised and validated as the caller's final entry takes it. */
  | { kind: "act"; verdict: GraphVerdict; act: GraphAct; evidence: string[]; reason: string }
  /** The answer cannot be used; `reason` says why, in the caller's own words. */
  | { kind: "refused"; reason: string };

/** The judge's searches: each a query, or a query with the one project it is scoped to. */
function searchesOf(value: unknown): Search[] | null {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value)) return null;
  const searches: Search[] = [];
  for (const item of value) {
    const query = typeof item === "string" ? item : field(item, "query");
    const project = typeof item === "string" ? null : (field(item, "project") ?? null);
    if (typeof query !== "string" || query.trim() === "") return null;
    if (project !== null && (typeof project !== "string" || !/^[A-Z][A-Z0-9]*$/.test(project)))
      return null;
    searches.push({ query, project });
  }
  return searches;
}

/**
 * Why `reading` is too large, or null: the entry the caller writes from it passes the limit, or,
 * for needs, which make no entry but reach the packet and the next round's prompt, the answer does.
 */
function sizeFault(
  reading: JudgeReading,
  answer: Record<string, unknown>,
  item: string
): string | null {
  if (reading.kind === "refused") return null;
  if (reading.kind === "needs") {
    const bytes = Buffer.byteLength(JSON.stringify(answer), "utf8");
    return bytes > MAX_ENTRY_BYTES
      ? `the judge's needs are too large: an answer of ${bytes} bytes, at most ${MAX_ENTRY_BYTES}`
      : null;
  }
  let entry: GraphEntry;
  if (reading.kind === "act") {
    const { kind: _, ...judged } = reading;
    entry = { ...WIDEST, item, state: "final", ...judged };
  } else {
    const state = reading.kind === "none" ? "retry" : "reversed";
    entry = {
      ...WIDEST,
      item,
      state,
      verdict: null,
      act: null,
      evidence: [],
      reason: reading.reason,
    };
  }
  const bytes = Buffer.byteLength(renderGraphEntry(entry), "utf8");
  return bytes > MAX_ENTRY_BYTES
    ? `the judge's answer is too large: its entry would take ${bytes} bytes of the day's record, at most ${MAX_ENTRY_BYTES}`
    : null;
}

/** Reads one judge's reply: its JSON answer, normalised for `item` in `recordsProject`. */
export function readJudgeAnswer(text: string, item: string, recordsProject: string): JudgeReading {
  const answer = answerOf(text);
  if (answer === null) return { kind: "refused", reason: "the judge gave no JSON answer" };
  const reading = readAnswer(answer, item, recordsProject);
  const fault = sizeFault(reading, answer, item);
  return fault === null ? reading : { kind: "refused", reason: fault };
}

/** The reading of a judge's JSON answer, before `sizeFault` weighs it. */
function readAnswer(
  answer: Record<string, unknown>,
  item: string,
  recordsProject: string
): JudgeReading {
  const verdict = answer.verdict ?? null;
  const needs = answer.needs;
  const searches = searchesOf(field(needs, "search"));
  const issues = field(needs, "issues") ?? [];
  if (
    (needs !== undefined && needs !== null && asObject(needs) === null) ||
    searches === null ||
    !isStrings(issues) ||
    searches.length > MAX_SEARCHES ||
    issues.length > MAX_NEEDED_ISSUES
  ) {
    return {
      kind: "refused",
      reason: `the judge's needs are refused: expected up to ${MAX_SEARCHES} searches and ${MAX_NEEDED_ISSUES} issue keys`,
    };
  }
  if (searches.length > 0 || issues.length > 0) {
    return verdict === null
      ? { kind: "needs", searches, issues }
      : { kind: "refused", reason: "the judge requested unserved needs with a verdict" };
  }
  if (verdict === null) {
    return answer.reversed === true
      ? {
          kind: "reversed",
          reason: stringField(answer, "reason") || "the owner reversed the last act",
        }
      : { kind: "none", reason: stringField(answer, "reason") || "the judge chose no act" };
  }
  try {
    return {
      kind: "act",
      ...parseJudgedAct({
        verdict,
        act: verdict === "ask" ? shadowAskAct(answer.act, item, recordsProject) : answer.act,
        evidence: answer.evidence ?? [],
        reason: answer.reason ?? "",
      }),
    };
  } catch (error) {
    if (!(error instanceof GraphEntryError)) throw error;
    return { kind: "refused", reason: `the judge's answer is refused: ${error.message}` };
  }
}
