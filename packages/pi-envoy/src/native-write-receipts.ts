import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import {
  type AcceptedUserTurnDelivery,
  confirmWrite,
  type QueuedRecovery,
  recoverReservations,
} from "@legion/pi-shared/accept-user-turn";
import {
  handledAttemptKey,
  parseAttemptKey,
  requestedWriteReceipts,
  WRITE_RESERVATION_ENTRY,
  writtenUserTurnAttempts,
} from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";
import { customEntries } from "./custom-entries";
import { type CommandAddress, commandAddressKey } from "./dispatch-command-receipts";

export const NATIVE_WRITE_RECEIPT_ENTRY = "envoy-dispatch-native-write-receipt";
const CONFIRMATION_CONCURRENCY = 4;
const recordSchema = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
  // `withdrawn`: a Stop withdrew the Send while the plugin still held it, before Oh My Pi had it.
  state: z.enum(["accepted", "card", "written", "confirmed", "cancelled", "withdrawn"]),
});
type NativeRecord = z.infer<typeof recordSchema>;
const receiptRank = {
  accepted: 0,
  card: 1,
  cancelled: 2,
  withdrawn: 3,
  written: 4,
  confirmed: 5,
} as const;
interface Receipt {
  readonly address: CommandAddress;
  state: "reserved" | NativeRecord["state"];
  dirty: boolean;
  sending: boolean;
  // Old transcripts have no exact native-write record. Recovery must authorize the attempt
  // before its message tag can be used; a handled card is never positive receipt evidence.
  recoverNative: boolean;
}

/** Owns receipt persistence, exact attempt bindings and the bounded confirmation queue. */
export class NativeWriteReceipts {
  private readonly receipts = new Map<string, Receipt>();
  private readonly pending = new Set<Receipt>();
  private active = 0;

  constructor(
    private readonly options: {
      readonly env: NodeJS.ProcessEnv;
      readonly dispatch: (session: string) => Promise<DispatchClient | undefined>;
      readonly append: (session: string, type: string, data: unknown) => void;
      // Dispatch hears of an attempt's native write only once its command outcome is saved.
      readonly outcomeSaved: (address: CommandAddress) => boolean;
      readonly warn: (error: unknown) => void;
      /** Hears of each recovery step that waits behind another action on its attempt. */
      readonly queued?: (step: QueuedRecovery) => void;
    }
  ) {}

  private file(address: CommandAddress): string {
    const name = createHash("sha256")
      .update(handledAttemptKey(address.message_id, address.attempt))
      .digest("hex");
    return join(
      sessionDirectory(this.options.env, address.session_id),
      "native-write-receipts",
      name
    );
  }

  private entry(address: CommandAddress): Receipt {
    const key = commandAddressKey(address);
    let receipt = this.receipts.get(key);
    if (receipt === undefined) {
      receipt = {
        address: {
          session_id: address.session_id,
          message_id: address.message_id,
          attempt: address.attempt,
        },
        state: "reserved",
        dirty: false,
        sending: false,
        recoverNative: false,
      };
      this.receipts.set(key, receipt);
    }
    return receipt;
  }

  private persist(receipt: Receipt): void {
    if (receipt.state === "reserved") return;
    const record: NativeRecord = { ...receipt.address, state: receipt.state };
    const file = this.file(receipt.address);
    let privateError: unknown;
    try {
      mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
      writeAtomically(file, `${JSON.stringify(record)}\n`);
      receipt.dirty = false;
    } catch (error) {
      privateError = error;
    }
    // Private state belongs to the original recipient even while another transcript is open.
    // The custom record also survives compaction without reading any old message body.
    try {
      this.options.append(record.session_id, NATIVE_WRITE_RECEIPT_ENTRY, record);
    } catch (error) {
      this.options.warn(error);
    }
    if (privateError !== undefined) throw privateError;
  }

