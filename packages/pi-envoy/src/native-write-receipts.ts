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
  // `withdrawn`: a Stop withdrew the Send before Oh My Pi wrote it, while the plugin still held it
  // or from Oh My Pi's own queue.
  state: z.enum(["accepted", "card", "written", "confirmed", "cancelled", "withdrawn"]),
  // A withdrawal's answer is finished: Dispatch holds the outcome of the attempt a Stop withdrew,
  // so a restart asks it nothing more of it (`withdrawalAnswered`). An older build's schema drops
  // the key and reads the record as withdrawn.
  answered: z.literal(true).optional(),
});
type NativeRecord = z.infer<typeof recordSchema>;

/** `data` as a saved native write receipt (`NATIVE_WRITE_RECEIPT_ENTRY`), or undefined where it is
 *  none. */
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
  // Until a frame's answer hands this restored Send back to the live process.
  restored: boolean;
  dirty: boolean;
  sending: boolean;
  // Old transcripts have no exact native-write record. Recovery must authorize the attempt
  // before its message tag can be used; a handled card is never positive receipt evidence.
  recoverNative: boolean;
  // When the answer of the Stop that withdrew the Send is owed to Dispatch (`stopAnswerOwed`):
  // at once for a withdrawal a process before this one recorded and did not finish, for one whose
  // record this process could not write (`withdrawHanded`), and for any other no `stopped` answer
  // names (`withdrawalUnnamed`); and timed from its record, on `Date.now`'s clock, for one this
  // process recorded. None once the withdrawal is finished (`withdrawalAnswered`), or for a Send
  // no Stop withdrew.
  stopAnswerDue: StopAnswerDue | undefined;
  // Whether Dispatch holds the outcome of the attempt a Stop withdrew (`withdrawalAnswered`),
  // saved with the record (`answered`).
  withdrawalAnswered: boolean;
}

/** What a Stop's withdrawal of a Send from Oh My Pi's queue came to (`withdrawHanded`): the
 *  attempt it withdrew, and whether its record is written, or the failure that kept it from
 *  disk. */
type HandedWithdrawal =
  | { readonly address: CommandAddress; readonly recorded: true }
  | { readonly address: CommandAddress; readonly recorded: false; readonly error: unknown };

/** Owns receipt persistence, exact attempt bindings and the bounded confirmation queue. */
export class NativeWriteReceipts {
  private readonly receipts = new Map<string, Receipt>();
  // Native tags identify a message, not an attempt. Keep all its accepted candidates so an
  // ambiguous tag never confirms either one, without scanning completed receipt history.
  private readonly acceptedBySession = new Map<string, Map<string, Set<Receipt>>>();
  private readonly unfinished = new Set<Receipt>();
  private session: string | undefined;
  private readonly pending = new Set<Receipt>();
  private active = 0;

