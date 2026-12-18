/**
 * Where a character the page deliberately deleted stands among a replaced unit's tokens, for the
 * explanation of the page's logged deletes (./structural-carry-alignment.ts, `explainLogged`): at
 * the gap its own item gives it (`ownGap`), or between its two neighbours (`unmatchedSpan`). The
 * planner reads what orders the items that were not visible (`UnitOrder`); the log reads which
 * neighbour places an entry (`placingNeighbour`). It imports nothing of the carry's.
 */

import { type ItemId, itemKey } from "./item-ranges";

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

/**
 * A run of a unit's characters that were not visible before the transaction, deleted earlier or
 * by a compensating delete the page has not written yet: `length` code units from `client` at
 * `clock`, standing after `at` tokens of the unit, in the unit's child at `child`.
 */
export interface HiddenRun {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly at: number;
  readonly child: number;
}

/**
 * The items a unit token was written between, as Yjs keeps them: its left and right origins; and
 * the unit's child at `child` that holds it, a text, or the inline node itself.
 */
export interface Origins {
  readonly origin: ItemId | null;
  readonly rightOrigin: ItemId | null;
  readonly child: number;
}

/**
 * The unit's children that a child of the unit was written between: the places, among all the
 * unit's children, deleted ones included, of those its left and right origins name, or undefined
 * for a list's start or end.
 */
export interface ChildOrigins {
  readonly origin: number | undefined;
  readonly rightOrigin: number | undefined;
}

/**
 * What tells where an item that was not visible stands among a unit's tokens: the unit's hidden
 * runs, each token's origins, index for index, and each child's, place for place. All are empty
 * where the planner read none.
 */
export interface UnitOrder {
  readonly hidden: readonly HiddenRun[];
  readonly origins: readonly Origins[];
  readonly children: readonly ChildOrigins[];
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
 * place uncertain.
 */
export function ownGap(
  character: LoggedPlace,
  index: ReadonlyMap<string, number>,
  count: number,
  { children, hidden, origins }: UnitOrder
): number | undefined {
  if (hidden.length === 0) return undefined;
  const placeOf = (id: ItemId | null): UnitPlace | undefined => {
    if (id === null) return undefined;
    const token = index.get(itemKey(id));
    if (token !== undefined) return { at: token, offset: 0, run: hidden.length };
    const run = hidden.findIndex(
      ({ client, clock, length }) =>
        client === id.client && id.clock >= clock && id.clock < clock + length
    );
    return run < 0 ? undefined : { at: hidden[run].at, offset: id.clock - hidden[run].clock, run };
  };
  const compare = (a: UnitPlace, b: UnitPlace) =>
    a.at - b.at || a.run - b.run || a.offset - b.offset;
  const own = placeOf(character.id);
  const left = indexOf(index, character.before, -1);
  const right = indexOf(index, character.after, count);
  if (own === undefined || own.run === hidden.length || left === undefined || right === undefined) {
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
}
