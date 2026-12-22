/**
 * Where a character the page deliberately deleted stands among a replaced unit's tokens, for the
 * explanation of the page's logged deletes (./structural-carry-explain.ts, `explainLogged`): at
 * the gap its own item gives it (`ownGaps`), or between its two neighbours (`unmatchedSpan`), read
 * from what orders the items that were not visible (`UnitOrder`); the log reads which neighbour
 * places an entry (`placingNeighbour`).
 */

import { type ItemId, itemKey } from "./item-ranges";
import type { UnitOrder } from "./structural-carry-types";

/**
 * Where a character the page deliberately deleted stood: its content and marks, its own item
 * (deleted, or of the copy the carry deleted it in last), and the characters or inline nodes it
 * stands between, `null` at the unit's start or end. The log keeps both neighbours visible: a
 * later delete of one hands over that delete's own neighbours, and a rewrite of one its new id.
 */
export interface LoggedPlace {
  readonly content: string;
  readonly marks: string;
  readonly id: ItemId;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
}

/**
 * The neighbour a logged character's place is read from where the neighbours alone place it: the
 * one before it, or, at the unit's start, the one after it. The log retires an entry whose
 * neighbour this names hands over past a character the transaction wrote again.
 */
export function placingNeighbour(place: Pick<LoggedPlace, "before" | "after">): "before" | "after" {
  return place.before === null ? "after" : "before";
}

/** The index of `id` among a unit's tokens, or `edge` for `null`, the unit's start or end. */
function indexOf(
  index: ReadonlyMap<string, number>,
  id: ItemId | null,
  edge: number
): number | undefined {
  return id === null ? edge : index.get(itemKey(id));
}

/**
 * The tokens around a logged character's place, its two neighbours, where every token between
 * them has no counterpart in the target: every gap between them then names the same window of the
 * target, so where among them it stands does not matter, and with no token between them it can
 * stand nowhere else. The log's neighbours are visible items, or rewrites it paired within one
 * transaction, so a token between them is new content or a restore at the character's place,
 * which origins cannot order against it, and only its counterpart could split the window.
 */
export function unmatchedSpan(
  character: LoggedPlace,
  index: ReadonlyMap<string, number>,
  count: number,
  matches: Int32Array
): { readonly left: number; readonly right: number } | undefined {
  const left = indexOf(index, character.before, -1);
  const right = indexOf(index, character.after, count);
  if (left === undefined || right === undefined || right <= left) return undefined;
  for (let token = left + 1; token < right; token++) if (matches[token] >= 0) return undefined;
  return { left, right };
}

/**
 * Where an item stands among a unit's tokens: after `at` tokens, and, for an item of hidden run
 * `run`, `offset` code units into it. A token stands after every hidden run at its own index, so
 * its `run` is the number of runs.
 */
interface UnitPlace {
  readonly at: number;
  readonly run: number;
  readonly offset: number;
}

/**
 * The gap among a unit's tokens that a logged character's own item gives, where `order.hidden`
 * holds that item, it lies between the character's neighbours, and each token between them
 * stands on its side of the item for certain: a token stands before an item its right origin
 * names, or one before it, and after one its left origin names, or one after it. A token of
 * another of the unit's children, the text after an inline node or the node itself, stands on its
 * side where its child's right origin, or left origin, names the child that holds the item or one
 * on that side of it. Text written at the same place by a writer that did not have the item is
 * ordered by client id, which says nothing of the character's place, so such a token leaves the
 * place uncertain. The hidden runs are read by client and clock once, for every character of the
 * unit.
 */
export function ownGaps(
  index: ReadonlyMap<string, number>,
  count: number,
  { children, hidden, origins }: UnitOrder
): (character: LoggedPlace) => number | undefined {
  if (hidden.length === 0) return () => undefined;
  // Each client's runs by clock; no two runs hold one item, as each is a stretch of one item.
  const runs = new Map<number, number[]>();
  for (const [run, { client }] of hidden.entries()) {
    const known = runs.get(client);
    if (known === undefined) runs.set(client, [run]);
    else known.push(run);
  }
  for (const known of runs.values()) known.sort((a, b) => hidden[a].clock - hidden[b].clock);
  const runOf = ({ client, clock }: ItemId): number | undefined => {
    const known = runs.get(client);
    if (known === undefined) return undefined;
    let low = 0;
    let high = known.length;
    while (low < high) {
      const middle = (low + high) >>> 1;
      if (hidden[known[middle]].clock <= clock) low = middle + 1;
      else high = middle;
    }
    const run = low === 0 ? undefined : known[low - 1];
    return run !== undefined && clock < hidden[run].clock + hidden[run].length ? run : undefined;
  };
  const placeOf = (id: ItemId | null): UnitPlace | undefined => {
    if (id === null) return undefined;
    const token = index.get(itemKey(id));
    if (token !== undefined) return { at: token, offset: 0, run: hidden.length };
    const run = runOf(id);
    return run === undefined
      ? undefined
      : { at: hidden[run].at, offset: id.clock - hidden[run].clock, run };
  };
  const compare = (a: UnitPlace, b: UnitPlace) =>
    a.at - b.at || a.run - b.run || a.offset - b.offset;
  return (character) => {
    const own = placeOf(character.id);
    const left = indexOf(index, character.before, -1);
    const right = indexOf(index, character.after, count);
    if (
      own === undefined ||
      own.run === hidden.length ||
      left === undefined ||
      right === undefined
    ) {
      return undefined;
    }
    if (own.at <= left || own.at > right) return undefined;
    const ownChild = hidden[own.run].child;
    for (let token = left + 1; token < right; token++) {
      const { child, origin, rightOrigin } = origins[token];
      if (child !== ownChild) {
        const named = token < own.at ? children[child]?.rightOrigin : children[child]?.origin;
        if (named === undefined) return undefined;
        if (token < own.at ? named > ownChild : named < ownChild) return undefined;
        continue;
      }
      const named = placeOf(token < own.at ? rightOrigin : origin);
      if (named === undefined) return undefined;
      if (token < own.at ? compare(named, own) > 0 : compare(named, own) < 0) return undefined;
    }
    return own.at;
  };
}
