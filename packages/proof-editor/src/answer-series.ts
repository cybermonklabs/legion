/**
 * The state answer a page's SyncStep1 gets, as the series of messages ygo cuts it into: Updates
 * that each integrate on their own, then the SyncStep2 that ends it, always sent and empty when
 * nothing is left (ygo `sync.EncodeSyncStep2Split`, `crdt.SplitStateAsUpdateV1`). A client's
 * deletes ride in the message that brings its structs, and the deletes of a client with no new
 * structs go after every struct, so a copy can integrate in one message and the delete of the
 * element it replaces in a later one, or, in an answer cut into messages of 64 KiB, an earlier
 * one. The series records what each of its messages added and deleted, so the carry can read the
 * message that brings the last of a replacement as it reads the answer delivered in one frame
 * (`answerReading`).
 *
 * The connection marks the series from the protocol. The server writes a Stateless message whose
 * payload is `DOCUMENT_ANSWER_START_MESSAGE` first in its answer to the page's SyncStep1, in the
 * same write as the answer's parts, so nothing comes between it and the first part, and the
 * series begins there. ygo joins the page's socket to the room's broadcasts as it opens, so live
 * Updates of other writers can come after the page's SyncStep1 and before the marker; no series
 * runs then, and each is read on its own, as a live frame. The series ends at the first of: the
 * SyncStep2, once applied; the page's next SyncStep1; that socket's close, or the open of the
 * page's next socket where it comes first, as where the provider replaces a socket it found
 * silent before that socket's close event. A server that writes no marker starts no series: the
 * page reads each message of its answer on its own, as at `main`.
 *
 * From the page's SyncStep1 until a marker, the page records what each message of the connection
 * added up to the answer's SyncStep2, or, where the socket closes first, up to the SyncStep2 of
 * the next connection's answer (`unmarkedCopies`): a message read alone that deletes an element
 * whose copy one of them brought plans no carry for it, as at `main`, since that message names
 * no replacer and reads every letter of the page's as one the copy's writer never had. A copy
 * that a live message brings after the SyncStep2 reads as ever. The record ends at the next
 * marker or at the next SyncStep1 of the page after that SyncStep2; one whose socket closed
 * before its SyncStep2 answers through the end of the series that marker begins
 * (`droppedCopies`).
 *
 * A series whose socket closes before its last part keeps what it recorded for the next marked
 * series, which begins with it and goes on in it; nothing changes it while it waits. A live
 * Update that comes while it waits reads on its own and is no part of it. The wait ends at that
 * marker, at the page's close, and at the SyncStep2 of an answer that came with no marker, which
 * drops it, so no later marked series begins with what an older answer kept. The next series'
 * end drops what it began with, but for its socket's close before its last part, which keeps what
 * that series recorded, the kept set included, for the series after. A message read alone that
 * deletes an element whose copy the kept set brought plans no carry for it either, while the set
 * waits and through the series that begins with it (`droppedCopies`).
 *
 * After a remote transaction that changed a text with formatting, Yjs runs a format cleanup of
 * its own: a local transaction with no origin, begun once every `afterTransaction` listener has
 * returned, that deletes format items which set nothing any more. The answer in one frame runs
 * none before the carry reads it, so the series records the cleanup after a message other than
 * its last as part of that message (`recordsFormatCleanup`): a later message reads what it
 * deleted as the series' delete, not as the page's before the series.
 *
 * Yjs collects deleted content only as the transaction that deleted it ends, and not that of a
 * message of the series other than its last, nor that of the format cleanup it records with such
 * a message (`mayCollect`), since a later message reads it; the series collects that content
 * itself where it ends, but for what a socket's close keeps.
 */

import * as Y from "yjs";
import type { ItemId } from "./item-ranges";

/** A run of clocks of one client: `from` up to, not including, `to`. */
interface Clocks {
  readonly from: number;
  to: number;
}

/**
 * What a series recorded: what its messages added and deleted, and how many were applied. The
 * series that begins with a kept set records on in that set's record, which nothing else holds
 * then.
 */
interface Recorded {
  readonly added: Map<number, Clocks[]>;
  readonly deletes: Y.Transaction["deleteSet"][];
  messages: number;
}

/**
 * A running series: the socket it came on; whether it began with a kept set; what the messages of
 * an answer that came with no marker added before their socket closed, where this series' marker
 * came after them; what it recorded, the kept set included; and whether a message of it is being
 * applied, a part or the last part.
 */
interface Running {
  readonly socket: unknown;
  readonly continuesKept: boolean;
  readonly droppedUnmarked: Map<number, Clocks[]> | undefined;
  readonly recorded: Recorded;
  applying: "no" | "part" | "last";
}

