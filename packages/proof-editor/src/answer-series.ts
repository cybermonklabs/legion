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
 * deleted can come back, or one can read twice, worse than with no carry. The series ends at the
 * first of: the SyncStep2, once applied; the page's next SyncStep1; that socket's close, or the
 * open of the page's next socket where it comes first, as where the provider replaces a socket it
 * found silent before that socket's close event. A server that writes no marker starts no series.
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
 * which then reads as with no carry. At `ANSWER_BOUND_MS` after the page's SyncStep1 where
 * neither a marker nor a SyncStep2 came (`overdue`), it releases the held frames the same way,
 * then applies each later Update of that socket as it comes, still read alone, until its marker
 * or SyncStep2.
 * A marked answer that comes after the bound reads as its series: only the frames applied between
 * the bound and that marker read with no carry, and the series answers for a copy one of them
 * brought (`addedBeforeTheMarker`). Every other end drops the held frames and ends that reading:
 * the socket's close, the next open, the series' other ends and the page's close. The page never
 * applied a dropped frame, so the answer to its next SyncStep1 brings each, after what it was
 * built on, from the server that then serves the page.
 *
 * From the page's SyncStep1 until a marker, the page records what each message of the connection
 * added up to the answer's SyncStep2, or, where the socket closes first, up to the SyncStep2 of
 * the next connection's answer (`unmarkedCopies`): the carry plans no carry for an element whose
 * copy one of them brought, where its reading does not hold that copy, since such a reading names
 * no replacer and reads every letter of the page's as one the copy's writer never had. A copy
 * that a live message brings after the SyncStep2 reads as ever. The record ends at the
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
import { updateDeletes } from "./update-deletes";

/** A run of clocks of one client: `from` up to, not including, `to`. */
interface Clocks {
  readonly from: number;
  to: number;
}

/** What messages added, by client. */
type Added = Map<number, Clocks[]>;

/**
 * What a series recorded: what its messages added and deleted, how many were applied, which of
 * those deletes are of a format cleanup the pending sync keeps until the server answers it, and
 * each message's update as the connection read it from the message (`frameDeleted`). The series
 * that begins with a kept set records on in that set's record, which nothing else holds then.
 */
interface Recorded {
  readonly added: Added;
  readonly deletes: Y.Transaction["deleteSet"][];
  readonly syncKeeps: Set<Y.Transaction["deleteSet"]>;
  readonly updates: Uint8Array[];
  messages: number;
}

/**
 * A record of what frames applied under one cause added, as the carry's reports read it: the case
 * the page reports where the record leaves an element the carry would have planned for with no
 * carry, the one in force as its frames applied, and none for a marked series' own messages. The
 * page reports each record once (`./answer-fallback-reports.ts`); the frames a join window applies
 * read alone share its record, so the window reports once, whether for a frame read alone
 * (`AnswerSeriesReader.readAloneCopies`) or for a later reading that the earlier-copy rule leaves
 * (`AnswerSeriesReader.earlierCopies`).
 */
export interface CopiesRecord {
  readonly fallback: AnswerFallback | undefined;
}

/** What frames applied under one cause added, by client, as copies a later reading finds earlier. */
interface Copies extends CopiesRecord {
  readonly added: Added;
}

/** A record of copies as a reading of a later transaction finds it (`earlierCopies`). */
export interface EarlierCopies {
  readonly record: CopiesRecord;
  /** Whether an item that came before that transaction is one the record's frames added. */
  readonly copied: (id: ItemId) => boolean;
}

/**
 * What a series whose socket closed before its last part leaves the next marked series: what it
 * recorded, where a message of it was applied, and the records of what each answer it answers for
 * added, its own record's included.
 */
interface Kept {
  readonly recorded: Recorded | undefined;
  readonly dropped: readonly Copies[];
}

/**
 * A running series: the socket it came on; the records of what each answer whose socket closed
 * before its last part, and that this series answers for, added, the kept set it began with among
 * them, which its own messages extend, and of what its socket's frames added after the bound,
 * before its marker; what it recorded, the kept set included; whether a message of it is being
 * applied, a part or the last part; and the frames the join window of its socket held before its
 * marker, as the connection's apply of each, in the order they came, which wait for its end.
 */
