import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { messageKey } from "@legion/pi-shared/context-request";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { messageTag } from "@legion/pi-shared/injected-user-turns";
import { z } from "zod";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

export const WRITE_RECEIPT_ENTRY = "envoy-dispatch-write-receipt";

export const RECEIPT_RETRY_FIRST_MS = 5_000;

export const RECEIPT_RETRY_LONGEST_MS = 600_000;

const REFUSED_FOR_GOOD: Readonly<Record<string, true>> = {
  WRITE_RECEIPT_UNACCEPTED: true,
  ACCEPT_FORBIDDEN: true,
  DELIVERY_NOT_FOUND: true,
  COMMENT_NOT_FOUND: true,
};

const writeReceiptMark = z.object({
  session_id: z.string().min(1),
  comment_id: z.string().min(1),
  attempt: z.number().int().positive(),
  state: z.enum(["promised", "sent", "dropped"]),
  unasked: z.literal(true).optional(),
});
export type WriteReceiptMark = z.infer<typeof writeReceiptMark>;

const takenRow = z.object({ message_id: z.string(), message_key: z.string() });

function custom(entry: unknown, customType: string): unknown {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (!("type" in entry) || entry.type !== "custom") return undefined;
  if (!("customType" in entry) || entry.customType !== customType) return undefined;
  return "data" in entry ? entry.data : undefined;
}

function markOf(entry: unknown): WriteReceiptMark | undefined {
  const data = custom(entry, WRITE_RECEIPT_ENTRY);
  if (data === undefined) return undefined;
  const read = writeReceiptMark.safeParse(data);
  return read.success ? read.data : undefined;
}

const markKey = (mark: Pick<WriteReceiptMark, "comment_id" | "attempt">) =>
  handledAttemptKey(mark.comment_id, mark.attempt);

export function openWriteReceipts(
  entries: readonly unknown[],
  session: string
): Map<string, WriteReceiptMark> {
  const open = new Map<string, WriteReceiptMark>();
  const closed = new Set<string>();
  for (const entry of entries) {
    const mark = markOf(entry);
    if (mark === undefined || mark.session_id !== session) continue;
    const key = markKey(mark);
    if (mark.state !== "promised") {
      closed.add(key);
      open.delete(key);
    } else if (!closed.has(key)) {
      open.set(key, mark);
    }
  }
  return open;
}

function rowTag(entry: object): string | undefined {
  if (!("type" in entry)) return undefined;
  if (entry.type === "message" && "message" in entry) return messageTag(entry.message);
  if (entry.type === "custom_message" && "tag" in entry && typeof entry.tag === "string") {
    return entry.tag;
  }
  return undefined;
}

export function heldPostRows(
  entries: readonly unknown[],
  marks: readonly WriteReceiptMark[]
): Set<string> {
  const wanted = new Set(marks.map((mark) => mark.comment_id));
  const held = new Set<string>();
  const tagged = new Set<string>();
  const untaggedRows = new Map<string, number>();
  const takes: { readonly postId: string; readonly key: string }[] = [];
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "custom") {
      const data = custom(entry, MESSAGE_TAKEN_ENTRY);
      if (data === undefined) continue;
      const taken = takenRow.safeParse(data);
      if (taken.success) {
        takes.push({ postId: taken.data.message_id, key: taken.data.message_key });
      }
      continue;
    }
    const tag = rowTag(entry);
    if (tag !== undefined) {
      tagged.add(tag);
      if (wanted.has(tag)) held.add(tag);
    } else if (entry.type === "message" && "message" in entry) {
      const key = messageKey(entry.message);
      untaggedRows.set(key, (untaggedRows.get(key) ?? 0) + 1);
    }
  }
  const needing = new Map<string, Set<string>>();
  for (const take of takes) {
    if (tagged.has(take.postId)) continue;
    const posts = needing.get(take.key) ?? new Set<string>();
    posts.add(take.postId);
    needing.set(take.key, posts);
  }
  for (const [key, posts] of needing) {
    if ((untaggedRows.get(key) ?? 0) < posts.size) continue;
    for (const postId of posts) {
      if (wanted.has(postId)) held.add(postId);
    }
  }
  return held;
}

function refusedForGood(error: unknown, mark: WriteReceiptMark): boolean {
  if (!(error instanceof DispatchServiceError) || !error.fromDispatch) return false;
  if (Object.hasOwn(REFUSED_FOR_GOOD, error.code)) return true;
  return mark.unasked === true && error.code === "STATE_INVALID";
}

export interface WriteReceiptsHost {
  readonly record: (mark: WriteReceiptMark) => void;
  readonly send: (mark: WriteReceiptMark) => Promise<void>;
  readonly warn: (text: string, fields: Record<string, unknown>) => void;
  readonly later: (run: () => void, delayMs: number) => void;
  readonly now?: () => number;
}