/**
 * The messages of the connection since the page's SyncStep1 while no marker came: the socket the
 * SyncStep1 went out on; what they added up to the answer's SyncStep2, or across a socket that
 * closed before it; whether this record goes on from one whose socket closed so; whether that
 * SyncStep2 has been applied; and whether the socket closed before it.
 */
interface Unmarked {
  readonly socket: unknown;
  readonly added: Map<number, Clocks[]>;
  readonly continuesDropped: boolean;
  ended: boolean;
  dropped: boolean;
}

/** Records into `added` the clocks `transaction` added. */
function recordAdded(added: Map<number, Clocks[]>, transaction: Y.Transaction): void {
  for (const [client, to] of transaction.afterState) {
    const from = transaction.beforeState.get(client) ?? 0;
    if (to <= from) continue;
    const runs = added.get(client);
    const last = runs?.at(-1);
    if (last !== undefined && last.to === from) last.to = to;
    else if (runs === undefined) added.set(client, [{ from, to }]);
    else runs.push({ from, to });
  }
}

/**
 * Whether an item that came before `transaction` is one of `records` added; undefined where they
 * hold nothing.
 */
function addedIn(
  transaction: Y.Transaction,
  records: readonly (Map<number, Clocks[]> | undefined)[]
): ((id: ItemId) => boolean) | undefined {
  const held = records.filter(
    (added): added is Map<number, Clocks[]> => added !== undefined && added.size > 0
  );
  if (held.length === 0) return undefined;
  return ({ client, clock }) =>
    clock < (transaction.beforeState.get(client) ?? 0) &&
    held.some((added) =>
      (added.get(client) ?? []).some(({ from, to }) => clock >= from && clock < to)
    );
}

/** What the carry reads of the connection's answer series; the connection alone marks it. */
export interface AnswerSeriesReader {
  /** Whether `transaction` applies a message of the series. */
  carries(transaction: Y.Transaction): boolean;
  /**
   * Whether a reader of the series as one frame holds back what it records of `transaction`: a
   * message of the series other than its last part, recorded with the messages after it.
   */
  holdsRecord(transaction: Y.Transaction): boolean;
  /**
   * Whether `transaction` applies a message of the series after an earlier one of it: one that a
   * reader of the series reads with the messages before it, from before the first.
   */
  continues(transaction: Y.Transaction): boolean;
  /**
   * The lowest clock of `client` from which the series' messages added every clock up to
   * `clock`: `clock` itself where the message just before it added none of that client's.
   */
  addedFrom(client: number, clock: number): number;
  /**
   * What the series' messages deleted so far: each message's delete set, and that of the format
   * cleanup recorded with it (`AnswerSeries.recordsFormatCleanup`), in the order they came.
   */
  deleted(): readonly Y.Transaction["deleteSet"][];
  /**
   * Where `transaction` comes, whether an earlier message added an item as part of an answer the
   * page reads in parts it cannot join: one that came with no marker (`unmarkedCopies`), or one
   * whose socket closed before its last part (`droppedCopies`). Undefined where no such message is
   * recorded.
   */
  earlierCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined;
  /**
   * Calls `listener` each time a series ends, with whether the next series begins with what it
   * recorded. Answers what removes it.
   */
  onEnd(listener: (kept: boolean) => void): () => void;
}

const seriesOfDoc = new WeakMap<Y.Doc, AnswerSeries>();

/** The answer series of the connection that syncs `doc`, where one does, as the carry reads it. */
export function answerSeriesOf(doc: Y.Doc): AnswerSeriesReader | undefined {
  return seriesOfDoc.get(doc);
}

/** What a series that began with nothing begins with. */
function nothing(): Recorded {
  return { added: new Map(), deletes: [], messages: 0 };
}

export class AnswerSeries implements AnswerSeriesReader {
  /** The series that runs, if one does. */
  private running: Running | undefined;
  /** What a series whose socket closed before its last part recorded, for the next one to begin with. */
  private kept: Recorded | undefined;
  /** What the messages of an answer with no marker added, while no marker has come since. */
  private unmarked: Unmarked | undefined;
  /** Whether a SyncStep2 is applying while no series runs: the end of an answer with no marker. */
  private unmarkedEnding = false;
  /**
   * Whether Yjs is cleaning up a message of the series other than its last, or the format cleanup
   * recorded with it.
   */
  private keepsDeletes = false;
  /** The message of the series, other than its last, after which Yjs's format cleanup begins. */
  private cleaning: Y.Transaction | undefined;
  /** The last transaction to begin while `cleaning` is set, where it is local with no origin. */
  private cleanup: Y.Transaction | undefined;
  private readonly endListeners = new Set<(kept: boolean) => void>();

