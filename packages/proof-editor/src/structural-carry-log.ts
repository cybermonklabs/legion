/**
 * The books a page keeps for the carry of structural edits (./structural-carry.ts) between
 * transactions: the log of its deliberate deletes, so a copy made before a delete does not bring
 * the deleted text back, and the pending records of a move in two transactions, so the paste of a
 * cut carries the page's text the cut took.
 *
 * The page records each of its local transactions into the log inside `afterTransaction`, before
 * Yjs collects what the transaction deleted, and settles each plan `planCarry` returns into the
 * pending records and into the log, whose entries follow the plan's `moves` into the copies the
 * carry deletes their characters in. Both read the time from the `now` they are given, and both
 * hold their entries for 60 s: a copy of what the page deleted, or the paste of a cut, that
 * arrives later is left alone, as at `main`. The log holds at most 10,000 entries in all and the
 * pending records at most 200; what either drops at its count bound, and a pending record that
 * ages out, goes with a `console.warn` line, while a log entry that ages out is the window working
 * and ends without one.
 */

import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import type { ItemId, ItemRange } from "./item-ranges";
import {
  addedBy,
  blockIdBefore,
  type CarryPlan,
  type CharacterMove,
  type DeletionLog,
  forEachNewStruct,
  isCarryContainer,
  type LoggedCharacter,
  type LoggedElement,
  type PendingMoveRecord,
  type PendingMoves,
  rootOf,
  writtenBlockId,
} from "./structural-carry";

/** How long the log keeps an entry, in the milliseconds `now` counts. */
export const DELETION_LOG_WINDOW_MS = 60_000;
/** How many entries the log holds, characters and elements together. */
export const DELETION_LOG_BOUND = 10_000;
/** How long a pending record of a cut waits for its paste. */
export const PENDING_MOVE_WINDOW_MS = 60_000;
/** How many pending records the page keeps. */
export const PENDING_MOVE_BOUND = 200;

/** Whether `ranges` holds the code unit of `client` at `clock`. */
function holdsItem(ranges: readonly ItemRange[], client: number, clock: number): boolean {
  return ranges.some(
    ({ id, length }) => id.client === client && clock >= id.clock && clock < id.clock + length
  );
}

type Entry =
  | { readonly kind: "element"; readonly value: LoggedElement }
  | { readonly kind: "character"; readonly value: LoggedCharacter };

/** A character a local transaction deleted, before it becomes an entry. */
interface Deleted {
  readonly content: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
}

/**
 * A character a local transaction inserted, and the neighbours it may have been restored
 * between: the visible characters around its run, and past each of them the run of visible
 * characters equal to the run's first or last one, since a restore among equal characters (an
 * Undo through ProseMirror's history, which the binding writes as a diff) can land anywhere in
 * it. `START` and `END` stand for the unit's start and end.
 */
interface Restored {
  readonly content: string;
  readonly window: ReadonlySet<string>;
}

/** What one local transaction did to the characters of one textblock it kept. */
interface UnitReading {
  readonly blockId: string;
  readonly unit: ItemId;
  readonly deleted: Deleted[];
  readonly restored: Restored[];
}

const START = "start";
const END = "end";

function idKey({ client, clock }: ItemId): string {
  return `${client}:${clock}`;
}

/**
 * The log of the page's deliberate deletes: the list items and rows it deleted whose block id
 * it wrote onto no other element, and the characters it deleted inside a textblock it kept that
 * a list item or row holds. A character's entry follows each copy the carry deletes it in
 * (`follow`), so a later replacement of that copy finds it. Reads answer only the entries within
 * their 60 s.
 */
export class DeliberateDeleteLog implements DeletionLog {
  private next = 0;
  /** Every entry by its number, oldest first. */
  private readonly entries = new Map<number, Entry>();
  private readonly elements = new Map<string, number>();
  private readonly characterEntries = new Map<string, Map<number, LoggedCharacter>>();
  private readonly unitItems = new Map<string, { readonly id: ItemId; count: number }>();

