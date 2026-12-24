import { createHash } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { DeliveryReplyTarget } from "@legion/envoy-client/delivery";
import type { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { sessionDirectory, writeAtomically } from "@legion/envoy-client/dispatch-session-directory";
import { hasErrnoCode } from "@legion/envoy-client/errors";
import {
  type AcceptedUserTurnDelivery,
  actOnAttempt,
  confirmWrite,
  type QueuedRecovery,
  recoverReservations,
  type StopAnswerDue,
  stopAnswerOwed,
  type UserTurnReservations,
  type UserTurnWithdrawals,
} from "@legion/pi-shared/accept-user-turn";
import { customEntries } from "@legion/pi-shared/custom-entry";
import {
  firstHandledPositions,
  handledAttemptKey,
  handledAttempts,
  parseAttemptKey,
  requestedWriteReceipts,
  userTurnMessageTag,
  WRITE_RESERVATION_ENTRY,
  writtenUserTurnAttempts,
} from "@legion/pi-shared/dispatch-user-turn";
import { z } from "zod";
import { type CommandAddress, commandAddressKey } from "./dispatch-command-receipts";

export const NATIVE_WRITE_RECEIPT_ENTRY = "envoy-dispatch-native-write-receipt";
const CONFIRMATION_CONCURRENCY = 4;
const recordSchema = z.object({
  session_id: z.string().min(1),
  message_id: z.string().min(1),
  attempt: z.number().int().positive(),
  state: z.enum(["accepted", "card", "written", "confirmed", "cancelled", "withdrawn"]),
  answered: z.literal(true).optional(),
});
type NativeRecord = z.infer<typeof recordSchema>;

export function parseNativeWriteReceipt(data: unknown): NativeRecord | undefined {
  const parsed = recordSchema.safeParse(data);
  return parsed.success ? parsed.data : undefined;
}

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
  restored: boolean;
  dirty: boolean;
  sending: boolean;
  recoverNative: boolean;
  stopAnswerDue: StopAnswerDue | undefined;
  withdrawalAnswered: boolean;
}

type HandedWithdrawal =
  | { readonly address: CommandAddress; readonly recorded: true }
  | { readonly address: CommandAddress; readonly recorded: false; readonly error: unknown };

export class NativeWriteReceipts {
  private readonly receipts = new Map<string, Receipt>();
  private readonly acceptedBySession = new Map<string, Map<string, Set<Receipt>>>();
  private readonly unfinished = new Set<Receipt>();
  private session: string | undefined;
  private readonly pending = new Set<Receipt>();
  private active = 0;

  constructor(
    private readonly options: {
      readonly env: NodeJS.ProcessEnv;
      readonly dispatch: (session: string) => Promise<DispatchClient | undefined>;
      readonly append: (session: string, type: string, data: unknown) => boolean;
      readonly outcomeSaved: (address: CommandAddress) => boolean;
      readonly commandRunning: (address: CommandAddress) => boolean;
      readonly warn: (error: unknown) => void;
      readonly answerWithdrawal: (session: string, target: DeliveryReplyTarget) => Promise<void>;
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

  private entry(address: CommandAddress, restored = false): Receipt {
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
        restored,
        dirty: false,
        sending: false,
        recoverNative: false,
        stopAnswerDue: undefined,
        withdrawalAnswered: false,
      };
      this.receipts.set(key, receipt);
    }
    return receipt;
  }

  private track(receipt: Receipt): void {
    const { session_id, message_id } = receipt.address;
    let messages = this.acceptedBySession.get(session_id);
    let candidates = messages?.get(message_id);
    if (receipt.state === "accepted") {
      if (messages === undefined) {
        messages = new Map();
        this.acceptedBySession.set(session_id, messages);
      }
      if (candidates === undefined) {
        candidates = new Set();
        messages.set(message_id, candidates);
      }
      candidates.add(receipt);
    } else if (candidates?.delete(receipt)) {
      if (candidates.size === 0) messages?.delete(message_id);
      if (messages?.size === 0) this.acceptedBySession.delete(session_id);
    }
    if (
      receipt.dirty ||
      receipt.recoverNative ||
      receipt.stopAnswerDue !== undefined ||
      receipt.state === "written"
    ) {
      this.unfinished.add(receipt);
    } else {
      this.unfinished.delete(receipt);
      this.pending.delete(receipt);
    }
  }

  private writeRecord(file: string, record: NativeRecord): void {
    mkdirSync(dirname(file), { recursive: true, mode: 0o700 });
    writeAtomically(file, `${JSON.stringify(record)}\n`);
  }

