import type { GraphConfig } from "./config.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import type { GraphEntry, Role } from "./entry.ts";
import { asObject, field, listField, stringField, stringsField } from "./json.ts";

export interface GraphOpenItem {
  path: string;
  kind: "commitment" | "question" | "decision";
  status: string;
  /** The SHA-256 of the record's text, which a guarded write binds to. */
  sha256: string;
  title: string;
  opened: string | null;
  tracked_by: string[];
  roles: Role[];
}

/** The paths of the latest read that was readable, which the empty-read check compares with. */
export interface GraphPrevious {
  owner: string[];
  waiting_on: string[];
}

export type GraphItemsRead =
  | { ok: true; items: GraphOpenItem[]; owner: string[]; waiting_on: string[] }
  | { ok: false; reason: string };

export interface AskState {
  id: string;
  open: boolean;
  state: string;
  selected: string[];
  text: string | null;
}

export type DispatchGet = (path: string) => Promise<{ status: number; body: unknown }>;

export type GraphAsksRead =
  | { ok: true; asks: Map<string, AskState> }
  | { ok: false; reason: string };

/** A record status that still lists it as open (ctx-memory's schema). */
const OPEN_STATUSES = ["open", "deferred", "proposed"];
const KINDS = ["commitment", "question", "decision"];

export class Unreadable extends Error {}

const QUERIES: { role: Role; flag: string }[] = [
  { role: "owner", flag: "--owner" },
  { role: "waiting_on", flag: "--waiting-on" },
];

/** The `data` of a ctx JSON envelope printed by `command`, or null for any other output. */
export function envelopeData(stdout: string, command: string): Record<string, unknown> | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(stdout);
  } catch {
    return null;
  }
  if (field(parsed, "command") !== command) return null;
  return asObject(field(parsed, "data"));
}

function openItemOf(raw: unknown, role: Role): GraphOpenItem {
  const sha256 = field(raw, "sha256");
  if (typeof sha256 !== "string") {
    throw new Unreadable(
      "ctx open gives no sha256: the ctx client or server is older than the content-hash guard"
    );
  }
  const path = stringField(raw, "path");
  const kind = stringField(raw, "kind");
  if (path === "" || !KINDS.includes(kind)) {
    throw new Unreadable(`ctx open gave an item with no path or kind: ${JSON.stringify(raw)}`);
  }
  const opened = field(raw, "opened");
  return {
    path,
    kind: kind as GraphOpenItem["kind"],
    status: stringField(raw, "status"),
    sha256,
    title: stringField(raw, "title"),
    opened: typeof opened === "string" ? opened : null,
    tracked_by: stringsField(raw, "tracked_by"),
    roles: [role],
  };
}

async function readQuery(
  person: string,
  query: { role: Role; flag: string },
  run: RunCtx
): Promise<GraphOpenItem[]> {
  const name = `ctx open ${query.flag}`;
  const r = await run(["--json", "open", query.flag, person], { timeoutMs: CTX_READ_TIMEOUT_MS });
  if (r.timedOut) throw new Unreadable(`${name} ran past ${CTX_READ_TIMEOUT_MS / 1000} s`);
  if (r.code !== 0) throw new Unreadable(`${name} exited ${r.code}`);
  const data = envelopeData(r.stdout, "open");
  if (data === null || !Array.isArray(data.items)) {
    throw new Unreadable(`${name} printed no JSON envelope`);
  }
  return data.items.map((raw) => openItemOf(raw, query.role));
}

/** A record as `ctx record show` gives it: its text, the hash of the text and its frontmatter. */
export interface ShownRecord {
  path: string;
  sha256: string;
  text: string;
  frontmatter: Record<string, unknown>;
}

export async function showRecord(path: string, run: RunCtx): Promise<ShownRecord> {
  const name = `ctx record show ${path}`;
  const r = await run(["--json", "record", "show", path], { timeoutMs: CTX_READ_TIMEOUT_MS });
  if (r.timedOut) throw new Unreadable(`${name} ran past ${CTX_READ_TIMEOUT_MS / 1000} s`);
  if (r.code !== 0) throw new Unreadable(`${name} exited ${r.code}`);
  const data = envelopeData(r.stdout, "record show");
  const frontmatter = asObject(data?.frontmatter);
  if (data === null || frontmatter === null)
    throw new Unreadable(`${name} printed no JSON envelope`);
  return {
    path,
    sha256: stringField(data, "sha256"),
    text: stringField(data, "text"),
    frontmatter,
  };
}

/**
 * An empty answer after a non-empty one is believed only when every record the last read listed
 * now reads as closed: a server whose tree has not loaded, or a client that reached another
 * deployment, also answers an empty list.
 */