  constructor(private readonly now: () => number) {}

  get size(): number {
    this.prune();
    return this.entries.size;
  }

  hasBlockId(blockId: string): boolean {
    this.prune();
    return this.elements.has(blockId) || this.characterEntries.has(blockId);
  }

  units(): Iterable<ItemId> {
    this.prune();
    return [...this.unitItems.values()].map(({ id }) => id);
  }

  element(blockId: string): LoggedElement | undefined {
    this.prune();
    const number = this.elements.get(blockId);
    const entry = number === undefined ? undefined : this.entries.get(number);
    return entry?.kind === "element" ? entry.value : undefined;
  }

  characters(unitBlockId: string): readonly LoggedCharacter[] {
    this.prune();
    return [...(this.characterEntries.get(unitBlockId)?.values() ?? [])];
  }

  /** Ends every entry past its 60 s, without a line. */
  prune(): void {
    const now = this.now();
    for (const [number, { value }] of this.entries) {
      if (now - value.at < DELETION_LOG_WINDOW_MS) break;
      this.remove(number);
    }
  }

  /**
   * Records `transaction`, a local transaction of the page, read inside `afterTransaction`
   * before Yjs collects what it deleted. It logs the list items and rows the transaction deleted
   * whose block id it wrote onto no other element (so the page's own Tab, Shift-Tab and
   * promotion log nothing), and each character it deleted inside a textblock it kept, whose
   * block id it did not rewrite, under a list item or row. It never logs an item `excluded`
   * names: the deletes of the carry and of the promotion yield, which their write's marker
   * names, while every other delete of a transaction they share is logged. It retires the entry
   * of an element whose block id the transaction writes onto a live element again (the paste of
   * the page's own outliner move, an Undo or a Redo), and of a character it restores, found by
   * unit, content and neighbours since a restore gets a new id; a character it deletes and
   * inserts again at the same place in the same transaction is no delete. A textblock where the
   * transaction only inserted, and whose block id holds no logged character, is not read: there
   * is nothing to log or retire in it, so typing costs no read of its paragraph. Past 10,000
   * entries it drops the oldest, with one `console.warn` line that says how many. A remote
   * transaction records nothing.
   */
  recordLocalDeletes(transaction: Y.Transaction, excluded: readonly ItemRange[] = []): void {
    this.prune();
    if (!transaction.local) return;
    const { written, elements, units } = readLocalTransaction(transaction, excluded, (blockId) =>
      this.characterEntries.has(blockId)
    );
    for (const blockId of written) {
      const number = this.elements.get(blockId);
      if (number !== undefined) this.remove(number);
    }
    const at = this.now();
    for (const blockId of elements) {
      const known = this.elements.get(blockId);
      if (known !== undefined) this.remove(known);
      this.add({ kind: "element", value: { at, blockId } });
    }
    for (const { blockId, deleted, restored, unit } of units) {
      const kept = [...deleted];
      for (const character of restored) {
        const same = kept.findIndex((candidate) => restores(character, candidate));
        if (same >= 0) kept.splice(same, 1);
        else this.retireCharacter(blockId, character);
      }
      for (const { after, before, content } of kept) {
        this.add({
          kind: "character",
          value: { after, at, before, content, unit, unitBlockId: blockId },
        });
      }
    }
    let dropped = 0;
    for (const [number] of this.entries) {
      if (this.entries.size <= DELETION_LOG_BOUND) break;
      this.remove(number);
      dropped += 1;
    }
    if (dropped > 0) {
      console.warn(
        `structural carry: the log of deliberate deletes holds at most ${DELETION_LOG_BOUND} entries; it dropped the ${dropped} oldest, whose copies are no longer deleted`
      );
    }
  }

