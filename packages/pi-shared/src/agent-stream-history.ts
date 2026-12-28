import { createHash, createHmac, timingSafeEqual } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  compareAgentStreamHistoryPosition,
} from "@legion/contracts";

type MaterializeHistoryMessage<M, Body> = (message: M) => Promise<Body>;

export interface AgentStreamHistoryRead<M, Body = M> {
  readonly messages: readonly M[];
  readonly dispatchMessageIdOf?: (message: Body) => string | undefined;
  readonly positionOf?: (message: M) => { readonly at: number } | undefined;
  readonly withMessageBodies: <T>(
    use: (materialize: MaterializeHistoryMessage<M, Body>) => Promise<T>
  ) => Promise<T | undefined>;
}

export interface AgentStreamHistorySource<M, Body = M> {
  readonly read: () =>
    | AgentStreamHistoryRead<M, Body>
    | undefined
    | Promise<AgentStreamHistoryRead<M, Body> | undefined>;
}

export interface OrderedHistoryEntry {
  readonly key: string;
  readonly at: number;
  historyTie?: string;
}

export interface TranscriptEntry<M> extends OrderedHistoryEntry {
  readonly raw: M;
}

interface HistoryPosition {
  readonly at: number;
  readonly tie: string;
}

export type HistoryBoundary = HistoryPosition | "tail";

export function historyTie(entry: OrderedHistoryEntry): string {
  entry.historyTie ??= createHash("sha256").update(entry.key).digest("base64url");
  return entry.historyTie;
}

function tieOf(position: OrderedHistoryEntry | HistoryPosition): string {
  return "key" in position ? historyTie(position) : position.tie;
}

export function compareHistory(
  left: OrderedHistoryEntry,
  right: OrderedHistoryEntry | HistoryPosition
): number {
  return compareAgentStreamHistoryPosition(left, right, tieOf);
}

export function conversationPlace(newest: number | undefined, time: number | undefined): number {
  if (newest === undefined) return time ?? 0;
  return time === undefined ? newest + 1 : Math.max(time, newest + 1);
}

export type ConversationRow = "counted" | "draft" | "report";

export interface UncountedRows<T extends OrderedHistoryEntry = OrderedHistoryEntry> {
  readonly drafts: readonly T[];
  readonly reports: readonly T[];
}

export function placedLast<T extends OrderedHistoryEntry>(rows: readonly T[]): T | undefined {
  let last: T | undefined;
  for (const row of rows) {
    if (last === undefined || row.at > last.at) last = row;
  }
  return last;
}

export class ConversationOrder {
  #newest: OrderedHistoryEntry | undefined;
  #first: string | undefined;

  get first(): string | undefined {
    return this.#first;
  }

  next(time: number | undefined, key?: string): number {
    const newest = this.#newest;
    return newest !== undefined && newest.key === key
      ? newest.at
      : conversationPlace(newest?.at, time);
  }

  place(
    kind: ConversationRow,
    time: number | undefined,
    key: string | undefined,
    uncounted: UncountedRows
  ): number {
    if (kind === "counted") return this.next(time, key);
    const newest = this.#newest?.at;
    const drafts = placedLast(uncounted.drafts)?.at;
    const place = conversationPlace(
      drafts === undefined || (newest !== undefined && newest >= drafts) ? newest : drafts,
      time
    );
    if (kind === "draft") return place;
    let gap: number | undefined;
    for (const report of uncounted.reports) {
      const before = place - report.at;
      if (before > 0 && before < 1 && (gap === undefined || before < gap)) gap = before;
    }
    return gap === undefined ? place - 1 / 2 : place - gap / (1 + gap);
  }

  take<T extends OrderedHistoryEntry>(
    entry: OrderedHistoryEntry,
    drafts: readonly T[]
  ): { readonly at: number; readonly draft: T }[] {
    this.count(entry);
    const moved: { readonly at: number; readonly draft: T }[] = [];
    let before = entry.at;
    const after = drafts.filter((draft) => draft.key !== entry.key && draft.at >= entry.at);
    for (const draft of after.sort((left, right) => left.at - right.at)) {
      const at = Math.max(draft.at, before + 1);
      before = at;
      if (at !== draft.at) moved.push({ at, draft });
    }
    return moved;
  }

