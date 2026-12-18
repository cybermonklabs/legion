import { asObject, isStrings } from "./json.ts";

export type Role = "owner" | "waiting_on";
export type GraphVerdict = "close" | "link" | "hand_on" | "ask";
type CloseStatus = "completed" | "answered" | "decided" | "closed";
export type EntryState = "in_progress" | "final" | "retry" | "unknown" | "reversed";

interface Evidence {
  source: string;
  quote: string;
  tier: 1 | 2 | 3;
}

export type GraphAct =
  | { type: "close"; status: CloseStatus; evidence: Evidence }
  /** One write: an issue's Link:, a pull request's URL, or a covering ask's dispatch:// reference. */
  | { type: "link"; urls: string[] }
  | { type: "hand_on"; via: "comment" | "issue"; url: string; to: string; tracked_by: string }
  | {
      type: "ask";
      ask_id: string | null;
      project: string;
      reused: boolean;
      tracked_by: string | null;
      question: string;
      options: { label: string; description: string }[];
      drafts: string[];
    };

/**
 * One step of one judgement of one graph record. Every entry of a judgement carries the same
 * `id`, which the wake that lists the item mints and which names the judgement's graph write
 * (`CTX_SESSION=owner-proxy.graph_items.<id>`).
 */
export interface GraphEntry {
  kind: "graph_items";
  id: string;
  at: string;
  session: string;
  item: string;
  revision: string;
  roles: Role[];
  mode: "shadow" | "decide";
  state: EntryState;
  verdict: GraphVerdict | null;
  act: GraphAct | null;
  evidence: string[];
  reason: string;
  sha_after: string | null;
  sha_expected: string | null;
  reverse: string | null;
}

export class GraphEntryError extends Error {}

const ROLES: readonly Role[] = ["owner", "waiting_on"];
const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
const CLOSE_STATUSES: readonly CloseStatus[] = ["completed", "answered", "decided", "closed"];
const STATES: readonly EntryState[] = ["in_progress", "final", "retry", "unknown", "reversed"];
const HASH = /^[0-9a-f]{64}$/;
/**
 * The longest id, within ctx's 128-character session id once `owner-proxy.graph_items.` is put
 * before it, and the longest session, so the answer's size limit can measure an entry at its widest.
 */
export const MAX_ID = 100;
const ID = new RegExp(`^[A-Za-z0-9._:-]{1,${MAX_ID}}$`);
const ID_FORM = `1 to ${MAX_ID} ASCII letters, digits, '.', '_', ':' or '-'`;
/** `toISOString`'s form: the latest entry is chosen by comparing `at` as text, so one form only. */
const AT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/;

function fail(message: string): never {
  throw new GraphEntryError(message);
}

function objectOf(value: unknown, what: string): Record<string, unknown> {
  return asObject(value) ?? fail(`${what} must be an object`);
}

function stringOf(value: unknown, what: string): string {
  if (typeof value !== "string") fail(`${what} must be a string`);
  return value;
}

function nullableOf<T>(value: unknown, read: (v: unknown) => T): T | null {
  return value === null || value === undefined ? null : read(value);
}

function stringsOf(value: unknown, what: string): string[] {
  if (!isStrings(value)) fail(`${what} must be a list of strings`);
  return value;
}

function oneOf<T extends string>(value: unknown, allowed: readonly T[], what: string): T {
  if (!allowed.includes(value as T)) fail(`${what} must be one of ${allowed.join(", ")}`);
  return value as T;
}

function hashOf(value: unknown, what: string): string {
  const text = stringOf(value, what);
  if (!HASH.test(text)) fail(`${what} must be 64 lowercase hex characters`);
  return text;
}

function evidenceOf(value: unknown): Evidence {
  const raw = objectOf(value, "act.evidence");
  const tier = raw.tier;
  if (tier !== 1 && tier !== 2 && tier !== 3) fail("act.evidence.tier must be 1, 2 or 3");
  return {
    source: stringOf(raw.source, "act.evidence.source"),
    quote: stringOf(raw.quote, "act.evidence.quote"),
    tier,
  };
}