  /**
   * Moves each entry a plan's `moves` names into the copy the carry deleted it in, under the same
   * number, so it keeps its place among the entries, its content and its time: the count bound and
   * the 60 s from the page's own delete hold as before. An entry the log no longer holds, aged out
   * or dropped, stays gone, and so does a second move of one entry, which names the value the
   * first move replaced: a character two copies explain follows the first.
   */
  follow(moves: readonly CharacterMove[]): void {
    for (const { after, before, entry, unit, unitBlockId } of moves) {
      const number = this.numberOf(entry);
      if (number === undefined) continue;
      this.unindex(number, entry);
      const value: LoggedCharacter = { ...entry, after, before, unit, unitBlockId };
      this.entries.set(number, { kind: "character", value });
      this.index(number, value);
    }
  }

  private numberOf(entry: LoggedCharacter): number | undefined {
    for (const [number, value] of this.characterEntries.get(entry.unitBlockId) ?? []) {
      if (value === entry) return number;
    }
    return undefined;
  }

  private add(entry: Entry): void {
    const number = this.next++;
    this.entries.set(number, entry);
    if (entry.kind === "element") this.elements.set(entry.value.blockId, number);
    else this.index(number, entry.value);
  }

  private remove(number: number): void {
    const entry = this.entries.get(number);
    if (entry === undefined) return;
    if (entry.kind === "element") {
      if (this.elements.get(entry.value.blockId) === number)
        this.elements.delete(entry.value.blockId);
    } else {
      this.unindex(number, entry.value);
    }
    this.entries.delete(number);
  }

  /** Files character entry `number` under its unit's block id and its unit's item. */
  private index(number: number, value: LoggedCharacter): void {
    const { unit, unitBlockId } = value;
    const characters = this.characterEntries.get(unitBlockId) ?? new Map<number, LoggedCharacter>();
    characters.set(number, value);
    this.characterEntries.set(unitBlockId, characters);
    const item = this.unitItems.get(idKey(unit));
    if (item === undefined) this.unitItems.set(idKey(unit), { count: 1, id: unit });
    else item.count += 1;
  }

  /** Takes character entry `number`, `value`, out of `index`'s files; the entry itself stays. */
  private unindex(number: number, value: LoggedCharacter): void {
    const { unit, unitBlockId } = value;
    const characters = this.characterEntries.get(unitBlockId);
    characters?.delete(number);
    if (characters?.size === 0) this.characterEntries.delete(unitBlockId);
    const item = this.unitItems.get(idKey(unit));
    if (item !== undefined && --item.count === 0) this.unitItems.delete(idKey(unit));
  }

  /**
   * Retires the oldest entry of `unitBlockId` that `character` restores: the lowest number, since
   * an entry that followed a copy is filed after the entries it was logged before.
   */
  private retireCharacter(unitBlockId: string, character: Restored): void {
    let oldest: number | undefined;
    for (const [number, logged] of this.characterEntries.get(unitBlockId) ?? []) {
      if (restores(character, logged) && (oldest === undefined || number < oldest)) oldest = number;
    }
    if (oldest !== undefined) this.remove(oldest);
  }
}

/** Whether `character` puts back `deleted`: the same content, between the same neighbours. */
function restores(character: Restored, deleted: Deleted): boolean {
  const { before, after } = deleted;
  return (
    character.content === deleted.content &&
    character.window.has(before === null ? START : idKey(before)) &&
    character.window.has(after === null ? END : idKey(after))
  );
}

/**
 * What a local transaction wrote and deleted: the block ids it wrote onto live elements, the
 * block ids of the list items and rows it deleted, or kept but took the block id off, that no
 * live element holds after it, and, for each textblock it kept under a list item or row, the
 * characters it deleted and inserted. A textblock where it deleted no text is read only where
 * `holdsCharacters` says the log holds a character of its block id, which an insert may restore.
 */
