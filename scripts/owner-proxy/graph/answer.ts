import { shadowAskAct } from "../../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import { answerOf } from "../../../skills/owner-proxy/scripts/lib/graph-judge-output.ts";
import {
  asObject,
  field,
  isStrings,
  stringField,
} from "../../../skills/owner-proxy/scripts/lib/json.ts";
import {
  type GraphAct,
  type GraphEntry,
  GraphEntryError,
  type GraphVerdict,
  MAX_ID,
  parseJudgedAct,
  recordedEntry,
  renderGraphEntry,
} from "./entry.ts";

const MAX_SEARCHES = 3;
const MAX_NEEDED_ISSUES = 5;
const MAX_ENTRY_BYTES = 16_384;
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
export interface Search {
  query: string;
  project: string | null;
}

export type JudgeReading =
  | { kind: "needs"; searches: Search[]; issues: string[] }
  | { kind: "reversed"; reason: string }
  | { kind: "none"; reason: string }
  | { kind: "act"; verdict: GraphVerdict; act: GraphAct; evidence: string[]; reason: string }
  | { kind: "refused"; reason: string };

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
  const bytes = Buffer.byteLength(renderGraphEntry(recordedEntry(entry)), "utf8");
  return bytes > MAX_ENTRY_BYTES
    ? `the judge's answer is too large: its entry would take ${bytes} bytes of the day's record, at most ${MAX_ENTRY_BYTES}`
    : null;
}

export function readJudgeAnswer(text: string, item: string, recordsProject: string): JudgeReading {
  const answer = answerOf(text);
  if (answer === null) return { kind: "refused", reason: "the judge gave no JSON answer" };
  const reading = readAnswer(answer, item, recordsProject);
  const fault = sizeFault(reading, answer, item);
  return fault === null ? reading : { kind: "refused", reason: fault };
}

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
