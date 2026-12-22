/**
 * Writes the structural carry (./structural-carry.ts) as the person's own editor transaction.
 *
 * Read remote transactions in `afterTransaction`, before Yjs collects deleted content, and build
 * what each carries as ProseMirror nodes there, so content the schema refuses fails that
 * transaction's reading alone. Write their carry in one microtask after cleanup: compensating
 * deletes by item id without history, then runs, attributes and blocks through `view.dispatch`,
 * with history, one dispatch per part and all of them one Undo step
 * (./structural-carry-parts.ts). Each plan's parts are first tried alone on the editor's state: a
 * plan the editor refuses, where what it writes into is gone or a host's filter refuses a part, is
 * dropped alone, and the others go in as that one step. Where the last change y-prosemirror was
 * to redraw missed its redraw, as where the selection it restores cannot be made, no microtask
 * dispatches until a later redraw lands: y-prosemirror has rewritten its mapping by then, and each
 * dispatch has it write the whole view, so any write would put that stale document back over the
 * change. The progressive writer handles those dispatches until the binding adopts; direct Yjs
 * deletes wait for adoption because the progressive writer skips ySyncPluginKey's origin. The row
 * hold allows the dispatches' STRUCTURAL_CARRY_TR_META because the carried text was the person's
 * own.
 *
 * Neither editor writer copies arbitrary ProseMirror meta to Yjs. WriteMarker bridges the
 * synchronous dispatch, as its comment says. A carry marker names only its deleted item ids; a
 * promotion marker names only its dispatch's client-clock range.
 * Other edits sharing an outer Yjs transaction keep their own classification.
 *
 * Keep every client id Yjs gives this open page. Restored edits from an earlier page are not
 * owned by this page, even when they were restored from its pending-edit store.
 *
 * An error in the reading of a transaction never reaches the Yjs apply that runs the listener:
 * the page carries nothing for that transaction and says so in one `console.warn` line. An error
 * in a write never reaches the build's adoption or the microtask, nor stops the writes after it:
 * that write is dropped with one `console.warn` line, as is a plan the editor refuses and what a
 * microtask would dispatch over a view that missed a redraw. An error in the host's reporter drops
 * only what it would have reported, with one `console.warn` line.
 */

