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
 * series begins there. A marker counts only while the page's SyncStep1 on its socket is
 * unanswered, so one a server of the release before relays from a peer after the answer begins
 * nothing (`marked`); one that lands before that answer's SyncStep2, which only a client that
 * sends it on purpose makes, begins a series that reads the socket's later live Updates and the
 * answer's later parts as parts of one answer, so a character the replacing writer saw and
 * deleted can come back, or one can read twice, worse than `main`. The series ends at the first
 * of: the SyncStep2, once applied; the page's next SyncStep1; that socket's close, or the open of
 * the page's next socket where it comes first, as where the provider replaces a socket it found
 * silent before that socket's close event. A server that writes no marker starts no series.
 *
 * ygo joins the page's socket to the room's broadcasts as it opens, so another writer's live
 * Update can reach the page before the answer that brings what it was built on. From the socket's
 * open the series holds every Update that socket brings unapplied (`takes`): the join window. One
 * held before the page's SyncStep1 stays out of the state vector it sends, so the answer brings
 * it. The window ends at the marker on that socket, at that socket's close, at the open of the
 * page's next socket, and, where no marker comes, at the answer's SyncStep2, which the page cannot
 * tell apart from a live Update until then. After a marker the series reads the answer, and the
 * held frames wait for the series' end: where its last part ends it, the series applies them in
 * the order they came, each read alone, once that part's carry has been written, so one the room
 * applied before it encoded the answer integrates nothing, and one it applied after comes after
 * the answer, as a live frame would. At an unmarked SyncStep2 the series applies them, an unmarked
 * answer's own parts among them, and then that SyncStep2, each read alone where it may lack what
 * it was built on, so the carry plans nothing for an element one of them deletes (`suppresses`),
 * which then reads as at `main`. At `ANSWER_BOUND_MS` after the page's SyncStep1 where neither a
 * marker nor a SyncStep2 came (`overdue`), it releases the held frames the same way, then applies
 * each later Update of that socket as it comes, still read alone, until its marker or SyncStep2.
 * A marked answer that comes after the bound reads as its series: only the frames applied between
 * the bound and that marker read as at `main`, and the series answers for a copy one of them
 * brought (`addedBeforeTheMarker`). Every other end drops the held frames and ends that reading:
 * the socket's close, the next open, the series' other ends and the page's close. The page never
 * applied a dropped frame, so the answer to its next SyncStep1 brings each, after what it was
 * built on, from the server that then serves the page.
 *
 * From the page's SyncStep1 until a marker, the page records what each message of the connection
 * added up to the answer's SyncStep2, or, where the socket closes first, up to the SyncStep2 of
 * the next connection's answer (`unmarkedCopies`): the carry plans no carry for an element whose
 * copy one of them brought, where its reading does not hold that copy, as at `main`, since such a
 * reading names no replacer and reads every letter of the page's as one the copy's writer never
 * had. A copy that a live message brings after the SyncStep2 reads as ever. The record ends at the
 * next marker or at the next SyncStep1 of the page after that SyncStep2. One whose socket closed
 * before its SyncStep2 goes on into the next connection's record, apart from what that socket's
 * messages add, and a marker that then comes ends the record: the dropped record answers through
 * the end of the series that marker begins, or, where that series' socket closes before its last
 * part, waits with what that close keeps and ends with it (`droppedCopies`). So does what that
 * socket's frames added before the marker, which only frames applied after the bound can
 * (`addedBeforeTheMarker`), since the series' reading holds no copy one of them brought.
 *
 * A series whose socket closes before its last part keeps what it recorded for the next marked
 * series, which begins with it and goes on in it; nothing changes it while it waits. A live
 * Update that comes while it waits reads on its own and is no part of it. The wait ends at that
 * marker, at the page's close, and at the SyncStep2 of an answer that came with no marker, which
 * drops it, so no later marked series begins with what an older answer kept. The next series'
 * end drops what it began with, but for its socket's close before its last part, which keeps what
 * that series recorded, the kept set included, for the series after. The carry plans no carry
 * either for an element whose copy the kept set, or a message of the series that begins with it,
 * brought, where its reading does not hold that copy, while the set waits and through that
 * series (`droppedCopies`).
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
 * itself where it ends, but for what a socket's close keeps, and for a format cleanup the pending
 * sync keeps until the server answers it, which the sync lets go then.
 */