async function checkEmpty(
  query: { role: Role; flag: string },
  items: GraphOpenItem[],
  previous: GraphPrevious | null,
  run: RunCtx
): Promise<void> {
  const before = previous?.[query.role] ?? [];
  if (items.length > 0 || before.length === 0) return;
  const lead = `ctx open ${query.flag} read 0 items where it read ${before.length} before, and`;
  for (const path of before) {
    let status: string;
    try {
      status = stringField((await showRecord(path, run)).frontmatter, "status");
    } catch (error) {
      if (error instanceof Unreadable) throw new Unreadable(`${lead} ${error.message}`);
      throw error;
    }
    if (status === "" || OPEN_STATUSES.includes(status)) {
      throw new Unreadable(`${lead} ${path} still reads ${status || "with no status"}`);
    }
  }
}

/** The open records the graph person owns or that wait on them, each listed once with its roles. */
export async function readGraphItems(
  config: GraphConfig,
  run: RunCtx,
  previous: GraphPrevious | null
): Promise<GraphItemsRead> {
  try {
    const byPath = new Map<string, GraphOpenItem>();
    const paths: Record<Role, string[]> = { owner: [], waiting_on: [] };
    for (const query of QUERIES) {
      const items = await readQuery(config.person, query, run);
      await checkEmpty(query, items, previous, run);
      for (const item of items) {
        paths[query.role].push(item.path);
        const known = byPath.get(item.path);
        if (known === undefined) byPath.set(item.path, item);
        else if (!known.roles.includes(query.role)) known.roles.push(query.role);
      }
    }
    return {
      ok: true,
      items: [...byPath.values()],
      owner: paths.owner,
      waiting_on: paths.waiting_on,
    };
  } catch (error) {
    if (error instanceof Unreadable) return { ok: false, reason: error.message };
    throw error;
  }
}

/** The body of a GET that answered 200; any other status is unreadable, never empty. */
export async function getOk(get: DispatchGet, path: string): Promise<unknown> {
  const r = await get(path);
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

function askStateOf(raw: unknown, open: boolean): AskState {
  const answer = field(raw, "answer");
  const text = field(answer, "text");
  return {
    id: String(field(raw, "id")),
    open,
    state: stringField(raw, "state", open ? "open" : "closed"),
    selected: stringsField(answer, "selected"),
    text: typeof text === "string" ? text : null,
  };
}

/** The latest final or reversed entry of each item. */
export function latestFinals(entries: readonly GraphEntry[]): Map<string, GraphEntry> {
  const latest = new Map<string, GraphEntry>();
  for (const entry of entries) {
    if (entry.state !== "final" && entry.state !== "reversed") continue;
    const known = latest.get(entry.item);
    if (known === undefined || entry.at >= known.at) latest.set(entry.item, entry);
  }
  return latest;
}

/**
 * The state of each ask the kind made, latest per item: open while it is on its project's open
 * list, and otherwise read once for its answer. The records project's asks must reach the owner,
 * or an ask of this kind would wait on someone else.
 */
export async function readGraphAsks(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  get: DispatchGet
): Promise<GraphAsksRead> {
  try {
    const assignees = await getOk(get, "/api/v1/settings/project-default-assignees");
    const row = (Array.isArray(assignees) ? assignees : []).find(
      (a) => field(a, "project") === config.recordsProject
    );
    const assignee = stringField(row, "assignee", "nobody");
    if (assignee !== config.ownerEmail) {
      return {
        ok: false,
        reason: `an ask on ${config.recordsProject} reaches ${assignee}, not the owner ${config.ownerEmail}`,
      };
    }

    const kindAsks = new Map<string, string>();
    for (const entry of latestFinals(entries).values()) {
      if (entry.act?.type === "ask" && entry.act.ask_id !== null) {
        kindAsks.set(entry.act.ask_id, entry.act.project);
      }
    }

    const projects = new Set([config.recordsProject, ...kindAsks.values()]);
    const openRows = new Map<string, unknown>();
    for (const project of projects) {
      const body = await getOk(get, `/api/v1/asks/open?project=${project}`);
      for (const ask of listField(body, "asks")) openRows.set(String(field(ask, "id")), ask);
    }

    const asks = new Map<string, AskState>();
    for (const id of kindAsks.keys()) {
      const open = openRows.get(id);
      if (open !== undefined) {
        asks.set(id, askStateOf(open, true));
        continue;
      }
      asks.set(id, askStateOf(field(await getOk(get, `/api/v1/asks/${id}`), "ask"), false));
    }
    return { ok: true, asks };
  } catch (error) {
    if (error instanceof Unreadable) return { ok: false, reason: error.message };
    throw error;
  }
}
