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
  type TranscriptSources,
} from "@legion/contracts";

type MaterializeHistoryMessage<M, Body> = (message: M) => Promise<Body>;

export interface AgentStreamHistoryRead<M, Body = M> {
  readonly messages: readonly M[];
  readonly dispatchMessageIdOf?: (message: Body) => string | undefined;
  readonly positionOf?: (message: M) => { readonly at: number } | undefined;
  readonly transcriptSources?: () => TranscriptSources;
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
  readonly follows?: string | undefined;
  readonly withdraws?: readonly string[] | undefined;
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

export function* withoutNotices<T extends OrderedHistoryEntry>(
  entries: Iterable<T>,
  notices: Map<string, T>
): Generator<T> {
  for (const entry of entries) {
    if (entry.follows === undefined) yield entry;
    else notices.set(entry.key, entry);
  }
}

export function selectRestoreTail<T extends OrderedHistoryEntry>(
  entries: Iterable<T>
): { evicted: boolean; latest: T[] } {
  const latest: T[] = [];
  const notices = new Map<string, T>();
  let evicted = false;
  for (const entry of withoutNotices(entries, notices)) {
    if (keepNewestHistoryEntry(latest, entry)) evicted = true;
  }
  const kept = new Set(latest.map(({ key }) => key));
  const beside = [...notices.values()].filter(({ follows }) => follows && kept.has(follows));
  return { evicted, latest: [...latest.reverse(), ...beside] };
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

export function historyCursor(secret: Uint8Array, entry: OrderedHistoryEntry | undefined): string {
  return signedCursor(secret, entry === undefined ? "tail" : `${entry.at}:${historyTie(entry)}`);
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
const MAX_HISTORY_FRAME_BYTES = AGENT_STREAM_LIMITS.historyBytes - JSON_ARRAY_BYTES;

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
    readonly frame: AgentStreamFrame;
    readonly bytes: number;
  }[] = [];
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

  tryAdd(
    entry: OrderedHistoryEntry,
    frame: AgentStreamFrame,
    bytes = jsonBytes(frame),
    described?: { readonly frame: AgentStreamFrame; readonly bytes: number }
  ): boolean {
    if (!this.#budget.tryAdd(bytes)) {
      this.cut = true;
      return false;
    }
    if (described !== undefined) {
      this.#described.push({ ...described, at: this.#frames.length });
    }
    this.#frames.push(frame);
    this.first = entry;
    return true;
  }

  finish(): AgentStreamFrame[] {
    for (const { at, bytes, frame } of this.#described) {
      const plain = this.#frames[at];
      if (plain !== undefined && this.#budget.tryGrow(bytes - jsonBytes(plain))) {
        this.#frames[at] = frame;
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

function fitHistoryFrame(frame: AgentStreamFrame): { frame: AgentStreamFrame; bytes: number } {
  const bytes = jsonBytes(frame);
  if (bytes <= MAX_HISTORY_FRAME_BYTES) return { frame, bytes };
  const plain = agentStreamFrameWithoutTools(frame);
  if (frame.kind !== "message") {
    return plain === frame ? { frame, bytes } : { bytes: jsonBytes(plain), frame: plain };
  }
  const bare = plain.kind === "message" ? plain.message.parts : frame.message.parts;
  const plainBytes = jsonBytes(plain);
  if (plainBytes <= MAX_HISTORY_FRAME_BYTES) {
    return { bytes: plainBytes, frame: plain };
  }
  const marker = { type: "text", text: AGENT_STREAM_TRUNCATION_SUFFIX } as const;
  const parts: AgentStreamPart[] = [];
  const clipped = { ...frame, message: { ...frame.message, parts } };
  const emptyBytes = jsonBytes(clipped);
  const budget = new JsonArrayBudget(AGENT_STREAM_LIMITS.historyBytes - emptyBytes);
  budget.charge(jsonBytes(marker));
  for (const part of bare) {
    if (!budget.tryAdd(jsonBytes(part))) break;
    parts.push(part);
  }
  parts.push(marker);
  return { frame: clipped, bytes: emptyBytes + budget.bytes - JSON_ARRAY_BYTES };
}

interface HistorySelection<T> {
  readonly candidates: readonly T[];
  readonly notices: readonly T[];
  readonly more: boolean;
}

export function selectHistoryPage<T extends OrderedHistoryEntry>(
  entries: Iterable<T>,
  boundary: HistoryBoundary
): HistorySelection<T> | undefined {
  const candidates: T[] = [];
  const notices = new Map<string, T>();
  let more = false;
  let found = boundary === "tail";
  for (const entry of withoutNotices(entries, notices)) {
    if (boundary !== "tail") {
      const order = compareHistory(entry, boundary);
      if (order === 0) found = true;
      if (order >= 0) continue;
    }
    if (keepNewestHistoryEntry(candidates, entry)) more = true;
  }
  return found ? { candidates, more, notices: [...notices.values()] } : undefined;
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
  readonly #added: TranscriptRow[] = [];
  readonly #byTie = new Map<string, TranscriptRow>();
  #tied = 0;

  add({ at, follows, key }: OrderedHistoryEntry, position: number): void {
    const held = this.#bySlot.get(key);
    if (held !== undefined) {
      held.position = position;
      return;
    }
    const row: TranscriptRow = { at, follows, key, position };
    const last = this.#rows.at(-1);
    if (last !== undefined && compareHistory(last, row) > 0) this.#unsorted = true;
    this.#rows.push(row);
    this.#bySlot.set(key, row);
    this.#added.push(row);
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

  tieNext(): boolean {
    const row = this.#added[this.#tied];
    if (row === undefined) return false;
    this.#byTie.set(historyTie(row), row);
    this.#tied += 1;
    return true;
  }

  positionOfTie(tie: string): number | undefined {
    return this.#byTie.get(tie)?.position;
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
    let left = AGENT_STREAM_LIMITS.historyMessages + 1;
    for (let index = end - 1; index >= 0 && left > 0; index -= 1) {
      const row = rows[index];
      if (row === undefined || held.has(row.key)) continue;
      page.push(row);
      if (row.follows === undefined) left -= 1;
    }
    return page;
  }
}

export function withdrawing<T extends AgentStreamFrame>(
  frame: T,
  withdraws: readonly string[] | undefined
): T {
  if (withdraws === undefined || frame.kind !== "message") return frame;
  return { ...frame, supersedes: [...(frame.supersedes ?? []), ...withdraws] };
}

export function addNotices(
  frames: AgentStreamFrame[],
  entries: readonly OrderedHistoryEntry[],
  notices: readonly { readonly follows: string; readonly frame: AgentStreamFrame }[],
  rowLimit = Number.POSITIVE_INFINITY
): AgentStreamFrame[] {
  const withdrawn = new Map(
    entries.flatMap(({ key, withdraws }) =>
      withdraws === undefined ? [] : [[key.slice(2), withdraws] as const]
    )
  );
  if (notices.length === 0 && withdrawn.size === 0) return frames;
  const byReply = new Map(notices.map(({ follows, frame }) => [follows.slice(2), frame]));
  let bytes = jsonBytes(frames);
  for (const [at, row] of frames.entries()) {
    const withdraws = row.kind === "message" ? withdrawn.get(row.message.id) : undefined;
    if (withdraws === undefined) continue;
    const marked = withdrawing(row, withdraws);
    const grown = bytes + jsonBytes(marked) - jsonBytes(row);
    if (grown > AGENT_STREAM_LIMITS.historyBytes) continue;
    bytes = grown;
    frames[at] = marked;
  }
  for (let at = frames.length - 1; at >= 0 && frames.length < rowLimit; at -= 1) {
    const row = frames[at];
    const notice = row?.kind === "message" ? byReply.get(row.message.id) : undefined;
    if (notice === undefined) continue;
    const grown = bytes + 1 + jsonBytes(notice);
    if (grown > AGENT_STREAM_LIMITS.historyBytes) continue;
    bytes = grown;
    frames.splice(at + 1, 0, notice);
  }
  return frames;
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
  const placed = new Set<string>();
  for (const entry of selection.candidates) {
    const projected = project(entry, kept.remainingFrameBytes);
    const body = projected instanceof Promise ? await projected : projected;
    if (body === undefined) return undefined;
    if (body === null) {
      kept.cut = true;
      break;
    }
    const fit = fitHistoryFrame(body);
    if (fit.bytes > MAX_HISTORY_FRAME_BYTES) {
      kept.first = entry;
      continue;
    }
    const plain = agentStreamFrameWithoutTools(fit.frame);
    if (plain === fit.frame) {
      if (!kept.tryAdd(entry, fit.frame, fit.bytes)) break;
    } else {
      const described = { bytes: fit.bytes, frame: fit.frame };
      if (!kept.tryAdd(entry, plain, jsonBytes(plain), described)) break;
    }
    placed.add(entry.key);
  }
  const notices: { follows: string; frame: AgentStreamFrame }[] = [];
  for (const notice of selection.notices) {
    const { follows } = notice;
    if (follows === undefined || !placed.has(follows)) continue;
    const projected = project(notice, undefined);
    const body = projected instanceof Promise ? await projected : projected;
    if (body === undefined) return undefined;
    if (body !== null) notices.push({ follows, frame: body });
  }
  return {
    kind: "history",
    session_id: sessionID,
    v: AGENT_STREAM_PROTOCOL,
    frames: addNotices(
      kept.finish(),
      selection.candidates,
      notices,
      AGENT_STREAM_LIMITS.historyMessages
    ),
    ...((selection.more || kept.cut) && { earlier: historyCursor(secret, kept.first) }),
  };
}
