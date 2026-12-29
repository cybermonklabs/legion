import { messageFor } from "@legion/envoy-client/errors";
import { messageKey } from "@legion/pi-shared/context-request";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import { messageTag } from "@legion/pi-shared/injected-user-turns";
import { z } from "zod";
import { MESSAGE_TAKEN_ENTRY } from "./untaken-messages";

export const WRITE_RECEIPT_ENTRY = "envoy-dispatch-write-receipt";

const writeReceiptMark = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
  state: z.enum(["promised", "sent"]),
});
export type WriteReceiptMark = z.infer<typeof writeReceiptMark>;

const takenRow = z.object({ message_id: z.string(), message_key: z.string() });

function custom(entry: unknown, customType: string): unknown {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (!("type" in entry) || entry.type !== "custom") return undefined;
  if (!("customType" in entry) || entry.customType !== customType) return undefined;
  return "data" in entry ? entry.data : undefined;
}

export function openWriteReceipts(
  entries: readonly unknown[],
  session: string
): Map<string, WriteReceiptMark> {
  const open = new Map<string, WriteReceiptMark>();
  const sent = new Set<string>();
  for (const entry of entries) {
    const read = writeReceiptMark.safeParse(custom(entry, WRITE_RECEIPT_ENTRY));
    if (!read.success || read.data.session_id !== session) continue;
    const key = handledAttemptKey(read.data.message_id, read.data.attempt);
    if (read.data.state === "sent") {
      sent.add(key);
      open.delete(key);
    } else if (!sent.has(key)) {
      open.set(key, read.data);
    }
  }
  return open;
}

export function holdsMessageRow(entries: readonly unknown[], messageId: string): boolean {
  const keys = new Set<string>();
  for (const entry of entries) {
    const taken = takenRow.safeParse(custom(entry, MESSAGE_TAKEN_ENTRY));
    if (taken.success && taken.data.message_id === messageId) keys.add(taken.data.message_key);
  }
  return entries.some((entry) => {
    if (typeof entry !== "object" || entry === null) return false;
    if (!("type" in entry) || entry.type !== "message" || !("message" in entry)) return false;
    return messageTag(entry.message) === messageId || keys.has(messageKey(entry.message));
  });
}

export interface WriteReceiptsHost {
  readonly record: (mark: WriteReceiptMark) => void;
  readonly send: (mark: WriteReceiptMark) => Promise<void>;
  readonly warn: (text: string, fields: Record<string, unknown>) => void;
}

export interface SessionRecord {
  readonly getEntries: () => readonly unknown[];
  readonly ensureOnDisk: () => Promise<void>;
}

export class WriteReceipts {
  readonly #host: WriteReceiptsHost;
  #open = new Map<string, WriteReceiptMark>();
  readonly #sending = new Set<string>();

  constructor(host: WriteReceiptsHost) {
    this.#host = host;
  }

  restore(entries: readonly unknown[], session: string): void {
    this.#open = openWriteReceipts(entries, session);
  }

  promised(session: string, messageId: string, attempt: number): void {
    const mark = {
      session_id: session,
      message_id: messageId,
      attempt,
      state: "promised",
    } as const;
    this.#open.set(handledAttemptKey(messageId, attempt), mark);
    this.#record(mark, "envoy: a promised write receipt could not be recorded in the session file");
  }

  async flush(session: string, record: SessionRecord): Promise<void> {
    const due = [...this.#open].filter(
      ([key, mark]) => mark.session_id === session && !this.#sending.has(key)
    );
    if (due.length === 0) return;
    const entries = record.getEntries();
    for (const [key, mark] of due) {
      if (!holdsMessageRow(entries, mark.message_id)) continue;
      this.#sending.add(key);
      try {
        await record.ensureOnDisk();
        await this.#host.send(mark);
      } catch (error) {
        this.#host.warn("envoy: a Send's write receipt did not reach Dispatch; it is sent again", {
          attempt: mark.attempt,
          error: messageFor(error),
          messageID: mark.message_id,
        });
        continue;
      } finally {
        this.#sending.delete(key);
      }
      if (this.#open.get(key) === mark) this.#open.delete(key);
      this.#record(
        { ...mark, state: "sent" },
        "envoy: a sent write receipt could not be recorded in the session file; a restart sends it again"
      );
    }
  }

  #record(mark: WriteReceiptMark, warning: string): void {
    try {
      this.#host.record(mark);
    } catch (error) {
      this.#host.warn(warning, {
        attempt: mark.attempt,
        error: messageFor(error),
        messageID: mark.message_id,
      });
    }
  }
}