  /** `origin` is the origin of the transactions that apply the connection's messages. */
  constructor(
    private readonly doc: Y.Doc,
    private readonly origin: unknown
  ) {
    seriesOfDoc.set(doc, this);
    doc.on("beforeTransaction", this.began);
    doc.on("afterTransaction", this.record);
    doc.on("afterTransactionCleanup", this.cleaned);
    doc.on("afterAllTransactions", this.applied);
  }

  /**
   * The server marked where its answer starts on `socket`: the series begins with what a series
   * kept at its socket's close, and any earlier one ends.
   */
  opened(socket: unknown): void {
    this.closed();
    const unmarked = this.unmarked;
    this.running = {
      applying: "no",
      continuesKept: this.kept !== undefined,
      droppedUnmarked: unmarked?.continuesDropped === true ? unmarked.added : undefined,
      recorded: this.kept ?? nothing(),
      socket,
    };
    this.kept = undefined;
    this.unmarked = undefined;
    this.unmarkedEnding = false;
  }

  /**
   * `socket` opened: a series or a record of another socket's messages ends as that socket's
   * close ends it, since the provider can open the next socket before the close event of the one
   * it replaced, which then ends nothing.
   */
  socketOpened(socket: unknown): void {
    const running = this.running;
    if (running !== undefined && running.socket !== socket) this.socketClosed(running.socket);
    const unmarked = this.unmarked;
    if (unmarked !== undefined && unmarked.socket !== socket) this.socketClosed(unmarked.socket);
  }

  /**
   * The page wrote its SyncStep1 on `socket`: the series that runs ends, and the page records the
   * messages of the connection until the answer's SyncStep2, or until a marker comes. What the
   * messages of an answer whose socket closed before its SyncStep2 added goes on into this record.
   */
  syncStep1Written(socket: unknown): void {
    this.closed();
    const dropped = this.unmarked?.dropped === true ? this.unmarked.added : undefined;
    this.unmarked = {
      added: dropped ?? new Map(),
      continuesDropped: dropped !== undefined,
      dropped: false,
      ended: false,
      socket,
    };
  }

  /**
   * A sync message the provider is about to apply: an Update, or the SyncStep2 when `last`. A
   * SyncStep2 with no series running ends an answer that came with no marker, and with it the wait
   * of a kept set.
   */
  arriving(last: boolean): void {
    if (this.running !== undefined) this.running.applying = last ? "last" : "part";
    else if (last) this.unmarkedEnding = true;
  }

  /** The series ended otherwise than by its socket's close: none runs, and nothing is kept. */
  closed(): void {
    const running = this.running;
    if (running === undefined) return;
    this.running = undefined;
    this.end(running.recorded, false);
  }

  /**
   * `socket` closed: the series that came on it ends, and what it recorded, a kept set included,
   * is kept for the next connection's series, once a message of it has been applied. Another
   * socket's close, such as an older one's that closes late, ends nothing.
   */
  socketClosed(socket: unknown): void {
    const unmarked = this.unmarked;
    if (unmarked !== undefined && unmarked.socket === socket && !unmarked.ended) {
      unmarked.dropped = true;
    }
    const running = this.running;
    if (running === undefined || running.socket !== socket) return;
    this.running = undefined;
    const kept = running.recorded.messages > 0;
    if (kept) this.kept = running.recorded;
    this.end(running.recorded, kept);
  }

