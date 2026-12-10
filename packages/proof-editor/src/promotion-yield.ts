/**
 * Two concurrent header-row deletes of one table keep one copy of each run they insert alike.
 *
 * A header-row delete promotes the first body row into the header row. Its writer rewrites each
 * header cell's text by a prefix and suffix diff against the header it saw (y-prosemirror's
 * `updateYText`, the API's `simpleDiff`), so two promotions made unseen by each other insert, in a
 * cell, the same characters after the same character and before the same character. Yjs keeps
 * both runs side by side, and the cell reads the text twice.
 *
 * The page records the ids of the characters its own promotion inserted into header paragraphs.
 * When a later transaction brings another client's run of the same characters at the same place,
 * between the same neighbours, the page deletes the characters of the higher client, its own or
 * the other's, by id, in a transaction of its own. Every page of this release that promoted
 * deletes the same run, and a delete is idempotent, so the pages converge.
 *
 * Characters are matched by id in clock ranges, never by struct: Yjs merges a client's adjacent
 * items and splits them again at will (yjs `Item.js` `mergeWith`, `Transaction.js`
 * `cleanupTransactions`), so a run and the typing after it can arrive as one struct, or a run as
 * several. Within one item, character k > 0 has the character before it as its origin and the
 * item's right origin as its own, which is what a split gives the right half; a merge needs the
 * same. A format item is never deleted, nor any character next to the run: format items are
 * transitions in one shared sequence that Yjs's own cleanup may already have thinned (`YText.js`
 * `cleanupYTextFormatting`), so the surviving text keeps the formatting that cleanup leaves.
 */

import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

/**
 * The Yjs transaction meta a promotion's write carries: `true` names every clock the transaction
 * gave the page's own client, and a `PromotionRange` names those clocks itself.
 */
export const PROMOTION_META = "promotion";

/**
 * The Yjs transaction meta of a yield's write: the `IdRange`s it deleted, so a reader of the
 * transaction's delete set can tell those ids from any other delete.
 */
export const PROMOTION_YIELD_META = "promotionYield";

/** How many promotion records a page keeps while it is open; the oldest is dropped past it. */
export const PROMOTION_RECORD_BOUND = 100;

/** The clocks `from` (included) to `to` (excluded) of `client`, where a promotion's write is. */
export interface PromotionRange {
  readonly client: number;
  readonly from: number;
  readonly to: number;
}

/** The characters `(client, clock)` to `(client, clock + length - 1)`, one UTF-16 unit each. */
export interface IdRange {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
}

/**
 * One run of the page's own promotion: characters at consecutive clocks of one client in one
 * header text, the first after `origin`, each next after the one before it, and every one before
 * `rightOrigin`.
 */
export interface PromotionRun {
  /** The header paragraph that holds the run (`table_header_row > table_header > paragraph`). */
  readonly paragraph: Y.XmlElement;
  readonly blockId: string | undefined;
  readonly text: Y.XmlText;
  /** The first character's id; character k is at the same client's clock `start.clock + k`. */
  readonly start: Y.ID;
  readonly characters: string;
  /** The first character's origin: the character it was inserted after. */
  readonly origin: Y.ID | null;
  /** Every character's right origin: the character they were all inserted before. */
  readonly rightOrigin: Y.ID | null;
}

/** The runs one promotion of the page inserted into header paragraphs. */
export interface PromotionRecord {
  readonly runs: readonly PromotionRun[];
}

export interface PromotionYieldOptions {
  /**
   * Whether the progressive build still draws the document (./progressive-build.ts). It skips
   * every transaction with y-prosemirror's origin, so a yield written then would never reach the
   * editor: the deletes wait until the binding adopts the document and calls `adopted`.
   */
  readonly isProgressiveBuilding?: () => boolean;
}

/**
 * The work `PromotionYield` has done since `resetPromotionYieldWork`, for tests: how many times it
 * read a header paragraph for another client's run. A transaction that changes no paragraph with
 * a record reads none.
 */
export const promotionYieldWork = { reads: 0 };

