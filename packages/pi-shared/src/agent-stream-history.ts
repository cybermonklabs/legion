import { createHash, createHmac, timingSafeEqual } from "node:crypto";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_REPLY_MAX_BYTES,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  type AgentStreamReplay,
  compareAgentStreamHistoryPosition,
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import type { DescribedFrame, FrameResult } from "./agent-stream-render";
import { LoopSlice } from "./loop-slice";

const INDEX_ROW_BYTES = 320;
const TRANSCRIPT_INDEX_KEY_CHARS = 43;

type MaterializeHistoryMessage<M, Body> = (message: M) => Promise<Body>;

export interface AgentStreamHistoryRead<M, Body = M> {
  readonly messages: readonly M[];
  readonly dispatchMessageIdOf?: (message: Body) => string | undefined;
  readonly positionOf?: (message: M) => { readonly at: number } | undefined;
  readonly transcriptSources?: () => TranscriptSources;
  readonly withMessageBodies: <T>(
    use: (materialize: MaterializeHistoryMessage<M, Body>) => Promise<T>,
    candidates?: readonly M[]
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
  readonly indexKey?: string | undefined;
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
  left: OrderedHistoryEntry | HistoryPosition,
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
    const key = Buffer.from(entry.key, "utf16le").toString("utf16le");
    this.#first ??= key;
    if (this.#newest === undefined || compareHistory(entry, this.#newest) > 0) {
      this.#newest = {
        key,
        at: entry.at,
        ...(entry.historyTie !== undefined && { historyTie: entry.historyTie }),
      };
    }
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

function keepNewestHistoryEntry<T extends OrderedHistoryEntry | HistoryPosition>(
  entries: T[],
  entry: T
): boolean {
  const last = entries.at(-1);
  if (
    entries.length === AGENT_STREAM_LIMITS.historyMessages &&
    last !== undefined &&
    compareHistory(last, entry) > 0
  ) {
    return true;
  }
  const duplicate = entries.findIndex((candidate) => tieOf(candidate) === tieOf(entry));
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

export function signedCursor(secret: Uint8Array, body: string): string {
  return `${body}.${signHistory(secret, body)}`;
}

export function signedCursorBody(secret: Uint8Array, before: string): string | undefined {
  if (before.length > AGENT_STREAM_HISTORY_CURSOR_BYTES) return undefined;
  const end = before.lastIndexOf(".");
  if (end === -1) return undefined;
  const body = before.slice(0, end);
  const expected = Buffer.from(signHistory(secret, body));
  const received = Buffer.from(before.slice(end + 1));
  return expected.length === received.length && timingSafeEqual(expected, received)
    ? body
    : undefined;
}

export function historyCursor(
  secret: Uint8Array,
  entry: OrderedHistoryEntry | HistoryPosition | undefined
): string {
  return signedCursor(secret, entry === undefined ? "tail" : `${entry.at}:${tieOf(entry)}`);
}

export function readHistoryCursor(secret: Uint8Array, before: string): HistoryBoundary | undefined {
  const body = signedCursorBody(secret, before);
  if (body === undefined) return undefined;
  if (body === "tail") return body;
  const separator = body.indexOf(":");
  return { at: Number(body.slice(0, separator)), tie: body.slice(separator + 1) };
}

const encoder = new TextEncoder();
export const JSON_ARRAY_BYTES = 2;

export function jsonBytes(value: unknown): number {
  return encoder.encode(JSON.stringify(value)).length;
}

type AgentStreamReply = AgentStreamHistoryPage | AgentStreamReplay;

export function sealAgentStreamReply(
  answer: AgentStreamReply,
  trim?: (keepLast: boolean) => AgentStreamReply | undefined,
  limit = AGENT_STREAM_REPLY_MAX_BYTES
): string | undefined {
  const measured = new WeakMap<object, number>();
  const bytesOf = (value: object): number => {
    let bytes = measured.get(value);
    if (bytes === undefined) {
      bytes = jsonBytes(value);
      measured.set(value, bytes);
    }
    return bytes;
  };
  let current = answer;
  let reduced = false;
  for (;;) {
    const sources = reduced ? UNKNOWN_TRANSCRIPT_SOURCES : current.transcriptSources;
    let bytes =
      jsonBytes({ ...current, frames: [], transcriptSources: sources && null }) +
      Math.max(0, current.frames.length - 1) +
      (sources === undefined ? 0 : bytesOf(sources) - jsonBytes(null));
    for (const frame of current.frames) {
      if (bytes > limit) break;
      bytes += bytesOf(frame);
    }
    if (bytes <= limit) {
      const json = JSON.stringify({ ...current, transcriptSources: sources });
      if (Buffer.byteLength(json) <= limit) return json;
    }
    const next = trim?.(!reduced);
    if (next !== undefined) current = next;
    else if (reduced) return undefined;
    else reduced = true;
  }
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

  tryGrow(bytes: number): boolean {
    if (this.#bytes + bytes > this.#limit) return false;
    this.#bytes += bytes;
    return true;
  }
}

export class HistoryFrames {
  readonly #budget = new JsonArrayBudget(AGENT_STREAM_LIMITS.historyBytes);
  readonly #frames: AgentStreamFrame[] = [];
  readonly #described: {
    readonly at: number;
    readonly bytes: number;
    readonly overlay: DescribedFrame;
  }[] = [];
  readonly #tail: readonly AgentStreamFrame[] | undefined;
  first: OrderedHistoryEntry | HistoryPosition | undefined;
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

  tryAdd(
    entry: OrderedHistoryEntry | HistoryPosition,
    frame: AgentStreamFrame,
    bytes = jsonBytes(frame),
    described?: DescribedFrame
  ): boolean {
    if (!this.#budget.tryAdd(bytes)) {
      this.cut = true;
      return false;
    }
    if (described !== undefined) {
      this.#described.push({ overlay: described, bytes, at: this.#frames.length });
    }
    this.#frames.push(frame);
    this.first = entry;
    return true;
  }

  finish(): AgentStreamFrame[] {
    for (const { at, bytes, overlay } of this.#described) {
      if (overlay.maxGrowth > this.#budget.remaining) continue;
      const result = overlay.serialize();
      if (this.#budget.tryGrow(result.bytes - bytes)) {
        this.#frames[at] = result.frame;
      }
    }
    this.#frames.reverse();
    if (this.#tail !== undefined) this.#frames.push(...this.#tail);
    return this.#frames;
  }
}

function describedPart(part: AgentStreamPart): boolean {
  return (
    part.type === "tool-call" &&
    (part.kind !== undefined ||
      part.status !== undefined ||
      part.startedAt !== undefined ||
      part.view !== undefined)
  );
}

function withoutToolDescription(part: AgentStreamPart): AgentStreamPart {
  if (part.type !== "tool-call") return part;
  const { argsText, title, toolCallId, toolName } = part;
  return {
    argsText,
    toolCallId,
    toolName,
    type: "tool-call",
    ...(title !== undefined && { title }),
  };
}

export function agentStreamFrameWithoutTools(frame: AgentStreamFrame): AgentStreamFrame {
  if (frame.kind === "tool-result") {
    const { endedAt, status, view, ...held } = frame.result;
    if (endedAt === undefined && status === undefined && view === undefined) return frame;
    return { ...frame, result: held };
  }
  if (frame.kind !== "message" || !frame.message.parts.some(describedPart)) return frame;
  const parts = frame.message.parts.map(withoutToolDescription);
  return { ...frame, message: { ...frame.message, parts } };
}

interface HistorySelection<T> {
  readonly candidates: readonly T[];
  readonly more: boolean;
}

export function selectHistoryPage<T extends OrderedHistoryEntry | HistoryPosition>(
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

interface TranscriptRow {
  at: number;
  readonly indexKey: string;
  position: number;
}

export function transcriptIndexKey(key: string): string {
  return key.length <= TRANSCRIPT_INDEX_KEY_CHARS && /^[mt]:[ -~]*$/.test(key)
    ? key
    : historyTie({ key, at: 0 });
}

function transcriptTie({ at, indexKey }: TranscriptRow): string {
  return indexKey[1] === ":" ? historyTie({ key: indexKey, at }) : indexKey;
}

function firstAtOrAfter(rows: readonly TranscriptRow[], position: HistoryPosition): number {
  let low = 0;
  let high = rows.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    const row = rows[mid];
    if (
      row !== undefined &&
      compareAgentStreamHistoryPosition<TranscriptRow | HistoryPosition>(row, position, (entry) =>
        "tie" in entry ? entry.tie : transcriptTie(entry)
      ) < 0
    )
      low = mid + 1;
    else high = mid;
  }
  return low;
}

export class TranscriptRows {
  readonly #rows: TranscriptRow[] = [];
  #unsorted = false;
  readonly #byKey = new Map<string, TranscriptRow>();
  readonly #keyBuffer = Buffer.allocUnsafe(2 * TRANSCRIPT_INDEX_KEY_CHARS);
  #imageRow: { readonly tie: string; readonly row: TranscriptRow } | undefined;

  retained(): { rows: number; bytes: number } {
    const bytes = this.#rows.reduce(
      (sum, { indexKey }) => sum + 2 * indexKey.length + INDEX_ROW_BYTES,
      0
    );
    return { rows: this.#rows.length, bytes };
  }

  add(indexKey: string, at: number, position: number): void {
    const held = this.#byKey.get(indexKey);
    if (held !== undefined) {
      held.position = position;
      return;
    }
    const bytes = this.#keyBuffer.write(indexKey, "utf16le");
    const detached = this.#keyBuffer.toString("utf16le", 0, bytes);
    const row: TranscriptRow = { at, indexKey: detached, position };
    const last = this.#rows.at(-1);
    if (last !== undefined && last.at >= at) this.#unsorted = true;
    this.#rows.push(row);
    this.#byKey.set(detached, row);
  }

  move(indexKey: string, at: number): void {
    const row = this.#byKey.get(indexKey);
    if (row === undefined || row.at === at) return;
    row.at = at;
    this.#unsorted = true;
  }

  rowOf(indexKey: string): TranscriptRow | undefined {
    return this.#byKey.get(indexKey);
  }

  async positionOfTie(tie: string, current: () => boolean): Promise<number | undefined> {
    if (this.#imageRow?.tie === tie) return this.#imageRow.row.position;
    const hashed = this.#byKey.get(tie);
    if (hashed !== undefined) return hashed.position;
    const slice = new LoopSlice();
    for (const row of this.#byKey.values()) {
      if (transcriptTie(row) === tie) {
        this.#imageRow = { row, tie };
        return row.position;
      }
      if (!slice.spent) continue;
      await slice.next();
      if (!current()) return undefined;
    }
    return undefined;
  }

  page(
    boundary: HistoryBoundary,
    held: ReadonlySet<string>
  ): (HistoryPosition & { readonly indexKey: string; readonly position: number })[] {
    if (this.#unsorted) {
      const ties = new Map<TranscriptRow, string>();
      const tieOfRow = (row: TranscriptRow): string => {
        const known = ties.get(row);
        if (known !== undefined) return known;
        const tie = transcriptTie(row);
        ties.set(row, tie);
        return tie;
      };
      this.#rows.sort((left, right) => compareAgentStreamHistoryPosition(left, right, tieOfRow));
      this.#unsorted = false;
    }
    const rows = this.#rows;
    const end = boundary === "tail" ? rows.length : firstAtOrAfter(rows, boundary);
    const page: TranscriptRow[] = [];
    const edge = rows[end];
    if (edge !== undefined && !held.has(edge.indexKey)) page.push(edge);
    const limit = page.length + AGENT_STREAM_LIMITS.historyMessages + 1;
    for (let index = end - 1; index >= 0 && page.length < limit; index -= 1) {
      const row = rows[index];
      if (row !== undefined && !held.has(row.indexKey)) page.push(row);
    }
    return page.map((row) => ({ ...row, tie: transcriptTie(row) }));
  }
}

export async function buildHistoryPage<T extends OrderedHistoryEntry | HistoryPosition>(
  sessionID: string,
  secret: Uint8Array,
  selection: HistorySelection<T>,
  project: (
    entry: T,
    remainingFrameBytes: number | undefined
  ) => FrameResult | undefined | Promise<FrameResult | undefined>
): Promise<AgentStreamHistoryPage | undefined> {
  const kept = new HistoryFrames();
  for (const entry of selection.candidates) {
    const projected = project(entry, kept.remainingFrameBytes);
    const body = projected instanceof Promise ? await projected : projected;
    if (body === undefined) return undefined;
    if (body.kind === "hidden") {
      kept.first = entry;
      continue;
    }
    if (body.kind === "cut") {
      kept.cut = true;
      break;
    }
    if (!kept.tryAdd(entry, body.plain.frame, body.plain.bytes, body.described)) break;
  }
  return {
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
    frames: kept.finish(),
    ...((selection.more || kept.cut) && { earlier: historyCursor(secret, kept.first) }),
  };
}
