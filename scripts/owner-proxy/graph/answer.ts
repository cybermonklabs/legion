import { shadowAskAct } from "./ask-marker.ts";
import { type GraphAct, GraphEntryError, type GraphVerdict, parseJudgedAct } from "./entry.ts";
import { asObject, field, isStrings, stringField } from "./json.ts";
import { answerOf } from "./judge.ts";

/** The searches and issue reads a judge may ask for, as its reference promises. */
const MAX_SEARCHES = 3;
export const MAX_NEEDED_ISSUES = 5;
/**
 * The longest answer an entry takes. Text a record's cited sources fed the judge reaches the day's
 * record document, which Dispatch holds to 1 MiB, and a reason is written there twice (the line
 * and its JSON). The shadow pass's longest answer was an ask of 4,000 characters.
 */
const MAX_REASON = 2_000;
const MAX_ANSWER = 12_000;
/** One Dispatch search a judge asks for in its first round. */
export interface Search {
  query: string;
  project: string | null;
}

type JudgeReading =
  /** The judge asked for more evidence and gave no verdict. */
  | { kind: "needs"; searches: Search[]; issues: string[] }
  /** The owner reversed the previous act. */
  | { kind: "reversed"; reason: string }
  /** No act fits, so the item is judged again later. */
  | { kind: "none"; reason: string }
  /** One act, normalised and validated as the runner's final entry takes it. */
  | { kind: "act"; verdict: GraphVerdict; act: GraphAct; evidence: string[]; reason: string }
  /** The answer cannot be used; `reason` says why, in the runner's own words. */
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

/** Reads one judge's reply: its JSON answer, normalised for `item` in `recordsProject`. */
export function readJudgeAnswer(text: string, item: string, recordsProject: string): JudgeReading {
  const answer = answerOf(text);
  if (answer === null) return { kind: "refused", reason: "the judge gave no JSON answer" };
  const reasonLength = stringField(answer, "reason").length;
  const answerLength = JSON.stringify(answer).length;
  if (reasonLength > MAX_REASON || answerLength > MAX_ANSWER) {
    return {
      kind: "refused",
      reason: `the judge's answer is too long: a reason of ${reasonLength} characters (at most ${MAX_REASON}) in an answer of ${answerLength} (at most ${MAX_ANSWER})`,
    };
  }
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