export interface SessionRecord {
  readonly getSessionId: () => string;
  readonly getSessionFile: () => string | undefined;
  readonly getEntries: () => readonly unknown[];
  readonly ensureOnDisk: () => Promise<void>;
  readonly flush?: () => Promise<void>;
}

interface Retry {
  readonly failures: number;
  readonly at: number;
}

export class WriteReceipts {
  readonly #host: WriteReceiptsHost;
  #open = new Map<string, WriteReceiptMark>();
  readonly #closed = new Set<string>();
  readonly #retries = new Map<string, Retry>();
  readonly #sending = new Set<string>();

  constructor(host: WriteReceiptsHost) {
    this.#host = host;
  }

  restore(entries: readonly unknown[], session: string): void {
    this.#open = openWriteReceipts(entries, session);
  }

  promised(session: string, postId: string, attempt: number): void {
    this.#start({ session_id: session, comment_id: postId, attempt, state: "promised" });
  }

  unasked(session: string, postId: string, attempt: number): void {
    const key = markKey({ comment_id: postId, attempt });
    if (this.#open.has(key) || this.#closed.has(key)) return;
    this.#start({
      session_id: session,
      comment_id: postId,
      attempt,
      state: "promised",
      unasked: true,
    });
  }

  async flush(session: string, record: SessionRecord): Promise<void> {
    try {
      await this.#flush(session, record);
    } catch (error) {
      this.#host.warn(
        "envoy: Send write receipts could not be checked; they are checked again at the session's next message",
        { error: messageFor(error), sessionID: session }
      );
    }
  }

  #start(mark: WriteReceiptMark): void {
    this.#open.set(markKey(mark), mark);
    this.#record(mark, "envoy: a promised write receipt could not be recorded in the session file");
  }

  #now(): number {
    return this.#host.now?.() ?? Date.now();
  }

  async #flush(session: string, record: SessionRecord): Promise<void> {
    if (record.getSessionId() !== session) return;
    const now = this.#now();
    const due = [...this.#open].filter(
      ([key, mark]) =>
        mark.session_id === session &&
        !this.#sending.has(key) &&
        (this.#retries.get(key)?.at ?? 0) <= now
    );
    if (due.length === 0) return;
    if (record.getSessionFile() === undefined || record.flush === undefined) return;
    const marks = due.map(([, mark]) => mark);
    const before = heldPostRows(record.getEntries(), marks);
    const ready = due.filter(([, mark]) => before.has(mark.comment_id));
    if (ready.length === 0) return;
    for (const [key] of ready) this.#sending.add(key);
    try {
      await record.ensureOnDisk();
      await record.flush();
      if (record.getSessionId() !== session) return;
      const after = heldPostRows(record.getEntries(), marks);
      for (const [key, mark] of ready) {
        if (after.has(mark.comment_id)) await this.#send(session, record, key, mark);
      }
    } finally {
      for (const [key] of ready) this.#sending.delete(key);
    }
  }

  async #send(
    session: string,
    record: SessionRecord,
    key: string,
    mark: WriteReceiptMark
  ): Promise<void> {
    const fields = { attempt: mark.attempt, commentID: mark.comment_id };
    try {
      await this.#host.send(mark);
    } catch (error) {
      if (refusedForGood(error, mark)) {
        this.#close(key, mark, "dropped");
        this.#host.warn("envoy: Dispatch refused a Send's write receipt; it is not sent again", {
          ...fields,
          error: messageFor(error),
        });
        return;
      }
      const failures = (this.#retries.get(key)?.failures ?? 0) + 1;
      const delay = Math.min(
        RECEIPT_RETRY_FIRST_MS * 2 ** (failures - 1),
        RECEIPT_RETRY_LONGEST_MS
      );
      this.#retries.set(key, { failures, at: this.#now() + delay });
      if (failures === 1) {
        this.#host.warn("envoy: a Send's write receipt did not reach Dispatch; it is sent again", {
          ...fields,
          error: messageFor(error),
        });
      }
      this.#host.later(() => void this.flush(session, record), delay);
      return;
    }
    this.#close(key, mark, "sent");
  }

  #close(key: string, mark: WriteReceiptMark, state: "sent" | "dropped"): void {
    this.#retries.delete(key);
    this.#closed.add(key);
    if (this.#open.get(key) === mark) this.#open.delete(key);
    this.#record(
      { ...mark, state },
      "envoy: a settled write receipt could not be recorded in the session file; a restart checks it again"
    );
  }

  #record(mark: WriteReceiptMark, warning: string): void {
    try {
      this.#host.record(mark);
    } catch (error) {
      this.#host.warn(warning, {
        attempt: mark.attempt,
        commentID: mark.comment_id,
        error: messageFor(error),
      });
    }
  }
}
