/**
 * The reads of a replaced unit's target after the transaction, for the carry of structural edits
 * (./structural-carry.ts), made inside `afterTransaction` with the Yjs reads of
 * ./structural-carry-read.ts: the target's tokens (`targetTokens`); their count, read without
 * building them, by which the planner decides whether a unit takes the alignment's fallback by its
 * sizes alone (`targetLength`); and the letters of the copy in a unit that does
 * (`forEachCopyToken`). A read that walks items counts them in `carryWork`.
 */

import * as Y from "yjs";
import { ofCopy, type TargetToken, WILDCARD } from "./structural-carry-alignment";
import {
  addedBy,
  characterAt,
  characterWidth,
  entriesOf,
  formatted,
  inlineKey,
  marksKey,
  type Reading,
} from "./structural-carry-read";
import { carryWork } from "./structural-carry-types";

/**
 * Whether the target's readers read `item` after the transaction: live, or inserted and deleted by
 * the transaction, which its writer copied and then removed.
 */
function readAfter(transaction: Y.Transaction, item: Y.Item): boolean {
  return !item.deleted || addedBy(transaction, item);
}

/** What `item`, a child of a target, holds where the target's readers read it (`readAfter`). */
function typeAfter(transaction: Y.Transaction, item: Y.Item): Y.AbstractType<unknown> | undefined {
  if (!readAfter(transaction, item)) return undefined;
  return item.content instanceof Y.ContentType ? item.content.type : undefined;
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
    const type = typeAfter(reading.transaction, child);
    if (type instanceof Y.XmlText) {
      offset = targetText(reading, type, offset, tokens, replacer, proven);
    } else if (type instanceof Y.XmlElement) {
      const live = !child.deleted;
      tokens.push({
        client: child.id.client,
        clock: child.id.clock,
        fresh: addedBy(reading.transaction, child),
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
    const type = typeAfter(transaction, child);
    if (type instanceof Y.XmlText) {
      for (let item = type._start; item !== null; item = item.right) {
        carryWork.walked += 1;
        if (!readAfter(transaction, item)) continue;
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
  for (let at = 0; at < text.length; count++) at += characterWidth(text, at);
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
    const type = typeAfter(transaction, child);
    if (type instanceof Y.XmlText) {
      copyLetters(reading, type, replacer, visit);
    } else if (
      type instanceof Y.XmlElement &&
      !child.deleted &&
      ofCopy(addedBy(transaction, child), child.id.client, false, replacer)
    ) {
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
  const textLater = textLaterOf(transaction, text);
  const current = new Map<string, unknown>();
  let marks = marksKey({});
  for (let item = text._start; item !== null; item = item.right) {
    if (item.deleted) continue;
    const { content } = item;
    if (content instanceof Y.ContentFormat) {
      marks = formatted(current, content);
    } else if (content instanceof Y.ContentString) {
      const later = textLater || writtenLater(transaction, item);
      if (!ofCopy(addedBy(transaction, item), item.id.client, later, replacer)) continue;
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
  const textLater = textLaterOf(transaction, text);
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
    if (!readAfter(transaction, item)) continue;
    const content = item.content;
    const fresh = addedBy(transaction, item);
    const live = !item.deleted;
    const { client, clock } = item.id;
    const later = textLater || writtenLater(transaction, item);
    const copied = !fresh || ofCopy(fresh, client, later, replacer);
    if (content instanceof Y.ContentFormat) {
      if (copied) {
        own.set(content.key, content.value);
        known?.add(content.key);
      }
      copyLook = undefined;
      if (!live) continue;
      marks = formatted(current, content);
      if (client !== replacer) foreign.add(content.key);
      else foreign.delete(content.key);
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

/** Whether `text` is a fresh text its writer wrote after her copy (`writtenLater`). */
function textLaterOf(transaction: Y.Transaction, text: Y.XmlText): boolean {
  const item = text._item;
  return item !== null && addedBy(transaction, item) && writtenLater(transaction, item);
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