import * as Y from "yjs";
import type { ItemId } from "./item-ranges";

/** A run of clocks of one client: `from` up to, not including, `to`. */
interface Clocks {
  readonly from: number;
  to: number;
}

/** What messages added, by client. */
type Added = Map<number, Clocks[]>;

/**
 * What a series recorded: what its messages added and deleted, how many were applied, and which
 * of those deletes are of a format cleanup the pending sync keeps until the server answers it. The
 * series that begins with a kept set records on in that set's record, which nothing else holds
 * then.
 */
interface Recorded {
  readonly added: Added;
  readonly deletes: Y.Transaction["deleteSet"][];
  readonly syncKeeps: Set<Y.Transaction["deleteSet"]>;
  messages: number;
}

/**
 * What a series whose socket closed before its last part leaves the next marked series: what it
 * recorded, where a message of it was applied, and what each answer it answers for added, its own
 * record's included.
 */
interface Kept {
  readonly recorded: Recorded | undefined;
  readonly dropped: readonly Added[];
}

/**
 * A running series: the socket it came on; what each answer whose socket closed before its last
 * part, and that this series answers for, added, the kept set it began with among them, which its
 * own messages extend, and what its socket's frames added after the bound, before its marker;
 * what it recorded, the kept set included; whether a message of it is being applied, a part or
 * the last part; and the frames the join window of its socket held before its marker, as the
 * connection's apply of each, in the order they came, which wait for its end.
 */
interface Running {
  readonly socket: unknown;
  readonly dropped: readonly Added[];
  readonly recorded: Recorded;
  readonly waiting: readonly (() => void)[];
  applying: "no" | "part" | "last";
}

/**
 * The messages of the connection since the page's SyncStep1 while no marker came: the socket the
 * SyncStep1 went out on; what they added up to the answer's SyncStep2; what the messages of each
 * earlier answer with no marker that this record goes on from added, whose sockets each closed
 * before its SyncStep2; whether that SyncStep2 has been applied; and whether the socket closed
 * before it. While neither holds and no SyncStep2 is applying, the page's SyncStep1 on that socket
 * is unanswered (`marked`).
 */
interface Unmarked {
  readonly socket: unknown;
  readonly added: Added;
  readonly earlier: readonly Added[];
  ended: boolean;
  dropped: boolean;
}

/**
 * A socket's join window: the socket; the frames it holds, as the connection's apply of each, in
 * the order they came, until it ends at the bound: it then holds none, and the page applies each
 * frame of that socket as it comes, read alone, until its marker, its SyncStep2, its close, the
 * next socket's open or the page's close; and whether the page reported a fallback for it, which
 * it does once (`readAlone`).
 */
interface JoinWindow {
  readonly socket: unknown;
  held: (() => void)[] | undefined;
  reported: boolean;
}

/** Frames a join window applies read alone, and the fallback in force as they apply. */
interface Alone {
  readonly window: JoinWindow;
  readonly fallback: AnswerFallback;
}

/** Records into `added` the clocks `transaction` added. */
function recordAdded(added: Added, transaction: Y.Transaction): void {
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
  records: readonly Added[]
): ((id: ItemId) => boolean) | undefined {
  const held = records.filter((added) => added.size > 0);
  if (held.length === 0) return undefined;
  return ({ client, clock }) =>
    clock < (transaction.beforeState.get(client) ?? 0) &&
    held.some((added) =>
      (added.get(client) ?? []).some(({ from, to }) => clock >= from && clock < to)
    );
}

/**
 * A join window whose frames the page read with no carry gave `main`'s result where one of them,
 * read alone, deleted an element the carry would have planned for (`readAlone`). The page reports
 * it once for each window, after that frame applies, by the case in force then: `answer-bound`
 * where the bound ended the window's hold (`overdue`), and `no-marker-reconnect` where the
 * SyncStep2 of an answer that came with no marker ended it first (`takes`). A window none of whose
 * frames deletes such an element reports nothing. A host builds the editor once its connection's
 * first answer has applied, so the editor's carry hears only a reconnect's windows.
 */
