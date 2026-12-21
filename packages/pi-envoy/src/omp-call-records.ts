// When each call of an Oh My Pi session started and ended, how it ended and its intent: from the
// host's live `tool_execution_*` events, the journal's `tool_execution_start` entries and each
// call's result, and from the older part of a restored branch, read back only when a page needs a
// call stamped there.
import { fields, text } from "./omp-tool-kinds";
import { callResult, entryTime, isTime, TOOL_EXECUTION_START } from "./omp-turn-rules";

export interface CallRecord {
  startedAt?: number;
  endedAt?: number;
  intent?: string;
  ended?: "completed" | "failed";
}

/** The older part of a restored branch whose call starts are read only when a page needs one. */
interface UnreadStarts {
  readonly branch: readonly unknown[];
  /** Entries before this index are not read yet. */
  end: number;
  /** A message stamped before this time may be among them. */
  readonly before: number;
}

export class OmpCallRecords {
  readonly #calls = new Map<string, CallRecord>();
  #unread: UnreadStarts | undefined;

  /** Forgets every call, then reads those of the live part of `branch` (from `liveStart`), the
   *  part before it left for `record` to read back. */
  restore(branch: readonly unknown[], liveStart: number): void {
    this.#calls.clear();
    for (let index = liveStart; index < branch.length; index += 1) this.note(branch[index]);
    this.#unread =
      liveStart > 0
        ? {
            before: entryTime(branch[liveStart]) ?? Number.POSITIVE_INFINITY,
            branch,
            end: liveStart,
          }
        : undefined;
  }

  /** A call's start from its journal entry, or its end from its result's. */
  note(raw: unknown): void {
    const entry = fields(raw);
    if (entry?.type === "custom" && entry.customType === TOOL_EXECUTION_START) {
      const data = fields(entry.data);
      const toolCallId = text(data?.toolCallId);
      if (data === undefined || toolCallId === undefined) return;
      const startedAt = Date.parse(String(data.startedAt));
      const call = this.#call(toolCallId);
      if (Number.isFinite(startedAt)) call.startedAt ??= startedAt;
      call.intent ??= text(data.intent);
      return;
    }
    const result = entry?.type === "message" ? callResult(entry.message) : undefined;
    if (result === undefined) return;
    const call = this.#call(result.toolCallId);
    if (result.at !== undefined) call.endedAt ??= result.at;
    call.ended ??= result.isError ? "failed" : "completed";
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

  /** A call's record, reading the older part of the branch back for a call stamped there. */
  record(toolCallId: string, timestamp: unknown): CallRecord | undefined {
    const known = this.#calls.get(toolCallId);
    if (known?.startedAt !== undefined) return known;
    const unread = this.#unread;
    if (unread === undefined || !isTime(timestamp) || timestamp >= unread.before) return known;
    // Newest first, so a page read back from the newest needs only the entries since the last.
    while (unread.end > 0 && this.#calls.get(toolCallId)?.startedAt === undefined) {
      unread.end -= 1;
      this.note(unread.branch[unread.end]);
    }
    if (unread.end === 0) this.#unread = undefined;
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