function readLocalTransaction(
  transaction: Y.Transaction,
  excluded: readonly ItemRange[],
  holdsCharacters: (blockId: string) => boolean
) {
  const { deleteSet, doc } = transaction;
  const written = new Set<string>();
  const textblocks = new Map<
    Y.XmlElement,
    { readonly blockId: string; readonly unit: ItemId; deleted: boolean }
  >();
  const keptTextblock = (text: unknown, deleted: boolean): void => {
    const owner = text instanceof Y.XmlText ? text._item?.parent : undefined;
    if (!(owner instanceof Y.XmlElement) || owner._item === null || owner._item.deleted) return;
    const known = textblocks.get(owner);
    if (known !== undefined) {
      known.deleted ||= deleted;
      return;
    }
    const entry = owner._map.get(BLOCK_ID_ATTR);
    if (addedBy(transaction, owner._item) || entry === undefined || entry.deleted) return;
    const blockId: unknown = owner.getAttribute(BLOCK_ID_ATTR);
    if (addedBy(transaction, entry) || typeof blockId !== "string") return;
    for (let parent: unknown = owner._item.parent; parent instanceof Y.XmlElement; ) {
      if (isCarryContainer(parent)) {
        const { client, clock } = owner._item.id;
        textblocks.set(owner, { blockId, deleted, unit: { client, clock } });
        return;
      }
      parent = parent._item?.parent;
    }
  };
  forEachNewStruct(transaction, (struct) => {
    const blockId = writtenBlockId(struct);
    if (blockId !== undefined) written.add(blockId);
    else if (struct instanceof Y.Item && struct.content instanceof Y.ContentString) {
      if (!struct.deleted) keptTextblock(struct.parent, false);
    }
    return false;
  });
  const elements: string[] = [];
  const relabeled: { readonly blockId: string; readonly owner: Y.XmlElement }[] = [];
  const handed = new Set<string>();
  for (const [client, ranges] of deleteSet.clients) {
    const structs = doc.store.clients.get(client);
    if (structs === undefined) continue;
    for (const { clock: rangeStart, len } of ranges) {
      for (let index = Y.findIndexSS(structs, rangeStart); index < structs.length; index++) {
        const struct = structs[index];
        if (struct.id.clock >= rangeStart + len) break;
        if (!(struct instanceof Y.Item) || addedBy(transaction, struct)) continue;
        const { content } = struct;
        // ProseMirror fills a list it empties with a new item, which y-prosemirror writes into
        // the deleted item's element: the element stays, and only its block id goes. A promotion
        // keeps an element too, but hands it the block id of the row it deletes (`handed`).
        if (struct.parentSub === BLOCK_ID_ATTR) {
          const owner = struct.parent;
          const [before] = content.getContent();
          if (owner instanceof Y.XmlElement && typeof before === "string") {
            const kept = owner._item;
            if (
              kept !== null &&
              !kept.deleted &&
              isCarryContainer(owner) &&
              !addedBy(transaction, kept) &&
              !holdsItem(excluded, kept.id.client, kept.id.clock)
            ) {
              relabeled.push({ blockId: before, owner });
            }
          }
          continue;
        }
        if (content instanceof Y.ContentString) {
          keptTextblock(struct.parent, true);
          continue;
        }
        if (!(content instanceof Y.ContentType) || !(content.type instanceof Y.XmlElement))
          continue;
        const { client: itemClient, clock: itemClock } = struct.id;
        if (!isCarryContainer(content.type) || holdsItem(excluded, itemClient, itemClock)) continue;
        const blockId = blockIdBefore(transaction, content.type);
        if (blockId === undefined) continue;
        handed.add(blockId);
        if (!written.has(blockId)) elements.push(blockId);
      }
    }
  }
  for (const { blockId, owner } of relabeled) {
    const now: unknown = owner.getAttribute(BLOCK_ID_ATTR);
    if (typeof now === "string" && handed.has(now)) continue;
    if (!written.has(blockId) && !elements.includes(blockId) && !heldInDocument(owner, blockId)) {
      elements.push(blockId);
    }
  }
  const units = [...textblocks].flatMap(([textblock, { blockId, deleted, unit }]) => {
    if (!deleted && !holdsCharacters(blockId)) return [];
    const reading = readTextblock(transaction, textblock, blockId, unit, excluded);
    return reading.deleted.length + reading.restored.length > 0 ? [reading] : [];
  });
  return { elements, units, written };
}