export type AnswerFallback = "answer-bound" | "no-marker-reconnect";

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
   * whose socket closed before its last part, and the series that goes on from its kept set, or a
   * frame applied after the bound before the marker of the series that runs (`droppedCopies`).
   * Undefined where no such message is recorded.
   */
  earlierCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined;
  /**
   * Whether `transaction` applies a frame that a join window with no marker held, the SyncStep2
   * that ended it, or a frame its socket brought after the bound until its marker or SyncStep2:
   * read alone, where the page may lack what that frame was built on.
   */
  suppresses(transaction: Y.Transaction): boolean;
  /**
   * Calls `listener` each time a series ends, with whether the next series begins with what it
   * recorded. Answers what removes it.
   */
  onEnd(listener: (kept: boolean) => void): () => void;
  /**
   * Where `transaction` applies a frame the series reads alone (`suppresses`) and its join window
   * has reported no fallback, asks `gaveMainsResult` whether the frame deleted an element the
   * carry would have planned for, and where it did, reports the window's fallback in force
   * (`AnswerFallback`) to the `onFallback` listeners: once for each window.
   */
  readAlone(transaction: Y.Transaction, gaveMainsResult: () => boolean): void;
  /**
   * Calls `listener` each time the series reports a join window's fallback (`readAlone`).
   * Answers what removes it.
   */
  onFallback(listener: (fallback: AnswerFallback) => void): () => void;
}

const seriesOfDoc = new WeakMap<Y.Doc, AnswerSeries>();

/** The answer series of the connection that syncs `doc`, where one does, as the carry reads it. */
export function answerSeriesOf(doc: Y.Doc): AnswerSeriesReader | undefined {
  return seriesOfDoc.get(doc);
}

/** What a series that began with nothing begins with. */
function nothing(): Recorded {
  return { added: new Map(), deletes: [], messages: 0, syncKeeps: new Set() };
}

/**
 * How long a join window holds after the page's SyncStep1 for a marker or a SyncStep2 before it
 * ends as at an unmarked SyncStep2, so a server that never answers holds no live Update for ever.
 * packages/envoy/internal/dispatch/docs/answer_latency_measure_test.go measures the server side
 * on loopback, one joining page at a time on a freshly seeded document, with three writers
 * connected, one to three of them typing. On a build Job of 8 CPUs under gVisor, 462 reconnects of
 * documents up to the 1 MiB cap, from empty and stale state vectors, each got the marker at most
 * 26.2 ms after the page's SyncStep1, and the answer's SyncStep2 at most 2.47 s after it. That
 * 2.47 s was one answer of 1,200 large empty-state answers over eight such runs, and no other
 * passed 221 ms; 1,200 measured the same way at `main` reached at most 415.3 ms. 10 s is over 380
 * times the first and over four times the second, and a third of the 30 s after which the
 * provider closes a silent socket (Hocuspocus's `messageReconnectTimeout`). On a real link an
 * unmarked answer's whole transfer counts toward the bound too, so a large answer on a slow link
 * can pass it; a marked answer stops it at its marker, which comes first. Past the bound each
 * frame the page applies, until the marker or the SyncStep2, reads with no carry for an element it
 * deletes, as at `main`, never worse, apart from a copy of a peer's marker that a server of the
 * release before relays while the page's SyncStep1 is unanswered (`marked`). The bound covers
 * every replaced element, header rows and retyped lists included.
 */
export const ANSWER_BOUND_MS = 10_000;

export class AnswerSeries implements AnswerSeriesReader {
  /** The series that runs, if one does. */
  private running: Running | undefined;
  /**
   * What a series whose socket closed before its last part leaves the next one to begin with,
   * while no marker has come since.
   */
  private kept: Kept | undefined;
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
  private readonly fallbackListeners = new Set<(fallback: AnswerFallback) => void>();
  /** The join window of the page's latest socket, while it holds or reads past the bound. */
  private window: JoinWindow | undefined;
  /** The frames being applied read alone (`suppresses`), with their window's fallback in force. */
  private alone: Alone | undefined;
  private destroyed = false;
  /** The timer of `ANSWER_BOUND_MS` that runs from the SyncStep1 of a window's socket. */
  private bound: ReturnType<typeof setTimeout> | undefined;