  restore(session: string, entries: readonly unknown[], live: readonly unknown[]): void {
    const reservations = requestedWriteReceipts(entries);
    const records = new Map<string, NativeRecord>();
    for (const data of customEntries(entries, NATIVE_WRITE_RECEIPT_ENTRY)) {
      const parsed = recordSchema.safeParse(data);
      if (!parsed.success || parsed.data.session_id !== session) continue;
      records.set(handledAttemptKey(parsed.data.message_id, parsed.data.attempt), parsed.data);
    }
    for (const key of new Set([...reservations, ...records.keys()])) {
      const parsed = parseAttemptKey(key);
      if (parsed === undefined) continue;
      const address = {
        session_id: session,
        message_id: parsed.messageId,
        attempt: parsed.attempt,
      };
      const receipt = this.entry(address);
      if (receipt.dirty || receipt.sending) continue;
      let record = records.get(key);
      try {
        const saved = recordSchema.parse(JSON.parse(readFileSync(this.file(address), "utf8")));
        if (
          commandAddressKey(saved) === commandAddressKey(address) &&
          (record === undefined || receiptRank[saved.state] > receiptRank[record.state])
        ) {
          record = saved;
        }
      } catch (error) {
        if (!hasErrnoCode(error, "ENOENT")) {
          this.options.warn(error);
          // Keep the transcript evidence and retry private persistence on the next flush.
          if (record !== undefined) receipt.dirty = true;
        }
      }
      if (record !== undefined) receipt.state = record.state;
      else if (!reservations.has(key)) receipt.state = "cancelled";
    }
    // Only live message bodies may be inspected. All metadata, including records before the
    // compaction cut and on other branches, was restored above.
    const custom = entries.filter(
      (entry) =>
        typeof entry === "object" && entry !== null && "type" in entry && entry.type === "custom"
    );
    for (const { messageId, attempt } of writtenUserTurnAttempts([...custom, ...live])) {
      const receipt = this.receipts.get(
        commandAddressKey({ session_id: session, message_id: messageId, attempt })
      );
      if (receipt?.state === "accepted" && this.nativeAttempt(session, messageId) === receipt) {
        this.seen(receipt.address);
      } else if (
        receipt?.state === "reserved" &&
        reservations.has(handledAttemptKey(messageId, attempt))
      ) {
        receipt.recoverNative = true;
      }
    }
  }

  reserve(address: CommandAddress): void {
    this.options.append(address.session_id, WRITE_RESERVATION_ENTRY, {
      message_id: address.message_id,
      attempt: address.attempt,
      requested: true,
    });
    this.entry(address);
  }

  recoverable(address: CommandAddress): boolean {
    const receipt = this.receipts.get(commandAddressKey(address));
    return (
      receipt !== undefined &&
      receipt.state !== "card" &&
      receipt.state !== "cancelled" &&
      receipt.state !== "confirmed" &&
      receipt.state !== "withdrawn"
    );
  }

  /** Records that a Stop withdrew the Send of `address` while the plugin still held it, before
   *  Oh My Pi had it, and answers whether it did: a Send Oh My Pi already wrote stays written.
   *  The private record is on disk when this returns true, before the receipt reads as withdrawn,
   *  and no later answer of the Send's accept, frame of its attempt or restart hands it to Oh My
   *  Pi. It throws, leaving the receipt as it was, when that record cannot be written. */
  withdraw(address: CommandAddress): boolean {
    const receipt = this.entry(address);
    if (receipt.state === "written" || receipt.state === "confirmed") return false;
    if (receipt.state === "withdrawn") return true;
    const record: NativeRecord = { ...receipt.address, state: "withdrawn" };
    const file = this.file(receipt.address);
    mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
    writeAtomically(file, `${JSON.stringify(record)}\n`);
    receipt.state = "withdrawn";
    receipt.recoverNative = false;
    receipt.dirty = false;
    try {
      this.options.append(record.session_id, NATIVE_WRITE_RECEIPT_ENTRY, record);
    } catch (error) {
      this.options.warn(error);
    }
    return true;
  }

  withdrawn(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.state === "withdrawn";
  }

  keepCard(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (receipt.state !== "reserved") return;
    // A known-unaccepted frame keeps its handled-card boundary without deleting the
    // reservation. Later frames cannot turn that card into fresh acceptance authority.
    receipt.state = "card";
    receipt.dirty = true;
    this.persist(receipt);
  }

  accepted(address: CommandAddress, accepted: AcceptedUserTurnDelivery): void {
    const receipt = this.entry(address);
    // A Stop's withdrawal outlasts whatever the Send's accept answered after it.
    if (receipt.state === "withdrawn") return;
    if (accepted.receipt !== "unwritten") receipt.recoverNative = false;
    switch (accepted.receipt) {
      case "legacy":
        this.cancel(address);
        return;
      case "written":
        receipt.state = "confirmed";
        break;
      case "settled":
        // Dispatch keeps the write receipt apart from the outcome that settled the attempt: a
        // native write already seen stays for `send` to post, so the turn shows as written.
        if (receipt.state === "written") return;
        receipt.state = "confirmed";
        break;
      case "unwritten":
        if (receipt.state === "written" || receipt.state === "confirmed") return;
        receipt.state = "accepted";
        break;
    }
    receipt.dirty = true;
    this.persist(receipt);
  }

