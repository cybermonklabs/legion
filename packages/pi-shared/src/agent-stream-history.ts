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
  /** Host messages or index entries supplying just the metadata needed to select a page. */
  readonly messages: readonly M[];
  readonly dispatchMessageIdOf?: (message: Body) => string | undefined;
  /** The place a host that places its rows itself gave a message (`AgentStreamPosition`), as it
   *  gives a live one: the walk counts the message there rather than placing it again, and
   *  `restoreHistory`'s `priorTo` compares against it. */
  readonly positionOf?: (message: M) => { readonly at: number } | undefined;
  /** Opens a body reader for one bounded selection, and returns undefined if it becomes stale. */
  readonly withMessageBodies: <T>(
    use: (materialize: MaterializeHistoryMessage<M, Body>) => Promise<T>
  ) => Promise<T | undefined>;
}

export interface AgentStreamHistorySource<M, Body = M> {
  /** Read the attached session's transcript, not a path or session selected by the cursor.
   *  Return undefined if the source is no longer current or cannot be read. */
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
  // An identity can contain a provider id or arbitrary tag. Keep the cursor bounded even then.
  entry.historyTie ??= createHash("sha256").update(entry.key).digest("base64url");
  return entry.historyTie;
}

function tieOf(position: OrderedHistoryEntry | HistoryPosition): string {
  return "key" in position ? historyTie(position) : position.tie;
}

/** The boundary order cannot depend on a live sequence number lost when the ring evicts. */
export function compareHistory(
  left: OrderedHistoryEntry,
  right: OrderedHistoryEntry | HistoryPosition
): number {
  return compareAgentStreamHistoryPosition(left, right, tieOf);
}

/**
 * The conversation's one place rule: a row of time `time` read after the newest row, placed at
 * `newest`, stands at its own time or a millisecond after that row, whichever is later. A row with
 * no time stands a millisecond after the newest row, and the first row with none at 0. Every
 * host's order takes its places from this (`ConversationOrder`), and a host that places its rows
 * itself places them by it too.
 */
export function conversationPlace(newest: number | undefined, time: number | undefined): number {
  if (newest === undefined) return time ?? 0;
  return time === undefined ? newest + 1 : Math.max(time, newest + 1);
}

/**
 * What a row is to the conversation order: `counted`, a row the host writes, under a journal once
 * the journal holds it, which later rows stand after; a `draft`, a row the host writes that its
 * journal does not hold yet, which its commit places; or a `report`, a row the host never writes,
 * which no read of the transcript holds.
 */
export type ConversationRow = "counted" | "draft" | "report";

/** The rows a conversation order does not count, each where it stands now: the ring's, or a walk's
 *  own while it places them again. The order holds no copy of them. */
export interface UncountedRows<T extends OrderedHistoryEntry = OrderedHistoryEntry> {
  readonly drafts: readonly T[];
  readonly reports: readonly T[];
}

/** The row of `rows` that stands highest. Of drafts or of reports it is the one placed last where
 *  that row had no time of its own, since such a row stands after the others of its kind. */
export function placedLast<T extends OrderedHistoryEntry>(rows: readonly T[]): T | undefined {
  let last: T | undefined;
  for (const row of rows) {
    if (last === undefined || row.at > last.at) last = row;
  }
  return last;
}