  constructor(
    private readonly options: {
      readonly env: NodeJS.ProcessEnv;
      readonly dispatch: (session: string) => Promise<DispatchClient | undefined>;
      /** Appends an entry to the transcript of the session `session`, and answers whether that
       *  transcript now holds it: false where the host has another session's transcript open,
       *  which takes nothing of this one's. */
      readonly append: (session: string, type: string, data: unknown) => boolean;
      // Dispatch hears of an attempt's native write only once its command outcome is saved.
      readonly outcomeSaved: (address: CommandAddress) => boolean;
      /** Whether a live command still owns this receipt's attempt. Read inside recovery's owner. */
      readonly commandRunning: (address: CommandAddress) => boolean;
      readonly warn: (error: unknown) => void;
      /** Posts on the attempt `target` names, as the session `session`, the Stop's error reply of
       *  a Send whose withdrawal's answer is owed, and resolves once Dispatch holds it. Its caller
       *  holds the attempt's owner. */
      readonly answerWithdrawal: (session: string, target: DeliveryReplyTarget) => Promise<void>;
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

  // Private state belongs to the original recipient even while another transcript is open.
  // The custom record also survives compaction without reading any old message body. Answers
  // whether the session's transcript holds the record.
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
      // The host drops the left session's holds. Its next Stop must see these Sends even
      // before redelivery. Re-reading the same live session leaves its handoffs alone.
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
          // Keep the transcript evidence and retry private persistence on the next flush.
          if (record !== undefined) receipt.dirty = true;
        }
      }
      if (
        record !== undefined &&
        (receipt.state === "reserved" || receiptRank[record.state] >= receiptRank[receipt.state])
      ) {
        // Completion is monotonic, including a private completion whose transcript append
        // failed and a second restore that already found the stale withdrawal owed.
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
    // Older entries can be cold: role is hot, but reading tag can decompress an old block.
    // Open them only for restored attempts still missing native evidence, newest first, and no
    // further back than the message's first handled record: the plugin records an attempt handled
    // before it hands any attempt of the message to Oh My Pi, so no older row is its write. The
    // walk ends once every candidate is found or passed. No scan reads message content.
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
    // Each candidate's lower bound, nearest the end first, so the walk drops them in order.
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
          // The tag names only the message. Dispatch's recovery must authorize this attempt.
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

  /** Whether `address` holds a reservation `retire` would end: one reserved or accepted, with no
   *  native write, outcome or withdrawal saved. A retirement neither store took leaves it so. */
  retirable(address: CommandAddress): boolean {
    const state = this.receipts.get(commandAddressKey(address))?.state;
    return state === "reserved" || state === "accepted";
  }

  /** Restored reservations or acceptances no frame has handed back to this process yet.
   *  Stop still checks saved command outcomes and live host holds. */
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

  /** Whether a Stop withdrew the Send of `address` and its answer is owed to Dispatch now
   *  (`stopAnswerOwed`): a frame of its attempt then goes on to its accept step, which answers
   *  it. */
  withdrawalOwed(address: CommandAddress): boolean {
    return stopAnswerOwed(this.receipts.get(commandAddressKey(address))?.stopAnswerDue, Date.now());
  }

  /** Records that a Stop withdrew the Send of `address` before Oh My Pi wrote it, and answers
   *  whether it did: a Send Oh My Pi already wrote stays written. The private record is on disk
   *  when this returns true, before the receipt reads as withdrawn, and no later answer of the
   *  Send's accept, frame of its attempt or restart hands it to Oh My Pi. It throws, leaving the
   *  receipt as it was, when that record cannot be written. */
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

  /** Records, as `withdraw` does, that a Stop withdrew from Oh My Pi's queue the Send of the
   *  message `message` the session `session` handed it: the one attempt of that message Dispatch
   *  accepted. A message no accepted receipt names withdraws nothing. Oh My Pi holds the Send no
   *  more: where its record cannot be written, the receipt still reads as withdrawn in this
   *  process, so no frame of its attempt hands it to Oh My Pi again, and the next flush writes the
   *  record again. The Stop then leaves the Send out of its answer, so Dispatch never records
   *  that Stop's answer for it, and its answer is owed at once: the Stop posts its error reply as
   *  one action on the attempt's owner, and the next flush's step queues behind that reply. The
   *  step finds the attempt settled, or posts the reply once where the Stop's post failed. */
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

  /** Records that no `stopped` answer names the withdrawn Send of `address`, so Dispatch never
   *  records that Stop's answer for it: its answer is owed at once (`stopAnswerOwed`), and the
   *  next flush posts the Stop's error reply where the Stop's own post failed. In memory only:
   *  a restart reads every unfinished withdrawal as owed at once. A withdrawal already finished,
   *  or a Send no Stop withdrew, is left as it is. */
  withdrawalUnnamed(address: CommandAddress): void {
    const receipt = this.receipts.get(commandAddressKey(address));
    if (receipt?.state !== "withdrawn" || receipt.withdrawalAnswered) return;
    receipt.stopAnswerDue = { owed: "at-once" };
  }

  /** Records that Dispatch holds the outcome of the withdrawn attempt of `address`: no answer of
   *  its withdrawal is owed from then on, and none after a restart (`answered`). A record that
   *  cannot be written is a warning, and the next flush writes it again. */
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

  /** Whether Dispatch holds the outcome of the withdrawn attempt of `address`, as a frame or a
   *  recovery that finished the withdrawal recorded it (`withdrawalAnswered`). */
  withdrawalFinished(address: CommandAddress): boolean {
    return this.receipts.get(commandAddressKey(address))?.withdrawalAnswered === true;
  }

  /** The record of the Stop's withdrawal of the Send of `address`, as the accept step and a
   *  recovery read it (`UserTurnWithdrawals`). */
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
    // A Send accepted for this process's session is a live one: a Stop withdraws it through the
    // live handoff or host queue, not the restored-receipt path.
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
        // Dispatch keeps the write receipt apart from the outcome that settled the attempt: a
        // native write already seen stays for `send` to post, so the turn shows as written.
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

  /** Retires the reservation of `address`: its frame keeps the Send's card, Dispatch refused the
   *  attempt for good, or a server without write receipts accepted it. It returns once the private
   *  record or the session's own transcript holds the cancellation, so no restart recovers the
   *  reservation and hands the Send over again besides its card. Where neither takes it, it throws
   *  the private record's failure and leaves the receipt as it was, still recoverable and still the
   *  message's native candidate: the next frame or pass recovers the reservation rather than
   *  reading it retired. A Send already written, confirmed or withdrawn keeps its state. */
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
    // A record the transcript alone took: the next flush writes the private one again.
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

  /** Cancels the reservation of `address` once its typed input submitted nothing and so wrote
   *  nothing natively (`runTypedInput`: a command that ran, or an input Oh My Pi refused or failed
   *  to take), or after `retire` retired it already (`accepted`'s legacy answer). Each caller runs
   *  it as an action on the attempt's owner. The receipt reads cancelled at once, so no native row
   *  of the message confirms a write the input never made; a command's saved outcome, not this
   *  record, keeps the command from running again. A cancellation neither store took is a warning,
   *  and the next flush writes it again. */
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

  /** Native evidence also includes an old tagged row whose acceptance recovery is still pending.
   *  It prevents a duplicate handoff or withdrawal, but only recovery may authorize its receipt. */
  written(address: CommandAddress): boolean {
    const receipt = this.receipts.get(commandAddressKey(address));
    return receipt?.state === "written" || receipt?.recoverNative === true;
  }

  /** Whether Dispatch holds this attempt's native write, reply or host failure. */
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
    // A native tag names only the message. Its accepting attempt must be unambiguous.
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
        // A withdrawal whose record the disk refuses still owes Dispatch the Stop's error reply
        // (`withdrawHanded`): the failed write is a warning, the recovery below answers it, and
        // the next flush writes the record again.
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
      // The step reads `recoverNative` when its turn at the attempt's owner comes: a frame of the
      // attempt may have settled it meanwhile.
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
        // A frame or a queued recovery may have settled the receipt before this action began.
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

  /** Recovers the attempt of `receipt` alone, as one action on its owner (`recoverReservations`),
   *  with `state` as its reservation and `withdrawals` as its Stop's withdrawal, where it has
   *  one. */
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

  /** Recovers a withdrawn attempt whose Stop answer is owed, as one action on its owner
   *  (`recoverOne`): Dispatch's answer that it holds the attempt accepted and unsettled gets the
   *  Stop's error reply, and any other answer, or Dispatch's final refusal, leaves nothing owed.
   *  Where Dispatch finds no acceptance of the attempt, the unaccepted path's accept gives that
   *  answer, so an accept a process before this one sent cannot commit after it unanswered. A
   *  step whose `/recover` started before the answer was owed finishes nothing, and the step reads
   *  the owed answer when its turn comes: a frame of the attempt may have finished it meanwhile. */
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
        // A withdrawn Send is never written.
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
      // Failed work is not enqueued here: a later event or heartbeat retries it.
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
