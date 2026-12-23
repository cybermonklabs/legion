// When each call of an Oh My Pi session started and ended, how it ended and its intent: from the
// host's live `tool_execution_*` events, the journal's `tool_execution_start` entries and each
// call's result, and for the older part of a restored branch, from the entries the projection walk
// of the branch indexed under each reply (`ReplyIndex`), read only for a reply a page draws.
import { readOnce } from "@legion/pi-shared/read-once";
import { fields, text } from "./omp-tool-kinds";
import { isTime, TOOL_EXECUTION_START } from "./omp-turn-rules";

export interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
}

interface CallStart {
  readonly toolCallId: string;
  readonly startedAt?: number;
  readonly intent?: string;
}

/** A `tool_execution_start` entry's call, read once per process: the release keeps the entry's
 *  data in its store, so each read parses the stored record. */
const callStart = readOnce((value: object): CallStart | undefined => {
  const data = fields(fields(value)?.data);
  const toolCallId = text(data?.toolCallId);
  if (data === undefined || toolCallId === undefined) return undefined;
  const startedAt = Date.parse(String(data.startedAt));
  const intent = text(data.intent);
  return {
    toolCallId,
    ...(Number.isFinite(startedAt) && { startedAt }),
    ...(intent !== undefined && { intent }),
  };
});

interface ReplySpan {
  readonly starts: unknown[];
  readonly results: unknown[];
}

/**
 * The start and result entries that follow each reply on a session's branch, by the reply's stamp,
 * from the entries a walk of the branch passes, in their order: each reply opens a span that each
 * later start and result entry joins, read from each entry's type and role alone, so the walk
 * reads no stored record. A walk of the whole branch begins it again (`begin`); a walk of the
 * entries the branch gained since goes on from where the last walk ended.
 */
export class ReplyIndex {
  readonly #spans = new Map<number, ReplySpan>();
  #open: ReplySpan | undefined;

  begin(): void {
    this.#spans.clear();
    this.#open = undefined;
  }

  add(raw: unknown): void {
    const entry = fields(raw);
    if (entry === undefined) return;
    const { type } = entry;
    if (type === "message") {
      const message = fields(entry.message);
      if (message?.role === "assistant" && isTime(message.timestamp)) {
        this.#open = { results: [], starts: [] };
        this.#spans.set(message.timestamp, this.#open);
      } else if (message?.role === "toolResult") {
        this.#open?.results.push(raw);
      }
    } else if (type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      this.#open?.starts.push(raw);
    }
  }

  /** The span of the reply stamped `stamp`, which the index then lets go of: a reply's calls are
   *  noted from it once. */
  take(stamp: number): ReplySpan | undefined {
    const span = this.#spans.get(stamp);
    this.#spans.delete(stamp);
    return span;
  }
}

export class OmpCallRecords {
  readonly #calls = new Map<string, CallRecord>();
  /** Filled by the projection walk of the session's branch (`transcriptMessageStream`). */
  readonly replies = new ReplyIndex();

  /** Forgets every call and every reply indexed, then reads the calls of the live part of
   *  `branch` (from `liveStart`). */
  restore(branch: readonly unknown[], liveStart: number): void {
    this.#calls.clear();
    this.replies.begin();
    for (let index = liveStart; index < branch.length; index += 1) this.note(branch[index]);
  }

  /** A call's start from its journal entry, or its end from its result's. */
  note(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      this.#noteStart(entry);
    } else if (entry?.type === "message") {
      this.#noteResult(entry);
    }
  }

  #noteStart(entry: Record<string, unknown>): void {
    const start = callStart(entry);
    if (start === undefined) return;
    const call = this.#call(start.toolCallId);
    call.startedAt ??= start.startedAt;
    call.intent ??= start.intent;
  }

  /** A call's end from its result's id, stamp and error flag alone: the release keeps a result's
   *  details behind an accessor that parses its stored record. */
  #noteResult(entry: Record<string, unknown>): void {
    const message = fields(entry.message);
    const toolCallId = message?.role === "toolResult" ? text(message.toolCallId) : undefined;
    if (message === undefined || toolCallId === undefined) return;
    const call = this.#call(toolCallId);
    if (isTime(message.timestamp)) call.endedAt ??= message.timestamp;
    call.ended ??= message.isError === true ? "failed" : "completed";
  }

  /** The host's `tool_execution_start`, at `at`. */
  started(toolCallId: string, intent: unknown, at: number): void {
    const call = this.#call(toolCallId);
    call.startedAt ??= at;
    call.intent ??= text(intent);
  }

  /** The host's `tool_execution_end`, at `at`: the call's record with its end. */
  ended(toolCallId: string, isError: boolean, at: number): CallRecord {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    return call;
  }

  /** A call's record as read so far. */
  get(toolCallId: string): CallRecord | undefined {
    return this.#calls.get(toolCallId);
  }

  /** A call's record, noting, for a call of the reply stamped `timestamp`, the start and result
   *  entries the projection walk indexed under that reply alone (`replies`), at the first such
   *  read of that reply's calls. */
  record(toolCallId: string, timestamp: unknown): CallRecord | undefined {
    const known = this.#calls.get(toolCallId);
    if (known?.startedAt !== undefined) return known;
    const span = isTime(timestamp) ? this.replies.take(timestamp) : undefined;
    for (const raw of span?.starts ?? []) {
      const entry = fields(raw);
      if (entry !== undefined) this.#noteStart(entry);
    }
    for (const raw of span?.results ?? []) {
      const entry = fields(raw);
      if (entry !== undefined) this.#noteResult(entry);
    }
    return this.#calls.get(toolCallId);
  }

  #call(toolCallId: string): CallRecord {
    let call = this.#calls.get(toolCallId);
    if (call === undefined) {
      call = {};
      this.#calls.set(toolCallId, call);
    }
    return call;
  }
}