export function resetPromotionYieldWork(): void {
  promotionYieldWork.reads = 0;
}

type Store = Y.Doc["store"];

/** A live text character: its item and its offset in the item. */
interface Character {
  readonly item: Y.Item;
  readonly offset: number;
}

/** The text character `(client, clock)` while it is live text, else undefined. */
function liveCharacter(store: Store, client: number, clock: number): Character | undefined {
  const structs = store.clients.get(client);
  if (structs === undefined || clock >= Y.getState(store, client)) return undefined;
  const struct = structs[Y.findIndexSS(structs, clock)];
  if (
    !(struct instanceof Y.Item) ||
    struct.deleted ||
    !(struct.content instanceof Y.ContentString)
  ) {
    return undefined;
  }
  return { item: struct, offset: clock - struct.id.clock };
}

function characterOf({ item, offset }: Character): string {
  return (item.content as Y.ContentString).str[offset];
}

/** What a character was inserted after: its item's origin, or the character before it there. */
function originOf({ item, offset }: Character): Y.ID | null {
  return offset === 0 ? item.origin : Y.createID(item.id.client, item.id.clock + offset - 1);
}

/** The paragraph that holds `text` where it is a header cell's (`table_header_row > table_header`). */
function headerParagraphOf(text: Y.XmlText): Y.XmlElement | undefined {
  const paragraph = text.parent;
  if (!(paragraph instanceof Y.XmlElement) || paragraph.nodeName !== "paragraph") return undefined;
  const cell = paragraph.parent;
  if (!(cell instanceof Y.XmlElement) || cell.nodeName !== "table_header") return undefined;
  const row = cell.parent;
  if (!(row instanceof Y.XmlElement) || row.nodeName !== "table_header_row") return undefined;
  return paragraph;
}

interface OpenRun {
  paragraph: Y.XmlElement;
  blockId: string | undefined;
  text: Y.XmlText;
  start: Y.ID;
  characters: string;
  origin: Y.ID | null;
  rightOrigin: Y.ID | null;
}

/**
 * The live text `range` inserted into header paragraphs, in runs: a character continues the run
 * before it where it is in the same text at the next clock, has the character before it as its
 * origin, and has the same right origin.
 */
export function readPromotionRuns(doc: Y.Doc, range: PromotionRange): PromotionRun[] {
  const { client } = range;
  const structs = doc.store.clients.get(client);
  const end = Math.min(range.to, Y.getState(doc.store, client));
  if (structs === undefined || range.from >= end) return [];
  const runs: OpenRun[] = [];
  let open: OpenRun | undefined;
  let next = -1;
  for (let index = Y.findIndexSS(structs, range.from); index < structs.length; index++) {
    const struct = structs[index];
    if (struct.id.clock >= end) break;
    const text = struct instanceof Y.Item ? struct.parent : null;
    const paragraph = text instanceof Y.XmlText ? headerParagraphOf(text) : undefined;
    if (
      !(struct instanceof Y.Item) ||
      struct.deleted ||
      !(struct.content instanceof Y.ContentString) ||
      !(text instanceof Y.XmlText) ||
      paragraph === undefined
    ) {
      open = undefined;
      continue;
    }
    const last = Math.min(end, struct.id.clock + struct.length);
    for (let clock = Math.max(range.from, struct.id.clock); clock < last; clock++) {
      const character = { item: struct, offset: clock - struct.id.clock };
      const origin = originOf(character);
      if (
        open !== undefined &&
        open.text === text &&
        next === clock &&
        Y.compareIDs(origin, Y.createID(client, clock - 1)) &&
        Y.compareIDs(open.rightOrigin, struct.rightOrigin)
      ) {
        open.characters += characterOf(character);
      } else {
        const blockId = paragraph.getAttribute(BLOCK_ID_ATTR);
        open = {
          blockId: typeof blockId === "string" ? blockId : undefined,
          characters: characterOf(character),
          origin,
          paragraph,
          rightOrigin: struct.rightOrigin,
          start: Y.createID(client, clock),
          text,
        };
        runs.push(open);
      }
      next = clock + 1;
    }
  }
  return runs;
}