import { type EditorState, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { type ProsemirrorBinding, ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { earlierCopiesFallbacks, readAloneFallback } from "./answer-fallback-reports";
import type { AnswerFallback, AnswerSeriesReader, EarlierCopies } from "./answer-series";
import { blockIdOf } from "./editor/schema/block-ids";
import { isEditorRepair } from "./editor-repair";
import { cleanFormatsAround, deleteItemRanges, type ItemRange } from "./item-ranges";
import { type Parked, parkedOf, parksMore } from "./parked-updates";
import { addPromotionRange, PROMOTION_YIELD_META, PromotionYield } from "./promotion-yield";
import { dispatchPartsAsOwnUndoStep, type EditRefusal, partsRefusal } from "./shared-undo";
import { planCarry } from "./structural-carry";
import { ALIGNMENT_BOUND } from "./structural-carry-alignment";
import { DeliberateDeleteLog } from "./structural-carry-log";
import {
  type Caret,
  type CarryWork,
  holdsWork,
  joined,
  partsOf,
  workOf,
} from "./structural-carry-parts";
import { PendingMoveStore } from "./structural-carry-pending";
import { type AnswerReading, answerReading } from "./structural-carry-read";
import type { CarryDelete, CarryDeleteKind, CarryPlan } from "./structural-carry-types";
import { deletesAPlannedElement, leavesACopiedElement } from "./structural-carry-units";

/**
 * The Yjs transaction meta of a carry's writes: the `ItemRange`s each deleted, which the log of
 * deliberate deletes leaves out.
 */
export const STRUCTURAL_CARRY_META = "structuralCarry";

/**
 * The ProseMirror meta of the table menu's header-row delete (./table-commands.ts): `run` marks
 * the Yjs write of a transaction that carries it as a promotion (`markPromotionWrite`).
 */
export const PROMOTION_TR_META = "proof-editor:promotion";

/**
 * The case a report names: a fresh character of another writer or a paste that the page's log of
 * deliberate deletes deleted; a replaced element that took the fallback: no band within the
 * alignment's size bound aligned it, or the page could not allocate its table; or a reading with
 * no carry for what a frame deletes: a join window that reads frames so (`AnswerFallback`), or a
 * transaction whose placements the relay-race guard withheld (`CarryPlan.withheld`).
 */
export type DeliberateDeleteCase =
  | CarryDeleteKind
  | "alignment-fallback"
  | AnswerFallback
  | "relay-race-withheld";

/**
 * The host's report of each compensating delete the page makes through its log of deliberate
 * deletes, of each replaced element that takes the fallback above the alignment's size bound, and
 * of each join window that reads frames with no carry and each transaction whose placements the
 * relay-race guard withheld. `enabled` is asked first, and when it answers false nothing more is
 * built or called. `report` is told the case and, for an alignment fallback, the characters of the
 * whole element and of its target's: no document text, no block id and no item id.
 */
export interface DeliberateDeleteReporter {
  enabled(): boolean;
  report(
    ...report:
      | [kind: Exclude<DeliberateDeleteCase, "alignment-fallback">]
      | [kind: "alignment-fallback", lengths: [number, number]]
  ): void;
}

/** The structural carry of each editor's view, for the marker bridge and for tests. */
const carries = new WeakMap<EditorView, StructuralCarry>();
/** One marker bridge per document, shared by any editor surfaces binding that document. */
const markers = new WeakMap<Y.Doc, { marker: WriteMarker; owners: number }>();

/**
 * Installs the structural carry on `ydoc`, the document `view` binds, which reads a reconnect's
 * state answer through `series`, the answer series of the connection that syncs `ydoc`, where
 * given. The editor calls `adopted` once the binding has adopted the progressive build's
 * document, and `destroy` as it is torn down.
 */
export function installStructuralCarry(
  view: EditorView,
  ydoc: Y.Doc,
  reporter?: DeliberateDeleteReporter,
  series?: AnswerSeriesReader
): StructuralCarry {
  const carry = new StructuralCarry(view, ydoc, reporter, series);
  carries.set(view, carry);
  return carry;
}

/** The structural carry installed for `view`, if any. */
export function structuralCarryOf(view: EditorView): StructuralCarry | undefined {
  return carries.get(view);
}

/**
 * Runs `write`, the dispatch of the page's own header-row delete, with its Yjs write marked as a
 * promotion (`PROMOTION_META`, the clocks of the page's client it wrote), so the promotion yield
 * records the runs it inserted. Without a structural carry on `view` it runs `write` alone.
 */
export function markPromotionWrite(view: EditorView, write: () => void): void {
  const carry = carries.get(view);
  if (carry === undefined) write();
  else carry.marker.mark("promotion", write);
}

interface Queued {
  readonly deletes: readonly CarryDelete[];
  readonly work: CarryWork;
}

/**
 * A page's structural carry: its log of deliberate deletes, its pending records of moves in two
 * transactions, its promotion yield, and the plans waiting to be written.
 */
export class StructuralCarry {
  readonly log: DeliberateDeleteLog;
  readonly pendingMoves: PendingMoveStore;
  readonly promotions: PromotionYield;
  readonly marker: WriteMarker;
  /** Every client id the document has had since the carry was installed; the yield reads it. */
  readonly ownClients: Set<number>;
  /** Plans waiting for the microtask that writes them; a later plan reads their deletes as made. */
  private queue: Queued[] = [];
  private flushQueued = false;
  private isAdopted = false;
  private destroyed = false;
  /**
   * Compensating deletes held while the progressive build draws the document; a later plan reads
   * them as made.
   */
  private waitingDeletes: CarryDelete[] = [];
  /** Work whose target the progressive build has not drawn yet. */
  private waitingWork: CarryWork[] = [];
  private readonly carets = new WeakMap<Y.Transaction, Caret>();
  /** What the store parked as each remote transaction began, for the relay-race guard. */
  private readonly parked = new WeakMap<Y.Transaction, Parked>();
  /**
   * The editor's state, and the binding that draws it, as each transaction that y-prosemirror is
   * to redraw began (`noteRedraw`).
   */
  private readonly statesBefore = new WeakMap<
    Y.Transaction,
    { readonly binding: ProsemirrorBinding; readonly state: EditorState }
  >();
  /** Whether the last change y-prosemirror was to redraw missed its redraw (`noteRedraw`). */
  private redrawMissed = false;
  /**
   * The transaction whose observers run while the binding's mutex is free, so y-prosemirror
   * redraws it, until its `afterTransaction` or, where a listener before the carry's throws, its
   * cleanup; and the transactions that began inside the mutex meanwhile. Only the redraw takes the
   * mutex then, so those are the writes it makes as it reads (`pageChose`).
   */
  private redrawing: Y.Transaction | undefined;
  private readonly redrawWrites = new WeakSet<Y.Transaction>();
  /**
   * The answer series of the connection that syncs the document, where the editor was given one.
   * Then the messages of it whose record the log holds back, as the series so far in one frame,
   * and whether the log has recorded the running series once already.
   */
  private readonly series: AnswerSeriesReader | undefined;
  private held: Y.Transaction | undefined;
  private seriesRecorded = false;
  private readonly endsListening: (() => void) | undefined;

  constructor(
    readonly view: EditorView,
    readonly doc: Y.Doc,
    private readonly reporter?: DeliberateDeleteReporter,
    series?: AnswerSeriesReader
  ) {
    const now = () => Date.now();
    this.log = new DeliberateDeleteLog(now);
    this.pendingMoves = new PendingMoveStore(now);
    this.ownClients = new Set([doc.clientID]);
    this.promotions = new PromotionYield(doc, this.ownClients, {
      isProgressiveBuilding: () => !this.isAdopted,
    });
    let shared = markers.get(doc);
    if (shared === undefined) {
      shared = { marker: new WriteMarker(doc), owners: 0 };
      markers.set(doc, shared);
    }
    shared.owners += 1;
    this.marker = shared.marker;
    doc.on("beforeTransaction", this.beforeTransaction);
    doc.on("beforeObserverCalls", this.beforeObserverCalls);
    doc.on("afterTransaction", this.afterTransaction);
    doc.on("afterTransactionCleanup", this.afterTransactionCleanup);
    this.series = series;
    this.endsListening = this.series?.onEnd(this.seriesEnded);
  }

  /**
   * Writes what waited for the binding to adopt the progressive build's document: the promotion
   * yield's deletes, the compensating deletes, and the work whose target was not drawn yet.
   */
  adopted(): void {
    if (this.isAdopted || this.destroyed) return;
    this.isAdopted = true;
    dropOnFailure("the promotion yield", () => this.promotions.adopted());
    const deletes = this.waitingDeletes;
    const work = this.waitingWork;
    this.waitingDeletes = [];
    this.waitingWork = [];
    if (this.view.isDestroyed || !this.view.editable) return;
    dropOnFailure("compensating deletes", () => this.applyDeletes(deletes));
    for (const each of work) dropOnFailure("carried content", () => this.write(each));
  }

  /**
   * Writes the queued plans now. The microtask the listener queues calls it; a test calls it
   * inside a Yjs transaction of its own. Each plan's work is tried alone first, so a plan the
   * editor refuses drops alone; the rest are written together, one Undo step. Where the last
   * change y-prosemirror was to redraw missed its redraw (`noteRedraw`), it dispatches no work,
   * with one `console.warn` line; the compensating deletes, which name item ids and are not
   * written from the view, still go in.
   */
  flush(): void {
    const queue = this.queue;
    this.queue = [];
    if (this.destroyed || this.view.isDestroyed || !this.view.editable || queue.length === 0)
      return;
    const deletes = queue.flatMap((each) => each.deletes);
    // An open transaction has not redrawn the view yet: a diff of that stale document would
    // reinsert compensating deletes. In that case only, write the inserts before the deletes.
    const open = this.doc._transaction !== null;
    if (!open) dropOnFailure("compensating deletes", () => this.delete(deletes));
    const works = queue.map(({ work }) => work);
    if (!this.redrawMissed) {
      const taken = works.filter((work) => this.takes(work));
      if (taken.length > 0) dropOnFailure("carried content", () => this.write(joined(taken)));
    } else if (works.some(holdsWork)) {
      console.warn(
        "structural carry: dropped carried content: the editor's view missed the redraw of a remote change, and a write would put the stale view back over it"
      );
    }
    if (open) dropOnFailure("compensating deletes", () => this.delete(deletes));
  }

  /** Stops reading the document and drops every record and waiting write: the page closed. */
  destroy(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    this.doc.off("beforeTransaction", this.beforeTransaction);
    this.doc.off("beforeObserverCalls", this.beforeObserverCalls);
    this.doc.off("afterTransaction", this.afterTransaction);
    this.doc.off("afterTransactionCleanup", this.afterTransactionCleanup);
    const shared = markers.get(this.doc);
    if (shared !== undefined && --shared.owners === 0) {
      shared.marker.detach();
      markers.delete(this.doc);
    }
    this.promotions.destroy();
    this.endsListening?.();
    this.held = undefined;
    this.queue = [];
    this.waitingDeletes = [];
    this.waitingWork = [];
    if (carries.get(this.view) === this) carries.delete(this.view);
  }

  /**
   * Notes the editor's state as each transaction that y-prosemirror is to redraw begins, which
   * `noteRedraw` compares with the state after, and each transaction a redraw writes
   * (`redrawWrites`); and, as a remote transaction begins, where the caret stood, since a carry may
   * move it after its run, and what the store parked then, which the relay-race guard compares
   * with what it parks after (`planCarry`).
   */
  private readonly beforeTransaction = (transaction: Y.Transaction): void => {
    const binding = this.binding();
    if (binding !== undefined && outsideMutex(binding)) {
      this.statesBefore.set(transaction, { binding, state: this.view.state });
    } else if (binding !== undefined && this.redrawing !== undefined) {
      this.redrawWrites.add(transaction);
    }
    if (transaction.local || this.view.isDestroyed) return;
    this.parked.set(transaction, parkedOf(this.doc));
    const { selection } = this.view.state;
    if (!(selection instanceof TextSelection) || !selection.empty) return;
    const { $head } = selection;
    const blockId = blockIdOf($head.parent);
    if (blockId !== null) this.carets.set(transaction, { blockId, offset: $head.parentOffset });
  };

  /**
   * Notes `transaction` as the one y-prosemirror redraws where its observers begin while the
   * binding's mutex is free: the redraw decides by the mutex as the observers run, and a
   * transaction a redraw wrote has its observers run after that redraw has let the mutex go.
   */
  private readonly beforeObserverCalls = (transaction: Y.Transaction): void => {
    const binding = this.binding();
    this.redrawing = binding !== undefined && outsideMutex(binding) ? transaction : undefined;
  };

  /** The binding that draws the editor, once it has adopted the progressive build's document. */
  private binding(): ProsemirrorBinding | undefined {
    return this.isAdopted
      ? (ySyncPluginKey.getState(this.view.state)?.binding ?? undefined)
      : undefined;
  }

  /**
   * Reads each transaction of the document. Nothing it throws reaches the Yjs apply or the
   * listeners after it: the page carries nothing for that transaction, with one `console.warn`
   * line naming the transaction's origin.
   */
  private readonly afterTransaction = (transaction: Y.Transaction): void => {
    if (this.redrawing === transaction) this.redrawing = undefined;
    try {
      this.ownClients.add(this.doc.clientID);
      this.read(transaction);
    } catch (error) {
      const { origin } = transaction;
      const name = typeof origin === "string" ? origin : (origin?.constructor?.name ?? `${origin}`);
      const reason = error instanceof Error ? error.message : String(error);
      console.warn(
        `structural carry: carried nothing for a transaction of origin ${name}, whose reading failed: ${reason}`
      );
    }
  };

  /**
   * Ends the redraw of `transaction` where `afterTransaction` did not reach the carry, as where a
   * listener before it threw: Yjs emits the cleanup from a `finally`.
   */
  private readonly afterTransactionCleanup = (transaction: Y.Transaction): void => {
    if (this.redrawing === transaction) this.redrawing = undefined;
  };

  /**
   * Plans the carry of a remote transaction, then reads every transaction into the log: the plan
   * places each logged character by the neighbours it had before the transaction, and the log
   * then hands over those the transaction deleted, past the deletes the plan queued.
   */
  private read(transaction: Y.Transaction): void {
    this.noteRedraw(transaction);
    this.promotions.onTransaction(transaction);
    const reading = answerReading(
      transaction,
      transaction.local ? undefined : this.series,
      this.ownClients
    );
    try {
      if (!transaction.local) this.carry(transaction, reading);
    } finally {
      this.record(transaction, reading);
    }
  }

  /**
   * Notes whether the view redrew `transaction` where it changed the fragment the adopted binding
   * draws and began outside the binding's mutex (`beforeTransaction`). y-prosemirror redraws a
   * change whose observers run outside that mutex. Remote changes, the compensating deletes, the
   * promotion yield and an Undo begin outside it, and Yjs's `transact` is synchronous, so their
   * observers run outside it too and the probe as each begins gives the redraw's own decision;
   * the binding's own writes begin inside it and run their observers there, so it skips them. A
   * write the redraw makes as it reads (`redrawWrites`) begins inside the mutex, but its
   * observers run after the redraw has let the mutex go, so y-prosemirror redraws it too; this
   * probe leaves it out, which costs nothing: that redraw draws what the view already holds, and
   * a miss in it would last only until a later noted redraw lands. y-prosemirror's redraw
   * (`_typeChanged`) always dispatches a replace of the whole document, so a redraw that landed
   * always leaves a new state; a redraw that threw, as where the selection it restores cannot be
   * made, a change of that set skipped anyway, and a view already destroyed leave the state the
   * transaction began with, and count as missed, which only drops writes: every flush drops its
   * writes until a later redraw lands, since until then each dispatch would write that stale
   * view. A redraw that lands ends an earlier miss: it rebuilds every block from the binding's
   * mapping, which the redraw that threw had already rewritten. A view that leads its binding has
   * redrawn, as where a plugin view gives a heading its derived id inside the redraw, and a write
   * takes that along.
   */
  private noteRedraw(transaction: Y.Transaction): void {
    const before = this.statesBefore.get(transaction);
    if (before === undefined) return;
    this.statesBefore.delete(transaction);
    // Yjs keys this map by `AbstractType<YEvent<any>>`, which the fragment's type, invariant in
    // the event it emits, is not.
    const changed: ReadonlyMap<unknown, unknown> = transaction.changedParentTypes;
    if (!changed.has(before.binding.type)) return;
    this.redrawMissed = this.view.state === before.state;
  }

  /**
   * Hands the log `transaction`. The log reads a reconnect's state answer cut into messages as one
   * frame, as the plan reads it: it holds back the record of each message of the series
   * (`AnswerSeriesReader.holdsRecord`) until the plan reads one as the whole series
   * (`AnswerReading.whole`), the last part comes, or the series ends (`seriesEnded`), and then
   * records them once, as the series so far (`AnswerReading.view`). A socket's close that keeps
   * the series' set for the next connection's series is no end here: the log holds on until that
   * series reads or ends. The series' later messages, and the page's own transactions at any time,
   * record as they come.
   */
  private record(transaction: Y.Transaction, reading: AnswerReading): void {
    const excluded = transaction.local ? excludedItems(transaction) : [];
    if (!reading.inSeries || this.seriesRecorded) {
      this.log.record(transaction, excluded, this.unwrittenDeletes(), this.pageChose(transaction));
      return;
    }
    if (!reading.whole && this.series?.holdsRecord(transaction) === true) {
      this.held = reading.view;
      return;
    }
    const held = this.held;
    this.held = undefined;
    if (held !== undefined || reading.whole) this.seriesRecorded = true;
    this.log.record(
      held === undefined ? transaction : reading.view,
      excluded,
      this.unwrittenDeletes(),
      false
    );
  }

  /**
   * Whether the page chose `transaction`, which the log reads as the page's own edit: a local
   * transaction that is none of the writes the editor makes as it draws a change. Those are the
   * editor's repairs (`isEditorRepair`), as where y-prosemirror deletes an element the schema
   * refuses, which the progressive build's drawing makes before the adoption and the binding's
   * redraw after it; and the other writes the binding's redraw makes as it reads, which begin
   * inside its mutex while it redraws (`redrawWrites`), as where it merges two texts of the
   * page's with no origin. That mutex is this editor surface's own: a second surface on one
   * document, which no host opens, would read the first one's origin-free writes as the page's.
   */
  private pageChose(transaction: Y.Transaction): boolean {
    return transaction.local && !isEditorRepair(transaction) && !this.redrawWrites.has(transaction);
  }

  /**
   * Records what the log held back of a series that ended before it recorded it once, unless the
   * next series begins with what it recorded (`kept`), which then holds it.
   */
  private readonly seriesEnded = (kept: boolean): void => {
    if (kept) return;
    const held = this.held;
    this.held = undefined;
    this.seriesRecorded = false;
    if (held === undefined || this.destroyed) return;
    dropOnFailure("the deletion log", () =>
      this.log.record(held, [], this.unwrittenDeletes(), false)
    );
  };

  /**
   * Hands `report` to the host where its monitoring is on. An error in the host's reporter never
   * reaches the carry of the transaction being read: the report is dropped.
   */
  private report(...report: Parameters<DeliberateDeleteReporter["report"]>): void {
    const what = `the report of ${report[0]}`;
    const reporter = this.enabledReporter(what);
    if (reporter !== undefined) dropOnFailure(what, () => reporter.report(...report));
  }

  /**
   * The host's reporter where its monitoring is on. An error in its `enabled` reads as off: `what`
   * would have been reported is dropped, with one `console.warn` line.
   */
  private enabledReporter(what: string): DeliberateDeleteReporter | undefined {
    const { reporter } = this;
    if (reporter === undefined) return undefined;
    return dropOnFailure(what, () => reporter.enabled()) === true ? reporter : undefined;
  }

  /**
   * Plans the carry of `transaction` as `reading` reads it. It plans nothing for an element whose
   * copy an earlier message of an answer the page cannot read in one frame brought, outside what
   * the reading holds (`AnswerSeriesReader.earlierCopies`), whole or not: a whole reading of the
   * series names the replacer of each element whose copy it holds, and of no other. Nor does it
   * for an element that a frame deletes which a join window with no marker held, the SyncStep2
   * that ended it, or a frame its socket brought after the bound until its marker or SyncStep2
   * (`AnswerSeriesReader.suppresses`). Once the plan's work is queued, it reports the window's
   * fallback where such a frame deletes an element the plan would have read (`reportReadAlone`),
   * and, for any other transaction, the case of each record of earlier copies from which the
   * first rule left such an element with no carry (`reportEarlierCopies`). An error in a report
   * drops that report alone.
   */
  private carry(transaction: Y.Transaction, reading: AnswerReading): void {
    const caret = this.carets.get(transaction);
    this.carets.delete(transaction);
    const parked = this.parked.get(transaction);
    this.parked.delete(transaction);
    const read = reading.whole ? reading.view : transaction;
    const earlier = this.series?.earlierCopies(transaction) ?? [];
    const suppressed = this.series?.suppresses(transaction) === true;
    const plan = planCarry(read, this.ownClients, this.log, this.pendingMoves, {
      earlierCopy:
        earlier.length === 0 ? undefined : (id) => earlier.some(({ copied }) => copied(id)),
      frameDeleted: this.series?.frameDeleted(transaction, reading.whole),
      parksMore: parked === undefined ? undefined : () => parksMore(parked, this.doc),
      suppressed,
      unwritten: this.unwrittenDeletes(),
    });
    if (plan !== undefined) this.queuePlan(plan, caret);
    if (suppressed) {
      const what = "the report of a join window's reading";
      dropOnFailure(what, () => this.reportReadAlone(what, transaction, read));
    } else if (earlier.length > 0) {
      const what = "the report of a reading the earlier-copy rule left";
      dropOnFailure(what, () => this.reportEarlierCopies(what, earlier, read));
    }
  }

  /**
   * Reports the case of the join window whose frame `transaction` applies read alone, as `read`,
   * where the host's monitoring is on and the frame deleted an element the carry would have
   * planned for had it read the frame unsuppressed, once for each window
   * (`readAloneFallback`). It reads the frame with no earlier copies: the frame gives the result
   * with no carry for such an element even where an earlier message of its answer, or a series a
   * dropped socket kept, brought its copy. It asks `enabled` before it reads the frame, so with
   * the monitoring off it reads nothing.
   */
  private reportReadAlone(what: string, transaction: Y.Transaction, read: Y.Transaction): void {
    const reporter = this.enabledReporter(what);
    const alone = this.series?.readAloneCopies(transaction);
    if (reporter === undefined || alone === undefined) return;
    const fallback = readAloneFallback(alone, () =>
      deletesAPlannedElement(
        read,
        this.ownClients,
        this.log,
        this.pendingMoves,
        this.unwrittenDeletes()
      )
    );
    if (fallback !== undefined) reporter.report(fallback);
  }

  /**
   * Reports the case of each record of `earlier` from which the earlier-copy rule left, in the
   * transaction read as `read`, an element the carry would have planned for, once for each record
   * (`earlierCopiesFallbacks`), where the host's monitoring is on. It asks `enabled` before it
   * reads the transaction, so with the monitoring off it reads nothing.
   */
  private reportEarlierCopies(
    what: string,
    earlier: readonly EarlierCopies[],
    read: Y.Transaction
  ): void {
    const reporter = this.enabledReporter(what);
    if (reporter === undefined) return;
    const fallbacks = earlierCopiesFallbacks(earlier, (copied) =>
      leavesACopiedElement(
        read,
        this.ownClients,
        this.log,
        this.pendingMoves,
        this.unwrittenDeletes(),
        copied
      )
    );
    for (const fallback of fallbacks) reporter.report(fallback);
  }

  /**
   * Reports a placement the relay-race guard withheld in `plan` and each element it sent to the
   * alignment's fallback, and queues its work, with `caret`, for the microtask that writes it.
   */
  private queuePlan(plan: CarryPlan, caret: Caret | undefined): void {
    if (plan.withheld) this.report("relay-race-withheld");
    for (const [element, target] of plan.fallbacks) {
      console.warn(
        `structural carry: matched no character of an element of ${element} characters with its target's ${target}: its band needed more than ${ALIGNMENT_BOUND} cells, or the page could not allocate its table or band, so the page's own characters of the element that the writer is not shown to have seen go at the start of its target`
      );
      this.report("alignment-fallback", [element, target]);
    }
    const work = workOf(plan, caret, this.view.state.schema);
    this.pendingMoves.settle(plan);
    this.log.follow(plan.moves);
    const { deletes } = plan;
    if (deletes.length === 0 && !holdsWork(work)) return;
    this.queue.push({ deletes, work });
    if (this.flushQueued) return;
    this.flushQueued = true;
    queueMicrotask(() => {
      this.flushQueued = false;
      this.flush();
    });
  }

  /** The deletes of the queued plans, then those waiting for the adoption. */
  private *unwrittenDeletes(): Generator<CarryDelete> {
    for (const { deletes } of this.queue) yield* deletes;
    yield* this.waitingDeletes;
  }

  private delete(deletes: readonly CarryDelete[]): void {
    if (deletes.length === 0) return;
    if (this.isAdopted) this.applyDeletes(deletes);
    // The progressive build skips every transaction with y-prosemirror's origin, so a delete
    // written now would never reach the editor; it names item ids, so it can wait.
    else this.waitingDeletes.push(...deletes);
  }

  /**
   * Deletes the items `deletes` names, by id, in one Yjs transaction the binding draws: origin
   * `ySyncPluginKey`, meta `addToHistory` false, so neither Undo brings back a character the person
   * deleted, and `STRUCTURAL_CARRY_META` naming what it deleted. Deletes only live text and
   * elements, through `deleteItemRanges`, and cleans the formats around what it deleted as every
   * page the delete reaches does (`cleanFormatsAround`). Reports each delete it made to the host,
   * asking once whether its monitoring is on: an error in the host's reporter drops reports alone.
   */
  private applyDeletes(deletes: readonly CarryDelete[]): void {
    if (deletes.length === 0) return;
    const reporter = this.enabledReporter("the reports of compensating deletes");
    const made = reporter === undefined ? undefined : new Set<CarryDelete>();
    const fresh = this.doc._transaction === null;
    this.marker.mark("carry", () => {
      this.doc.transact((transaction) => {
        if (fresh) transaction.meta.set("addToHistory", false);
        const deleted: Y.Item[] = [];
        deleteItemRanges(
          transaction,
          deletes,
          ({ content }) => content instanceof Y.ContentString || content instanceof Y.ContentType,
          (item, range) => {
            made?.add(range);
            deleted.push(item);
          }
        );
        cleanFormatsAround(transaction, deleted);
      }, ySyncPluginKey);
    });
    if (made === undefined || reporter === undefined) return;
    for (const each of deletes) {
      if (!made.has(each)) continue;
      dropOnFailure(`the report of ${each.kind}`, () => reporter.report(each.kind));
    }
  }

  /**
   * Whether the editor takes `work`'s parts alone, tried on its state. Where it does not, as where
   * what a part writes into is gone or a host's filter refuses a part, the work is dropped with
   * one `console.warn` line naming why.
   */
  private takes(work: CarryWork): boolean {
    const taken = dropOnFailure("carried content", () => {
      const refusal = partsRefusal(this.view.state, partsOf(this.view.state, this.doc, work).parts);
      if (refusal !== undefined) warnRefused(refusal);
      return refusal === undefined;
    });
    return taken === true;
  }

  /**
   * Writes `work` in parts dispatched one at a time, all one Undo step (`partsOf`). Work whose
   * target the editor does not hold waits while the progressive build draws the document, and is
   * dropped once the binding has it all. The whole write is dropped where the editor refuses it,
   * with one `console.warn` line.
   */
  private write(work: CarryWork): void {
    const { missing, parts } = partsOf(this.view.state, this.doc, work);
    if (!this.isAdopted && holdsWork(missing)) this.waitingWork.push(missing);
    if (parts.length === 0) return;
    // Each run alone: given inserts at two places of one text in one dispatch, y-prosemirror can
    // delete that Yjs text and write a new one, losing what another page wrote into it meanwhile.
    this.marker.mark("carry", () => {
      const refusal = dispatchPartsAsOwnUndoStep(this.view, parts);
      if (refusal !== undefined) warnRefused(refusal);
    });
  }
}

/**
 * Marks the Yjs writes of a carry or a promotion (`mark`): in an open transaction at once, with
 * what the write itself did; otherwise through a slot that the first local transaction begun
 * during a promotion's write takes, and every one begun during a carry's, since a carry
 * dispatches each part alone, filled in before its observers run, which is before every
 * `afterTransaction` listener reads it. `mark` clears the slot in finally, even when no write ran.
 */
class WriteMarker {
  private slot: "carry" | "promotion" | undefined;
  private readonly filling = new WeakMap<Y.Transaction, (transaction: Y.Transaction) => void>();

  constructor(private readonly doc: Y.Doc) {
    doc.on("beforeTransaction", this.beforeTransaction);
    doc.on("beforeObserverCalls", this.beforeObserverCalls);
  }

  /** Runs `write` with the Yjs transaction it writes marked as `kind`. */
  mark(kind: "carry" | "promotion", write: () => void): void {
    const { doc } = this;
    const open = doc._transaction;
    if (open !== null) {
      if (kind === "promotion") {
        const client = doc.clientID;
        const from = Y.getState(doc.store, client);
        const range = { client, from, to: from };
        addPromotionRange(open, range);
        try {
          write();
        } finally {
          range.to = Y.getState(doc.store, client);
        }
        return;
      }
      const before = deleteCounts(open.deleteSet);
      addCarryItems(open, []);
      try {
        write();
      } finally {
        addCarryItems(open, deletedSince(open.deleteSet, before));
      }
      return;
    }
    this.slot = kind;
    try {
      write();
    } finally {
      this.slot = undefined;
    }
  }

  detach(): void {
    this.doc.off("beforeTransaction", this.beforeTransaction);
    this.doc.off("beforeObserverCalls", this.beforeObserverCalls);
    this.slot = undefined;
  }

  private readonly beforeTransaction = (transaction: Y.Transaction): void => {
    const kind = this.slot;
    if (kind === undefined || !transaction.local) return;
    if (kind === "promotion") {
      this.slot = undefined;
      const client = this.doc.clientID;
      const range = { client, from: transaction.beforeState.get(client) ?? 0, to: 0 };
      addPromotionRange(transaction, range);
      // The transaction began inside the write and ends inside it: every clock it gives the
      // page's client is the write's.
      this.filling.set(transaction, ({ afterState }) => {
        range.to = afterState.get(client) ?? range.from;
      });
      return;
    }
    const items: ItemRange[] = [];
    transaction.meta.set(STRUCTURAL_CARRY_META, items);
    this.filling.set(transaction, ({ deleteSet }) => {
      for (const [client, ranges] of deleteSet.clients) {
        for (const { clock, len } of ranges) items.push({ id: { client, clock }, length: len });
      }
    });
  };

  private readonly beforeObserverCalls = (transaction: Y.Transaction): void => {
    const fill = this.filling.get(transaction);
    if (fill === undefined) return;
    this.filling.delete(transaction);
    fill(transaction);
  };
}

/** How many delete ranges each client has in `deleteSet`, which an open transaction only appends to. */
function deleteCounts(deleteSet: Y.Transaction["deleteSet"]): Map<number, number> {
  const counts = new Map<number, number>();
  for (const [client, ranges] of deleteSet.clients) counts.set(client, ranges.length);
  return counts;
}

/** The ranges `deleteSet` gained since `counts` was read, as items. */
function deletedSince(
  deleteSet: Y.Transaction["deleteSet"],
  counts: ReadonlyMap<number, number>
): ItemRange[] {
  const items: ItemRange[] = [];
  for (const [client, ranges] of deleteSet.clients) {
    for (const { clock, len } of ranges.slice(counts.get(client) ?? 0)) {
      items.push({ id: { client, clock }, length: len });
    }
  }
  return items;
}

function addCarryItems(transaction: Y.Transaction, items: readonly ItemRange[]): void {
  const known: ItemRange[] | undefined = transaction.meta.get(STRUCTURAL_CARRY_META);
  if (known === undefined) transaction.meta.set(STRUCTURAL_CARRY_META, [...items]);
  else known.push(...items);
}

/** The items a local transaction's writes deleted by id, which the log leaves out. */
function excludedItems(transaction: Y.Transaction): ItemRange[] {
  const carried: readonly ItemRange[] = transaction.meta.get(STRUCTURAL_CARRY_META) ?? [];
  const yielded: readonly ItemRange[] = transaction.meta.get(PROMOTION_YIELD_META) ?? [];
  return [...carried, ...yielded];
}

/**
 * Whether `binding`'s mutex is free. The probe changes nothing: lib0's `createMutex` runs the
 * function it is given only while the mutex is free, and runs nothing while it is held.
 */
function outsideMutex(binding: ProsemirrorBinding): boolean {
  let free = false;
  binding.mux(() => {
    free = true;
  });
  return free;
}

/**
 * Runs `write` and answers what it answers; an error in it reaches neither its caller nor the
 * writes after it: `what` it wrote is dropped, with one `console.warn` line, and it answers
 * undefined.
 */
function dropOnFailure<T>(what: string, write: () => T): T | undefined {
  try {
    return write();
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    console.warn(`structural carry: dropped ${what}, whose write failed: ${reason}`);
    return undefined;
  }
}

const REFUSED: Readonly<Record<EditRefusal, string>> = {
  filtered: "a filter refused it",
  "not editable": "the editor takes no edit",
  "target gone": "what it writes into is gone",
};

/** The one `console.warn` line of carried content dropped because the editor refused it. */
function warnRefused(refusal: EditRefusal): void {
  console.warn(`structural carry: dropped carried content the editor refused: ${REFUSED[refusal]}`);
}