  /**
   * `origin` is the origin of the transactions that apply the connection's messages, and
   * `keptBySync` the pending sync's answer to whether it keeps what a transaction deleted until the
   * server answers it (`PendingSync.keeps`).
   */
  constructor(
    private readonly doc: Y.Doc,
    private readonly origin: unknown,
    private readonly keptBySync: (transaction: Y.Transaction) => boolean = () => false
  ) {
    seriesOfDoc.set(doc, this);
    doc.on("beforeTransaction", this.began);
    doc.on("afterTransaction", this.record);
    doc.on("afterTransactionCleanup", this.cleaned);
    doc.on("afterAllTransactions", this.applied);
  }

  /**
   * The server's answer-start marker came on `socket`: it begins a series only while the page's
   * SyncStep1 on that socket is unanswered. Any other marker begins none, such as a copy of a
   * peer's that a server of the release before relays.
   */
  marked(socket: unknown): void {
    const unmarked = this.unmarked;
    if (
      unmarked !== undefined &&
      unmarked.socket === socket &&
      !unmarked.ended &&
      !unmarked.dropped &&
      !this.unmarkedEnding
    ) {
      this.opened(socket);
    }
  }

  /**
   * The series begins on `socket` with what a series kept at its socket's close, and answers for
   * each answer it answered for, for each answer with no marker whose socket closed before its
   * SyncStep2 that the connection's record goes on from, and for what `socket`'s frames added
   * before the marker, which they can only after the bound; any earlier series ends, and so does
   * that record. The join window of `socket` holds no more, and its frames wait for this series'
   * end.
   */
  opened(socket: unknown): void {
    this.closed();
    const kept = this.kept;
    const window = this.window?.socket === socket ? this.window : undefined;
    this.running = {
      applying: "no",
      dropped: [
        ...(kept?.dropped ?? []),
        ...(this.unmarked?.earlier ?? []),
        ...this.addedBeforeTheMarker(socket),
      ],
      recorded: kept?.recorded ?? nothing(),
      socket,
      waiting: window?.held ?? [],
    };
    this.kept = undefined;
    this.unmarked = undefined;
    this.unmarkedEnding = false;
    if (window !== undefined) {
      this.window = undefined;
      this.stopBound();
    }
  }

  /**
   * `socket` opened: a series, a record of messages or a join window of another socket ends as
   * that socket's close ends it, since the provider can open the next socket before the close
   * event of the one it replaced, which then ends nothing; and the join window of `socket` opens.
   */
  socketOpened(socket: unknown): void {
    const running = this.running;
    if (running !== undefined && running.socket !== socket) this.socketClosed(running.socket);
    const unmarked = this.unmarked;
    if (unmarked !== undefined && unmarked.socket !== socket) this.socketClosed(unmarked.socket);
    const window = this.window;
    if (window !== undefined && window.socket !== socket) this.socketClosed(window.socket);
    this.window ??= { held: [], reported: false, socket };
  }

  /**
   * A sync message that `socket` brought, an Update or, where `last`, the SyncStep2, before the
   * connection applies it, and `apply`, which applies it as the connection does. Answers whether
   * the series takes it: it then calls `apply` at most once. The join window of `socket` holds
   * it until the window ends; an unmarked SyncStep2 applies the frames it held, then itself, each
   * read alone (`suppresses`) with `no-marker-reconnect` in force. After the bound the series
   * applies it now, read alone with `answer-bound` in force, until the marker or the SyncStep2 of
   * `socket`.
   */
  takes(socket: unknown, last: boolean, apply: () => void): boolean {
    const window = this.window;
    if (window === undefined || window.socket !== socket) return false;
    const { held } = window;
    if (held === undefined) {
      if (last) this.window = undefined;
      this.apply([apply], { fallback: "answer-bound", window });
      return true;
    }
    held.push(apply);
    if (last) {
      this.window = undefined;
      this.stopBound();
      this.apply(held, { fallback: "no-marker-reconnect", window });
    }
    return true;
  }