/**
 * The host's conversation order: one rule, read over rows in the order the session's transcript
 * holds them, which the live ring and every transcript read apply alike, so live frames, replays,
 * pages and a restore give each row one position.
 *
 * A row stands at its own time or a millisecond after the newest row the order counted, whichever
 * is later, and that is its `at`. Oh My Pi stamps a follow-up when it is queued and writes it only
 * when the run would end, after rows stamped later, so the follow-up stands after them. Two rows
 * written in one millisecond stand a millisecond apart, so a reader that sorts by `at` alone draws
 * them in the order the session wrote them and has no tie to break by digest. A row's key, and so
 * its frame's id and tie, never changes; only its place does. A row the order already holds as its
 * newest keeps the place it was counted at rather than moving past itself.
 *
 * A row the order does not count shares its place with no counted row. A draft stands after the
 * drafts before it too, and a counted row placed at or before a draft moves it, and each draft
 * after it, up to stand after that row and after one another: the place its commit would give it
 * then, since the journal writes it after that row. A report stands within the millisecond before
 * the place a row of its time would take, after the reports already there. Oh My Pi, the one host
 * that records reports, places its rows at whole milliseconds, and claude-envoy, whose rows can
 * stand within one, records none, so a report shares a place with no row and moves no row a page
 * places.
 *
 * `first` is the first row the order counted. claude-envoy records live messages before its
 * restore has walked the transcript, so until then the live order rests on those messages alone,
 * and a page that reads the transcript starts its own order again at that row (the publisher's
 * `restartAt`). Once a walk from the transcript's first message has been taken up (`adopt`),
 * `first` is the transcript's first row, and starting again there changes nothing.
 */
export class ConversationOrder {
  #newest: OrderedHistoryEntry | undefined;
  #first: string | undefined;

  get first(): string | undefined {
    return this.#first;
  }

  /** Where a counted row of `time`, undefined for none, would stand now; row `key`, where the
   *  order holds it as its newest, stands where it was counted. */
  next(time: number | undefined, key?: string): number {
    const newest = this.#newest;
    return newest !== undefined && newest.key === key
      ? newest.at
      : conversationPlace(newest?.at, time);
  }