  count(entry: OrderedHistoryEntry): void {
    this.#first ??= entry.key;
    if (this.#newest === undefined || compareHistory(entry, this.#newest) > 0) this.#newest = entry;
  }

  adopt(walk: ConversationOrder): void {
    if (walk.#first !== undefined) this.#first = walk.#first;
    if (walk.#newest !== undefined) this.count(walk.#newest);
  }

  reset(): void {
    this.#newest = undefined;
    this.#first = undefined;
  }
}

export function selectRestoreTail<T extends OrderedHistoryEntry>(
  entries: Iterable<T>
): { evicted: boolean; latest: T[] } {
  const latest: T[] = [];
  let evicted = false;
  for (const entry of entries) {
    if (keepNewestHistoryEntry(latest, entry)) evicted = true;
  }
  return { evicted, latest: latest.reverse() };
}

function keepNewestHistoryEntry<T extends OrderedHistoryEntry>(entries: T[], entry: T): boolean {
  const last = entries.at(-1);
  if (
    entries.length === AGENT_STREAM_LIMITS.historyMessages &&
    last !== undefined &&
    compareHistory(last, entry) > 0
  ) {
    return true;
  }
  const duplicate = entries.findIndex((candidate) => candidate.key === entry.key);
  if (duplicate !== -1) entries.splice(duplicate, 1);
  let low = 0;
  let high = entries.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    const candidate = entries[mid];
    if (candidate !== undefined && compareHistory(candidate, entry) > 0) low = mid + 1;
    else high = mid;
  }
  entries.splice(low, 0, entry);
  if (entries.length <= AGENT_STREAM_LIMITS.historyMessages) return false;
  entries.pop();
  return true;
}

function signHistory(secret: Uint8Array, body: string): string {
  return createHmac("sha256", secret).update(body).digest("base64url");
}

export function historyCursor(secret: Uint8Array, entry: OrderedHistoryEntry | undefined): string {
  const body = entry === undefined ? "tail" : `${entry.at}:${historyTie(entry)}`;
  return `${body}.${signHistory(secret, body)}`;
}

const ADAPTER_CURSOR_MARK = "!";

const IMAGE_CURSOR_MARK = "~";

const IMAGE_OFFSET_ROOM = String(Number.MAX_SAFE_INTEGER);

function signedBody(secret: Uint8Array, before: string): string | undefined {
  if (before.length > AGENT_STREAM_HISTORY_CURSOR_BYTES) return undefined;
  const end = before.lastIndexOf(".");
  if (end === -1) return undefined;
  const body = before.slice(0, end);
  const expected = Buffer.from(signHistory(secret, body));
  const received = Buffer.from(before.slice(end + 1));
  if (expected.length !== received.length || !timingSafeEqual(expected, received)) return undefined;
  return body;
}

export function readHistoryCursor(secret: Uint8Array, before: string): HistoryBoundary | undefined {
  const body = signedBody(secret, before);
  if (
    body === undefined ||
    body.startsWith(ADAPTER_CURSOR_MARK) ||
    body.startsWith(IMAGE_CURSOR_MARK)
  ) {
    return undefined;
  }
  if (body === "tail") return body;
  const separator = body.indexOf(":");
  return { at: Number(body.slice(0, separator)), tie: body.slice(separator + 1) };
}

export function adapterCursor(secret: Uint8Array, body: string): string | undefined {
  const marked = `${ADAPTER_CURSOR_MARK}${body}`;
  const cursor = `${marked}.${signHistory(secret, marked)}`;
  return encoder.encode(cursor).length <= AGENT_STREAM_HISTORY_CURSOR_BYTES ? cursor : undefined;
}

export function readAdapterCursor(secret: Uint8Array, before: string): string | undefined {
  const body = signedBody(secret, before);
  return body?.startsWith(ADAPTER_CURSOR_MARK) ? body.slice(ADAPTER_CURSOR_MARK.length) : undefined;
}

function signedCursor(secret: Uint8Array, body: string): string {
  return `${body}.${signHistory(secret, body)}`;
}

export function imageCursor(
  secret: Uint8Array,
  locator: string,
  offset: number
): string | undefined {
  const widest = `${IMAGE_CURSOR_MARK}${IMAGE_OFFSET_ROOM}:${locator}`;
  if (encoder.encode(signedCursor(secret, widest)).length > AGENT_STREAM_HISTORY_CURSOR_BYTES) {
    return undefined;
  }
  return signedCursor(secret, `${IMAGE_CURSOR_MARK}${offset}:${locator}`);
}

export function readImageCursor(
  secret: Uint8Array,
  before: string
): { readonly locator: string; readonly offset: number } | undefined {
  const body = signedBody(secret, before);
  if (!body?.startsWith(IMAGE_CURSOR_MARK)) return undefined;
  const separator = body.indexOf(":");
  const offset = Number(body.slice(IMAGE_CURSOR_MARK.length, separator));
  return separator === -1 || !Number.isSafeInteger(offset) || offset < 0
    ? undefined
    : { locator: body.slice(separator + 1), offset };
}

const encoder = new TextEncoder();
export const JSON_ARRAY_BYTES = 2;
export const MAX_HISTORY_FRAME_BYTES = AGENT_STREAM_LIMITS.historyBytes - JSON_ARRAY_BYTES;

export function jsonBytes(value: unknown): number {
  return encoder.encode(JSON.stringify(value)).length;
}

class JsonArrayBudget {
  readonly #limit: number;
  #bytes = JSON_ARRAY_BYTES;
  #separator = 0;

  constructor(limit: number) {
    this.#limit = limit;
  }

  get bytes(): number {
    return this.#bytes;
  }

  get remaining(): number {
    return this.#limit - this.#bytes - this.#separator;
  }

  charge(bytes: number): void {
    this.#bytes += bytes + this.#separator;
    this.#separator = 1;
  }

  tryAdd(bytes: number): boolean {
    if (this.#bytes + this.#separator + bytes > this.#limit) return false;
    this.charge(bytes);
    return true;
  }
}

export class HistoryFrames {
  readonly #budget = new JsonArrayBudget(AGENT_STREAM_LIMITS.historyBytes);
  readonly #frames: AgentStreamFrame[] = [];
  readonly #tail: readonly AgentStreamFrame[] | undefined;
  first: OrderedHistoryEntry | undefined;
  cut = false;

  constructor(tail?: readonly AgentStreamFrame[]) {
    this.#tail = tail;
    if (tail !== undefined) {
      for (const frame of tail) this.#budget.charge(jsonBytes(frame));
    }
  }

  get remainingFrameBytes(): number | undefined {
    return this.#frames.length === 0 ? undefined : this.#budget.remaining;
  }

  tryAdd(entry: OrderedHistoryEntry, frame: AgentStreamFrame, bytes = jsonBytes(frame)): boolean {
    if (!this.#budget.tryAdd(bytes)) {
      this.cut = true;
      return false;
    }
    this.#frames.push(frame);
    this.first = entry;
    return true;
  }

  finish(): AgentStreamFrame[] {
    this.#frames.reverse();
    if (this.#tail !== undefined) this.#frames.push(...this.#tail);
    return this.#frames;
  }
}

export function fitHistoryFrame(frame: AgentStreamFrame): {
  frame: AgentStreamFrame;
  bytes: number;
} {
  const bytes = jsonBytes(frame);
  if (bytes <= MAX_HISTORY_FRAME_BYTES || frame.kind !== "message") {
    return { frame, bytes };
  }
  const marker = { type: "text", text: AGENT_STREAM_TRUNCATION_SUFFIX } as const;
  const parts: AgentStreamPart[] = [];
  const clipped = { ...frame, message: { ...frame.message, parts } };
  const emptyBytes = jsonBytes(clipped);
  const budget = new JsonArrayBudget(AGENT_STREAM_LIMITS.historyBytes - emptyBytes);
  budget.charge(jsonBytes(marker));
  for (const part of frame.message.parts) {
    if (!budget.tryAdd(jsonBytes(part))) break;
    parts.push(part);
  }
  parts.push(marker);
  return { frame: clipped, bytes: emptyBytes + budget.bytes - JSON_ARRAY_BYTES };
}

interface HistorySelection<T> {
  readonly candidates: readonly T[];
  readonly more: boolean;
}

export function selectHistoryPage<T extends OrderedHistoryEntry>(
  entries: Iterable<T>,
  boundary: HistoryBoundary
): HistorySelection<T> | undefined {
  const candidates: T[] = [];
  let more = false;
  let found = boundary === "tail";
  for (const entry of entries) {
    if (boundary !== "tail") {
      const order = compareHistory(entry, boundary);
      if (order === 0) found = true;
      if (order >= 0) continue;
    }
    if (keepNewestHistoryEntry(candidates, entry)) more = true;
  }
  return found ? { candidates, more } : undefined;
}

export interface TranscriptRow extends OrderedHistoryEntry {
  at: number;
  position: number;
}

function firstAtOrAfter(
  rows: readonly OrderedHistoryEntry[],
  position: OrderedHistoryEntry | HistoryPosition
): number {
  let low = 0;
  let high = rows.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    const row = rows[mid];
    if (row !== undefined && compareHistory(row, position) < 0) low = mid + 1;
    else high = mid;
  }
  return low;
}

export class TranscriptRows {
  readonly #rows: TranscriptRow[] = [];
  readonly #bySlot = new Map<string, TranscriptRow>();
  #unsorted = false;

  add(key: string, at: number, position: number, tie?: string): TranscriptRow {
    const held = this.#bySlot.get(key);
    if (held !== undefined) {
      held.position = position;
      return held;
    }
    const row: TranscriptRow = { at, key, position, ...(tie !== undefined && { historyTie: tie }) };
    const last = this.#rows.at(-1);
    if (last !== undefined && compareHistory(last, row) > 0) this.#unsorted = true;
    this.#rows.push(row);
    this.#bySlot.set(key, row);
    return row;
  }

  move(key: string, at: number): void {
    const row = this.#bySlot.get(key);
    if (row === undefined || row.at === at) return;
    if (this.#unsorted) {
      row.at = at;
      return;
    }
    this.#rows.splice(firstAtOrAfter(this.#rows, row), 1);
    row.at = at;
    this.#rows.splice(firstAtOrAfter(this.#rows, row), 0, row);
  }

  page(boundary: HistoryBoundary, held: { has(key: string): boolean }): TranscriptRow[] {
    if (this.#unsorted) {
      this.#rows.sort(compareHistory);
      this.#unsorted = false;
    }
    const rows = this.#rows;
    const end = boundary === "tail" ? rows.length : firstAtOrAfter(rows, boundary);
    const page: TranscriptRow[] = [];
    const edge = rows[end];
    if (edge !== undefined && !held.has(edge.key)) page.push(edge);
    const limit = page.length + AGENT_STREAM_LIMITS.historyMessages + 1;
    for (let index = end - 1; index >= 0 && page.length < limit; index -= 1) {
      const row = rows[index];
      if (row !== undefined && !held.has(row.key)) page.push(row);
    }
    return page;
  }
}

export async function buildHistoryPage<T extends OrderedHistoryEntry>(
  sessionID: string,
  secret: Uint8Array,
  selection: HistorySelection<T>,
  project: (
    entry: T,
    remainingFrameBytes: number | undefined
  ) => AgentStreamFrame | null | undefined | Promise<AgentStreamFrame | null | undefined>
): Promise<AgentStreamHistoryPage | undefined> {
  const kept = new HistoryFrames();
  for (const entry of selection.candidates) {
    const projected = project(entry, kept.remainingFrameBytes);
    const body = projected instanceof Promise ? await projected : projected;
    if (body === undefined) return undefined;
    if (body === null) {
      kept.cut = true;
      break;
    }
    const { frame, bytes } = fitHistoryFrame(body);
    if (bytes > MAX_HISTORY_FRAME_BYTES) {
      kept.first = entry;
      continue;
    }
    if (!kept.tryAdd(entry, frame, bytes)) break;
  }
  return {
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
    frames: kept.finish(),
    ...((selection.more || kept.cut) && { earlier: historyCursor(secret, kept.first) }),
  };
}
