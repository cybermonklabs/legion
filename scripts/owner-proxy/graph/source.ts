import type { GraphConfig } from "./config.ts";
import { CTX_READ_TIMEOUT_MS, type CtxResult, type RunCtx } from "./ctx.ts";
import { type GraphEntry, latestEntries, type Role } from "./entry.ts";
import { asObject, field, isStrings, stringField, stringsField } from "./json.ts";

export interface GraphOpenItem {
  path: string;
  kind: "commitment" | "question" | "decision";
  status: string;
  sha256: string;
  title: string;
  opened: string | null;
  tracked_by: string[];
  roles: Role[];
}

export interface GraphPrevious {
  owner: string[];
  waiting_on: string[];
}

type GraphItemsRead =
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

type GraphAsksRead = { ok: true; asks: Map<string, AskState> } | { ok: false; reason: string };

const OPEN_STATUSES = ["open", "deferred", "proposed"];
const KINDS: readonly GraphOpenItem["kind"][] = ["commitment", "question", "decision"];
const SHA256 = /^[0-9a-f]{64}$/;

function isKind(value: unknown): value is GraphOpenItem["kind"] {
  return KINDS.some((kind) => kind === value);
}

export class Unreadable extends Error {}

const QUERIES: { role: Role; flag: string }[] = [
  { role: "owner", flag: "--owner" },
  { role: "waiting_on", flag: "--waiting-on" },
];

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
  const kind = field(raw, "kind");
  if (path === "" || !isKind(kind)) {
    throw new Unreadable(`ctx open gave an item with no path or kind: ${JSON.stringify(raw)}`);
  }
  if (!SHA256.test(sha256)) {
    throw new Unreadable(`ctx open gave ${path} a sha256 that is not 64 lowercase hex characters`);
  }
  const opened = field(raw, "opened");
  return {
    path,
    kind,
    status: stringField(raw, "status"),
    sha256,
    title: stringField(raw, "title"),
    opened: typeof opened === "string" ? opened : null,
    tracked_by: stringsField(raw, "tracked_by"),
    roles: [role],
  };
}

export function ctxErrorText(stdout: string, stderr: string): string {
  let text = stderr.trim().split("\n")[0] ?? "";
  try {
    const message = stringField(field(JSON.parse(stdout), "error"), "message");
    if (message !== "") text = message;
  } catch {
    if (text === "") text = stdout.trim().split("\n")[0] ?? "";
  }
  return text.trim() === "" ? "" : `: ${text.trim().slice(0, 300)}`;
}

