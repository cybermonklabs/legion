import { createHash, randomBytes } from "node:crypto";
import { isDeepStrictEqual } from "node:util";
import { KINDS, PROJECT_KEY } from "./config.ts";
import { markedEntry } from "./entry-format.ts";
import type { InstructionSeal } from "./instruction-seal.ts";
import { asObject } from "./json.ts";

type Revision = string | number | null | Record<string, unknown>;

export function hashVerdict(verdict: object): string {
  return createHash("sha256").update(JSON.stringify(verdict)).digest("hex");
}

export interface ProxyEntry extends Record<string, unknown>, InstructionSeal {
  type: string;
  kind: string;
  id: string;
  at: string;
  session: string;
  actor: string;
  item?: string;
  project?: string;
  revision?: Revision;
  mode?: "off" | "shadow" | "decide";
  state?: string;
  arrived?: string | null;
  observed_at?: string;
  source_observed_at?: string;
  observation_source?: string;
}

const itemTypes = [
  "found",
  "sample_draw",
  "slot_free",
  "judging",
  "verdict_before",
  "verdict",
  "owner_wait",
  "retry",
  "intent",
  "sending",
  "sent",
  "confirmed",
  "unknown",
  "cancelled",
  "stale_caught",
  "next_due",
  "followed",
  "owner_answer",
  "decision_observed",
  "deployment_pending",
  "follow_claim",
];
const proxyTypes = [
  "start",
  "stop",
  "ledger_switch",
  "cursor",
  "wake",
  "report",
  "grant_status",
  "grant_request",
  "principle_line",
  "principle_retired",
  "principle_file_change",
  "principle_file_restored",
  "principle_target",
  "principle_update",
  "learning_skipped",
  "learning_attribution",
  "learning_source",
  "learning_day",
  "learning_batch",
  "learning_proposal",
  "learning_edit",
  "learning_draft_decision",
  "learning_spec_notice_plan",
  "learning_spec_followup",
  "mode_hold",
  "mode_hold_cleared",
  "round",
  "shadow_report",
  "handled",
  "event_wait",
  "source_read",
  "cover_cutoff",
  "daily_report",
  "daily_review",
  "review_comment",
  "review_comment_done",
  "review_unreviewed",
  "review_withdrawn",
  "review_repaired",
  "review_repair_attempt",
  "mode_hold_ask",
  "mode_hold_notice",
];
const registered = new Map<string, (entry: ProxyEntry) => Record<string, unknown> | undefined>();
const ulid = /^[0-7][0-9A-HJKMNP-TV-Z]{25}$/;

export function registerEntryType(
  type: string,
  parse: (entry: ProxyEntry) => Record<string, unknown> | undefined
): void {
  if (registered.has(type)) throw new Error(`Entry type already registered: ${type}`);
  registered.set(type, parse);
}

function text(value: unknown, field: string): string {
  if (typeof value !== "string" || !value.trim()) throw new Error(`entry.${field} needs text`);
  return value;
}

export function utcTime(value: unknown, field: string): string {
  const raw = text(value, field);
  const time = new Date(raw);
  if (
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(raw) ||
    Number.isNaN(time.valueOf()) ||
    time.toISOString().slice(0, 19) !== raw.slice(0, 19)
  ) {
    throw new Error(`entry.${field} needs a valid UTC timestamp`);
  }
  return raw;
}

