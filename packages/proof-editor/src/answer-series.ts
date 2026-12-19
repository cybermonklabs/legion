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
 * SyncStep2, once applied; the page's next SyncStep1; that socket's close. A server that writes no
 * marker starts no series: the page reads each message of its answer on its own, as at `main`.
 * From the page's SyncStep1 until a marker, the page records what each message of the connection
 * added up to the answer's SyncStep2, or, where the socket closes first, up to the SyncStep2 of
 * the next connection's answer (`unmarkedCopies`): a message read alone that deletes an element
 * whose copy one of them brought plans no carry for it, as at `main`, since that message names
 * no replacer and reads every letter of the page's as one the copy's writer never had. A copy
 * that a live message brings after the SyncStep2 reads as ever. The record ends at the next
 * marker or at the next SyncStep1 of the page after that SyncStep2.
 *
 * A series whose socket closes before its last part keeps a copy of what it recorded for the next
 * marked series, which begins with it. A live Update that comes while it waits reads on its own and
 * is no part of it. The wait ends at that marker, at the page's close, and at the SyncStep2 of an
 * answer that came with no marker, which drops it, so no later marked series begins with what an
 * older answer kept. The next series' end drops what it began with, but for its socket's close
 * before its last part, which keeps what that series recorded, the kept set included, for the
 * series after.
 *
 * Yjs collects deleted content only as the transaction that deleted it ends, and not while a
 * message of the series other than its last applies (`mayCollect`), since a later message reads
 * it; the series collects that content itself where it ends, but for what a socket's close keeps.
 */

import * as Y from "yjs";
import { forEachStructIn, type ItemId } from "./item-ranges";

/** A run of clocks of one client: `from` up to, not including, `to`. */
interface Clocks {
  readonly from: number;
  to: number;
}

/**
 * What a series recorded: what its messages added and deleted, and how many were applied. A series
 * changes only a record of its own, never the one it began with (`own`).
 */
interface Recorded {
  readonly added: Map<number, Clocks[]>;
  readonly deletes: Y.Transaction["deleteSet"][];
  messages: number;
}

/**
 * A running series: the socket it came on; what it began with, a kept set; what it recorded, that
 * included; and whether a message of it is being applied, a part or the last part.
 */
interface Running {
  readonly socket: unknown;
  readonly carried: Recorded;
  recorded: Recorded;
  applying: "no" | "part" | "last";
}

/**
 * The messages of the connection since the page's SyncStep1 while no marker came: the socket the
 * SyncStep1 went out on; what they added up to the answer's SyncStep2, or across a socket that
 * closed before it; whether that SyncStep2 is being applied or has been; and whether the socket
 * closed before it.
 */