async function ctxData(
  run: RunCtx,
  args: readonly string[],
  command: string,
  name: string
): Promise<Record<string, unknown>> {
  let r: CtxResult;
  try {
    r = await run(["--json", ...args], { timeoutMs: CTX_READ_TIMEOUT_MS });
  } catch (error) {
    throw new Unreadable(
      `${name} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.timedOut) throw new Unreadable(`${name} ran past ${CTX_READ_TIMEOUT_MS / 1000} s`);
  if (r.code !== 0)
    throw new Unreadable(`${name} exited ${r.code}${ctxErrorText(r.stdout, r.stderr)}`);
  const data = envelopeData(r.stdout, command);
  if (data === null) throw new Unreadable(`${name} printed no JSON envelope`);
  return data;
}

async function readQuery(
  person: string,
  query: { role: Role; flag: string },
  run: RunCtx
): Promise<GraphOpenItem[]> {
  const name = `ctx open ${query.flag}`;
  const data = await ctxData(run, ["open", query.flag, person], "open", name);
  if (!Array.isArray(data.items)) throw new Unreadable(`${name} printed no JSON envelope`);
  return data.items.map((raw) => openItemOf(raw, query.role));
}

export interface ShownRecord {
  path: string;
  sha256: string;
  text: string;
  frontmatter: Record<string, unknown>;
}

export async function showRecord(path: string, run: RunCtx): Promise<ShownRecord> {
  const name = `ctx record show ${path}`;
  const data = await ctxData(run, ["record", "show", path], "record show", name);
  const frontmatter = asObject(data.frontmatter);
  const { sha256, text } = data;
  if (frontmatter === null || typeof text !== "string") {
    throw new Unreadable(`${name} printed no JSON envelope`);
  }
  if (typeof sha256 !== "string" || !SHA256.test(sha256)) {
    throw new Unreadable(`${name} gives no sha256 of 64 lowercase hex characters`);
  }
  return { path, sha256, text, frontmatter };
}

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

export async function readGraphItems(
  person: string,
  run: RunCtx,
  previous: GraphPrevious | null
): Promise<GraphItemsRead> {
  try {
    const byPath = new Map<string, GraphOpenItem>();
    const paths: Record<Role, string[]> = { owner: [], waiting_on: [] };
    for (const query of QUERIES) {
      const items = await readQuery(person, query, run);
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

export async function getOk(get: DispatchGet, path: string): Promise<unknown> {
  let r: { status: number; body: unknown };
  try {
    r = await get(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

export async function listOk(get: DispatchGet, path: string, key: string): Promise<unknown[]> {
  const list = field(await getOk(get, path), key);
  if (!Array.isArray(list)) throw new Unreadable(`${path} answered no ${key} list`);
  return list;
}

async function everyRowOk(get: DispatchGet, path: string): Promise<unknown[]> {
  const rows: unknown[] = [];
  for (;;) {
    const page = `${path}&limit=200&offset=${rows.length}`;
    const body = await getOk(get, page);
    const items = field(body, "items");
    const total = field(body, "total");
    if (!Array.isArray(items) || typeof total !== "number") {
      throw new Unreadable(`${page} answered no page of rows`);
    }
    rows.push(...items);
    if (items.length === 0 || rows.length >= total) return rows;
  }
}

const ASK_STATES = ["open", "answered", "resolved"];

function askIdOf(row: unknown, path: string): string {
  const id = field(row, "id");
  if (typeof id !== "string" || id === "") throw new Unreadable(`${path} gave an ask with no id`);
  return id;
}

function askStateOf(raw: unknown, id: string, state: string): AskState {
  const answer = field(raw, "answer");
  const text = field(answer, "text");
  if (
    state === "answered" &&
    (asObject(answer) === null ||
      !isStrings(field(answer, "selected")) ||
      (text !== null && typeof text !== "string"))
  ) {
    throw new Unreadable(`ask ${id} gave no readable answer`);
  }
  return {
    id,
    open: state === "open",
    state,
    selected: stringsField(answer, "selected"),
    text: typeof text === "string" ? text : null,
  };
}

export async function readGraphAsks(
  config: GraphConfig,
  entries: readonly GraphEntry[],
  get: DispatchGet
): Promise<GraphAsksRead> {
  try {
    const settings = await everyRowOk(get, "/api/v2/projects?include=default_assignee");
    const row = settings.find((project) => field(project, "key") === config.recordsProject);
    const assignee = stringField(row, "default_assignee", "nobody");
    if (assignee !== config.ownerEmail) {
      return {
        ok: false,
        reason: `an ask on ${config.recordsProject} reaches ${assignee}, not the owner ${config.ownerEmail}`,
      };
    }

    const kindAsks = new Map<string, string>();
    const finals = latestEntries(entries, (e) => e.state === "final" || e.state === "reversed");
    for (const entry of finals.values()) {
      if (entry.act?.type === "ask" && entry.act.ask_id !== null) {
        kindAsks.set(entry.act.ask_id, entry.act.project);
      }
    }

    const projects = new Set([config.recordsProject, ...kindAsks.values()]);
    const openRows = new Map<string, unknown>();
    for (const project of projects) {
      const path = `/api/v1/asks/open?project=${project}`;
      for (const ask of await listOk(get, path, "asks")) openRows.set(askIdOf(ask, path), ask);
    }

    const asks = new Map<string, AskState>();
    for (const id of kindAsks.keys()) {
      const open = openRows.get(id);
      if (open !== undefined) {
        asks.set(id, askStateOf(open, id, "open"));
        continue;
      }
      const path = `/api/v1/asks/${id}`;
      const ask = field(await getOk(get, path), "ask");
      const state = field(ask, "state");
      if (field(ask, "id") !== id || typeof state !== "string" || !ASK_STATES.includes(state)) {
        throw new Unreadable(`${path} gave no ask ${id} in state open, answered or resolved`);
      }
      asks.set(id, askStateOf(ask, id, state));
    }
    return { ok: true, asks };
  } catch (error) {
    if (error instanceof Unreadable) return { ok: false, reason: error.message };
    throw error;
  }
}
