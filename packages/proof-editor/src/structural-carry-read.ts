/**
 * The Yjs reads of the carry of structural edits (./structural-carry.ts), made inside
 * `afterTransaction`, before Yjs collects what a transaction deleted: block ids and attribute
 * entries as they stood before the transaction, the structs it added, a replaced unit's tokens as
 * they stood before it, its target's after it, and the members a copy of the unit can hold. The
 * planner and the log of deliberate deletes (./structural-carry-log.ts) read with it. A read that
 * walks items or scans structs counts them in `carryWork`.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { type ItemId, type ItemRangeSet, itemKey } from "./item-ranges";
import {
  COLLECTED,
  type TargetToken,
  type UnitToken,
  WILDCARD,
} from "./structural-carry-alignment";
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

/**
 * The character of `text` at UTF-16 index `at`, as `for…of` reads a string: a surrogate pair's
 * two code units, or one, without the object per character that the string's iterator makes.
 */
export function characterAt(text: string, at: number): string {
  return (text.codePointAt(at) ?? 0) > 0xffff ? text.slice(at, at + 2) : text[at];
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
function entriesOf(element: Y.XmlElement, live: boolean): Record<string, unknown> {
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
    const items: Y.Item[] = [];
    for (let child = element._start; child !== null; child = child.right) {
      places.set(child, items.length);
      items.push(child);
    }
    const placeOf = (id: Y.ID | null) => {
      if (id === null) return undefined;
      const place = items.findIndex(
        ({ id: { client, clock }, length }) =>
          client === id.client && id.clock >= clock && id.clock < clock + length
      );
      return place < 0 ? undefined : place;
    };
    for (const item of items) {
      order.children.push({
        origin: placeOf(item.origin),
        rightOrigin: placeOf(item.rightOrigin),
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
    formats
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
  formats?: ReadonlyMap<string, RemovedFormat>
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
  formats?: ReadonlyMap<string, RemovedFormat>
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
        const format = formats.get(itemKey(item.id));
        if (format !== undefined) setWrote(format.key, format.value);
      } else if (formats !== undefined && content instanceof Y.ContentDeleted) {
        for (let at = clock; at < clock + content.len; at++) {
          const format = formats.get(itemKey({ client, clock: at }));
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
 * `ownGap` reads a place. `id` itself where only format items lie past it.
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
 * `target`'s characters and inline nodes after the transaction: the live ones, and those this
 * transaction inserted and deleted, which its writer copied and then removed: with their content
 * where the frame kept it, and as wildcards where they arrived as a collected tombstone. A token
 * whose item `replacer` wrote in one copy run of `target` is `copyRun` (`copyRunProof`). The
 * target's children and items count as walked once, in `targetLength`, which the planner reads
 * first; only the proof's own walk counts here.
 */
export function targetTokens(
  reading: Reading,
  target: Y.XmlElement,
  replacer: number | undefined
): TargetToken[] {
  const tokens: TargetToken[] = [];
  const proven =
    replacer === undefined ? NOTHING_PROVEN : copyRunProof(reading.transaction, target, replacer);
  let offset = 0;
  for (let child = target._start; child !== null; child = child.right) {
    const fresh = addedBy(reading.transaction, child);
    if ((child.deleted && !fresh) || !(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlText) {
      offset = targetText(reading, type, offset, tokens, replacer, proven);
    } else if (type instanceof Y.XmlElement) {
      const live = !child.deleted;
      tokens.push({
        client: child.id.client,
        clock: child.id.clock,
        fresh,
        key: inlineKey(type.nodeName, entriesOf(type, live)),
        length: 1,
        live,
        offset,
        ...(proven(child) ? { copyRun: true } : {}),
      });
      if (live) offset += 1;
    }
  }
  return tokens;
}

/**
 * How many tokens `targetTokens` reads of `target`, counted without building them: the planner
 * decides from this and the unit's tokens alone whether a unit takes the alignment's fallback
 * (`AlignmentInput.fallsBack` in ./structural-carry-units.ts), and builds no tokens for one that
 * does. Its walk of the target's children and items is the one `carryWork` counts for the target.
 */
export function targetLength(reading: Reading, target: Y.XmlElement): number {
  const { transaction } = reading;
  let length = 0;
  for (let child = target._start; child !== null; child = child.right) {
    carryWork.walked += 1;
    const fresh = addedBy(transaction, child);
    if ((child.deleted && !fresh) || !(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlText) {
      for (let item = type._start; item !== null; item = item.right) {
        carryWork.walked += 1;
        if (item.deleted && !addedBy(transaction, item)) continue;
        const { content } = item;
        if (content instanceof Y.ContentString) length += characterCount(content.str);
        else if (content instanceof Y.ContentDeleted) length += content.len;
      }
    } else if (type instanceof Y.XmlElement) {
      length += 1;
    }
  }
  return length;
}

/** How many characters `characterAt` reads `text` as, a surrogate pair as one. */
function characterCount(text: string): number {
  let count = 0;
  for (let at = 0; at < text.length; count++) {
    at += (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1;
  }
  return count;
}

/**
 * Hands `visit` the key and marks of each token `targetTokens` reads of `target` that is live
 * and of `replacer`'s copy (`inCopy`), in the tokens' order, without building the tokens: the
 * spare letters of a unit that took the fallback by its sizes alone (`sparePool`). Its marks are
 * those `targetText` gives a letter: the live format items before it, read in the same way. It
 * walks the items `targetLength` counted, so it counts none.
 */
export function forEachCopyToken(
  reading: Reading,
  target: Y.XmlElement,
  replacer: number | undefined,
  visit: (key: string, marks: string | undefined) => void
): void {
  if (replacer === undefined) return;
  const { transaction } = reading;
  for (let child = target._start; child !== null; child = child.right) {
    const fresh = addedBy(transaction, child);
    if ((child.deleted && !fresh) || !(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlText) {
      copyLetters(reading, type, replacer, visit);
    } else if (type instanceof Y.XmlElement && !child.deleted && fresh) {
      if (child.id.client === replacer)
        visit(inlineKey(type.nodeName, entriesOf(type, true)), undefined);
    }
  }
}

/** `forEachCopyToken` on one text of the target, as `targetText` reads it. */
function copyLetters(
  reading: Reading,
  text: Y.XmlText,
  replacer: number,
  visit: (key: string, marks: string | undefined) => void
): void {
  const { transaction } = reading;
  const textItem = text._item;
  const textLater =
    textItem !== null && addedBy(transaction, textItem) && writtenLater(transaction, textItem);
  const current = new Map<string, unknown>();
  let marks = marksKey({});
  for (let item = text._start; item !== null; item = item.right) {
    const { content } = item;
    const fresh = addedBy(transaction, item);
    const live = !item.deleted;
    if (!live) continue;
    if (content instanceof Y.ContentFormat) {
      const value: unknown = content.value;
      if (value === null) current.delete(content.key);
      else current.set(content.key, value);
      marks = marksKey(Object.fromEntries(current));
    } else if (content instanceof Y.ContentString) {
      if (!fresh || item.id.client !== replacer || textLater || writtenLater(transaction, item)) {
        continue;
      }
      const { str } = content;
      for (let at = 0; at < str.length; ) {
        const character = characterAt(str, at);
        visit(character, marks);
        at += character.length;
      }
    }
  }
}

const NOTHING_PROVEN = (_item: Y.Item): boolean => false;

/**
 * Which items under `twin`, the live element that holds a replaced element's block id, the page
 * proves `replacer` wrote in the one copy run the replacing frame wrote of it
 * (`TargetToken.copyRun`). Yjs and y-prosemirror write a new element's item, then its children in
 * order, each with its whole subtree right after the one before, then its attributes, and every
 * twin carries its block id. So the copy run is the clocks from `twin`'s item to the one before
 * the lowest-clock attribute item of hers on `twin`, an overwritten one included, whose clock
 * before lies in `twin`'s children or is `twin`'s item; a twin with no such attribute proves
 * nothing. Her later writes, which come after that attribute, stand outside it, wherever they
 * are, and leave the run proven. An item is proven where it is hers, fresh, inside the run, has
 * no right origin, and follows the item written right before it, which is proven too: a letter or
 * a format item has her item at the clock before its own as its origin, or no origin as its
 * text's first item, when its text's own item is the one before it; a child of an element has her
 * previous child as its origin, whose subtree's highest clock of hers inside the run is the clock
 * before its own, or no origin as the first child, when its element's item is the one before it.
 * `twin`'s own item, which the frame wrote and which may have a right origin, is the root.
 * Anything else stops a chain unproven: another writer's item, a clock gap, a right origin, a
 * reused element, a struct Yjs collected. A second copy in one frame, written from a first she
 * typed into after it, is proven though it copies her later letter: the proof holds on the live
 * paths, where the room collects a first copy in the frame before it encodes, so the planner reads
 * no members against it (`collectedArrived`).
 */
function copyRunProof(
  transaction: Y.Transaction,
  twin: Y.XmlElement,
  replacer: number
): (item: Y.Item) => boolean {
  const root = twin._item;
  if (root === null || root.id.client !== replacer || !addedBy(transaction, root)) {
    return NOTHING_PROVEN;
  }
  const { store } = transaction.doc;
  // Whether `item` is one of `twin`'s children or stands under one, at any depth.
  const inChildren = (item: Y.Item): boolean => {
    if (item.parent === twin) return item.parentSub === null;
    for (
      let type = item.parent;
      type instanceof Y.AbstractType;
      type = type._item?.parent ?? null
    ) {
      if (type === twin) return true;
    }
    return false;
  };
  let close: number | undefined;
  for (const entry of twin._map.values()) {
    for (let value: Y.Item | null = entry; value !== null; value = value.left) {
      carryWork.walked += 1;
      const { client, clock } = value.id;
      if (client !== replacer || clock <= root.id.clock || (close !== undefined && clock > close)) {
        continue;
      }
      const before = Y.getItem(store, Y.createID(replacer, clock - 1));
      if (before === root || (before instanceof Y.Item && inChildren(before))) close = clock;
    }
  }
  if (close === undefined) return NOTHING_PROVEN;
  const end = close - 1;
  const ends = new Map<Y.Item, number>();
  // The highest clock of `replacer`'s inside the run among `item`, its attributes and its content.
  const endOf = (item: Y.Item): number => {
    const known = ends.get(item);
    if (known !== undefined) return known;
    let last = -1;
    const pending = [item];
    for (let struct = pending.pop(); struct !== undefined; struct = pending.pop()) {
      carryWork.walked += 1;
      const { client, clock } = struct.id;
      if (client === replacer && clock <= end) {
        last = Math.max(last, Math.min(clock + struct.length - 1, end));
      }
      if (!(struct.content instanceof Y.ContentType)) continue;
      const type = struct.content.type;
      for (let child = type._start; child !== null; child = child.right) pending.push(child);
      for (const entry of type._map.values()) {
        for (let value: Y.Item | null = entry; value !== null; value = value.left) {
          pending.push(value);
        }
      }
    }
    ends.set(item, last);
    return last;
  };
  const proofs = new Map<Y.Item, boolean>([[root, true]]);
  // The item `item`'s proof rests on, or its answer where the chain stops there.
  const step = (item: Y.Item): Y.Item | boolean => {
    const { id, origin, parent, rightOrigin } = item;
    if (id.client !== replacer || rightOrigin !== null || !addedBy(transaction, item)) {
      return false;
    }
    if (id.clock <= root.id.clock || id.clock + item.length - 1 > end) return false;
    if (!(parent instanceof Y.AbstractType)) return false;
    if (origin === null) return parent._item ?? false;
    if (origin.client !== replacer) return false;
    const before = Y.getItem(store, origin);
    if (!(before instanceof Y.Item) || before.content instanceof Y.ContentDeleted) return false;
    const last = parent instanceof Y.XmlText ? origin.clock : endOf(before);
    return last === id.clock - 1 ? before : false;
  };
  return (item) => {
    const chain: Y.Item[] = [];
    let current = item;
    let answer = proofs.get(current);
    while (answer === undefined) {
      carryWork.walked += 1;
      chain.push(current);
      const next = step(current);
      if (typeof next === "boolean") answer = next;
      else {
        current = next;
        answer = proofs.get(current);
      }
    }
    for (const each of chain) proofs.set(each, answer);
    return answer;
  };
}

/**
 * Appends `text`'s characters to `tokens`, each with the marks the live format items before it
 * give it, read as `YText.toDelta` reads formatting, and its marks as the copy wrote them: from
 * the format items there before the transaction and the replacer's own that were not written
 * later, readable even where a later edit deleted them, so a format item written later, or one
 * of another writer than `replacer`, which sets marks by place, never stands for the copy's.
 * After one of the replacer's fresh items that came in collected, which may have been her
 * format item of any key, only the keys a readable format item of hers sets again are known: the
 * live value of any other may be her later edit's, another writer's, or the absence of hers that
 * another writer deleted. A token whose live look a format item of another writer than
 * `replacer` sets, one this transaction added or one that stood before it, is `foreign`. Each
 * item of a fresh text written later (`writtenLater`) is `later` too, and a letter `proven` holds
 * is `copyRun`.
 */
function targetText(
  reading: Reading,
  text: Y.XmlText,
  from: number,
  tokens: TargetToken[],
  replacer: number | undefined,
  proven: (item: Y.Item) => boolean
): number {
  const { transaction } = reading;
  const textItem = text._item;
  const textLater =
    textItem !== null && addedBy(transaction, textItem) && writtenLater(transaction, textItem);
  let offset = from;
  const current = new Map<string, unknown>();
  let marks = marksKey({});
  const own = new Map<string, unknown>();
  let known: Set<string> | undefined;
  // The keys whose live value a format item of another writer than `replacer` set.
  const foreign = new Set<string>();
  let copyLook: Pick<TargetToken, "copyMarks" | "known"> | undefined;
  const lookOfCopy = (): Pick<TargetToken, "copyMarks" | "known"> => {
    if (copyLook !== undefined) return copyLook;
    const values: Record<string, unknown> = {};
    for (const [key, value] of own) {
      if ((known === undefined || known.has(key)) && value !== null) values[key] = value;
    }
    copyLook = {
      copyMarks: marksKey(values),
      ...(known === undefined ? {} : { known: [...known] }),
    };
    return copyLook;
  };
  for (let item = text._start; item !== null; item = item.right) {
    const content = item.content;
    const fresh = addedBy(transaction, item);
    const live = !item.deleted;
    if (!live && !fresh) continue;
    const { client, clock } = item.id;
    const later = textLater || writtenLater(transaction, item);
    const copied = !fresh || (client === replacer && !later);
    if (content instanceof Y.ContentFormat) {
      const value: unknown = content.value;
      if (copied) {
        own.set(content.key, value);
        known?.add(content.key);
      }
      copyLook = undefined;
      if (!live) continue;
      if (value === null) current.delete(content.key);
      else current.set(content.key, value);
      if (client !== replacer) foreign.add(content.key);
      else foreign.delete(content.key);
      marks = marksKey(Object.fromEntries(current));
    } else if (content instanceof Y.ContentString) {
      const look = copied ? lookOfCopy() : undefined;
      const foreignLook = foreign.size > 0 ? true : undefined;
      const copyRun = proven(item) ? true : undefined;
      const { str } = content;
      for (let at = 0; at < str.length; ) {
        const character = characterAt(str, at);
        tokens.push({
          client,
          clock: clock + at,
          fresh,
          key: character,
          later,
          length: character.length,
          live,
          marks,
          offset,
          copyMarks: look?.copyMarks,
          known: look?.known,
          foreign: foreignLook,
          copyRun,
        });
        at += character.length;
        if (live) offset += character.length;
      }
    } else if (content instanceof Y.ContentDeleted) {
      if (fresh && client === replacer) {
        known = new Set();
        copyLook = undefined;
      }
      for (let at = 0; at < content.len; at++) {
        tokens.push({ client, clock: clock + at, fresh, key: WILDCARD, length: 1, live, offset });
      }
    }
  }
  return offset;
}

/**
 * Whether `item`'s writer wrote it before an item already there that it did not write with it,
 * after its copy, where the replacer typed into the copy it wrote: its right origin names one of
 * its own of a lower clock, or another client's that `transaction` brought, which came into that
 * copy only after it. Another client's item that stood there before `transaction` stood there
 * before the copy too: a copy written into an existing element, as a promotion writes the header
 * row, keeps that element's own items, and the letters it writes stand before them.
 */
function writtenLater(transaction: Y.Transaction, { id, rightOrigin }: Y.Item): boolean {
  if (rightOrigin === null) return false;
  if (rightOrigin.client === id.client) return rightOrigin.clock < id.clock;
  return rightOrigin.clock >= (transaction.beforeState.get(rightOrigin.client) ?? 0);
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
 * `element`'s characters and inline nodes on the page, in Yjs order, as members a copy of it can
 * hold: those visible before the transaction, those deleted earlier, those the transaction
 * inserted before it replaced `element`, and each child Yjs collected whole, whose content is
 * gone (`COLLECTED`). `logged` holds the page's logged deletes in it, and `formats` the format
 * items the page removed from it. Undefined where one is unreadable: a block, or content neither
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
      if (!textMembers(reading, type, entries, formats, replacer, found)) return undefined;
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
 * character from its entry; any other is a character wildcard, after which, since it may have
 * been a format item, every key of the text is uncertain. Answers false for other content.
 */
function textMembers(
  reading: Reading,
  text: Y.XmlText,
  entries: ReadonlyMap<string, LoggedCharacter>,
  formats: ReadonlyMap<string, RemovedFormat>,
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
      for (let at = clock; at < clock + content.len; at++) {
        const id = itemKey({ client, clock: at });
        const format = formats.get(id);
        const entry = entries.get(id);
        if (format !== undefined) {
          const removedNow = Y.isDeleted(transaction.deleteSet, Y.createID(client, at));
          set(format.key, format.value, client === replacer && !removedNow);
        } else if (entry !== undefined) {
          found.push({ client, clock: at, key: entry.content, ...lookHere() });
        } else {
          found.push({ client, clock: at, key: WILDCARD, marks: undefined });
          open = true;
        }
      }
    } else {
      return false;
    }
  }
  return true;
}