  private appendRecord(record: NativeRecord): boolean {
    try {
      return this.options.append(record.session_id, NATIVE_WRITE_RECEIPT_ENTRY, record);
    } catch (error) {
      this.options.warn(error);
      return false;
    }
  }

  private persist(receipt: Receipt): void {
    this.track(receipt);
    if (receipt.state === "reserved") return;
    const record: NativeRecord = {
      ...receipt.address,
      state: receipt.state,
      ...(receipt.withdrawalAnswered ? { answered: true } : {}),
    };
    const file = this.file(receipt.address);
    let privateError: unknown;
    try {
      this.writeRecord(file, record);
      receipt.dirty = false;
    } catch (error) {
      privateError = error;
    }
    this.appendRecord(record);
    this.track(receipt);
    if (privateError !== undefined) throw privateError;
  }

  restore(session: string, entries: readonly unknown[], live: readonly unknown[]): void {
    if (this.session !== undefined && this.session !== session) {
      for (const receipt of this.receipts.values()) {
        if (
          receipt.address.session_id === this.session &&
          (receipt.state === "reserved" || receipt.state === "accepted")
        )
          receipt.restored = true;
      }
    }
    this.session = session;
    const reservations = requestedWriteReceipts(entries);
    const records = new Map<string, NativeRecord>();
    for (const data of customEntries(entries, NATIVE_WRITE_RECEIPT_ENTRY)) {
      const record = parseNativeWriteReceipt(data);
      if (record === undefined || record.session_id !== session) continue;
      records.set(handledAttemptKey(record.message_id, record.attempt), record);
    }
    for (const key of new Set([...reservations, ...records.keys()])) {
      const parsed = parseAttemptKey(key);
      if (parsed === undefined) continue;
      const address = {
        session_id: session,
        message_id: parsed.messageId,
        attempt: parsed.attempt,
      };
      const receipt = this.entry(address, true);
      if (receipt.dirty || receipt.sending) continue;
      let record = records.get(key);
      try {
        const saved = recordSchema.parse(JSON.parse(readFileSync(this.file(address), "utf8")));
        if (
          commandAddressKey(saved) === commandAddressKey(address) &&
          (record === undefined ||
            receiptRank[saved.state] > receiptRank[record.state] ||
            (saved.state === "withdrawn" &&
              record.state === "withdrawn" &&
              saved.answered === true))
        ) {
          record = saved;
        }
      } catch (error) {
        if (!hasErrnoCode(error, "ENOENT")) {
          this.options.warn(error);
          if (record !== undefined) receipt.dirty = true;
        }
      }
      if (
        record !== undefined &&
        (receipt.state === "reserved" || receiptRank[record.state] >= receiptRank[receipt.state])
      ) {
        if (record.state === "withdrawn") {
          if (record.answered === true || receipt.withdrawalAnswered) {
            receipt.withdrawalAnswered = true;
            receipt.stopAnswerDue = undefined;
          } else if (receipt.state !== "withdrawn") receipt.stopAnswerDue = { owed: "at-once" };
        }
        receipt.state = record.state;
      } else if (record === undefined && !reservations.has(key) && receipt.state === "reserved") {
        receipt.state = "cancelled";
      }
      this.track(receipt);
    }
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
        this.track(receipt);
      }
    }
    const candidates = new Map<string, Receipt[]>();
    for (const key of handledAttempts(custom)) {
      const parsed = parseAttemptKey(key);
      if (parsed === undefined) continue;
      const receipt = this.receipts.get(
        commandAddressKey({
          session_id: session,
          message_id: parsed.messageId,
          attempt: parsed.attempt,
        })
      );
      if (
        receipt === undefined ||
        !receipt.restored ||
        this.written(receipt.address) ||
        !(
          (receipt.state === "reserved" && reservations.has(key)) ||
          (receipt.state === "accepted" &&
            this.nativeAttempt(session, parsed.messageId) === receipt)
        )
      )
        continue;
      const pending = candidates.get(parsed.messageId);
      if (pending === undefined) candidates.set(parsed.messageId, [receipt]);
      else pending.push(receipt);
    }
    if (candidates.size === 0) return;
    const firstHandled = firstHandledPositions(entries);
    const bounds = [...candidates.keys()]
      .map((messageId) => ({ messageId, from: firstHandled.get(messageId) ?? entries.length }))
      .sort((left, right) => right.from - left.from);
    const liveEntries = new Set(live);
    let next = 0;
    for (let index = entries.length - 1; index >= 0 && candidates.size > 0; index--) {
      for (
        let bound = bounds[next];
        bound !== undefined && bound.from > index;
        bound = bounds[++next]
      )
        candidates.delete(bound.messageId);
      if (candidates.size === 0) break;
      const entry = entries[index];
      if (liveEntries.has(entry)) continue;
      const tag = userTurnMessageTag(entry);
      if (tag === undefined) continue;
      const pending = candidates.get(tag);
      if (pending === undefined) continue;
      for (const receipt of pending) {
        if (receipt.state === "accepted") this.seen(receipt.address);
        else {
          receipt.recoverNative = true;
          this.track(receipt);
        }
      }
      candidates.delete(tag);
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
      (receipt.state !== "withdrawn" || stopAnswerOwed(receipt.stopAnswerDue, Date.now()))
    );
  }

  retirable(address: CommandAddress): boolean {
    const state = this.receipts.get(commandAddressKey(address))?.state;
    return state === "reserved" || state === "accepted";
  }

  *restoredUnwrittenSends(session: string): IterableIterator<CommandAddress> {
    for (const receipt of this.receipts.values()) {
      if (
        receipt.restored &&
        receipt.address.session_id === session &&
        !this.written(receipt.address) &&
        (receipt.state === "reserved" || receipt.state === "accepted")
      )
        yield receipt.address;
    }
  }

  withdrawalOwed(address: CommandAddress): boolean {
    return stopAnswerOwed(this.receipts.get(commandAddressKey(address))?.stopAnswerDue, Date.now());
  }

  withdraw(address: CommandAddress): boolean {
    const receipt = this.entry(address);
    if (this.written(address) || receipt.state === "confirmed") return false;
    if (receipt.state === "withdrawn") return true;
    const record: NativeRecord = { ...receipt.address, state: "withdrawn" };
    this.writeRecord(this.file(receipt.address), record);
    receipt.state = "withdrawn";
    receipt.recoverNative = false;
    receipt.dirty = false;
    receipt.stopAnswerDue = { owed: "after-window", recordedAt: Date.now() };
    this.track(receipt);
    this.appendRecord(record);
    return true;
  }

  withdrawHanded(session: string, message: string): HandedWithdrawal | undefined {
    const receipt = this.nativeAttempt(session, message);
    if (receipt === undefined) return undefined;
    try {
      this.withdraw(receipt.address);
      return { address: receipt.address, recorded: true };
    } catch (error) {
      receipt.state = "withdrawn";
      receipt.recoverNative = false;
      receipt.dirty = true;
      receipt.stopAnswerDue = { owed: "at-once" };
      this.track(receipt);
      return { address: receipt.address, recorded: false, error };
    }
  }

  withdrawn(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.state === "withdrawn";
  }

  withdrawalUnnamed(address: CommandAddress): void {
    const receipt = this.receipts.get(commandAddressKey(address));
    if (receipt?.state !== "withdrawn" || receipt.withdrawalAnswered) return;
    receipt.stopAnswerDue = { owed: "at-once" };
  }

  withdrawalAnswered(address: CommandAddress): void {
    const receipt = this.receipts.get(commandAddressKey(address));
    if (receipt?.state !== "withdrawn" || receipt.withdrawalAnswered) return;
    receipt.stopAnswerDue = undefined;
    receipt.withdrawalAnswered = true;
    receipt.dirty = true;
    try {
      this.persist(receipt);
    } catch (error) {
      this.options.warn(error);
    }
  }

  withdrawalFinished(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.withdrawalAnswered === true;
  }

  withdrawals(address: CommandAddress): UserTurnWithdrawals {
    return {
      withdrawn: () => this.withdrawn(address),
      now: () => Date.now(),
      stopAnswerDue: () => this.receipts.get(commandAddressKey(address))?.stopAnswerDue,
      answer: (target) => this.options.answerWithdrawal(address.session_id, target),
      answered: async () => this.withdrawalAnswered(address),
    };
  }

  keepCard(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (receipt.state !== "reserved") return;
    receipt.state = "card";
    receipt.dirty = true;
    this.persist(receipt);
  }

  accepted(address: CommandAddress, accepted: AcceptedUserTurnDelivery): void {
    const receipt = this.entry(address);
    if (receipt.state === "withdrawn") return;
    receipt.restored = this.session !== undefined && this.session !== address.session_id;
    if (accepted.receipt !== "unwritten") receipt.recoverNative = false;
    switch (accepted.receipt) {
      case "legacy":
        this.cancel(address);
        return;
      case "written":
        receipt.state = "confirmed";
        break;
      case "settled":
        if (receipt.state === "written") {
          this.track(receipt);
          return;
        }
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

  retire(address: CommandAddress): void {
    const receipt = this.entry(address);
    if (
      receipt.state === "written" ||
      receipt.state === "confirmed" ||
      receipt.state === "withdrawn"
    )
      return;
    const record: NativeRecord = { ...receipt.address, state: "cancelled" };
    let privateError: unknown;
    try {
      this.writeRecord(this.file(receipt.address), record);
    } catch (error) {
      privateError = error;
    }
    if (!this.appendRecord(record) && privateError !== undefined) throw privateError;
    receipt.state = "cancelled";
    receipt.recoverNative = false;
    receipt.dirty = privateError !== undefined;
    this.track(receipt);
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

  cancel(address: CommandAddress): void {
    try {
      this.retire(address);
    } catch (error) {
      this.options.warn(error);
      const receipt = this.entry(address);
      receipt.state = "cancelled";
      receipt.recoverNative = false;
      receipt.dirty = true;
      this.track(receipt);
    }
  }

  awaitsNative(address: CommandAddress): boolean {
    const state = this.receipts.get(commandAddressKey(address))?.state;
    return state === "accepted" || state === "written";
  }

  written(address: CommandAddress): boolean {
    const receipt = this.receipts.get(commandAddressKey(address));
    return receipt?.state === "written" || receipt?.recoverNative === true;
  }

  confirmed(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.state === "confirmed";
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
    this.track(receipt);
  }

  private nativeAttempt(session: string, message: string): Receipt | undefined {
    const candidates = this.acceptedBySession.get(session)?.get(message);
    return candidates?.size === 1 ? candidates.values().next().value : undefined;
  }

  seenMessage(session: string, message: string): void {
    const match = this.nativeAttempt(session, message);
    if (match !== undefined) this.seen(match.address);
  }

  private async send(receipt: Receipt): Promise<void> {
    if (!this.options.outcomeSaved(receipt.address)) return;
    if (receipt.dirty) {
      try {
        this.persist(receipt);
      } catch (error) {
        if (!stopAnswerOwed(receipt.stopAnswerDue, Date.now())) throw error;
        this.options.warn(error);
      }
    }
    if (stopAnswerOwed(receipt.stopAnswerDue, Date.now())) {
      await this.recoverWithdrawal(receipt);
      return;
    }
    if (receipt.recoverNative) {
      const key = handledAttemptKey(receipt.address.message_id, receipt.address.attempt);
      await this.recoverOne(receipt, {
        receiptAttempts: () => (receipt.recoverNative ? [key] : []),
        retireReservation: () => this.retire(receipt.address),
        confirmReceipt: async () => {
          receipt.state = "confirmed";
          receipt.recoverNative = false;
          receipt.dirty = true;
          this.persist(receipt);
        },
        nativeWritten: () => this.written(receipt.address),
        settleNativeWrite: async (_key, confirm) => {
          this.seen(receipt.address);
          this.persist(receipt);
          await confirm();
          receipt.state = "confirmed";
          receipt.dirty = true;
          this.persist(receipt);
        },
      });
      return;
    }
    if (receipt.state !== "written") return;
    await actOnAttempt(
      handledAttemptKey(receipt.address.message_id, receipt.address.attempt),
      async () => {
        if (receipt.state !== "written" || !this.options.outcomeSaved(receipt.address)) return;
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
    );
  }

  private recoverOne(
    receipt: Receipt,
    state: UserTurnReservations,
    withdrawals?: UserTurnWithdrawals
  ): Promise<void> {
    const { address } = receipt;
    return recoverReservations({
      actorId: address.session_id,
      dispatch: () => this.options.dispatch(address.session_id),
      recovery: { kind: "native-only" },
      commandRunning: () => this.options.commandRunning(address),
      state,
      ...(withdrawals === undefined ? {} : { withdrawals }),
      warn: (_message, error) => this.options.warn(error),
      ...(this.options.queued === undefined ? {} : { queued: this.options.queued }),
    });
  }

  private async recoverWithdrawal(receipt: Receipt): Promise<void> {
    const { address } = receipt;
    const key = handledAttemptKey(address.message_id, address.attempt);
    const answered = async (): Promise<void> => this.withdrawalAnswered(address);
    await this.recoverOne(
      receipt,
      {
        receiptAttempts: () => (stopAnswerOwed(receipt.stopAnswerDue, Date.now()) ? [key] : []),
        retireReservation: answered,
        confirmReceipt: answered,
        nativeWritten: () => false,
        settleNativeWrite: answered,
      },
      this.withdrawals(address)
    );
  }

  flush(): void {
    for (const receipt of this.unfinished) {
      if (
        !receipt.sending &&
        (receipt.dirty ||
          receipt.recoverNative ||
          stopAnswerOwed(receipt.stopAnswerDue, Date.now()) ||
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
      void this.send(receipt)
        .catch((error: unknown) => this.options.warn(error))
        .finally(() => {
          receipt.sending = false;
          this.track(receipt);
          this.active--;
          this.pump();
        });
    }
  }
}
