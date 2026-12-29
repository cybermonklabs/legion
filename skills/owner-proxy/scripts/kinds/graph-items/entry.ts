import { codeSpan, markedEntry } from "../../lib/entry-format.ts";
import { asObject, isStrings } from "../../lib/json.ts";
import { judgedOf, parseJudgedAct } from "./entry-act.ts";

export type Role = "owner" | "waiting_on";
export type GraphVerdict = "close" | "link" | "hand_on" | "ask";
type CloseStatus = "completed" | "answered" | "decided" | "closed";
export type EntryState = "in_progress" | "final" | "retry" | "unknown" | "reversed";

export interface Evidence {
  source: string;
  quote: string;
  tier: 1 | 2 | 3;
}

export type GraphAct =
  | { type: "close"; status: CloseStatus; evidence: Evidence }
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
export const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
export const CLOSE_STATUSES: readonly CloseStatus[] = [
  "completed",
  "answered",
  "decided",
  "closed",
];
const STATES: readonly EntryState[] = ["in_progress", "final", "retry", "unknown", "reversed"];
const HASH = /^[0-9a-f]{64}$/;
export const MAX_ID = 100;
const ID = new RegExp(`^[A-Za-z0-9._:-]{1,${MAX_ID}}$`);
const ID_FORM = `1 to ${MAX_ID} ASCII letters, digits, '.', '_', ':' or '-'`;
const AT = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/;

export function fail(message: string): never {
  throw new GraphEntryError(message);
}

export function objectOf(value: unknown, what: string): Record<string, unknown> {
  return asObject(value) ?? fail(`${what} must be an object`);
}

export function stringOf(value: unknown, what: string): string {
  if (typeof value !== "string") fail(`${what} must be a string`);
  return value;
}

export function nullableOf<T>(value: unknown, read: (v: unknown) => T): T | null {
  return value === null || value === undefined ? null : read(value);
}

export function stringsOf(value: unknown, what: string): string[] {
  if (!isStrings(value)) fail(`${what} must be a list of strings`);
  return value;
}

export function oneOf<T extends string>(value: unknown, allowed: readonly T[], what: string): T {
  if (!allowed.includes(value as T)) fail(`${what} must be one of ${allowed.join(", ")}`);
  return value as T;
}

export function hashOf(value: unknown, what: string): string {
  const text = stringOf(value, what);
  if (!HASH.test(text)) fail(`${what} must be 64 lowercase hex characters`);
  return text;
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

// The kind's own records, apart from the engine's `## graph_items` entries.
export const RECORD_SECTION = "graph_records";

export function renderGraphEntry(entry: GraphEntry): string {
  let tag = `${entry.verdict ?? entry.state} (${entry.mode}) · ${codeSpan(entry.reason)}`;
  if (entry.reverse !== null) tag += ` · reverse: ${codeSpan(entry.reverse)}`;
  const note =
    entry.state === "unknown"
      ? `Write not confirmed: the record should read sha256 ${entry.sha_expected}.`
      : undefined;
  return markedEntry(RECORD_SECTION, entry.item, tag, entry, note);
}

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