/** Whether every character of `run` is still live text. */
function isLive(store: Store, run: PromotionRun): boolean {
  for (let k = 0; k < run.characters.length; k++) {
    if (liveCharacter(store, run.start.client, run.start.clock + k) === undefined) return false;
  }
  return true;
}

/**
 * Whether `text`, another client's text in `run`'s paragraph, stands where `run`'s does. A run
 * with an origin or a right origin is placed by them, and they are characters of `run`'s own
 * text. A run with neither filled a text that was empty: another client's new text matches when
 * it was inserted into the paragraph between the same neighbours as `run`'s.
 */
function samePlace(run: PromotionRun, text: Y.XmlText): boolean {
  if (text === run.text) return true;
  if (run.origin !== null || run.rightOrigin !== null) return false;
  const ours = run.text._item;
  const theirs = text._item;
  return (
    ours !== null &&
    theirs !== null &&
    text.parent === run.paragraph &&
    Y.compareIDs(ours.origin, theirs.origin) &&
    Y.compareIDs(ours.rightOrigin, theirs.rightOrigin)
  );
}

/**
 * Whether `run.characters.length` characters from `(client, clock)` on are live text holding
 * `run`'s characters, the first after `run`'s origin, each next after the one before it, and
 * every one before `run`'s right origin.
 */
function matchesFrom(store: Store, run: PromotionRun, client: number, clock: number): boolean {
  for (let k = 0; k < run.characters.length; k++) {
    const character = liveCharacter(store, client, clock + k);
    if (character === undefined || characterOf(character) !== run.characters[k]) return false;
    if (!Y.compareIDs(character.item.rightOrigin, run.rightOrigin)) return false;
    const origin = k === 0 ? run.origin : Y.createID(client, clock + k - 1);
    if (!Y.compareIDs(originOf(character), origin)) return false;
  }
  return true;
}

/** The text items of `paragraph` that `transaction` integrated from a client not in `own`. */
function arrivals(
  paragraph: Y.XmlElement,
  transaction: Y.Transaction,
  own: ReadonlySet<number>
): Y.Item[] {
  const found: Y.Item[] = [];
  for (let child = paragraph._start; child !== null; child = child.right) {
    if (child.deleted || !(child.content instanceof Y.ContentType)) continue;
    const text = child.content.type;
    if (!(text instanceof Y.XmlText)) continue;
    for (let item = text._start; item !== null; item = item.right) {
      const { client, clock } = item.id;
      if (
        !item.deleted &&
        item.content instanceof Y.ContentString &&
        !own.has(client) &&
        clock >= (transaction.beforeState.get(client) ?? 0)
      ) {
        found.push(item);
      }
    }
  }
  return found;
}

/**
 * The deletes that settle `transaction` against `runs`, the page's live runs in the paragraphs it
 * changed: for each run, another client's run that the transaction brought, with the same
 * characters at the same place between the same neighbours, gives the characters of the higher
 * client of the two. `own` holds every client id the page's document has had; their characters
 * are never another client's run.
 */
export function planPromotionYield(
  transaction: Y.Transaction,
  runs: readonly PromotionRun[],
  own: ReadonlySet<number>
): IdRange[] {
  const { store } = transaction.doc;
  const byParagraph = new Map<Y.XmlElement, PromotionRun[]>();
  for (const run of runs) {
    const listed = byParagraph.get(run.paragraph);
    if (listed === undefined) byParagraph.set(run.paragraph, [run]);
    else listed.push(run);
  }
  const deletes = new Map<string, IdRange>();
  for (const [paragraph, paragraphRuns] of byParagraph) {
    if (paragraph._item?.deleted) continue;
    promotionYieldWork.reads += 1;
    const items = arrivals(paragraph, transaction, own);
    if (items.length === 0) continue;
    for (const run of paragraphRuns) {
      if (!isLive(store, run)) continue;
      const length = run.characters.length;
      for (const item of items) {
        if (!samePlace(run, item.parent as Y.XmlText)) continue;
        const { client } = item.id;
        for (let offset = 0; offset < item.length; offset++) {
          const clock = item.id.clock + offset;
          if (!matchesFrom(store, run, client, clock)) continue;
          const higher =
            client > run.start.client
              ? { client, clock, length }
              : { client: run.start.client, clock: run.start.clock, length };
          deletes.set(`${higher.client}:${higher.clock}:${higher.length}`, higher);
        }
      }
    }
  }
  return [...deletes.values()];
}