interface Unmarked {
  readonly socket: unknown;
  readonly added: Map<number, Clocks[]>;
  answer: "open" | "ending" | "ended";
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
  /** What the series' messages deleted so far, each message's delete set in the order it came. */
  deleted(): readonly Y.Transaction["deleteSet"][];
  /**
   * Where `transaction` comes while no marker came since the page's SyncStep1: whether an item
   * was added by an earlier message of that unmarked answer, up to its SyncStep2 (`Unmarked`);
   * undefined where no such answer's messages are recorded.
   */
  unmarkedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined;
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

/** A copy of `recorded` that the series it goes to can extend, leaving `recorded` as it is. */
function copyOf(recorded: Recorded): Recorded {
  return {
    added: new Map(
      [...recorded.added].map(([client, runs]) => [client, runs.map((run) => ({ ...run }))])
    ),
    deletes: [...recorded.deletes],
    messages: recorded.messages,
  };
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
  /** Whether the SyncStep2 of an answer with no marker is applying while a kept set waits. */
  private keptEnding = false;
  /** What the messages of an answer with no marker added, while no marker has come since. */
  private unmarked: Unmarked | undefined;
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
   * The server marked where its answer starts on `socket`: the series begins, with a copy of what
   * a series kept at its socket's close, and any earlier one ends.
   */
  opened(socket: unknown): void {
    this.closed();
    const carried = this.kept ?? nothing();
    this.kept = undefined;
    this.keptEnding = false;
    this.unmarked = undefined;
    this.running = { applying: "no", carried, recorded: carried, socket };
  }

  /**
   * The page wrote its SyncStep1 on `socket`: the series that runs ends, and the page records the
   * messages of the connection until the answer's SyncStep2, or until a marker comes. What the
   * messages of an answer whose socket closed before its SyncStep2 added goes on into this record.
   */
  syncStep1Written(socket: unknown): void {
    this.closed();
    const carried = this.unmarked?.dropped === true ? this.unmarked.added : new Map();
    this.unmarked = { added: carried, answer: "open", dropped: false, socket };
  }

  /**
   * A sync message the provider is about to apply: an Update, or the SyncStep2 when `last`. A
   * SyncStep2 with no series running ends an answer that came with no marker, and with it the wait
   * of a kept set.
   */
  arriving(last: boolean): void {
    if (this.running !== undefined) this.running.applying = last ? "last" : "part";
    else if (last && this.kept !== undefined) this.keptEnding = true;
    if (this.running === undefined && last && this.unmarked?.answer === "open") {
      this.unmarked.answer = "ending";
    }
  }

  /** A new socket opened, or the series ended otherwise than by its socket's close: none runs. */
  closed(): void {
    const running = this.running;
    if (running === undefined) return;
    this.running = undefined;
    for (const listener of this.endListeners) listener(false);
    this.collect(running.recorded.deletes);
  }

  /**
   * `socket` closed: the series that came on it ends, and what it recorded, a kept set included,
   * is kept for the next connection's series, once a message of it has been applied. Another
   * socket's close, such as an older one's that closes late, ends nothing.
   */
  socketClosed(socket: unknown): void {
    const unmarked = this.unmarked;
    if (unmarked !== undefined && unmarked.socket === socket && unmarked.answer !== "ended") {
      unmarked.dropped = true;
    }
    const running = this.running;
    if (running === undefined || running.socket !== socket) return;
    this.running = undefined;
    const kept = running.recorded.messages > 0;
    if (kept) this.kept = copyOf(running.recorded);
    for (const listener of this.endListeners) listener(kept);
    if (!kept) this.collect(running.recorded.deletes);
  }

  onEnd(listener: (kept: boolean) => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  destroy(): void {
    this.closed();
    this.kept = undefined;
    this.keptEnding = false;
    this.unmarked = undefined;
    this.endListeners.clear();
    this.doc.off("afterTransaction", this.record);
    this.doc.off("afterAllTransactions", this.applied);
    if (seriesOfDoc.get(this.doc) === this) seriesOfDoc.delete(this.doc);
  }

  /**
   * Whether Yjs may collect what the transaction it is cleaning up deleted: not while a message of
   * the series other than its last applies, since a later message reads what it deleted as the
   * answer in one frame reads it, before Yjs collects anything.
   */
  mayCollect(): boolean {
    return this.running?.applying !== "part";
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

  unmarkedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    const added = this.unmarked?.added;
    if (added === undefined || added.size === 0) return undefined;
    return ({ client, clock }) =>
      clock < (transaction.beforeState.get(client) ?? 0) &&
      (added.get(client) ?? []).some(({ from, to }) => clock >= from && clock < to);
  }

  /** What `running` recorded, as a record of its own: a copy of the one it began with. */
  private own(running: Running): Recorded {
    if (running.recorded === running.carried) running.recorded = copyOf(running.carried);
    return running.recorded;
  }

  private readonly record = (transaction: Y.Transaction): void => {
    const running = this.running;
    const unmarked = this.unmarked;
    if (running === undefined) {
      if (
        unmarked !== undefined &&
        unmarked.answer !== "ended" &&
        transaction.origin === this.origin
      ) {
        recordAdded(unmarked.added, transaction);
      }
      return;
    }
    if (!this.carries(transaction)) return;
    const { added, deletes } = this.own(running);
    if (transaction.deleteSet.clients.size > 0) deletes.push(transaction.deleteSet);
    recordAdded(added, transaction);
  };

  private readonly applied = (): void => {
    if (this.unmarked?.answer === "ending") this.unmarked.answer = "ended";
    const running = this.running;
    if (running === undefined) {
      const kept = this.kept;
      if (!this.keptEnding || kept === undefined) return;
      this.keptEnding = false;
      this.kept = undefined;
      for (const listener of this.endListeners) listener(false);
      this.collect(kept.deletes);
      return;
    }
    if (running.applying === "no") return;
    const last = running.applying === "last";
    running.applying = "no";
    this.own(running).messages += 1;
    if (last) this.closed();
  };

  /**
   * Lets the content that `deletes` deleted go, where the document's filter allows, as Yjs lets it
   * go at the end of the transaction that deleted it, which a message of the series kept.
   */
  private collect(deletes: readonly Y.Transaction["deleteSet"][]): void {
    if (!this.doc.gc) return;
    const { store } = this.doc;
    for (const deleteSet of deletes) {
      for (const [client, ranges] of deleteSet.clients) {
        const structs = store.clients.get(client);
        if (structs === undefined) continue;
        forEachStructIn(structs, ranges, (struct) => {
          if (struct instanceof Y.Item && struct.deleted && !struct.keep) {
            if (this.doc.gcFilter(struct)) struct.gc(store, false);
          }
        });
      }
    }
  }
}