  /** Where row `key` of `kind` and `time`, undefined for none, would stand now beside `uncounted`,
   *  the rows the order does not count. */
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
    // The reports before one place stand a half, a third, a quarter… of a millisecond before it:
    // the next after the one `gap` before the place stands `gap / (1 + gap)` before it.
    let gap: number | undefined;
    for (const report of uncounted.reports) {
      const before = place - report.at;
      if (before > 0 && before < 1 && (gap === undefined || before < gap)) gap = before;
    }
    return gap === undefined ? place - 1 / 2 : place - gap / (1 + gap);
  }

  /** A counted row takes `entry`'s place: the order counts it there, and each of `drafts` but the
   *  row itself that stands at or after that place moves up to stand after it and after one
   *  another. Returns each draft that moved, with its new place. */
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

  /** Count a row whose position a copy already holds, such as the ring's. */
  count(entry: OrderedHistoryEntry): void {
    this.#first ??= entry.key;
    if (this.#newest === undefined || compareHistory(entry, this.#newest) > 0) this.#newest = entry;
  }

  /** Take up where a restore's walk of the transcript ended: its first row, if it counted one,
   *  and its newest, if that is newer. */
  adopt(walk: ConversationOrder): void {
    if (walk.#first !== undefined) this.#first = walk.#first;
    if (walk.#newest !== undefined) this.count(walk.#newest);
  }

  /** Start again with nothing counted. */
  reset(): void {
    this.#newest = undefined;
    this.#first = undefined;
  }
}

/** The newest `historyMessages` of `entries` by position, oldest first, and whether any did not fit. */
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

/** Insert into the bounded newest-first selection. Return true if a distinct key did not fit. */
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

/** The mark an adapter's own cursor body starts with (`adapterCursor`), which no conversation
 *  cursor's body does. */
const ADAPTER_CURSOR_MARK = "!";

/** The mark an image piece's cursor body starts with (`imageCursor`). */
const IMAGE_CURSOR_MARK = "~";

/** The most digits an image cursor's offset can take, so every later piece's cursor fits when the
 *  first does. */
const IMAGE_OFFSET_ROOM = String(Number.MAX_SAFE_INTEGER);

/** The signed body of `before`, or undefined for a cursor this secret did not sign. */
function signedBody(secret: Uint8Array, before: string): string | undefined {
  if (before.length > AGENT_STREAM_HISTORY_CURSOR_BYTES) return undefined;
  const end = before.lastIndexOf(".");
  if (end === -1) return undefined;
  const body = before.slice(0, end);
  // Compare the original spelling, not decoded base64url, which accepts noncanonical encodings.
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

/**
 * A cursor for a page the runtime's adapter answers itself, such as a subagent's own transcript or
 * an image's bytes: `body` signed, so a request can name only a cursor this process handed out,
 * and never a path or an id the adapter did not mint. Undefined when the cursor would pass the
 * contract's bound.
 */
export function adapterCursor(secret: Uint8Array, body: string): string | undefined {
  const marked = `${ADAPTER_CURSOR_MARK}${body}`;
  const cursor = `${marked}.${signHistory(secret, marked)}`;
  return encoder.encode(cursor).length <= AGENT_STREAM_HISTORY_CURSOR_BYTES ? cursor : undefined;
}

/** The body `adapterCursor` signed into `before`, or undefined for any other cursor. */
export function readAdapterCursor(secret: Uint8Array, before: string): string | undefined {
  const body = signedBody(secret, before);
  return body?.startsWith(ADAPTER_CURSOR_MARK) ? body.slice(ADAPTER_CURSOR_MARK.length) : undefined;
}

function signedCursor(secret: Uint8Array, body: string): string {
  return `${body}.${signHistory(secret, body)}`;
}

/**
 * A cursor for the piece at `offset` of the image the adapter names `locator`: signed, so a
 * request can name only an image this process listed. Undefined when the cursor of some later
 * piece of the same image would pass the contract's bound, so an image is never cut short at a
 * piece whose cursor could not be made.
 */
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

/** The image and offset `imageCursor` signed into `before`, or undefined for any other cursor. */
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

/** The UTF-8 bytes `value` serialises to, which is what NATS measures. */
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

/** Frames enter newest first, with the fixed replay tail paid for before any message. */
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

/** Keep a single large message pageable even if its individually capped parts together exceed
 *  the array budget. Replay and live frames keep their existing behavior. */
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
  // `emptyBytes` already includes the part brackets; the budget's two brackets are for frames.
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

/** A row of a transcript a page index holds (`TranscriptRows`): its slot, the place its first
 *  record took, and where the source's array holds its last record, which a page reads when it
 *  draws the row, since a source can replace a record in place with the row's newer words. */
export interface TranscriptRow extends OrderedHistoryEntry {
  at: number;
  position: number;
}

/** The first of `rows`, which stand in place order, at or after `position`. */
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

/** The rows of a transcript, each slot once, in place order, from one walk of an array of
 *  messages a source handed, and the rows of them a page reads (`page`). */
export class TranscriptRows {
  readonly #rows: TranscriptRow[] = [];
  readonly #bySlot = new Map<string, TranscriptRow>();
  /** Whether `#rows` holds a row out of place order, which a page sorts before it reads them. */
  #unsorted = false;

  /** Keeps the record of slot `key` at `position` of the array, placed at `at`. A slot already
   *  held keeps the place its first record took, and reads its last record. */
  add(key: string, at: number, position: number): void {
    const held = this.#bySlot.get(key);
    if (held !== undefined) {
      held.position = position;
      return;
    }
    const row: TranscriptRow = { at, key, position };
    const last = this.#rows.at(-1);
    if (last !== undefined && compareHistory(last, row) > 0) this.#unsorted = true;
    this.#rows.push(row);
    this.#bySlot.set(key, row);
  }

  /** Moves slot `key`'s row, where one is held, to `at`. */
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

  row(key: string): TranscriptRow | undefined {
    return this.#bySlot.get(key);
  }

  /** The rows a page before `boundary` reads, of slots `held` does not hold: the first at or after
   *  `boundary`, which tells the page whether its boundary still stands (`selectHistoryPage`), and
   *  the `historyMessages` + 1 newest before it, so the page knows whether rows stand before the
   *  ones it keeps. */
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
  project: (entry: T) => AgentStreamFrame | Promise<AgentStreamFrame | undefined>
): Promise<AgentStreamHistoryPage | undefined> {
  const kept = new HistoryFrames();
  for (const entry of selection.candidates) {
    const projected = project(entry);
    const body = projected instanceof Promise ? await projected : projected;
    if (body === undefined) return undefined;
    const { frame, bytes } = fitHistoryFrame(body);
    // An unrepresentable identity cannot be shortened without changing the frame's key. Step
    // past it, so a page cut never returns the same cursor and attempts this row forever.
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