/**
 * Deletes the live text characters `deletes` names, and nothing else, in one transaction with
 * y-prosemirror's origin, so the binding draws it: meta `addToHistory` false keeps it out of the
 * shared Undo (./shared-undo.ts), and meta `promotionYield` holds the ranges it deleted. Answers
 * those ranges. Splits at both ends of each range as Yjs's UndoManager does, and clears the
 * search markers of each text it deleted from, which a local transaction does not do
 * (yjs `UndoManager.js`, `popStackItem`).
 */
export function applyYield(ydoc: Y.Doc, deletes: readonly IdRange[]): IdRange[] {
  if (deletes.length === 0) return [];
  const named = Y.createDeleteSet();
  for (const { client, clock, length } of deletes) {
    const ranges = named.clients.get(client);
    if (ranges === undefined) named.clients.set(client, [{ clock, len: length }]);
    else ranges.push({ clock, len: length });
  }
  // Sorted and merged, as `iterateDeletedStructs` reads a client's ranges in clock order.
  const sorted = Y.mergeDeleteSets([named]);
  const deleted: IdRange[] = [];
  ydoc.transact((transaction) => {
    transaction.meta.set("addToHistory", false);
    transaction.meta.set(PROMOTION_YIELD_META, deleted);
    const texts = new Set<Y.AbstractType<unknown>>();
    Y.iterateDeletedStructs(transaction, sorted, (struct) => {
      if (
        !(struct instanceof Y.Item) ||
        struct.deleted ||
        !(struct.content instanceof Y.ContentString)
      ) {
        return;
      }
      struct.delete(transaction);
      deleted.push({ client: struct.id.client, clock: struct.id.clock, length: struct.length });
      texts.add(struct.parent as Y.AbstractType<unknown>);
    });
    for (const text of texts) {
      if (text._searchMarker !== null) text._searchMarker.length = 0;
    }
  }, ySyncPluginKey);
  return deleted;
}

/** Whether `value` is a `PromotionRange`, as a promotion marker may hold one. */
export function isPromotionRange(value: unknown): value is PromotionRange {
  if (typeof value !== "object" || value === null) return false;
  const { client, from, to } = value as Record<string, unknown>;
  return typeof client === "number" && typeof from === "number" && typeof to === "number";
}

/** Every clock `transaction` gave its document's own client. */
function ownClocksOf(transaction: Y.Transaction): PromotionRange {
  const { doc } = transaction;
  const client = doc.clientID;
  return {
    client,
    from: transaction.beforeState.get(client) ?? 0,
    to: transaction.afterState.get(client) ?? Y.getState(doc.store, client),
  };
}

/**
 * A page's records of its own promotions, and the yields they make. `onTransaction` reads every
 * transaction of the document: it records a local one that carries `PROMOTION_META`, and for any
 * other that changed a paragraph with a record, it writes the deletes `planPromotionYield` gives.
 */
export class PromotionYield {
  private readonly records: PromotionRecord[] = [];
  private readonly runsByParagraph = new Map<Y.XmlElement, PromotionRun[]>();
  /** Every client id the document has had: Yjs gives it a new one while it stays open. */
  private readonly own = new Set<number>();
  private waiting: IdRange[] = [];
  private attached = false;
  private readonly listener = (transaction: Y.Transaction): void => {
    this.onTransaction(transaction);
  };

  constructor(
    readonly doc: Y.Doc,
    private readonly options: PromotionYieldOptions = {}
  ) {
    this.own.add(doc.clientID);
  }

  /** How many promotion records the page holds. */
  get size(): number {
    return this.records.length;
  }

  /** The deletes waiting for the binding to adopt the document. */
  get waitingDeletes(): readonly IdRange[] {
    return this.waiting;
  }