function parseGraphAct(value: unknown): GraphAct {
  const raw = objectOf(value, "act");
  const type = oneOf(raw.type, VERDICTS, "act.type");
  switch (type) {
    case "close":
      return {
        type,
        status: oneOf(raw.status, CLOSE_STATUSES, "act.status"),
        evidence: evidenceOf(raw.evidence),
      };
    case "link": {
      const urls = stringsOf(raw.urls, "act.urls");
      if (urls.length === 0) fail("a link act needs at least one URL");
      if (urls.some((url) => url.trim() === "")) fail("a link act needs non-empty URLs");
      return { type, urls };
    }
    case "hand_on":
      return {
        type,
        via: oneOf(raw.via, ["comment", "issue"] as const, "act.via"),
        url: stringOf(raw.url, "act.url"),
        to: stringOf(raw.to, "act.to"),
        tracked_by: stringOf(raw.tracked_by, "act.tracked_by"),
      };
    case "ask": {
      if (!Array.isArray(raw.options)) fail("act.options must be a list");
      const question = stringOf(raw.question, "act.question");
      if (question.trim() === "") fail("act.question must not be empty");
      if (typeof raw.reused !== "boolean") fail("act.reused must be true or false");
      return {
        type,
        ask_id: nullableOf(raw.ask_id, (v) => stringOf(v, "act.ask_id")),
        project: stringOf(raw.project, "act.project"),
        reused: raw.reused,
        tracked_by: nullableOf(raw.tracked_by, (v) => stringOf(v, "act.tracked_by")),
        question,
        options: raw.options.map((option, i) => {
          const o = objectOf(option, `act.options[${i}]`);
          return {
            label: stringOf(o.label, `act.options[${i}].label`),
            description: stringOf(o.description, `act.options[${i}].description`),
          };
        }),
        drafts: stringsOf(raw.drafts, "act.drafts"),
      };
    }
  }
}

type JudgedFields = { verdict: unknown; act: unknown; evidence: unknown; reason: unknown };

/** The judge-controlled fields of an entry; only a final entry needs its verdict and act. */
function judgedOf(raw: JudgedFields): {
  verdict: GraphVerdict | null;
  act: GraphAct | null;
  evidence: string[];
  reason: string;
} {
  const verdict = nullableOf(raw.verdict, (v) => oneOf(v, VERDICTS, "entry.verdict"));
  const act = nullableOf(raw.act, parseGraphAct);
  if (act !== null && verdict !== null && act.type !== verdict) {
    fail(`the act's type ${act.type} is not the verdict ${verdict}`);
  }
  return {
    verdict,
    act,
    evidence: stringsOf(raw.evidence, "entry.evidence"),
    reason: stringOf(raw.reason, "entry.reason"),
  };
}

/** The judge-controlled part of a final entry: its verdict, act, evidence and reason. */
export function parseJudgedAct(raw: JudgedFields): {
  verdict: GraphVerdict;
  act: GraphAct;
  evidence: string[];
  reason: string;
} {
  const judged = judgedOf(raw);
  const { verdict, act } = judged;
  if (verdict === null || act === null) fail("a final entry needs a verdict and an act");
  return { ...judged, verdict, act };
}

