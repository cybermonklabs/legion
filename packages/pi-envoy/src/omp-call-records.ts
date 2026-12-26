import { readOnce } from "@legion/pi-shared/read-once";
import { fields, text } from "./omp-tool-kinds";
import { callEnd, isTime, TOOL_EXECUTION_START } from "./omp-turn-rules";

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

  take(stamp: number): ReplySpan | undefined {
    const span = this.#spans.get(stamp);
    this.#spans.delete(stamp);
    return span;
  }
}

export class OmpCallRecords {
  readonly #calls = new Map<string, CallRecord>();
  readonly replies = new ReplyIndex();

  restore(branch: readonly unknown[], liveStart: number): void {
    this.#calls.clear();
    this.replies.begin();
    for (let index = liveStart; index < branch.length; index += 1) this.note(branch[index]);
  }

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

  #noteResult(entry: Record<string, unknown>): void {
    const end = callEnd(entry.message);
    if (end === undefined) return;
    const call = this.#call(end.toolCallId);
    if (end.at !== undefined) call.endedAt ??= end.at;
    call.ended ??= end.isError ? "failed" : "completed";
  }

  started(toolCallId: string, intent: unknown, at: number): void {
    const call = this.#call(toolCallId);
    call.startedAt ??= at;
    call.intent ??= text(intent);
  }

  ended(toolCallId: string, isError: boolean, at: number): CallRecord {
    const call = this.#call(toolCallId);
    call.endedAt ??= at;
    call.ended = isError ? "failed" : "completed";
    return call;
  }

  get(toolCallId: string): CallRecord | undefined {
    return this.#calls.get(toolCallId);
  }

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
