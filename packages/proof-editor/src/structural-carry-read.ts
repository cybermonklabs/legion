/**
 * The Yjs reads of the carry of structural edits (./structural-carry.ts), made inside
 * `afterTransaction`, before Yjs collects what a transaction deleted: block ids and attribute
 * entries as they stood before the transaction, the structs it added, a replaced unit's tokens as
 * they stood before it, and the members a copy of the unit can hold. Its target's tokens after it
 * are read by ./structural-carry-target.ts. The planner and the log of deliberate deletes
 * (./structural-carry-log.ts) read with it. A read that walks items or scans structs counts them
 * in `carryWork`.
 */

import * as Y from "yjs";
import type { AnswerSeriesReader } from "./answer-series";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import {
  forEachStructIn,
  ItemClocks,
  type ItemId,
  type ItemRangeSet,
  itemKey,
} from "./item-ranges";
import { COLLECTED, type UnitToken, WILDCARD } from "./structural-carry-alignment";
import {
  type CarriedNode,
  type ChildOrigins,
  carryWork,
  type HiddenRun,
  type LoggedCharacter,
  type Marks,
  type Member,
  type Origins,
  type RemovedFormat,
} from "./structural-carry-types";

/**
 * The elements whose replacement carries the text under them: a list item, a table row and a
 * header row. A top-level paragraph that moves carries nothing.
 */
const CONTAINERS: Readonly<Record<string, true>> = {
  list_item: true,
  table_header_row: true,
  table_row: true,
};

/** Whether `element` is a list item, a table row or a header row, whose replacement carries. */
export function isCarryContainer(element: Y.XmlElement): boolean {
  return CONTAINERS[element.nodeName] === true;
}