  /**
   * The page wrote its SyncStep1 on `socket`: the series that runs ends, and the page records the
   * messages of the connection until the answer's SyncStep2, or until a marker comes, which then
   * counts on that socket alone. The record goes on from one whose socket closed before its
   * SyncStep2, apart from what this socket's messages add.
   */
  syncStep1Written(socket: unknown): void {
    this.closed();
    const last = this.unmarked;
    this.unmarked = {
      added: new Map(),
      dropped: false,
      earlier: last?.dropped === true ? [...last.earlier, last.added] : [],
      ended: false,
      socket,
    };
    const window = this.window;
    if (
      window !== undefined &&
      window.socket === socket &&
      window.held !== undefined &&
      this.bound === undefined
    ) {
      this.bound = setTimeout(() => this.overdue(socket), ANSWER_BOUND_MS);
    }
  }

  /**
   * Neither a marker nor a SyncStep2 came on `socket` within `ANSWER_BOUND_MS` of the page's
   * SyncStep1: its join window ends as at an unmarked SyncStep2, its frames applied in the order
   * they came, each read alone (`suppresses`), but with `answer-bound` in force. The page holds no
   * more of that socket's frames, but reads each alone as it comes until the marker or SyncStep2
   * of that socket: until then it can lack what such a frame was built on.
   */
  overdue(socket: unknown): void {
    this.bound = undefined;
    const window = this.window;
    if (window === undefined || window.socket !== socket || window.held === undefined) return;
    const { held } = window;
    window.held = undefined;
    this.apply(held, { fallback: "answer-bound", window });
  }

  /**
   * A sync message the provider is about to apply: an Update, or the SyncStep2 when `last`. A
   * SyncStep2 answers the page's SyncStep1, so no marker counts after it; with no series running it
   * ends an answer that came with no marker, and with it the wait of a kept set.
   */
  arriving(last: boolean): void {
    if (this.running !== undefined) this.running.applying = last ? "last" : "part";
    else if (last) this.unmarkedEnding = true;
  }

  /**
   * The series ended otherwise than by its socket's close: none runs, and nothing is kept. The
   * frames its marker's join window held are dropped: the page never applied them, so the answer
   * to its next SyncStep1 brings them.
   */
  closed(): void {
    const running = this.running;
    if (running === undefined) return;
    this.running = undefined;
    this.end(running.recorded, false);
  }

  /**
   * `socket` closed: the series that came on it ends, and what it recorded, a kept set included,
   * is kept for the next connection's series, once a message of it has been applied, with what
   * each answer it answered for added, a close before any part included. The frames its join
   * window held are dropped, as at a series' other ends. Another socket's close, such as an older
   * one's that closes late, ends nothing.
   */
  socketClosed(socket: unknown): void {
    const unmarked = this.unmarked;
    if (unmarked !== undefined && unmarked.socket === socket && !unmarked.ended) {
      unmarked.dropped = true;
    }
    const running = this.running;
    if (running !== undefined && running.socket === socket) {
      this.running = undefined;
      const { dropped, recorded } = running;
      const kept = recorded.messages > 0 ? recorded : undefined;
      const answered =
        kept === undefined || dropped.includes(kept.added) ? dropped : [...dropped, kept.added];
      if (answered.length > 0) this.kept = { dropped: answered, recorded: kept };
      this.end(recorded, kept !== undefined);
    }
    if (this.window?.socket === socket) {
      this.window = undefined;
      this.stopBound();
    }
  }

  onEnd(listener: (kept: boolean) => void): () => void {
    this.endListeners.add(listener);
    return () => this.endListeners.delete(listener);
  }

  onFallback(listener: (fallback: AnswerFallback) => void): () => void {
    this.fallbackListeners.add(listener);
    return () => this.fallbackListeners.delete(listener);
  }

  /** The page closed: the series drops what it holds, the frames of a join window included. */
  destroy(): void {
    this.destroyed = true;
    this.window = undefined;
    this.stopBound();
    this.closed();
    this.kept = undefined;
    this.unmarked = undefined;
    this.unmarkedEnding = false;
    this.endListeners.clear();
    this.fallbackListeners.clear();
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
   * was added by an earlier message of that unmarked answer, up to its SyncStep2, or of one it goes
   * on from (`Unmarked`); undefined where no such answer's messages are recorded.
   */
  unmarkedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    const unmarked = this.unmarked;
    return unmarked === undefined
      ? undefined
      : addedIn(transaction, [...unmarked.earlier, unmarked.added]);
  }

