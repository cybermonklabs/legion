import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import {
  type AcceptedUserTurnDelivery,
  confirmWrite,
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
import type { CommandAddress, CommandReceipt } from "./dispatch-command-receipts";

export const NATIVE_WRITE_RECEIPT_ENTRY = "envoy-dispatch-native-write-receipt";
const CONFIRMATION_CONCURRENCY = 4;
const recordSchema = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
  state: z.enum(["accepted", "card", "written", "confirmed", "cancelled"]),
});
type NativeRecord = z.infer<typeof recordSchema>;
const receiptRank = { accepted: 0, card: 1, cancelled: 2, written: 3, confirmed: 4 } as const;
interface Receipt {
  readonly address: CommandAddress;
  state: "reserved" | NativeRecord["state"];
  dirty: boolean;
  sending: boolean;
  // Old transcripts have no exact native-write record. Recovery must authorize the attempt
  // before its message tag can be used; a handled card is never positive receipt evidence.
  recoverNative: boolean;
  outcome?: CommandReceipt;
  outcomeSaved: boolean;
}
const scopedKey = (address: CommandAddress): string =>
  `${address.session_id}\0${handledAttemptKey(address.message_id, address.attempt)}`;

/** Owns receipt persistence, exact attempt bindings and the bounded confirmation queue. */
export class NativeWriteReceipts {
  private readonly receipts = new Map<string, Receipt>();
  private readonly ownedCommands = new Set<string>();
  private readonly pending = new Set<Receipt>();
  private active = 0;

  constructor(
    private readonly options: {
      readonly env: NodeJS.ProcessEnv;
      readonly dispatch: (session: string) => Promise<DispatchClient | undefined>;
      readonly append: (session: string, type: string, data: unknown) => void;
      readonly saveCommand: (command: CommandReceipt) => void;
      readonly warn: (error: unknown) => void;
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
    const key = scopedKey(address);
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
        outcomeSaved: true,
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
    for (const entry of entries) {
      if (
        typeof entry !== "object" ||
        entry === null ||
        !("type" in entry) ||
        entry.type !== "custom"
      )
        continue;
      if (
        !("customType" in entry) ||
        entry.customType !== NATIVE_WRITE_RECEIPT_ENTRY ||
        !("data" in entry)
      )
        continue;
      const parsed = recordSchema.safeParse(entry.data);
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
          scopedKey(saved) === scopedKey(address) &&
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
        scopedKey({ session_id: session, message_id: messageId, attempt })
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
    const receipt = this.receipts.get(scopedKey(address));
    return (
      receipt !== undefined &&
      receipt.state !== "card" &&
      receipt.state !== "cancelled" &&
      receipt.state !== "confirmed"
    );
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
    if (receipt.state === "written" || receipt.state === "confirmed") return;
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
    const state = this.receipts.get(scopedKey(address))?.state;
    return state === "accepted" || state === "written";
  }

  written(address: CommandAddress): boolean {
    return this.receipts.get(scopedKey(address))?.state === "written";
  }

  seen(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (receipt.state === "confirmed" || receipt.state === "cancelled") return;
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
    this.flush();
  }

  own(address: CommandAddress): void {
    this.ownedCommands.add(scopedKey(address));
  }

  release(address: CommandAddress): void {
    this.ownedCommands.delete(scopedKey(address));
  }

  owns(address: CommandAddress): boolean {
    return this.ownedCommands.has(scopedKey(address));
  }

  outcome(address: CommandAddress): CommandReceipt | undefined {
    return this.receipts.get(scopedKey(address))?.outcome;
  }

  complete(command: CommandReceipt): void {
    const receipt = this.entry(command);
    // A late host answer must not overwrite an already restored terminal outcome.
    if (receipt.outcome?.state === "succeeded" || receipt.outcome?.state === "answered") return;
    receipt.outcome = command;
    receipt.outcomeSaved = false;
    switch (command.state) {
      case "succeeded":
        this.seen(command);
        break;
    }
    try {
      this.options.saveCommand(command);
      receipt.outcomeSaved = true;
    } catch (error) {
      this.options.warn(error);
    }
    this.flush();
  }

  private async send(receipt: Receipt): Promise<void> {
    if (!receipt.outcomeSaved && receipt.outcome !== undefined) {
      this.options.saveCommand(receipt.outcome);
      receipt.outcomeSaved = true;
    }
    if (receipt.dirty) this.persist(receipt);
    if (receipt.recoverNative) {
      const key = handledAttemptKey(receipt.address.message_id, receipt.address.attempt);
      await recoverReservations({
        actorId: receipt.address.session_id,
        dispatch: () => this.options.dispatch(receipt.address.session_id),
        recovery: { kind: "native-only" },
        state: {
          receiptAttempts: () => [key],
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
        (receipt.dirty ||
          !receipt.outcomeSaved ||
          receipt.recoverNative ||
          receipt.state === "written")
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