export function parseGraphEntry(value: unknown): GraphEntry {
  const raw = objectOf(value, "entry");
  if (raw.kind !== "graph_items") fail("entry.kind must be graph_items");
  const id = stringOf(raw.id, "entry.id");
  if (!ID.test(id)) fail(`entry.id must be ${ID_FORM}`);
  const at = stringOf(raw.at, "entry.at");
  if (!AT.test(at) || Number.isNaN(Date.parse(at))) {
    fail("entry.at must be an RFC 3339 UTC time with milliseconds, as toISOString writes it");
  }
  const session = stringOf(raw.session, "entry.session");
  if (!ID.test(session)) fail(`entry.session must be ${ID_FORM}`);
  const item = stringOf(raw.item, "entry.item");
  if (!item.endsWith(".md")) fail("entry.item must be a record path ending .md");
  const roles = stringsOf(raw.roles, "entry.roles").map((r) => oneOf(r, ROLES, "entry.roles"));
  if (roles.length === 0) fail("entry.roles must name owner, waiting_on or both");
  const state = oneOf(raw.state, STATES, "entry.state");
  const judged = { verdict: raw.verdict, act: raw.act, evidence: raw.evidence, reason: raw.reason };
  const { verdict, act, evidence, reason } =
    state === "final" ? parseJudgedAct(judged) : judgedOf(judged);
  const shaExpected = nullableOf(raw.sha_expected, (v) => hashOf(v, "entry.sha_expected"));
  if (state === "unknown" && shaExpected === null) fail("an unknown entry needs sha_expected");
  return {
    kind: "graph_items",
    id,
    at,
    session,
    item,
    revision: hashOf(raw.revision, "entry.revision"),
    roles,
    mode: oneOf(raw.mode, ["shadow", "decide"] as const, "entry.mode"),
    state,
    verdict,
    act,
    evidence,
    reason,
    sha_after: nullableOf(raw.sha_after, (v) => hashOf(v, "entry.sha_after")),
    sha_expected: shaExpected,
    reverse: nullableOf(raw.reverse, (v) => stringOf(v, "entry.reverse")),
  };
}

/**
 * Untrusted text on the entry's one line, as one code span: folded to single spaces, so it cannot
 * open a markdown block (an ask, a code fence) in the record document, and inside a run of
 * backticks longer than any it holds, so no inline markdown of it (an image whose URL carries
 * packet text, a link) takes effect when Dispatch draws the document. The whole text is in the
 * entry's JSON.
 */
function codeSpan(text: string): string {
  const flat = text.replace(/\s+/g, " ").trim();
  let longest = 0;
  for (const run of flat.matchAll(/`+/g)) longest = Math.max(longest, run[0].length);
  const ticks = "`".repeat(longest + 1);
  // A span takes one space off each end, so text that starts or ends with a backtick gets one, and
  // empty text is one space: an empty pair of backticks would open a span a later one closes.
  if (flat === "") return `${ticks} ${ticks}`;
  const pad = flat.startsWith("`") || flat.endsWith("`") ? " " : "";
  return `${ticks}${pad}${flat}${pad}${ticks}`;
}

/** The entry as the owner reads it in the day's record: one line, then the entry as JSON. */
export function renderGraphEntry(entry: GraphEntry): string {
  let line = `**graph_items** ${codeSpan(entry.item)} · ${entry.verdict ?? entry.state} (${entry.mode}) · ${codeSpan(entry.reason)}`;
  if (entry.reverse !== null) line += ` · reverse: ${codeSpan(entry.reverse)}`;
  const lines = [line];
  if (entry.state === "unknown") {
    lines.push("", `Write not confirmed: the record should read sha256 ${entry.sha_expected}.`);
  }
  // Compact: the day's document has a size limit, and indentation adds to every entry.
  lines.push("", "```json", JSON.stringify(entry), "```", "");
  return lines.join("\n");
}

/** The newest entry of each item, among the entries `keep` admits. */
export function latestEntries(
  entries: readonly GraphEntry[],
  keep: (entry: GraphEntry) => boolean = () => true
): Map<string, GraphEntry> {
  const latest = new Map<string, GraphEntry>();
  for (const entry of entries) {
    if (!keep(entry)) continue;
    const known = latest.get(entry.item);
    if (known === undefined || entry.at >= known.at) latest.set(entry.item, entry);
  }
  return latest;
}
