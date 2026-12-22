/**
 * The pairing of what one transaction inserted into a textblock with what it deleted there, for
 * the log of deliberate deletes (./structural-carry-log.ts): a character deleted and inserted
 * again between the same neighbours, in the same marks, was written again rather than deleted,
 * and so was an inline node deleted and inserted again of the same kind between the same two
 * visible tokens. The rule that an inserted character's window holds a deleted one's place
 * (`holdsPlace`) also says which logged entry the page's own transaction restores (`restores`).
 */

import { type ItemId, itemKey, type NearestItems, nearestEachWay, sameId } from "./item-ranges";
import { carryWork } from "./structural-carry-types";

export const START = "start";
export const END = "end";

/**
 * A character a transaction deleted that a rewrite may pair, with the neighbours that stayed
 * visible around it: of a local transaction, it becomes an entry where nothing pairs it.
 */
export interface Deleted {
  readonly id: ItemId;
  readonly content: string;
  /** Its marks before the transaction, as `marksKey` writes them. */
  readonly marks: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  /** Its index among its reading's tokens. */
  readonly at: number;
}

/**
 * A character a transaction inserted, the visible characters or inline nodes around its run
 * (`null` at the unit's start or end), and the neighbours it may have been restored between:
 * those, and past each of them the run of visible characters equal to the run's first or last
 * one, since a restore among equal characters (an Undo through ProseMirror's history, which the
 * binding writes as a diff) can land anywhere in it. `START` and `END` stand for the unit's start
 * and end.
 */
export interface Restored {
  readonly id: ItemId;
  readonly content: string;
  /** Its marks after the transaction, as `marksKey` writes them. */
  readonly marks: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
  readonly window: ReadonlySet<string>;
}

/**
 * A character or inline node of a textblock, read in its order with what the transaction did: a
 * visible one, which it neither inserted nor deleted and no compensating delete waits for; a
 * `queued` one, which a compensating delete the page has not written yet waits for; one it
 * deleted, which a rewrite may pair where it is a character no `excluded` range names, with the
 * marks it had; and one it inserted, a character with the marks it has after it. A character's
 * `key` is its text.
 */
export type Token =
  | { readonly kind: "visible"; readonly key: string; readonly id: ItemId }
  | { readonly kind: "queued" }
  | {
      readonly kind: "deleted" | "inserted";
      readonly key: string;
      readonly id: ItemId;
      readonly inline: boolean;
      readonly marks?: string;
    };

/**
 * What one transaction did to one textblock it kept, as a pairing reads it: the characters it
 * deleted that a rewrite may pair, those it inserted, and every token of the textblock in order,
 * with the visible token before each (`-1` before the first).
 */
export interface RewriteReading {
  readonly deleted: readonly Deleted[];
  readonly restored: readonly Restored[];
  readonly tokens: readonly Token[];
  readonly previous: Int32Array;
}

/** `id` as a key of a restore's window (`Restored.window`), `edge` for `null`. */
export function windowKey(id: ItemId | null, edge: string): string {
  return id === null ? edge : itemKey(id);
}

/**
 * Whether a restore's `window` holds both neighbours of a deleted character, `before` and `after`
 * as `windowKey` keys them: a character inserted with that window may put the deleted one back.
 */
function holdsPlace(window: ReadonlySet<string>, before: string, after: string): boolean {
  return window.has(before) && window.has(after);
}

/**
 * Whether `character` puts back `deleted`: the same content, between the same neighbours. Each
 * call counts as one logged entry compared (`carryWork.logCompared`).
 */
export function restores(
  character: Restored,
  deleted: Pick<Deleted, "after" | "before" | "content">
): boolean {
  carryWork.logCompared += 1;
  return (
    character.content === deleted.content &&
    holdsPlace(character.window, windowKey(deleted.before, START), windowKey(deleted.after, END))
  );
}

/**
 * A character's content and marks as one key: a character is one code point and its marks are
 * JSON, which holds no raw line feed, so the two read apart.
 */
function lookOf({ content, marks }: { readonly content: string; readonly marks: string }): string {
  return `${content}\n${marks}`;
}

/**
 * The windows of the runs of `restored`, by the look of the characters each run holds: the
 * transaction may have written a deleted character again as one of them (`mayWriteAgain`).
 */
export function windowsByLook(
  restored: readonly Restored[]
): Map<string, Set<ReadonlySet<string>>> {
  const windows = new Map<string, Set<ReadonlySet<string>>>();
  for (const character of restored) {
    const look = lookOf(character);
    const known = windows.get(look);
    if (known === undefined) windows.set(look, new Set([character.window]));
    else known.add(character.window);
  }
  return windows;
}

/**
 * Whether the transaction may have written `deleted` again as a character it inserted: one of the
 * same content and marks whose window (`windowsByLook`) holds its place (`holdsPlace`).
 */
export function mayWriteAgain(
  windows: ReadonlyMap<string, ReadonlySet<ReadonlySet<string>>>,
  deleted: Deleted
): boolean {
  const before = windowKey(deleted.before, START);
  const after = windowKey(deleted.after, END);
  for (const window of windows.get(lookOf(deleted)) ?? []) {
    if (holdsPlace(window, before, after)) return true;
  }
  return false;
}

/**
 * What one pairing of a transaction's inserted characters with those it deleted in a textblock
 * gives: the new id of each deleted character or inline node it wrote again, by the deleted one's
 * id, and the inserted characters it wrote no deleted one again as.
 */
interface Pairing {
  readonly rewrites: ReadonlyMap<string, ItemId>;
  readonly unpaired: ReadonlySet<Restored>;
}