/** How many UTF-16 code units the character of `text` at index `at` takes: a surrogate pair two. */
export function characterWidth(text: string, at: number): 1 | 2 {
  return (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
}

/**
 * The character of `text` at UTF-16 index `at`, as `for…of` reads a string: a surrogate pair's
 * two code units, or one, without the object per character that the string's iterator makes.
 */
export function characterAt(text: string, at: number): string {
  return characterWidth(text, at) === 2 ? text.slice(at, at + 2) : text[at];
}

/**
 * A remote transaction as the planner reads it: `unwritten` names the compensating deletes the
 * page planned for earlier transactions and has not written yet, whose items read as deleted
 * before `transaction`.
 */
export interface Reading {
  readonly transaction: Y.Transaction;
  readonly unwritten: ItemRangeSet;
}

/**
 * Hands `visit` each struct `transaction` added, client by client, until it answers true. Yjs
 * merges a transaction's structs into older ones only after `afterTransaction`, so each client's
 * new structs start exactly at its clock before the transaction.
 */
export function forEachNewStruct(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => boolean,
  clients: Iterable<number> = transaction.afterState.keys()
): void {
  for (const client of clients) {
    const from = transaction.beforeState.get(client) ?? 0;
    const structs = transaction.doc.store.clients.get(client);
    if ((transaction.afterState.get(client) ?? 0) <= from || structs === undefined) continue;
    for (let index = Y.findIndexSS(structs, from); index < structs.length; index++) {
      if (visit(structs[index])) return;
    }
  }
}

/** `forEachNewStruct` as the planner reads: each struct it hands `visit` counts as scanned. */
export function scanNewStructs(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => boolean,
  clients?: Iterable<number>
): void {
  forEachNewStruct(
    transaction,
    (struct) => {
      carryWork.scanned += 1;
      return visit(struct);
    },
    clients
  );
}

/** The block id `struct` makes an element's current `blockId`, if it does. */
export function writtenBlockId(struct: Y.Item | Y.GC): string | undefined {
  if (!(struct instanceof Y.Item) || struct.deleted || struct.parentSub !== BLOCK_ID_ATTR) return;
  const parent = struct.parent;
  if (!(parent instanceof Y.XmlElement) || parent._map.get(BLOCK_ID_ATTR) !== struct) return;
  const value = lastValue(struct);
  return typeof value === "string" ? value : undefined;
}

/** A map entry's value: Yjs can merge consecutive entries of one client into one item. */
export function lastValue(item: Y.Item): unknown {
  return item.content.getContent()[item.length - 1];
}

/** Whether `transaction` added `item`. */
export function addedBy(transaction: Y.Transaction, item: Y.Item): boolean {
  return item.id.clock >= (transaction.beforeState.get(item.id.client) ?? 0);
}

/**
 * Whether `item` was visible before `transaction`: older than it, and not deleted or deleted by
 * it. The transaction's delete set holds only what it deleted itself (yjs `Item.js`, `delete`).
 */
function visibleBefore(transaction: Y.Transaction, item: Y.Item): boolean {
  return (
    !addedBy(transaction, item) && (!item.deleted || Y.isDeleted(transaction.deleteSet, item.id))
  );
}

/**
 * Whether `item` was visible before the reading's transaction, with the page's unwritten deletes
 * made: an element or a text one names was not; a character of a string item is read one at a
 * time (`textBefore`).
 */
export function shownBefore({ transaction, unwritten }: Reading, item: Y.Item): boolean {
  if (!visibleBefore(transaction, item)) return false;
  if (!(item.content instanceof Y.ContentType)) return true;
  return !unwritten.has(item.id.client, item.id.clock);
}

/**
 * The entry of `key` on `type` as it stood before `transaction`, read from the map itself: the
 * public getter skips a deleted entry (yjs `AbstractType.js`, `typeMapGet`), and an element the
 * transaction deleted holds only deleted entries. Walks left past the entries this transaction
 * wrote, as `typeMapGetSnapshot` does.
 */
export function entryBefore(
  transaction: Y.Transaction,
  type: Y.XmlElement,
  key: string
): Y.Item | undefined {
  let entry = type._map.get(key) ?? null;
  while (entry !== null && addedBy(transaction, entry)) entry = entry.left;
  return entry !== null && visibleBefore(transaction, entry) ? entry : undefined;
}

/** The block id `type` held before `transaction`, read as `entryBefore` reads. */
export function blockIdBefore(transaction: Y.Transaction, type: Y.XmlElement): string | undefined {
  const entry = entryBefore(transaction, type, BLOCK_ID_ATTR);
  const value = entry === undefined ? undefined : lastValue(entry);
  return typeof value === "string" ? value : undefined;
}

/**
 * Whether `transaction` gave `element` its block id, `blockId`: it wrote the element's live
 * `blockId` entry over another block id the element held before it, as a header-row promotion
 * gives the block id of an element it replaces to one that stood before.
 */
export function gaveBlockId(
  transaction: Y.Transaction,
  element: Y.XmlElement,
  blockId: string
): boolean {
  const entry = element._map.get(BLOCK_ID_ATTR);
  if (entry === undefined || entry.deleted || !addedBy(transaction, entry)) return false;
  const before = blockIdBefore(transaction, element);
  return before !== undefined && before !== blockId;
}

/**
 * `transaction`, a message of a reconnect's state answer, as the series so far in one frame: a
 * view of it whose `beforeState` starts each of another writer's clients where the series'
 * messages began adding to it, and whose delete set holds what every message of the series
 * deleted, with what Yjs's format cleanup after one of them deleted, since the carry reads the
 * answer in one frame before any such cleanup. The page's own clients keep their clocks, so what
 * the page wrote between two messages reads as before the transaction. A struct of the series
 * that Yjs merged into an older one after its message reads as older. Undefined where no earlier
 * message added a struct of another writer or deleted anything.
 */
export function seriesView(
  transaction: Y.Transaction,
  series: AnswerSeriesReader,
  own: ReadonlySet<number>
): Y.Transaction | undefined {
  let beforeState: Map<number, number> | undefined;
  for (const [client, before] of transaction.beforeState) {
    if (own.has(client)) continue;
    const from = series.addedFrom(client, before);
    if (from === before) continue;
    beforeState ??= new Map(transaction.beforeState);
    beforeState.set(client, from);
  }
  const earlier = series.deleted().filter((deletes) => deletes !== transaction.deleteSet);
  if (beforeState === undefined && earlier.length === 0) return undefined;
  return Object.create(transaction, {
    beforeState: { value: beforeState ?? transaction.beforeState },
    deleteSet: { value: Y.mergeDeleteSets([...earlier, transaction.deleteSet]) },
  });
}

/** How the carry reads a transaction, which may apply a message of a reconnect's state answer. */
export interface AnswerReading {
  /** Whether the transaction applies a message of the connection's answer series. */
  readonly inSeries: boolean;
  /**
   * The series so far in one frame (`seriesView`), where the transaction applies a message of it
   * after an earlier one added a struct of another writer or deleted anything; else the
   * transaction itself.
   */
  readonly view: Y.Transaction;
  /**
   * Whether the planner reads `view`, the whole answer so far, in place of the transaction: the
   * series so far deletes an element, visible before the series, whose live twin a message of the
   * series wrote a block id on, so a copy or a delete an earlier message brought reads as the
   * message's own, and the copy's writer as the replacer.
   */
  readonly whole: boolean;
}

/** `transaction` as the carry reads it, with what `series`, where given, recorded of its answer. */
export function answerReading(
  transaction: Y.Transaction,
  series: AnswerSeriesReader | undefined,
  own: ReadonlySet<number>
): AnswerReading {
  if (series === undefined || !series.carries(transaction)) {
    return { inSeries: false, view: transaction, whole: false };
  }
  const view = seriesView(transaction, series, own) ?? transaction;
  const whole = view.beforeState !== transaction.beforeState && replacesWithAnswerTwin(view);
  return { inSeries: true, view, whole };
}

/**
 * Hands `visit` each struct of `clients` that `transaction` deleted, as its delete set names
 * them; each counts as walked.
 */
export function forEachDeletedStruct(
  transaction: Y.Transaction,
  visit: (struct: Y.Item | Y.GC) => void,
  clients: Iterable<number> = transaction.deleteSet.clients.keys()
): void {
  const { deleteSet, doc } = transaction;
  for (const client of clients) {
    const ranges = deleteSet.clients.get(client);
    const structs = doc.store.clients.get(client);
    if (ranges === undefined || structs === undefined) continue;
    forEachStructIn(structs, ranges, (struct) => {
      carryWork.walked += 1;
      visit(struct);
    });
  }
}

/**
 * Whether `answer` deletes an element that was visible before it and holds a block id whose live
 * entry it wrote: an element its series replaced.
 */
function replacesWithAnswerTwin(answer: Y.Transaction): boolean {
  const replaced = new Set<string>();
  forEachDeletedStruct(answer, (struct) => {
    if (!(struct instanceof Y.Item) || !(struct.content instanceof Y.ContentType)) return;
    const type = struct.content.type;
    if (!(type instanceof Y.XmlElement) || !visibleBefore(answer, struct)) return;
    const blockId = blockIdBefore(answer, type);
    if (blockId !== undefined) replaced.add(blockId);
  });
  if (replaced.size === 0) return false;
  let found = false;
  scanNewStructs(answer, (struct) => {
    const blockId = writtenBlockId(struct);
    found = blockId !== undefined && replaced.has(blockId);
    return found;
  });
  return found;
}

/** JSON with every object's keys sorted, so two equal values read the same. */
export function stableJson(value: unknown): string {
  return JSON.stringify(value, (_key, inner: unknown) =>
    inner !== null && typeof inner === "object" && !Array.isArray(inner)
      ? Object.fromEntries(Object.entries(inner).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : inner
  );
}

/**
 * `marks` as one string, equal for two characters whose format attributes are equal, so the carry
 * matches a logged character only with a copy that reads the same, authorship included.
 */
export function marksKey(marks: Marks): string {
  return stableJson(marks);
}

/**
 * Sets `current`, the marks a text's format items read so far give, by the next one, `content`,
 * as `YText.toDelta` reads formatting, and answers them as one string (`marksKey`).
 */
export function formatted(current: Map<string, unknown>, content: Y.ContentFormat): string {
  const value: unknown = content.value;
  if (value === null) current.delete(content.key);
  else current.set(content.key, value);
  return marksKey(Object.fromEntries(current));
}

/** The root type `type` lies in. */
export function rootOf(type: Y.XmlFragment): Y.XmlFragment {
  let root = type;
  while (root._item !== null && root._item.parent instanceof Y.XmlFragment) {
    root = root._item.parent;
  }
  return root;
}

/** Whether a live element of the document that holds `element` carries `blockId`. */
export function heldInDocument(element: Y.XmlElement, blockId: string): boolean {
  const holds = (type: Y.XmlFragment): boolean => {
    for (let item = type._start; item !== null; item = item.right) {
      if (item.deleted || !(item.content instanceof Y.ContentType)) continue;
      const child = item.content.type;
      if (!(child instanceof Y.XmlElement)) continue;
      if (child.getAttribute(BLOCK_ID_ATTR) === blockId || holds(child)) return true;
    }
    return false;
  };
  return holds(rootOf(element));
}

/**
 * An element's attributes after the transaction: the live ones, or for an element this
 * transaction inserted and deleted, the entries it wrote, whose content GC has not taken yet.
 */
export function entriesOf(element: Y.XmlElement, live: boolean): Record<string, unknown> {
  const attributes: Record<string, unknown> = {};
  for (const [key, entry] of element._map) {
    if (live ? !entry.deleted : entry.content.getContent().length > 0) {
      attributes[key] = lastValue(entry);
    }
  }
  return attributes;
}

/** The content an inline node is compared by: its name and its attributes. */
export function inlineKey(nodeName: string, attributes: Readonly<Record<string, unknown>>): string {
  return `<${nodeName} ${stableJson(attributes)}>`;
}

/** Appends `text` to `nodes`, joining it to a last text node of the same marks. */
export function appendNode(nodes: CarriedNode[], text: string, marks: Marks): void {
  const last = nodes.at(-1);
  if (last?.kind === "text" && stableJson(last.marks) === stableJson(marks)) {
    nodes[nodes.length - 1] = { ...last, text: last.text + text };
  } else {
    nodes.push({ kind: "text", marks, text });
  }
}

/** A character or inline node of a unit as it stood before the transaction, with what it is. */
export interface UnitCharacter extends UnitToken {
  readonly node: CarriedNode;
}

/** What the planner gathers of a unit to place its logged characters by their own items. */
export interface OrderReading {
  readonly hidden: HiddenRun[];
  readonly origins: Origins[];
  readonly children: ChildOrigins[];
}

/** Takes a run of a unit's characters that were not visible before a transaction, and its item. */
type Skip = (client: number, clock: number, length: number, item: Y.Item) => void;

/**
 * The format items the page removed from a textblock (`DeletionLog.removedFormats`), by item as
 * `client:clock`, and their clocks, so a run of collected items finds those it held by the
 * format items' clocks rather than by each of its own.
 */
interface RemovedFormats {
  readonly byItem: ReadonlyMap<string, RemovedFormat>;
  readonly clocks: ItemClocks;
}

/**
 * Takes a character of a unit's text, with its id, its marks, the item that holds it, and its
 * look as its writer wrote it (`marks` itself where the page removed no format item before it).
 */
type TextVisit = (
  character: string,
  client: number,
  clock: number,
  marks: Marks,
  item: Y.Item,
  wrote: Marks
) => void;

/**
 * `element`'s characters and inline nodes as they stood before the transaction, or undefined
 * for an element that holds a block (every block holds a block id), which is no textblock. With
 * `order`, each run of characters of a text visible before the transaction that was not goes
 * there with the count of tokens read before it, each token's origins, index for index, and the
 * place of each of `element`'s children, deleted ones included, that each child's origins name.
 * A character of another client than the page's, `own`, has its look as its writer wrote it, read
 * with the format items the page removed, `formats`, standing where they stood. The page's own
 * keep their live look: its own rewrite wrote them with it, and the items it removed beside them
 * may be those of the text the rewrite replaced.
 */
export function unitTokens(
  reading: Reading,
  own: ReadonlySet<number>,
  element: Y.XmlElement,
  formats: ReadonlyMap<string, RemovedFormat>,
  order?: OrderReading
): UnitCharacter[] | undefined {
  const { transaction } = reading;
  const tokens: UnitCharacter[] = [];
  const places = new Map<Y.Item, number>();
  if (order !== undefined) {
    const children: Y.Item[] = [];
    for (let child = element._start; child !== null; child = child.right) {
      places.set(child, children.length);
      children.push(child);
    }
    // An origin names an item of the store, and a child's origins name the element's children.
    const placeOf = (id: Y.ID | null) =>
      id === null ? undefined : places.get(Y.getItem(transaction.doc.store, id));
    for (const child of children) {
      order.children.push({
        origin: placeOf(child.origin),
        rightOrigin: placeOf(child.rightOrigin),
      });
    }
  }
  const childOf = (item: Y.Item) =>
    places.get((item.parent as Y.AbstractType<unknown>)._item as Y.Item) ?? -1;
  const skip =
    order === undefined
      ? undefined
      : (client: number, clock: number, length: number, item: Y.Item) => {
          order.hidden.push({ at: tokens.length, child: childOf(item), client, clock, length });
        };
  // `textBefore` hands every character of a run the run's one marks object. The run's text nodes,
  // by character, are shared by its tokens of that character: nothing writes a node.
  let runMarks: Marks | undefined;
  let runKey = "";
  let runNodes = new Map<string, CarriedNode>();
  let runWrote: Marks | undefined;
  let wroteKey = "";
  const read = contentBefore(
    reading,
    element,
    (text, client, clock, marks, item, wrote) => {
      if (marks !== runMarks) {
        runMarks = marks;
        runKey = marksKey(marks);
        runNodes = new Map();
      }
      if (wrote !== runWrote) {
        runWrote = wrote;
        wroteKey = wrote === marks ? runKey : marksKey(wrote);
      }
      const mine = own.has(client);
      let node = runNodes.get(text);
      if (node === undefined) {
        node = { kind: "text", marks, text };
        runNodes.set(text, node);
      }
      tokens.push({
        client,
        clock,
        key: text,
        length: text.length,
        marks: runKey,
        node,
        own: mine,
        wroteMarks: wroteKey === runKey || mine ? undefined : wroteKey,
      });
      order?.origins.push({
        child: childOf(item),
        origin:
          clock > item.id.clock
            ? { client, clock: clock - 1 }
            : pastFormats(reading, item.origin, -1),
        rightOrigin: pastFormats(reading, item.rightOrigin, 1),
      });
    },
    (type, item) => {
      if (blockIdBefore(transaction, type) !== undefined) return false;
      const node = elementBefore(reading, type);
      const { id } = item;
      tokens.push({
        client: id.client,
        clock: id.clock,
        key: inlineKey(node.nodeName, node.attributes),
        length: 1,
        node,
        own: own.has(id.client),
      });
      order?.origins.push({
        child: places.get(item) ?? -1,
        origin: item.origin,
        rightOrigin: item.rightOrigin,
      });
      return true;
    },
    skip,
    { byItem: formats, clocks: new ItemClocks(Array.from(formats.values(), ({ id }) => id)) }
  );
  return read ? tokens : undefined;
}

/**
 * Hands `text` each character of `element`'s texts as it stood before the transaction, as
 * `textBefore` reads them, and `inline` each child element visible before it, in order, until
 * `inline` answers false, and `skip` each run of characters of a text visible before it that
 * was not. Answers whether it read every child.
 */
function contentBefore(
  reading: Reading,
  element: Y.XmlElement,
  text: TextVisit,
  inline: (type: Y.XmlElement, item: Y.Item) => boolean,
  skip?: Skip,
  formats?: RemovedFormats
): boolean {
  for (let child = element._start; child !== null; child = child.right) {
    const type = typeBefore(reading, child);
    if (type instanceof Y.XmlText) textBefore(reading, type, text, skip, formats);
    else if (type instanceof Y.XmlElement && !inline(type, child)) return false;
  }
  return true;
}

/** What `item` holds, where it was visible before the transaction; each call walks one item. */
export function typeBefore(reading: Reading, item: Y.Item): Y.AbstractType<unknown> | undefined {
  carryWork.walked += 1;
  if (!shownBefore(reading, item) || !(item.content instanceof Y.ContentType)) return undefined;
  return item.content.type;
}

/**
 * Hands `visit` each character of `text` that was visible before the transaction and that no
 * compensating delete the page has not written yet names, a code point at a time (Yjs never
 * keeps half of a surrogate pair in an item), with the marks the format items visible before it
 * gave it, read as `YText.toDelta` reads formatting, the item that holds it, and its look as
 * its writer wrote it: read with each format item of `formats`, which the page removed, standing
 * where it stood, and the same marks object where there is none. `skip` takes each run of
 * characters that is not one of those.
 */
function textBefore(
  reading: Reading,
  text: Y.XmlText,
  visit: TextVisit,
  skip?: Skip,
  formats?: RemovedFormats
): void {
  const current = new Map<string, unknown>();
  let marks: Marks = {};
  // The writer's look follows `current` until the first format item the page removed.
  let wrote: Map<string, unknown> | undefined;
  let wroteMarks: Marks = marks;
  const setWrote = (key: string, value: unknown) => {
    wrote ??= new Map(current);
    if (value === null) wrote.delete(key);
    else wrote.set(key, value);
    wroteMarks = Object.fromEntries(wrote);
  };
  for (let item = text._start; item !== null; item = item.right) {
    carryWork.walked += 1;
    const content = item.content;
    const { client, clock } = item.id;
    if (!shownBefore(reading, item)) {
      if (formats !== undefined && content instanceof Y.ContentFormat) {
        const format = formats.byItem.get(itemKey(item.id));
        if (format !== undefined) setWrote(format.key, format.value);
      } else if (formats !== undefined && content instanceof Y.ContentDeleted) {
        for (const at of formats.clocks.within(client, clock, content.len)) {
          const format = formats.byItem.get(itemKey({ client, clock: at }));
          if (format !== undefined) setWrote(format.key, format.value);
        }
      }
      if (!(content instanceof Y.ContentFormat)) skip?.(client, clock, item.length, item);
      continue;
    }
    if (content instanceof Y.ContentFormat) {
      const value: unknown = content.value;
      if (value === null) current.delete(content.key);
      else current.set(content.key, value);
      marks = Object.fromEntries(current);
      if (wrote === undefined) wroteMarks = marks;
      else setWrote(content.key, value);
    } else if (content instanceof Y.ContentString) {
      const { str } = content;
      for (let offset = 0; offset < str.length; ) {
        const character = characterAt(str, offset);
        if (reading.unwritten.has(client, clock + offset)) {
          skip?.(client, clock + offset, character.length, item);
        } else {
          visit(character, client, clock + offset, marks, item, wroteMarks);
        }
        offset += character.length;
      }
    }
  }
}

/** `element` with its attributes and content as they stood before the transaction. */
export function elementBefore(
  reading: Reading,
  element: Y.XmlElement
): Extract<CarriedNode, { kind: "element" }> {
  const attributes: Record<string, unknown> = {};
  for (const key of element._map.keys()) {
    const entry = entryBefore(reading.transaction, element, key);
    if (entry !== undefined) attributes[key] = lastValue(entry);
  }
  const children: CarriedNode[] = [];
  contentBefore(
    reading,
    element,
    (text, _client, _clock, marks) => appendNode(children, text, marks),
    (type) => {
      children.push(elementBefore(reading, type));
      return true;
    }
  );
  return { attributes, children, kind: "element", nodeName: element.nodeName };
}

/**
 * The origin `id` of a character, where it names no format item; else the nearest item past the
 * format items there, in the direction `step` (-1 for a left origin, 1 for a right one), by its
 * code unit next to them. A character stands after its left origin and before its right one, so
 * after, or before, that item too; a format item is neither a token nor a hidden run, by which
 * `ownGaps` reads a place. `id` itself where only format items lie past it.
 */
function pastFormats(reading: Reading, id: Y.ID | null, step: -1 | 1): ItemId | null {
  if (id === null) return null;
  const named = Y.getItem(reading.transaction.doc.store, id);
  if (!(named instanceof Y.Item) || !(named.content instanceof Y.ContentFormat)) return id;
  let item: Y.Item | null = named;
  while (item !== null && item.content instanceof Y.ContentFormat) {
    carryWork.walked += 1;
    item = step < 0 ? item.left : item.right;
  }
  if (item === null) return id;
  return {
    client: item.id.client,
    clock: step < 0 ? item.id.clock + item.length - 1 : item.id.clock,
  };
}

/**
 * Whether `transaction` brought a struct the sender's document had already collected: what it
 * held, which a copy may hold, never reaches the page, so no reading of a replaced element shows
 * every item a copy of it came from.
 */
export function collectedArrived(transaction: Y.Transaction): boolean {
  let found = false;
  scanNewStructs(transaction, (struct) => {
    found = !(struct instanceof Y.Item);
    return found;
  });
  return found;
}

/**
 * The clocks of the page's logged deletes in an element, `logged`, and of the format items the
 * page removed from it, `formats`: a collected item the log names is one of these.
 */
export function loggedClocks(
  logged: readonly LoggedCharacter[],
  formats: ReadonlyMap<string, RemovedFormat>
): ItemClocks {
  return new ItemClocks([
    ...logged.map(({ id }) => id),
    ...Array.from(formats.values(), ({ id }) => id),
  ]);
}

/**
 * `element`'s characters and inline nodes on the page, in Yjs order, as members a copy of it can
 * hold: those visible before the transaction, those deleted earlier, those the transaction
 * inserted before it replaced `element`, and each child Yjs collected whole, whose content is
 * gone (`COLLECTED`). `logged` holds the page's logged deletes in it, and `formats` the format
 * items the page removed from it. A run of collected characters the log does not name is one
 * wildcard member with its length, so the members grow with the element's items, not with every
 * character its history deleted. Undefined where one is unreadable: a block, or content neither
 * text nor an element.
 */
export function members(
  reading: Reading,
  element: Y.XmlElement,
  logged: readonly LoggedCharacter[],
  formats: ReadonlyMap<string, RemovedFormat>,
  replacer: number
): Member[] | undefined {
  const entries = new Map(logged.map((entry) => [itemKey(entry.id), entry]));
  const named = loggedClocks(logged, formats);
  const found: Member[] = [];
  for (let child = element._start; child !== null; child = child.right) {
    carryWork.walked += 1;
    if (child.content instanceof Y.ContentDeleted) {
      const { client, clock } = child.id;
      found.push({ client, clock, key: COLLECTED, marks: undefined });
      continue;
    }
    if (!(child.content instanceof Y.ContentType)) return undefined;
    const type = child.content.type;
    if (type instanceof Y.XmlText) {
      if (!textMembers(reading, type, entries, formats, named, replacer, found)) return undefined;
    } else if (
      type instanceof Y.XmlElement &&
      blockIdBefore(reading.transaction, type) === undefined
    ) {
      const attributes = shownBefore(reading, child)
        ? elementBefore(reading, type).attributes
        : entriesOf(type, false);
      const { client, clock } = child.id;
      found.push({
        client,
        clock,
        key: inlineKey(type.nodeName, attributes),
        marks: undefined,
      });
    } else {
      return undefined;
    }
  }
  return found;
}

/**
 * Appends `text`'s characters to `found`, live and deleted alike, each with its look from the
 * format items before it: one visible before the transaction, inserted by it, or removed by the
 * page and still in `formats`. A format item's key is certain only where it is the replacer's
 * and stood there before the transaction, or the page removed it, and this transaction did not
 * delete it: she had it when she copied. The page's own, which it may have set unseen, any other
 * writer's, one the transaction inserted, which her own later edit may have removed before she
 * copied, one the transaction deleted, which her own edit before the copy may have removed in
 * the same frame, and one deleted earlier that `formats` does not name leave that key
 * uncertain. A collected item takes its content from the log: a format item from `formats`, a
 * character from its entry, each found by `named`, which holds both by clock; any other is a
 * character wildcard, after which, since it may have been a format item, every key of the text
 * is uncertain. Answers false for other content.
 */
function textMembers(
  reading: Reading,
  text: Y.XmlText,
  entries: ReadonlyMap<string, LoggedCharacter>,
  formats: ReadonlyMap<string, RemovedFormat>,
  named: ItemClocks,
  replacer: number,
  found: Member[]
): boolean {
  const { transaction } = reading;
  const keys = new Map<string, { readonly value: unknown; readonly certain: boolean }>();
  let open = false;
  let look: Pick<Member, "marks" | "unknown"> | undefined;
  const set = (key: string, value: unknown, certain: boolean) => {
    keys.set(key, { certain, value });
    look = undefined;
  };
  const lookHere = (): Pick<Member, "marks" | "unknown"> => {
    if (open) return { marks: undefined };
    if (look !== undefined) return look;
    const marks: Record<string, unknown> = {};
    const unknown: string[] = [];
    for (const [key, { certain, value }] of keys) {
      if (!certain) unknown.push(key);
      else if (value !== null) marks[key] = value;
    }
    look = { marks: marksKey(marks), unknown: unknown.length === 0 ? undefined : unknown };
    return look;
  };
  for (let item = text._start; item !== null; item = item.right) {
    carryWork.walked += 1;
    const { content } = item;
    const { client, clock } = item.id;
    if (content instanceof Y.ContentFormat) {
      const counted =
        (shownBefore(reading, item) || formats.has(itemKey(item.id))) &&
        !Y.isDeleted(transaction.deleteSet, item.id);
      set(content.key, content.value, counted && client === replacer);
    } else if (content instanceof Y.ContentString) {
      const earlier = !addedBy(transaction, item) && !shownBefore(reading, item);
      let offset = 0;
      for (const character of content.str) {
        const at = clock + offset;
        const unlogged = earlier && !entries.has(itemKey({ client, clock: at }));
        found.push({
          client,
          clock: at,
          key: character,
          ...lookHere(),
          ...(unlogged ? { unlogged } : {}),
        });
        offset += character.length;
      }
    } else if (content instanceof Y.ContentDeleted) {
      let from = clock;
      const wildcards = (to: number) => {
        if (to === from) return;
        found.push({ client, clock: from, key: WILDCARD, length: to - from, marks: undefined });
        open = true;
      };
      for (const at of named.within(client, clock, content.len)) {
        const id = itemKey({ client, clock: at });
        const format = formats.get(id);
        const entry = entries.get(id);
        wildcards(at);
        from = at + 1;
        if (format !== undefined) {
          const removedNow = Y.isDeleted(transaction.deleteSet, Y.createID(client, at));
          set(format.key, format.value, client === replacer && !removedNow);
        } else if (entry !== undefined) {
          found.push({ client, clock: at, key: entry.content, ...lookHere() });
        }
      }
      wildcards(clock + content.len);
    } else {
      return false;
    }
  }
  return true;
}

/**
 * `found` with each wildcard run (`Member.length`) as one wildcard member for each of its
 * characters, as `absentNodes` reads members.
 */
export function expandedMembers(found: readonly Member[]): readonly Member[] {
  if (found.every(({ length }) => length === undefined || length === 1)) return found;
  const each: Member[] = [];
  for (const member of found) {
    const { client, clock, key, length = 1 } = member;
    if (length === 1) {
      each.push(member);
      continue;
    }
    for (let at = 0; at < length; at++) {
      each.push({ client, clock: clock + at, key, marks: undefined });
    }
  }
  return each;
}