  onEnd(listener: (kept: boolean) => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  destroy(): void {
    this.closed();
    this.kept = undefined;
    this.unmarked = undefined;
    this.unmarkedEnding = false;
    this.endListeners.clear();
    this.doc.off("beforeTransaction", this.began);
    this.doc.off("afterTransaction", this.record);
    this.doc.off("afterTransactionCleanup", this.cleaned);
    this.doc.off("afterAllTransactions", this.applied);
    if (seriesOfDoc.get(this.doc) === this) seriesOfDoc.delete(this.doc);
  }

  /**
   * Whether Yjs may collect what the transaction it is cleaning up deleted: not for a message of
   * the series other than its last, nor for the format cleanup recorded with it, since a later
   * message reads what they deleted as the answer in one frame reads it, before Yjs collects
   * anything. Every other transaction, such as one a listener writes in that message's batch,
   * collects as ever, since nothing records its deletes.
   */
  mayCollect(): boolean {
    return !this.keepsDeletes;
  }

  /**
   * Whether `transaction` is the format cleanup Yjs ran after a message of the series other than
   * its last, which the series records as part of that message: the last transaction to begin
   * between that message's `afterTransaction` and its `afterTransactionCleanup`, local and with no
   * origin. Yjs begins that cleanup in that window once every `afterTransaction` listener has
   * returned, so a transaction a listener writes there begins before it.
   */
  recordsFormatCleanup(transaction: Y.Transaction): boolean {
    return transaction === this.cleanup;
  }

  carries(transaction: Y.Transaction): boolean {
    return (
      this.running !== undefined &&
      this.running.applying !== "no" &&
      transaction.origin === this.origin
    );
  }

  holdsRecord(transaction: Y.Transaction): boolean {
    return this.carries(transaction) && this.running?.applying === "part";
  }

  continues(transaction: Y.Transaction): boolean {
    return this.carries(transaction) && (this.running?.recorded.messages ?? 0) > 0;
  }

  addedFrom(client: number, clock: number): number {
    const runs = this.running?.recorded.added.get(client) ?? [];
    let from = clock;
    for (let index = runs.length - 1; index >= 0; index -= 1) {
      const run = runs[index];
      if (run.to < from) break;
      from = Math.min(from, run.from);
    }
    return from;
  }

  deleted(): readonly Y.Transaction["deleteSet"][] {
    return this.running?.recorded.deletes ?? [];
  }

  earlierCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    const unmarked = this.unmarkedCopies(transaction);
    const dropped = this.droppedCopies(transaction);
    if (unmarked === undefined || dropped === undefined) return unmarked ?? dropped;
    return (id) => unmarked(id) || dropped(id);
  }

  /**
   * Where `transaction` comes while no marker came since the page's SyncStep1: whether an item
   * was added by an earlier message of that unmarked answer, up to its SyncStep2 (`Unmarked`);
   * undefined where no such answer's messages are recorded.
   */
  unmarkedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    return addedIn(transaction, [this.unmarked?.added]);
  }

  /**
   * Where `transaction` comes, whether an item was added by an earlier message of an answer whose
   * socket closed before its last part: of the kept set, while it waits and through the series
   * that begins with it, whose own messages count with it; and of an answer with no marker,
   * through the end of the series the next marker begins. Undefined where neither is recorded.
   */
  droppedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    const running = this.running;
    return addedIn(transaction, [
      this.kept?.added,
      running?.continuesKept === true ? running.recorded.added : undefined,
      running?.droppedUnmarked,
    ]);
  }

  /** Takes the last transaction to begin while a message's format cleanup may begin (`cleanup`). */
  private readonly began = (transaction: Y.Transaction): void => {
    if (this.cleaning === undefined) return;
    this.cleanup = transaction.local && transaction.origin === null ? transaction : undefined;
  };

  private readonly record = (transaction: Y.Transaction): void => {
    const running = this.running;
    const unmarked = this.unmarked;
    const cleanup = this.recordsFormatCleanup(transaction);
    this.keepsDeletes =
      running?.applying === "part" && (transaction.origin === this.origin || cleanup);
    if (running === undefined) {
      if (unmarked !== undefined && !unmarked.ended && transaction.origin === this.origin) {
        recordAdded(unmarked.added, transaction);
      }
      return;
    }
    if (!this.carries(transaction) && !cleanup) return;
    const { added, deletes } = running.recorded;
    if (transaction.deleteSet.clients.size > 0) deletes.push(transaction.deleteSet);
    recordAdded(added, transaction);
    if (running.applying === "part" && transaction._needFormattingCleanup) {
      this.cleaning = transaction;
    }
  };

  private readonly cleaned = (transaction: Y.Transaction): void => {
    if (transaction === this.cleaning) this.cleaning = undefined;
  };

  private readonly applied = (): void => {
    this.keepsDeletes = false;
    this.cleanup = undefined;
    const running = this.running;
    if (running === undefined) {
      if (!this.unmarkedEnding) return;
      this.unmarkedEnding = false;
      if (this.unmarked !== undefined) this.unmarked.ended = true;
      const kept = this.kept;
      this.kept = undefined;
      if (kept !== undefined) this.end(kept, false);
      return;
    }
    if (running.applying === "no") return;
    const last = running.applying === "last";
    running.applying = "no";
    running.recorded.messages += 1;
    if (last) this.closed();
  };

  /**
   * Tells the end listeners that a series ended, and whether the next one begins with
   * `recorded`; where it does not, lets go what its messages deleted, as Yjs does at the end of the
   * transaction that deleted it, which a message of the series kept (`mayCollect`). The listeners
   * come first: the carry's log records then the messages it held back, which reads that content
   * and skips what Yjs collected.
   */
  private end(recorded: Recorded, kept: boolean): void {
    for (const listener of this.endListeners) listener(kept);
    if (kept || !this.doc.gc) return;
    for (const deleteSet of recorded.deletes) Y.tryGc(deleteSet, this.doc.store, this.doc.gcFilter);
  }
}