/**
 * Deleted characters of one look between the same two neighbours, in their order: an inserted
 * character may write all of them again or none, so a pairing takes them from one end. `indexes`
 * holds each one's place among the textblock's deleted characters, and those from `start` up to
 * `end` are left.
 */
interface PlaceGroup {
  readonly before: string;
  readonly after: string;
  readonly characters: Deleted[];
  readonly indexes: number[];
  start: number;
  end: number;
}

/**
 * The deleted characters `deleted` a pairing has left, by look and then by neighbours, so an
 * inserted character reads only the groups of its own look rather than every deleted character.
 */
function groupsByLook(deleted: readonly Deleted[]): Map<string, PlaceGroup[]> {
  const looks = new Map<string, PlaceGroup[]>();
  const places = new Map<string, PlaceGroup>();
  for (const [index, character] of deleted.entries()) {
    const look = lookOf(character);
    const before = windowKey(character.before, START);
    const after = windowKey(character.after, END);
    const place = `${look}\n${before} ${after}`;
    let group = places.get(place);
    if (group === undefined) {
      group = { after, before, characters: [], end: 0, indexes: [], start: 0 };
      places.set(place, group);
      const known = looks.get(look);
      if (known === undefined) looks.set(look, [group]);
      else known.push(group);
    }
    group.characters.push(character);
    group.indexes.push(index);
    group.end += 1;
  }
  return looks;
}

/**
 * Pairs each character `reading`'s transaction inserted with the first deleted one left of the
 * same content and marks whose place its window holds (`holdsPlace`), from the first inserted on,
 * or, `fromEnd`, with the last one left, from the last inserted on; and the inline nodes it wrote
 * again (`pairInlineNodes`). Equal characters can pair more than one way, and these two pairings
 * are the two extremes.
 */
export function pairRewrites(reading: RewriteReading, fromEnd: boolean): Pairing {
  const { deleted, restored } = reading;
  const left = groupsByLook(deleted);
  const rewrites = new Map<string, ItemId>();
  const unpaired = new Set<Restored>();
  for (let k = 0; k < restored.length; k++) {
    const character = restored[fromEnd ? restored.length - 1 - k : k];
    let same: PlaceGroup | undefined;
    let sameIndex = 0;
    for (const group of left.get(lookOf(character)) ?? []) {
      if (group.start === group.end) continue;
      if (!holdsPlace(character.window, group.before, group.after)) continue;
      const index = group.indexes[fromEnd ? group.end - 1 : group.start];
      if (same === undefined || (fromEnd ? index > sameIndex : index < sameIndex)) {
        same = group;
        sameIndex = index;
      }
    }
    if (same === undefined) {
      unpaired.add(character);
      continue;
    }
    const taken = same.characters[fromEnd ? --same.end : same.start++];
    rewrites.set(itemKey(taken.id), character.id);
  }
  pairInlineNodes(reading, rewrites);
  return { rewrites, unpaired };
}

/**
 * Pairs each inline node the transaction deleted with one it inserted of the same kind between
 * the same two visible tokens, in order, as a rewrite: y-prosemirror writes an inline node again
 * where it can no longer match it to its element.
 */
function pairInlineNodes(reading: RewriteReading, rewrites: Map<string, ItemId>): void {
  const { tokens, previous } = reading;
  const deleted = new Map<string, ItemId[]>();
  for (const [at, token] of tokens.entries()) {
    if (token.kind !== "deleted" || !token.inline) continue;
    const place = `${previous[at]} ${token.key}`;
    deleted.set(place, [...(deleted.get(place) ?? []), token.id]);
  }
  if (deleted.size === 0) return;
  for (const [at, token] of tokens.entries()) {
    if (token.kind !== "inserted" || !token.inline) continue;
    const old = deleted.get(`${previous[at]} ${token.key}`)?.shift();
    if (old !== undefined) rewrites.set(itemKey(old), token.id);
  }
}

/**
 * The characters and inline nodes a pairing wrote again (`items`, by the deleted one's id), and
 * the neighbour of each token of `reading` on either side: the nearest visible token, or a token
 * the transaction deleted and wrote again, as the item it wrote, or `null` at the textblock's
 * start or end. A transaction that deletes a hard break merges two texts and writes the tail of
 * one again, so a character it deletes beside that tail keeps the tail's new item as its
 * neighbour. The neighbours are read for every token at once, the first time one is asked.
 */
export class Rewrites {
  private sides: NearestItems | undefined;

  constructor(
    private readonly reading: RewriteReading,
    readonly items: ReadonlyMap<string, ItemId>
  ) {}

  /** The neighbour of the token at `at` in the direction `step`. */
  neighbour(at: number, step: -1 | 1): ItemId | null {
    this.sides ??= this.read();
    return (step < 0 ? this.sides.before : this.sides.after)[at];
  }

  private read(): NearestItems {
    const { tokens } = this.reading;
    return nearestEachWay(tokens.length, (at) => {
      const token = tokens[at];
      if (token.kind === "visible") return token.id;
      return token.kind === "deleted" ? this.items.get(itemKey(token.id)) : undefined;
    });
  }
}

/** Whether two pairings write the same deleted characters again as the same ones. */
export function sameRewrites(
  a: ReadonlyMap<string, ItemId>,
  b: ReadonlyMap<string, ItemId>
): boolean {
  if (a.size !== b.size) return false;
  for (const [key, id] of a) if (!sameId(b.get(key) ?? null, id)) return false;
  return true;
}