/** Whether a live element of the document that holds `element` carries `blockId`. */
function heldInDocument(element: Y.XmlElement, blockId: string): boolean {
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

/** A character or inline node of a textblock, read in its order with what the transaction did. */
type Token =
  | { readonly kind: "visible"; readonly key: string; readonly id: ItemId }
  | { readonly kind: "deleted"; readonly content: string }
  | { readonly kind: "inserted"; readonly content: string | undefined };

/**
 * The characters a local transaction deleted from `textblock` and those it inserted, each with
 * the neighbours that stayed visible around it: the visible characters and inline nodes before
 * and after it, which the transaction neither inserted nor deleted.
 */
function readTextblock(
  transaction: Y.Transaction,
  textblock: Y.XmlElement,
  blockId: string,
  unit: ItemId,
  excluded: readonly ItemRange[]
): UnitReading {
  const tokens: Token[] = [];
  for (let child = textblock._start; child !== null; child = child.right) {
    if (!(child.content instanceof Y.ContentType)) continue;
    const type = child.content.type;
    if (type instanceof Y.XmlElement) {
      const id = { client: child.id.client, clock: child.id.clock };
      if (addedBy(transaction, child)) {
        if (!child.deleted) tokens.push({ content: undefined, kind: "inserted" });
      } else if (!child.deleted) {
        tokens.push({ id, key: `<${type.nodeName}>`, kind: "visible" });
      }
      continue;
    }
    if (!(type instanceof Y.XmlText)) continue;
    for (let item = type._start; item !== null; item = item.right) {
      if (!(item.content instanceof Y.ContentString)) continue;
      const inserted = addedBy(transaction, item);
      const deletedHere = !inserted && item.deleted && Y.isDeleted(transaction.deleteSet, item.id);
      let offset = 0;
      for (const character of item.content.str) {
        const id = { client: item.id.client, clock: item.id.clock + offset };
        offset += character.length;
        if (inserted) {
          if (!item.deleted) tokens.push({ content: character, kind: "inserted" });
        } else if (!item.deleted) {
          tokens.push({ id, key: character, kind: "visible" });
        } else if (deletedHere && !holdsItem(excluded, id.client, id.clock)) {
          tokens.push({ content: character, kind: "deleted" });
        }
      }
    }
  }
  const count = tokens.length;
  const previous = new Int32Array(count).fill(-1);
  const next = new Int32Array(count).fill(count);
  for (let at = 1; at < count; at++) {
    previous[at] = tokens[at - 1].kind === "visible" ? at - 1 : previous[at - 1];
  }
  for (let at = count - 2; at >= 0; at--) {
    next[at] = tokens[at + 1].kind === "visible" ? at + 1 : next[at + 1];
  }
  const neighbour = (at: number): ItemId | null => {
    const token = tokens[at];
    return token?.kind === "visible" ? token.id : null;
  };
  const deleted: Deleted[] = [];
  for (let at = 0; at < count; at++) {
    const token = tokens[at];
    if (token.kind !== "deleted") continue;
    const { content } = token;
    deleted.push({ after: neighbour(next[at]), before: neighbour(previous[at]), content });
  }
  const restored: Restored[] = [];
  for (let at = 0; at < count; at++) {
    if (tokens[at].kind !== "inserted") continue;
    // A run of inserted characters between two visible ones, and the window it may restore into.
    let last = at;
    while (last + 1 < count && tokens[last + 1].kind !== "visible") last++;
    const run = tokens
      .slice(at, last + 1)
      .flatMap((inner) =>
        inner.kind === "inserted" && inner.content !== undefined ? [inner.content] : []
      );
    const window = new Set<string>();
    widen(window, tokens, previous, previous[at], run[0], START);
    widen(window, tokens, next, next[last], run.at(-1), END);
    for (const content of run) restored.push({ content, window });
    at = last;
  }
  return { blockId, deleted, restored, unit };
}

/**
 * Adds to `window` the visible token at `from` and, while each one added equals `content`, the
 * next visible one in the direction `step` walks, or `edge` once the walk leaves the textblock.
 */
function widen(
  window: Set<string>,
  tokens: readonly Token[],
  step: Int32Array,
  from: number,
  content: string | undefined,
  edge: string
): void {
  for (let at = from; ; at = step[at]) {
    const token = at < 0 || at >= tokens.length ? undefined : tokens[at];
    if (token?.kind !== "visible") {
      window.add(edge);
      return;
    }
    window.add(idKey(token.id));
    if (token.key !== content) return;
  }
}

/** A pending record and when the page kept it. */
interface Kept {
  readonly record: PendingMoveRecord;
  readonly at: number;
}

/**
 * The page's pending records of moves in two transactions, by the block id of their unit: what
 * a remote cut took from the page, kept until a paste brings the unit back. At most 200, each
 * for 60 s.
 */
export class PendingMoveStore implements PendingMoves {
  /** Oldest first. */
  private readonly records = new Map<string, Kept>();
  private readonly containers = new Map<string, number>();

  constructor(private readonly now: () => number) {}

  get size(): number {
    this.prune();
    return this.records.size;
  }

  hasBlockId(blockId: string): boolean {
    this.prune();
    return this.records.has(blockId) || this.containers.has(blockId);
  }

  record(unitBlockId: string): PendingMoveRecord | undefined {
    this.prune();
    return this.records.get(unitBlockId)?.record;
  }

  /** Drops each record older than 60 s, with a `console.warn` line for each. */
  prune(): void {
    const now = this.now();
    for (const [unitBlockId, { at }] of this.records) {
      if (now - at < PENDING_MOVE_WINDOW_MS) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped a pending move record older than ${PENDING_MOVE_WINDOW_MS / 1000} s; a paste of its unit is no longer carried`
      );
    }
  }

  /**
   * Settles what `plan` says of the pending records: drops those its paste took, then keeps the
   * new ones, a record of a unit kept again replacing the older one. Past 200 records it drops
   * the oldest, with a `console.warn` line for each.
   */
  settle(plan: Pick<CarryPlan, "pending" | "taken">): void {
    this.prune();
    for (const unitBlockId of plan.taken) this.drop(unitBlockId);
    const at = this.now();
    for (const record of plan.pending) {
      this.drop(record.unitBlockId);
      this.records.set(record.unitBlockId, { at, record });
      this.containers.set(
        record.containerBlockId,
        (this.containers.get(record.containerBlockId) ?? 0) + 1
      );
    }
    for (const [unitBlockId] of this.records) {
      if (this.records.size <= PENDING_MOVE_BOUND) break;
      this.drop(unitBlockId);
      console.warn(
        `structural carry: dropped the oldest pending move record at the bound of ${PENDING_MOVE_BOUND} records; a paste of its unit is no longer carried`
      );
    }
  }

  private drop(unitBlockId: string): void {
    const kept = this.records.get(unitBlockId);
    if (kept === undefined) return;
    this.records.delete(unitBlockId);
    const { containerBlockId } = kept.record;
    const count = (this.containers.get(containerBlockId) ?? 1) - 1;
    if (count === 0) this.containers.delete(containerBlockId);
    else this.containers.set(containerBlockId, count);
  }
}