  cancel(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (
      receipt.state === "written" ||
      receipt.state === "confirmed" ||
      receipt.state === "withdrawn"
    )
      return;
    receipt.state = "cancelled";
    receipt.recoverNative = false;
    receipt.dirty = true;
    try {
      this.persist(receipt);
    } catch (error) {
      this.options.warn(error);
    }
    try {
      this.options.append(address.session_id, WRITE_RESERVATION_ENTRY, {
        message_id: address.message_id,
        attempt: address.attempt,
        requested: false,
      });
    } catch (error) {
      this.options.warn(error);
    }
  }

  awaitsNative(address: CommandAddress): boolean {
    const state = this.receipts.get(commandAddressKey(address))?.state;
    return state === "accepted" || state === "written";
  }

  written(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.state === "written";
  }

  seen(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (
      receipt.state === "confirmed" ||
      receipt.state === "cancelled" ||
      receipt.state === "withdrawn"
    )
      return;
    receipt.state = "written";
    receipt.recoverNative = false;
    receipt.dirty = true;
  }

  private nativeAttempt(session: string, message: string): Receipt | undefined {
    // A native tag names only the message. Its accepting attempt must be unambiguous.
    let match: Receipt | undefined;
    for (const receipt of this.receipts.values()) {
      if (
        receipt.address.session_id !== session ||
        receipt.address.message_id !== message ||
        receipt.state !== "accepted"
      ) {
        continue;
      }
      if (match !== undefined) return undefined;
      match = receipt;
    }
    return match;
  }

  seenMessage(session: string, message: string): void {
    const match = this.nativeAttempt(session, message);
    if (match !== undefined) this.seen(match.address);
  }

  private async send(receipt: Receipt): Promise<void> {
    if (!this.options.outcomeSaved(receipt.address)) return;
    if (receipt.dirty) this.persist(receipt);
    if (receipt.recoverNative) {
      const key = handledAttemptKey(receipt.address.message_id, receipt.address.attempt);
      // The step reads `recoverNative` when its turn at the attempt's owner comes: a frame of the
      // attempt may have settled it meanwhile.
      await recoverReservations({
        actorId: receipt.address.session_id,
        dispatch: () => this.options.dispatch(receipt.address.session_id),
        recovery: { kind: "native-only" },
        state: {
          receiptAttempts: () => (receipt.recoverNative ? [key] : []),
          retireReservation: () => this.cancel(receipt.address),
          confirmReceipt: async () => {
            receipt.state = "confirmed";
            receipt.recoverNative = false;
            receipt.dirty = true;
            this.persist(receipt);
          },
          nativeWritten: () => true,
          settleNativeWrite: async (_key, confirm) => {
            this.seen(receipt.address);
            this.persist(receipt);
            await confirm();
            receipt.state = "confirmed";
            receipt.dirty = true;
            this.persist(receipt);
          },
        },
        warn: (_message, error) => this.options.warn(error),
        ...(this.options.queued === undefined ? {} : { queued: this.options.queued }),
      });
      return;
    }
    if (receipt.state !== "written") return;
    await confirmWrite(
      () => this.options.dispatch(receipt.address.session_id),
      receipt.address.session_id,
      receipt.address.message_id,
      receipt.address.attempt
    );
    receipt.state = "confirmed";
    receipt.dirty = true;
    this.persist(receipt);
  }

  flush(): void {
    for (const receipt of this.receipts.values()) {
      if (
        !receipt.sending &&
        (receipt.dirty || receipt.recoverNative || receipt.state === "written")
      ) {
        this.pending.add(receipt);
      }
    }
    this.pump();
  }

  private pump(): void {
    while (this.active < CONFIRMATION_CONCURRENCY) {
      const next = this.pending.values().next();
      if (next.done) return;
      const receipt = next.value;
      this.pending.delete(receipt);
      receipt.sending = true;
      this.active++;
      // Failed work is not enqueued here: a later event or heartbeat retries it.
      void this.send(receipt)
        .catch((error: unknown) => this.options.warn(error))
        .finally(() => {
          receipt.sending = false;
          this.active--;
          this.pump();
        });
    }
  }
}
