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
 * The connection marks the series from the protocol. It begins when the page writes its SyncStep1
 * on a socket. ygo queues a series' messages back to back (`peer.writeSeries`), so once its first
 * message has come no other frame comes before its last. The series ends at the first of: the
 * SyncStep2, once applied; a frame that is no sync Update, once a message of the series has come;
 * the page's next SyncStep1; the socket's close. An answer that never ends therefore leaves no live
 * update read as part of it past the next frame of another kind.
 *
 * A series whose socket closes before its last part keeps what it recorded for the next
 * connection's series, which begins with it: that came only from the answer's messages, and no
 * frame comes while no socket is open. The next series' end, however it comes, drops it, but for
 * its socket's close before its last part, which keeps what both recorded for the series after.
 */

import type * as Y from "yjs";

/** A run of clocks of one client: `from` up to, not including, `to`. */
interface Clocks {
  readonly from: number;
  to: number;
}

/** What a series recorded: what its messages added and deleted, and how many were applied. */
interface Recorded {
  readonly added: Map<number, Clocks[]>;
  readonly deletes: Y.Transaction["deleteSet"][];
  readonly messages: number;
}

const seriesOfDoc = new WeakMap<Y.Doc, AnswerSeries>();

/** The answer series of the connection that syncs `doc`, where one does. */
export function answerSeriesOf(doc: Y.Doc): AnswerSeries | undefined {
  return seriesOfDoc.get(doc);
}

export class AnswerSeries {
  /** By client, what the series' messages added, in clock order; undefined while none runs. */
  private added: Map<number, Clocks[]> | undefined;
  /** What each of the series' messages deleted, in the order they came. */
  private deletes: Y.Transaction["deleteSet"][] = [];
  /** Whether a message of the series has come, and how many have been applied. */
  private started = false;
  private appliedMessages = 0;
  /** Whether a message of the series is being applied, and whether it is the last one. */
  private applying = false;
  private ending = false;
  /** What a series whose socket closed before its last part recorded, for the next one to begin with. */
  private kept: Recorded | undefined;
  private readonly endListeners = new Set<(kept: boolean) => void>();

  /** `origin` is the origin of the transactions that apply the connection's messages. */
  constructor(
    private readonly doc: Y.Doc,
    private readonly origin: unknown
  ) {
    seriesOfDoc.set(doc, this);
    doc.on("afterTransaction", this.record);
    doc.on("afterAllTransactions", this.applied);
  }

  /**
   * The page wrote a SyncStep1 on the socket: the series it gets begins, with what a series kept
   * at its socket's close, and any earlier ends.
   */
  opened(): void {
    this.closed();
    const kept = this.kept;
    this.kept = undefined;
    this.added = kept?.added ?? new Map();
    this.deletes = kept?.deletes ?? [];
    this.appliedMessages = kept?.messages ?? 0;
  }

  /** A sync message the provider is about to apply: an Update, or the SyncStep2 when `last`. */
  arriving(last: boolean): void {
    if (this.added === undefined) return;
    this.started = true;
    this.applying = true;
    this.ending = last;
  }

  /**
   * A frame of another kind came: it ends a series one of whose messages has come. Before that,
   * the frames the server queued as the socket opened, ahead of the answer, can still come.
   */
  otherFrame(): void {
    if (this.started) this.closed();
  }

  /** A new socket opened, or the series ended otherwise than by its socket's close: none runs. */
  closed(): void {
    this.end(false);
  }

  /**
   * The socket closed: the series ends, and what it recorded, a kept set included, is kept for the
   * next connection's series, once a message of it has been applied.
   */
  socketClosed(): void {
    if (this.added !== undefined && this.appliedMessages > 0) {
      this.kept = { added: this.added, deletes: this.deletes, messages: this.appliedMessages };
    }
    this.end(this.kept !== undefined);
  }

  /**
   * Calls `listener` each time a series ends, however it ends, with whether the next series begins
   * with what it recorded; answers what removes it.
   */
  onEnd(listener: (kept: boolean) => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  destroy(): void {
    this.closed();
    this.kept = undefined;
    this.endListeners.clear();
    this.doc.off("afterTransaction", this.record);
    this.doc.off("afterAllTransactions", this.applied);
    if (seriesOfDoc.get(this.doc) === this) seriesOfDoc.delete(this.doc);
  }

  private end(kept: boolean): void {
    const running = this.added !== undefined;
    this.added = undefined;
    this.deletes = [];
    this.started = false;
    this.appliedMessages = 0;
    this.applying = false;
    this.ending = false;
    if (running) for (const listener of this.endListeners) listener(kept);
  }

  /**
   * Whether Yjs may collect what the transaction it is cleaning up deleted: not while a message of
   * the series other than its last applies, since a later message reads what it deleted as the
   * answer in one frame reads it, before Yjs collects anything.
   */
  mayCollect(): boolean {
    return !this.applying || this.ending;
  }

  /** Whether `transaction` applies a message of the series. */
  carries(transaction: Y.Transaction): boolean {
    return this.applying && this.added !== undefined && transaction.origin === this.origin;
  }

  /**
   * Whether a reader of the series as one frame holds back what it records of `transaction`: a
   * message of the series other than its last part, recorded with the messages after it.
   */
  holdsRecord(transaction: Y.Transaction): boolean {
    return this.carries(transaction) && !this.ending;
  }

  /**
   * Whether `transaction` applies a message of the series after an earlier one of it: one that
   * a reader of the series reads with the messages before it, from before the first.
   */
  continues(transaction: Y.Transaction): boolean {
    return this.carries(transaction) && this.appliedMessages > 0;
  }

  /**
   * The lowest clock of `client` from which the series' messages added every clock up to
   * `clock`: `clock` itself where the message just before it added none of that client's.
   */
  addedFrom(client: number, clock: number): number {
    const runs = this.added?.get(client) ?? [];
    let from = clock;
    for (let index = runs.length - 1; index >= 0; index -= 1) {
      const run = runs[index];
      if (run.to < from) break;
      from = Math.min(from, run.from);
    }
    return from;
  }

  /** What the series' messages deleted so far, each message's delete set in the order it came. */
  deleted(): readonly Y.Transaction["deleteSet"][] {
    return this.deletes;
  }

  private readonly record = (transaction: Y.Transaction): void => {
    if (!this.carries(transaction) || this.added === undefined) return;
    if (transaction.deleteSet.clients.size > 0) this.deletes.push(transaction.deleteSet);
    for (const [client, to] of transaction.afterState) {
      const from = transaction.beforeState.get(client) ?? 0;
      if (to <= from) continue;
      const runs = this.added.get(client);
      const last = runs?.at(-1);
      if (last !== undefined && last.to === from) last.to = to;
      else if (runs === undefined) this.added.set(client, [{ from, to }]);
      else runs.push({ from, to });
    }
  };

  private readonly applied = (): void => {
    if (!this.applying) return;
    this.applying = false;
    this.appliedMessages += 1;
    if (this.ending) this.closed();
  };
}