  /**
   * Where `transaction` comes, whether an item was added by an earlier message of an answer whose
   * socket closed before its last part, while what that close kept waits and through the series
   * that begins with it: of the kept set, whose series' own messages count with it, of an answer
   * with no marker, and of a frame applied after the bound before that series' marker. Undefined
   * where none is recorded.
   */
  droppedCopies(transaction: Y.Transaction): ((id: ItemId) => boolean) | undefined {
    return addedIn(transaction, [...(this.kept?.dropped ?? []), ...(this.running?.dropped ?? [])]);
  }

  suppresses(transaction: Y.Transaction): boolean {
    return this.alone !== undefined && transaction.origin === this.origin;
  }

  readAlone(transaction: Y.Transaction, gaveMainsResult: () => boolean): void {
    const alone = this.alone;
    if (alone === undefined || transaction.origin !== this.origin || alone.window.reported) return;
    if (!gaveMainsResult()) return;
    alone.window.reported = true;
    for (const listener of this.fallbackListeners) listener(alone.fallback);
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

  /**
   * Ends the window in which a message's format cleanup may begin, and takes whether the pending
   * sync keeps the cleanup the series recorded, as Yjs collected nothing of it.
   */
  private readonly cleaned = (transaction: Y.Transaction): void => {
    if (transaction === this.cleaning) this.cleaning = undefined;
    else if (this.recordsFormatCleanup(transaction) && this.keptBySync(transaction)) {
      this.running?.recorded.syncKeeps.add(transaction.deleteSet);
    }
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
      if (kept?.recorded !== undefined) this.end(kept.recorded, false);
      return;
    }
    if (running.applying === "no") return;
    const last = running.applying === "last";
    running.applying = "no";
    running.recorded.messages += 1;
    if (!last) return;
    const { waiting } = running;
    this.closed();
    // In a task after this part's, as a live frame after the answer comes, once the carry this
    // part planned, which the editor writes in a microtask, has been written.
    if (waiting.length > 0) queueMicrotask(() => this.apply(waiting, undefined));
  };

  /**
   * Tells the end listeners that a series ended, and whether the next one begins with
   * `recorded`; where it does not, lets go what its messages deleted, as Yjs does at the end of the
   * transaction that deleted it, which a message of the series kept (`mayCollect`), but for a
   * format cleanup the pending sync keeps, which it lets go once the server answers it. The
   * listeners come first: the carry's log records then the messages it held back, which reads that
   * content and skips what Yjs collected.
   */
  private end(recorded: Recorded, kept: boolean): void {
    for (const listener of this.endListeners) listener(kept);
    if (kept || !this.doc.gc) return;
    for (const deleteSet of recorded.deletes) {
      if (!recorded.syncKeeps.has(deleteSet)) {
        Y.tryGc(deleteSet, this.doc.store, this.doc.gcFilter);
      }
    }
  }

  /** Stops the timer of `ANSWER_BOUND_MS`, whose window ended otherwise. */
  private stopBound(): void {
    clearTimeout(this.bound);
    this.bound = undefined;
  }

  /**
   * What `socket`'s frames added before its marker, as the connection's record holds it
   * (`Unmarked`): only the frames its join window lets through after the bound apply before a
   * marker. A copy one of them brought is no part of the series' reading, so the series answers
   * for it as for a dropped answer's (`droppedCopies`).
   */
  private addedBeforeTheMarker(socket: unknown): Added[] {
    const unmarked = this.unmarked;
    return unmarked !== undefined && unmarked.socket === socket && unmarked.added.size > 0
      ? [unmarked.added]
      : [];
  }

  /**
   * Applies `frames` in the order they came, each read alone where `alone` names their window and
   * its fallback in force, unless the page closed. A frame whose apply throws throws again from a
   * microtask, and the frames after it still apply, as each frame from the socket applies on its
   * own.
   */
  private apply(frames: readonly (() => void)[], alone: Alone | undefined): void {
    if (this.destroyed) return;
    const outer = this.alone;
    this.alone = alone;
    try {
      for (const frame of frames) {
        try {
          frame();
        } catch (error) {
          queueMicrotask(() => {
            throw error;
          });
        }
      }
    } finally {
      this.alone = outer;
    }
  }
}