interface Running {
  readonly socket: unknown;
  readonly dropped: readonly Copies[];
  readonly recorded: Recorded;
  readonly waiting: readonly (() => void)[];
  applying: "no" | "part" | "last";
}

/**
 * The messages of the connection since the page's SyncStep1 while no marker came: the socket the
 * SyncStep1 went out on; the records of what they added up to the answer's SyncStep2, one for the
 * messages no join window held, which apply as they come, before the bound, and one for each
 * window whose frames applied read alone; the records of each earlier answer with no marker that
 * this record goes on from, whose sockets each closed before its SyncStep2; whether that SyncStep2
 * has been applied; and whether the socket closed before it. While neither holds and no SyncStep2
 * is applying, the page's SyncStep1 on that socket is unanswered (`marked`).
 */
interface Unmarked {
  readonly socket: unknown;
  readonly unheld: Copies;
  readonly windows: Copies[];
  readonly earlier: readonly Copies[];
  ended: boolean;
  dropped: boolean;
}

/**
 * A socket's join window: the socket; the frames it holds, as the connection's apply of each, in
 * the order they came, until it ends at the bound: it then holds none, and the page applies each
 * frame of that socket as it comes, read alone, until its marker, its SyncStep2, its close, the
 * next socket's open or the page's close; and the record of what the frames it applied read alone
 * added, with the fallback in force as they applied, once they begin to apply.
 */
interface JoinWindow {
  readonly socket: unknown;
  held: (() => void)[] | undefined;
  copies: Copies | undefined;
}

/**
 * The record of what `window`'s frames add as they apply read alone, with `fallback` in force: the
 * one in force as its first frame applied, which no later frame of the window changes.
 */
function windowCopies(window: JoinWindow, fallback: AnswerFallback): Copies {
  window.copies ??= { added: new Map(), fallback };
  return window.copies;
}

/** The records of an answer with no marker: of the frames no window held, then each window's. */
function recordsOf(unmarked: Unmarked): Copies[] {
  return [unmarked.unheld, ...unmarked.windows];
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
 * Each of `records` that holds an item, as a reading of `transaction` finds it; undefined where
 * none holds one.
 */
function earlierIn(
  transaction: Y.Transaction,
  records: readonly Copies[]
): EarlierCopies[] | undefined {
  const held = records.filter(({ added }) => added.size > 0);
  if (held.length === 0) return undefined;
  return held.map((record) => ({
    copied: ({ client, clock }: ItemId) =>
      clock < (transaction.beforeState.get(client) ?? 0) &&
      (record.added.get(client) ?? []).some(({ from, to }) => clock >= from && clock < to),
    record,
  }));
}

/**
 * A join window whose frames the page read alone, with no carry, where one of them deleted an
 * element the carry would have planned for, or where a later reading's earlier-copy rule left such
 * an element with no carry because a frame of the window brought its copy. Where its host's
 * monitoring is on, the page reports it once for each window, by the case in force as its frames
 * applied: `answer-bound` where the bound ended the window's hold (`overdue`), and
 * `no-marker-reconnect` where the SyncStep2 of an answer that came with no marker ended it first
 * (`takes`). The messages of an answer with no marker that no window held apply before the bound,
 * and report `no-marker-reconnect` once for that answer. A window none of whose frames left such
 * an element reports nothing. A host builds the editor once its connection's first answer has
 * applied, so the editor's carry hears only a reconnect's windows.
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
   * Whether the delete set of the frame `transaction` applies names an item, as the connection
   * read the frame before it applied it, and where `whole`, the delete set of any message of the
   * series so far (`AnswerReading.whole`). A frame names an item only where its writer deleted it:
   * the sender, or a room that re-encodes the frame, which names every child it held of an
   * element the frame deletes. Undefined where `transaction` applies no frame the connection
   * handed over (`arriving`), or one whose update did not read from its frame. The series keeps
   * each message's update before Yjs applies it, and a whole reading merges them all: so a message
   * Yjs refuses can still name a delete for a later message's check, and a message whose update
   * does not read as Yjs's makes the check of every later whole reading throw. The delete sets are
   * read from the updates once, on the first call, which the plan of most frames never makes, and
   * without building their structs (`updateDeletes`).
   */
  frameDeleted(transaction: Y.Transaction, whole: boolean): ((id: ItemId) => boolean) | undefined;
  /**
   * Where `transaction` comes, each record of what earlier messages added as part of an answer
   * the page reads in parts it cannot join, that holds an item: of one that came with no marker
   * (`unmarkedCopies`), then of one whose socket closed before its last part, and the series that
   * goes on from its kept set, or a frame applied after the bound before the marker of the series
   * that runs (`droppedCopies`). Empty where no such message is recorded.
   */
  earlierCopies(transaction: Y.Transaction): readonly EarlierCopies[];
  /**
   * Whether `transaction` applies a frame that a join window with no marker held, the SyncStep2
   * that ended it, or a frame its socket brought after the bound until its marker or SyncStep2:
   * read alone, where the page may lack what that frame was built on.
   */
  suppresses(transaction: Y.Transaction): boolean;
  /**
   * The record of the frames the series reads alone (`suppresses`), with the case in force as they
   * apply, where `transaction` applies one of them; undefined otherwise.
   */
  readAloneCopies(transaction: Y.Transaction): CopiesRecord | undefined;
  /**
   * Calls `listener` each time a series ends, with whether the next series begins with what it
   * recorded. Answers what removes it.
   */
  onEnd(listener: (kept: boolean) => void): () => void;
}