  /** Reads every transaction of the document from now on, until `destroy`. */
  attach(): this {
    if (!this.attached) {
      this.doc.on("afterTransaction", this.listener);
      this.attached = true;
    }
    return this;
  }

  /**
   * Records the runs `transaction`, a local write of the page's promotion, inserted into header
   * paragraphs within `range`: by default every clock the transaction gave the page's client.
   * Answers the record, or undefined where the promotion inserted no header text. Past
   * `PROMOTION_RECORD_BOUND` records the oldest is dropped, with a warning: a promotion racing it
   * keeps both runs.
   */
  recordPromotion(
    transaction: Y.Transaction,
    range: PromotionRange = ownClocksOf(transaction)
  ): PromotionRecord | undefined {
    this.own.add(range.client);
    const runs = readPromotionRuns(transaction.doc, range);
    if (runs.length === 0) return undefined;
    const record: PromotionRecord = { runs };
    this.records.push(record);
    for (const run of runs) {
      const listed = this.runsByParagraph.get(run.paragraph);
      if (listed === undefined) this.runsByParagraph.set(run.paragraph, [run]);
      else listed.push(run);
    }
    if (this.records.length > PROMOTION_RECORD_BOUND) {
      const dropped = this.records.shift();
      if (dropped !== undefined) this.forget(dropped);
      console.warn(
        `promotion-yield: dropped the oldest promotion record at the bound of ${PROMOTION_RECORD_BOUND}; a header-row delete racing it keeps both copies of its text`
      );
    }
    return record;
  }

  /** The `afterTransaction` listener `attach` installs. */
  onTransaction(transaction: Y.Transaction): void {
    this.own.add(this.doc.clientID);
    if (transaction.meta.has(PROMOTION_YIELD_META)) return;
    const marker = transaction.meta.get(PROMOTION_META);
    if (transaction.local && (marker === true || isPromotionRange(marker))) {
      this.recordPromotion(transaction, marker === true ? undefined : marker);
      return;
    }
    if (this.runsByParagraph.size === 0) return;
    const runs: PromotionRun[] = [];
    const seen = new Set<Y.XmlElement>();
    for (const type of transaction.changed.keys()) {
      const paragraph = type instanceof Y.XmlText ? type.parent : type;
      if (!(paragraph instanceof Y.XmlElement) || seen.has(paragraph)) continue;
      seen.add(paragraph);
      const tracked = this.runsByParagraph.get(paragraph);
      if (tracked !== undefined) runs.push(...tracked);
    }
    if (runs.length === 0) return;
    const deletes = planPromotionYield(transaction, runs, this.own);
    if (deletes.length === 0) return;
    this.waiting.push(...deletes);
    if (this.options.isProgressiveBuilding?.() !== true) this.adopted();
  }

  /**
   * Writes the deletes that waited for the binding to adopt the document, and answers the ranges
   * it deleted. The binding calls it once it adopts the document.
   */
  adopted(): IdRange[] {
    const deletes = this.waiting;
    this.waiting = [];
    return applyYield(this.doc, deletes);
  }

  /** Stops reading the document and drops every record and waiting delete: the page closed. */
  destroy(): void {
    if (this.attached) this.doc.off("afterTransaction", this.listener);
    this.attached = false;
    this.records.length = 0;
    this.runsByParagraph.clear();
    this.waiting = [];
  }

  private forget(record: PromotionRecord): void {
    for (const run of record.runs) {
      const listed = this.runsByParagraph.get(run.paragraph);
      if (listed === undefined) continue;
      const kept = listed.filter((other) => other !== run);
      if (kept.length === 0) this.runsByParagraph.delete(run.paragraph);
      else this.runsByParagraph.set(run.paragraph, kept);
    }
  }
}

/** A `PromotionYield` reading every transaction of `ydoc`, for the binding and for tests. */
export function attachPromotionYield(
  ydoc: Y.Doc,
  options: PromotionYieldOptions = {}
): PromotionYield {
  return new PromotionYield(ydoc, options).attach();
}