export function parseEntry(value: unknown): ProxyEntry {
  const raw = asObject(value);
  if (!raw) throw new Error("An entry needs a JSON object");
  if (!isDeepStrictEqual(raw, JSON.parse(JSON.stringify(raw))))
    throw new Error("An entry must contain JSON values");
  const type = text(raw.type, "type");
  const validator = registered.get(type);
  const itemType = itemTypes.includes(type);
  if (!itemType && !proxyTypes.includes(type) && !validator)
    throw new Error(`Unknown entry type: ${type}`);
  const kind = text(raw.kind, "kind");
  if (!/^[a-z][a-z0-9_]*$/.test(kind)) throw new Error("Invalid entry.kind");
  const id = text(raw.id, "id");
  if (!ulid.test(id)) throw new Error("entry.id needs a ULID");
  const at = utcTime(raw.at, "at");
  const session = text(raw.session, "session");
  const actor = text(raw.actor, "actor");
  if (raw.project !== undefined) text(raw.project, "project");
  if (raw.arrived === null) {
    utcTime(raw.observed_at, "observed_at");
    text(raw.observation_source, "observation_source");
  } else if (raw.arrived !== undefined) utcTime(raw.arrived, "arrived");
  if (raw.state !== undefined) text(raw.state, "state");
  if (
    raw.instructions_revision !== undefined &&
    (typeof raw.instructions_revision !== "string" ||
      !/^[0-9a-f]{64}$/.test(raw.instructions_revision))
  )
    throw new Error("entry.instructions_revision needs a SHA-256 digest");
  if (type === "cover_cutoff") {
    if (!KINDS.some((candidate) => candidate === kind))
      throw new Error("entry.kind needs a manual cover kind");
    if (actor !== "manual_cover") throw new Error("entry.actor needs manual_cover");
    if (raw.item !== undefined) throw new Error("cover_cutoff must have no entry.item");
    if (typeof raw.project === "string" && !PROJECT_KEY.test(raw.project))
      throw new Error("entry.project needs a Dispatch project key");
    const retained = raw.retained_projects;
    if (
      retained !== undefined &&
      (raw.project !== undefined ||
        !Array.isArray(retained) ||
        !retained.every((key) => typeof key === "string" && PROJECT_KEY.test(key)))
    ) {
      throw new Error(
        "entry.retained_projects needs a list of Dispatch project keys at owner scope"
      );
    }
  }
  if (itemType || raw.item !== undefined) {
    const item = text(raw.item, "item");
    if (!/^dispatch:\/\/|^https:\/\/github\.com\//i.test(item))
      throw new Error("entry.item needs a Dispatch or GitHub reference");
    if (
      raw.revision !== null &&
      typeof raw.revision !== "string" &&
      typeof raw.revision !== "number" &&
      !asObject(raw.revision)
    ) {
      throw new Error("entry.revision needs a source revision");
    }
    if (raw.mode !== "shadow" && raw.mode !== "decide")
      throw new Error("Item entry.mode needs shadow or decide");
  }
  if (raw.source_observed_at !== undefined) utcTime(raw.source_observed_at, "source_observed_at");
  if (type === "sample_draw") {
    const { rate, sampled } = raw;
    if (typeof rate !== "number" || !(rate >= 0 && rate <= 1))
      throw new Error("entry.rate must be in [0, 1]");
    if (typeof sampled !== "boolean") throw new Error("entry.sampled needs a boolean");
  }
  if (type === "verdict_before" || (type === "verdict" && raw.verdict_before !== undefined)) {
    const verdict = asObject(raw.verdict_before);
    if (!verdict || raw.verdict_before_hash !== hashVerdict(verdict)) {
      throw new Error("entry.verdict_before_hash must match the first verdict");
    }
  }
  if (type === "verdict" && !["act", "hold", "cannot_judge"].includes(String(raw.verdict))) {
    throw new Error("entry.verdict needs act, hold or cannot_judge");
  }
  const entry = { ...raw, type, kind, id, at, session, actor } as ProxyEntry;
  return { ...entry, ...validator?.(entry), type, kind, id, at, session, actor };
}

export function newEntry(fields: Record<string, unknown>): ProxyEntry {
  const supplied = Object.fromEntries(
    Object.entries(fields).filter(([, value]) => value !== undefined)
  );
  const now = new Date();
  const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
  let value = (BigInt(now.valueOf()) << 80n) | BigInt(`0x${randomBytes(10).toString("hex")}`);
  let id = "";
  for (let index = 0; index < 26; index++) {
    id = alphabet[Number(value & 31n)] + id;
    value >>= 5n;
  }
  return parseEntry({ id, at: now.toISOString(), ...supplied });
}

export function graphRecordFormat(value: unknown): "legacy" | "typed" | undefined {
  const raw = asObject(value);
  if (raw?.kind === "graph_items") return raw.type === undefined ? "legacy" : "typed";
}

export function entrySection(entry: ProxyEntry): string {
  return entry.item === undefined ? "proxy" : entry.kind;
}

export function renderEntry(entry: ProxyEntry): string {
  const summary = entry.item ?? entry.type;
  return markedEntry(entrySection(entry), summary, entry.type, entry);
}