/** What a series that began with nothing begins with. */
function nothing(): Recorded {
  return { added: new Map(), deletes: [], messages: 0, syncKeeps: new Set(), updates: [] };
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
 * passed 221 ms. 10 s is over 380 times the first and over four times the second, and a third of
 * the 30 s after which the provider closes a silent socket (Hocuspocus's
 * `messageReconnectTimeout`). On a real link an unmarked answer's whole transfer counts toward the
 * bound too, so a large answer on a slow link can pass it; a marked answer stops it at its marker,
 * which comes first. Past the bound each frame the page applies, until the marker or the
 * SyncStep2, reads with no carry for an element it deletes, never worse than with no carry, apart
 * from a copy of a peer's marker that a server of the release before relays while the page's
 * SyncStep1 is unanswered (`marked`). The bound covers every replaced element, header rows and
 * retyped lists included.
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
  /** The update of the message the connection is applying, until its transactions end. */
  private frame: Uint8Array | undefined;
  private readonly endListeners = new Set<(kept: boolean) => void>();
  /** The join window of the page's latest socket, while it holds or reads past the bound. */
  private window: JoinWindow | undefined;
  /** The record of the frames being applied read alone (`suppresses`), with their fallback in force. */
  private alone: Copies | undefined;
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
    this.window ??= { copies: undefined, held: [], socket };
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
      this.apply([apply], windowCopies(window, "answer-bound"));
      return true;
    }
    held.push(apply);
    if (last) {
      this.window = undefined;
      this.stopBound();
      this.apply(held, windowCopies(window, "no-marker-reconnect"));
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
      dropped: false,
      earlier: last?.dropped === true ? [...last.earlier, ...recordsOf(last)] : [],
      ended: false,
      socket,
      unheld: { added: new Map(), fallback: "no-marker-reconnect" },
      windows: [],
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
    this.apply(held, windowCopies(window, "answer-bound"));
  }

  /**
   * A sync message the provider is about to apply, with its update as the message holds it, or
   * undefined where that field does not read: an Update, or the SyncStep2 when `last`. A SyncStep2
   * answers the page's SyncStep1, so no marker counts after it; with no series running it ends an
   * answer that came with no marker, and with it the wait of a kept set.
   */
  arriving(last: boolean, update: Uint8Array | undefined): void {
    this.frame = update;
    const running = this.running;
    if (running !== undefined) {
      running.applying = last ? "last" : "part";
      if (update !== undefined) running.recorded.updates.push(update);
    } else if (last) this.unmarkedEnding = true;
  }

  /**
   * The provider's apply of the message `arriving` announced returned. Where Yjs ran no
   * transaction for it, as where its update did not read, the message ends here as the end of its
   * transactions ends it (`applied`): it counts for the series, its last part ends the series, and
   * a SyncStep2 with no series running ends the answer that came with no marker. Where a
   * transaction applied it, that end came already and this changes nothing; where an outer
   * transaction is still open, its end ends the message.
   */
  handled(): void {
    if (this.doc._transaction === null) this.applied();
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
        kept === undefined || dropped.some(({ added }) => added === kept.added)
          ? dropped
          : [...dropped, { added: kept.added, fallback: undefined }];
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
    this.doc.off("beforeTransaction", this.began);
    this.doc.off("afterTransaction", this.record);
    this.doc.off("afterTransactionCleanup", this.cleaned);
    this.doc.off("afterAllTransactions", this.applied);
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

  frameDeleted(transaction: Y.Transaction, whole: boolean): ((id: ItemId) => boolean) | undefined {
    const { frame, running } = this;
    if (frame === undefined || transaction.origin !== this.origin) return undefined;
    const updates =
      whole && running !== undefined && this.carries(transaction)
        ? running.recorded.updates
        : [frame];
    let deletes: Y.Transaction["deleteSet"] | undefined;
    return (id) => {
      deletes ??= Y.mergeDeleteSets(updates.map(updateDeletes));
      return Y.isDeleted(deletes, id);
    };
  }

  earlierCopies(transaction: Y.Transaction): readonly EarlierCopies[] {
    return [
      ...(this.unmarkedCopies(transaction) ?? []),
      ...(this.droppedCopies(transaction) ?? []),
    ];
  }

  /**
   * Where `transaction` comes while no marker came since the page's SyncStep1, each record of an
   * earlier message of that unmarked answer, up to its SyncStep2, or of one it goes on from
   * (`Unmarked`), that holds an item; undefined where none does.
   */
  unmarkedCopies(transaction: Y.Transaction): readonly EarlierCopies[] | undefined {
    const unmarked = this.unmarked;
    return unmarked === undefined
      ? undefined
      : earlierIn(transaction, [...unmarked.earlier, ...recordsOf(unmarked)]);
  }

  /**
   * Where `transaction` comes, each record of an earlier message of an answer whose socket closed
   * before its last part, while what that close kept waits and through the series that begins
   * with it, that holds an item: of the kept set, whose series' own messages count with it, of an
   * answer with no marker, and of a frame applied after the bound before that series' marker.
   * Undefined where none does.
   */
  droppedCopies(transaction: Y.Transaction): readonly EarlierCopies[] | undefined {
    return earlierIn(transaction, this.droppedRecords());
  }

  suppresses(transaction: Y.Transaction): boolean {
    return this.readAloneCopies(transaction) !== undefined;
  }

  readAloneCopies(transaction: Y.Transaction): CopiesRecord | undefined {
    return transaction.origin === this.origin ? this.alone : undefined;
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
        const copies = this.alone ?? unmarked.unheld;
        if (copies !== unmarked.unheld && !unmarked.windows.includes(copies)) {
          unmarked.windows.push(copies);
        }
        recordAdded(copies.added, transaction);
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
    this.frame = undefined;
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
   * The records of what `socket`'s frames added before its marker, as the connection's record
   * holds them (`Unmarked`): only the frames its join window lets through after the bound apply
   * before a marker, and frames no window holds. A copy one of them brought is no part of the
   * series' reading, so the series answers for it as for a dropped answer's (`droppedCopies`).
   */
  private addedBeforeTheMarker(socket: unknown): Copies[] {
    const unmarked = this.unmarked;
    return unmarked !== undefined && unmarked.socket === socket
      ? recordsOf(unmarked).filter(({ added }) => added.size > 0)
      : [];
  }

  /** The records of what each dropped answer added, while the kept set waits or the series runs. */
  private droppedRecords(): Copies[] {
    return [...(this.kept?.dropped ?? []), ...(this.running?.dropped ?? [])];
  }

  /**
   * Applies `frames` in the order they came, each read alone where `alone` is their window's
   * record, with its fallback in force, unless the page closed. A frame whose apply throws throws
   * again from a microtask, and the frames after it still apply, as each frame from the socket
   * applies on its own.
   */
  private apply(frames: readonly (() => void)[], alone: Copies | undefined): void {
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
