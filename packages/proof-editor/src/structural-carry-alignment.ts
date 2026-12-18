/**
 * The token alignment of the structural carry (./structural-carry.ts): a replaced unit's
 * characters as they stood before the transaction, aligned with its target's after it, and the
 * replacer's characters the page's logged deletes in the unit explain. An element whose whole
 * table is within the size bound is aligned by the whole table; one above it by a band of the
 * table's diagonals (`alignTokensBanded`), widened until it holds the whole table's best
 * alignment, so that both give the same matches. It reads no Yjs document: the planner hands it
 * the tokens it read.
 */

import type { ItemId, ItemRange } from "./item-ranges";

/**
 * The key of a target character that arrived as a collected tombstone (`ContentDeleted`): its
 * content is gone, so it matches any character. No character's key is empty. A tombstone stands
 * inside a text, so it never held an inline node: an inline node's key, `<name attributes>`, is
 * longer than any character's, and a wildcard does not match it.
 */
export const WILDCARD = "";

/** Whether `key` is an inline node's rather than a character's. */
function isInlineKey(key: string): boolean {
  return key.length > 2 && key.startsWith("<");
}

/**
 * The most entries one alignment's table may hold: (m+1)·(n+1) for a unit of m tokens and its
 * target of n, so 999 characters on each side is at the bound and 1,000 on each side (1,002,001)
 * is past it. The planner aligns an element within the bound by its whole table. Past it, the
 * planner aligns it in a band (`alignTokensBanded`) and holds the cells the band computes, over
 * all its widths, to the same bound: an element the band cannot align within that takes the
 * fallback, which matches nothing, so one alignment stays short and the apply of an update clear
 * of a failed allocation.
 */
export const ALIGNMENT_BOUND = 1_000_000;

/** A character or inline node of a unit as it stood before the transaction; a character's marks. */
export interface UnitToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly own: boolean;
  readonly marks?: string;
}

/**
 * A character or inline node of a target after the transaction: live, or inserted by this
 * transaction and deleted by it (a ghost, with its content, or a wildcard where it arrived
 * collected). `offset` is where it stands in the target's content; a ghost takes no room. A
 * character has its marks, as the planner writes them (`marksKey`).
 */
export interface TargetToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly offset: number;
  readonly live: boolean;
  readonly fresh: boolean;
  readonly marks?: string;
  /**
   * Whether its writer wrote it before an item of its own already there: after its copy, where
   * the replacer typed into the copy it had written.
   */
  readonly later?: boolean;
}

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
 * A placed logged character that explained nothing, by its item, and the rule that refused it:
 * an equal character around its place, or its window's count.
 */
export interface Refusal {
  readonly id: ItemId;
  readonly rule: "around" | "count";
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

/**
 * The replacer's characters the page's logged deletes in a unit explain, aligned once every
 * visible character is. A logged character stands only where its place is certain: at the gap
 * its own item gives it where Yjs origins order every token between its neighbours against that
 * item (`ownGap`), or between its two neighbours where no token between them has a counterpart
 * in the target (`unmatchedSpan`). One whose place is not certain explains nothing and comes
 * back, as at `main`.
 * It explains one live character the replacer inserted that the first alignment left over,
 * equal to it in content and marks, between the counterparts of the nearest matched characters
 * on either side, and that character is deleted by its id (case 8). A character the replacer
 * wrote into its copy afterwards (`later`) is never the copy of a logged one, so it is no
 * candidate. A character the update kept explains nothing (case 7), and a copy that already
 * lacks the logged character leaves nothing over to explain. Answers each explained character
 * with the logged one that explains it and
 * its index in `target`, and puts in `refused`, where given, each placed logged character that
 * explains nothing because a character around its place equals it, or because its window's
 * candidates number otherwise than the logged characters sharing it.
 */
export function explainLogged<Logged extends LoggedPlace>(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  replacer: number | undefined,
  logged: readonly Logged[],
  order: UnitOrder,
  refused?: Refusal[]
): { readonly logged: Logged; readonly at: number; readonly range: ItemRange }[] {
  if (logged.length === 0 || replacer === undefined) return [];
  const count = unit.length;
  const index = new Map(
    unit.map(({ client, clock }, at): [string, number] => [key(client, clock), at])
  );
  const used = new Uint8Array(target.length);
  for (const matched of matches) if (matched >= 0) used[matched] = 1;
  // For each gap between unit characters, the counterpart of the nearest matched character
  // before it, and of the nearest one after it.
  const before = new Int32Array(count + 1).fill(-1);
  for (let gap = 1; gap <= count; gap++) {
    before[gap] = matches[gap - 1] >= 0 ? matches[gap - 1] : before[gap - 1];
  }
  const after = new Int32Array(count + 1).fill(target.length);
  for (let gap = count - 1; gap >= 0; gap--) {
    after[gap] = matches[gap] >= 0 ? matches[gap] : after[gap + 1];
  }
  const placed = logged
    .flatMap((character, rank) => {
      const gap = ownGap(character, index, count, order);
      if (gap !== undefined) return [{ character, gap, hi: gap, lo: gap - 1, rank }];
      const span = unmatchedSpan(character, index, count, matches);
      if (span === undefined) return [];
      return [{ character, gap: span.right, hi: span.right, lo: span.left, rank }];
    })
    .sort((a, b) => a.gap - b.gap || a.rank - b.rank);
  // The logged characters that share a window, a content and marks pair with the replacer's fresh
  // characters equal to them there only where the two counts agree: equal fresh characters carry
  // no sign of which one copies a logged character, so one the replacer typed beside its copy of
  // it leaves the window to explain nothing. So does a character around the place equal to the
  // logged one in content and marks: the alignment may have paired it with the copy of the logged
  // character, and the equal character it leaves over may be another's.
  const windows = new Map<
    string,
    { from: number; to: number; content: string; marks: string; logged: Logged[] }
  >();
  for (const { character, gap, hi, lo } of placed) {
    const { content, marks } = character;
    const around = unit.slice(Math.max(lo, 0), hi + 1);
    if (around.some((token) => token.key === content && token.marks === marks)) {
      refused?.push({ id: character.id, rule: "around" });
      continue;
    }
    const from = before[gap] + 1;
    const to = after[gap];
    const id = `${from} ${to} ${content} ${marks}`;
    const window = windows.get(id) ?? { content, from, logged: [], marks, to };
    window.logged.push(character);
    windows.set(id, window);
  }
  const explained: { logged: Logged; at: number; range: ItemRange }[] = [];
  for (const { content, from, logged: sharing, marks, to } of windows.values()) {
    const candidates: number[] = [];
    for (let at = from; at < to; at++) {
      const token = target[at];
      if (used[at] === 1 || !token.live || !token.fresh || token.client !== replacer) continue;
      if (token.later === true) continue;
      if (token.key === content && token.marks === marks) candidates.push(at);
    }
    if (candidates.length !== sharing.length) {
      for (const { id } of sharing) refused?.push({ id, rule: "count" });
      continue;
    }
    for (const [rank, at] of candidates.entries()) {
      const token = target[at];
      used[at] = 1;
      const range = { id: { client: token.client, clock: token.clock }, length: token.length };
      explained.push({ at, logged: sharing[rank], range });
    }
  }
  return explained;
}

function key(client: number, clock: number): string {
  return `${client}:${clock}`;
}

/** The index of `id` among a unit's tokens, or `edge` for `null`, the unit's start or end. */
function indexOf(
  index: ReadonlyMap<string, number>,
  id: ItemId | null,
  edge: number
): number | undefined {
  return id === null ? edge : index.get(key(id.client, id.clock));
}

/**
 * The tokens around a logged character's place, its two neighbours, where every token between
 * them has no counterpart in the target: every gap between them then names the same window of the
 * target, so where among them it stands does not matter, and with no token between them it can
 * stand nowhere else. The log's neighbours are visible items, or rewrites it paired within one
 * transaction, so a token between them is new content or a restore at the character's place,
 * which origins cannot order against it, and only its counterpart could split the window.
 */
function unmatchedSpan(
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
function ownGap(
  character: LoggedPlace,
  index: ReadonlyMap<string, number>,
  count: number,
  { children, hidden, origins }: UnitOrder
): number | undefined {
  if (hidden.length === 0) return undefined;
  const placeOf = (id: ItemId | null): UnitPlace | undefined => {
    if (id === null) return undefined;
    const token = index.get(key(id.client, id.clock));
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

/** Which of the three moves a cell of the alignment took. */
const UP = 1;
const LEFT = 2;
const DIAGONAL = 3;

/**
 * A cell's first score is its matched count times `SCALE` plus how many of those matches are of
 * other clients than the page's, so one comparison ranks both. Every alignment the planner asks
 * for holds at most `ALIGNMENT_BOUND` cells, so a count stays far below `SCALE` and the score an
 * exact integer.
 */
const SCALE = 2 ** 24;

/**
 * The longest common subsequence of `unit` and `target` by content, a wildcard matching any
 * character, scored in this order: the most matched characters; then the most matched
 * characters of other clients than the page's; then the fewest matched characters in other marks;
 * then the page's own characters matched with the lowest clocks; then the fewest characters
 * matched to a wildcard; then the replacer's characters matched with the lowest clocks. Among
 * equal alignments it matches each character as early in the unit as it can. Answers, for each
 * unit token, the index of the target token it is matched to, or -1. It computes every cell of
 * the table: the planner hands it an element whose `(unit.length + 1) * (target.length + 1)`
 * entries are within `ALIGNMENT_BOUND`.
 */
export function alignTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined
): Int32Array {
  const { length: m } = unit;
  const { length: n } = target;
  return alignBand(unit, target, replacer, marksOf(unit, target), -m, n, m * n).matches;
}

/** Each token's marks as a number, equal for equal marks, the unit's and the target's. */
interface MarkIds {
  readonly unit: Int32Array;
  readonly target: Int32Array;
}

function marksOf(unit: readonly UnitToken[], target: readonly TargetToken[]): MarkIds {
  const ids = new Map<string | undefined, number>();
  // The planner gives each character of a run the run's one marks string.
  let last: string | undefined;
  let lastId = -1;
  const idOf = (marks: string | undefined) => {
    if (lastId >= 0 && marks === last) return lastId;
    let id = ids.get(marks);
    if (id === undefined) {
      id = ids.size;
      ids.set(marks, id);
    }
    last = marks;
    lastId = id;
    return id;
  };
  return {
    target: Int32Array.from(target, ({ marks }) => idOf(marks)),
    unit: Int32Array.from(unit, ({ marks }) => idOf(marks)),
  };
}

/** The width of the first band `alignTokensBanded` tries, unless the lengths differ by more. */
const FIRST_BAND = 8;

/**
 * `alignTokens`'s alignment of an element whose whole table is above `ALIGNMENT_BOUND`, computed
 * over a band of the table's diagonals. Cell (i, j) lies on diagonal d = j - i, and with
 * Δ = target.length - unit.length a path from (0, 0) to the corner through it leaves at least
 * |d| + |Δ - d| tokens unmatched: the band of width w holds the cells where that is at most w,
 * and a cell off it is unreachable, so no move of a cell in the band comes from it. The first
 * band is w = max(8, |Δ|), since every path leaves at least |Δ| unmatched, and each next one
 * doubles w, until the band's best path leaves at most w tokens unmatched: that path's matches
 * are the answer, and no band's before it are read. A band of width m + n holds the whole table,
 * so one always does. Before a band would take the cells computed over all of them above `limit`,
 * it stops and answers undefined.
 *
 * The band is exact because `outscores` ranks the match count strictly first, before every
 * preference: keep it so. Every best path of the whole table leaves e = m + n - 2·(the most
 * matches) tokens unmatched, so it lies in each band of width w >= e. A band's best path that
 * leaves e' <= w unmatched has e <= e' <= w: the whole table's chosen path then lies in the band
 * with its full score at each of its cells, each other neighbour's score in the band is at most
 * its score in the whole table, and the same tie order takes each move of that path again. A
 * preference ranked before the count could make a path with fewer matches, outside the band, the
 * best.
 */
export function alignTokensBanded(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined,
  limit: number
): Int32Array | undefined {
  const { length: m } = unit;
  const { length: n } = target;
  const skew = n - m;
  let computed = 0;
  // Read once a band is computed: a pair past the cell limit takes the fallback reading nothing.
  let marks: MarkIds | undefined;
  for (let width = Math.max(FIRST_BAND, Math.abs(skew)); ; width *= 2) {
    const low = Math.ceil((skew - width) / 2);
    const high = Math.floor((skew + width) / 2);
    const cells = bandCells(m, n, low, high);
    if (computed + cells > limit) return undefined;
    computed += cells;
    marks ??= marksOf(unit, target);
    const { matches, unmatched } = alignBand(unit, target, replacer, marks, low, high, cells);
    // Only a band whose best path leaves at most `width` unmatched certainly holds the whole
    // table's best path, the match count ranking first in `outscores`: another band's matches can
    // differ from the whole table's, so they are dropped.
    if (unmatched <= width) return matches;
  }
}

/** The cells (i, j), 1 <= i <= m and 1 <= j <= n, on the diagonals j - i from `low` to `high`. */
function bandCells(m: number, n: number, low: number, high: number): number {
  let cells = 0;
  for (let d = low; d <= high; d++) {
    cells += Math.max(0, Math.min(m, n - d) - Math.max(1, 1 - d) + 1);
  }
  return cells;
}

/**
 * The best path through the cells (i, j) of `unit` against `target` on the diagonals j - i from
 * `low` to `high`, which hold (0, 0) and the corner: each cell takes UP, then LEFT only where it
 * outscores, then DIAGONAL only where the tokens match and it outscores, from its neighbours on
 * those diagonals alone, and the path is traced back from the corner. `cells` is how many cells
 * with i and j above 0 those diagonals hold (`bandCells`). Answers, for each unit token, the index
 * of the target token it is matched to, or -1, and how many tokens of both the path leaves
 * unmatched.
 */
function alignBand(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined,
  marks: MarkIds,
  low: number,
  high: number,
  cells: number
): { readonly matches: Int32Array; readonly unmatched: number } {
  const { length: m } = unit;
  const { length: n } = target;
  // One score per diagonal, at d - low, overwritten row by row: when cell (i, j) is reached, its
  // diagonal still holds (i - 1, j - 1), its DIAGONAL neighbour; the next diagonal up holds
  // (i - 1, j), its UP neighbour; and the next one down, already of row i, (i, j - 1), its LEFT
  // one. Row 0 and column 0 score zero, and no row overwrites one of their cells before reading it.
  const span = high - low + 1;
  const counts = new Float64Array(span);
  const unlikes = new Float64Array(span);
  const owns = new Float64Array(span);
  const wilds = new Float64Array(span);
  const copies = new Float64Array(span);
  // Each row's moves, from its first cell on the diagonals to its last, after the row before's.
  const moves = new Uint8Array(cells);
  let at = 0;
  for (let i = 1; i <= m; i++) {
    const token = unit[i - 1];
    const tokenMarks = marks.unit[i - 1];
    const first = Math.max(1, i + low);
    const last = Math.min(n, i + high);
    let k = first - i - low;
    // The LEFT neighbour is the cell this row scored last, and the DIAGONAL one is the score the
    // cell before read as its UP neighbour, so each cell reads the arrays once.
    let leftCount = k > 0 ? counts[k - 1] : -1;
    let leftUnlike = k > 0 ? unlikes[k - 1] : 0;
    let leftOwn = k > 0 ? owns[k - 1] : 0;
    let leftWild = k > 0 ? wilds[k - 1] : 0;
    let leftCopy = k > 0 ? copies[k - 1] : 0;
    let diagCount = counts[k];
    let diagUnlike = unlikes[k];
    let diagOwn = owns[k];
    let diagWild = wilds[k];
    let diagCopy = copies[k];
    for (let j = first; j <= last; j++, k++) {
      // A count of -1 is no neighbour yet: every cell on the diagonals outscores it.
      let move = 0;
      let count = -1;
      let unlike = 0;
      let own = 0;
      let wild = 0;
      let copy = 0;
      let upCount = -1;
      let upUnlike = 0;
      let upOwn = 0;
      let upWild = 0;
      let upCopy = 0;
      if (k + 1 < span) {
        move = UP;
        count = upCount = counts[k + 1];
        unlike = upUnlike = unlikes[k + 1];
        own = upOwn = owns[k + 1];
        wild = upWild = wilds[k + 1];
        copy = upCopy = copies[k + 1];
      }
      if (
        k > 0 &&
        outscores(
          leftCount,
          leftUnlike,
          leftOwn,
          leftWild,
          leftCopy,
          count,
          unlike,
          own,
          wild,
          copy
        )
      ) {
        move = LEFT;
        count = leftCount;
        unlike = leftUnlike;
        own = leftOwn;
        wild = leftWild;
        copy = leftCopy;
      }
      const matched = target[j - 1];
      const wildcard = matched.key === WILDCARD;
      if ((wildcard && !isInlineKey(token.key)) || matched.key === token.key) {
        const c = diagCount + (token.own ? SCALE : SCALE + 1);
        const other = !wildcard && marks.target[j - 1] !== tokenMarks;
        const a = diagUnlike + (other ? 1 : 0);
        const w = diagOwn + (token.own ? token.clock : 0);
        const x = diagWild + (wildcard ? 1 : 0);
        const p = diagCopy + (matched.fresh && matched.client === replacer ? matched.clock : 0);
        if (outscores(c, a, w, x, p, count, unlike, own, wild, copy)) {
          move = DIAGONAL;
          count = c;
          unlike = a;
          own = w;
          wild = x;
          copy = p;
        }
      }
      counts[k] = leftCount = count;
      unlikes[k] = leftUnlike = unlike;
      owns[k] = leftOwn = own;
      wilds[k] = leftWild = wild;
      copies[k] = leftCopy = copy;
      diagCount = upCount;
      diagUnlike = upUnlike;
      diagOwn = upOwn;
      diagWild = upWild;
      diagCopy = upCopy;
      moves[at] = move;
      at++;
    }
  }
  const matches = new Int32Array(m).fill(-1);
  // Back from the corner, row by row: `end` is where the moves of row i end.
  let end = cells;
  for (let i = m, j = n; i > 0 && j > 0; ) {
    const first = Math.max(1, i + low);
    const start = end - (Math.min(n, i + high) - first + 1);
    const move = moves[start + j - first];
    if (move === DIAGONAL) {
      matches[i - 1] = j - 1;
      i--;
      j--;
      end = start;
    } else if (move === UP) {
      i--;
      end = start;
    } else {
      j--;
    }
  }
  return { matches, unmatched: m + n - 2 * Math.floor(counts[n - m - low] / SCALE) };
}

/**
 * Whether the score (matched count and its matches of other clients, as `SCALE` folds them;
 * matches in other marks; sum of own clocks; matched to a wildcard; sum of the replacer's clocks)
 * beats the second: more matched, then more of other clients, then fewer in other marks, then
 * lower own clocks, then fewer matched to a wildcard, then lower clocks of the replacer. The
 * count decides first, strictly: no preference chooses a path with fewer matches, which is what
 * makes `alignTokensBanded` exact. Equal content in other marks is the weaker counterpart: a
 * writer's marks set by place can sit on an equal neighbour of the letter that holds them. A
 * wildcard is a collected character whose content is gone: an equal character that is still
 * there is the better counterpart, or a run typed after it is placed at the gone character
 * instead of after the one that stands.
 */
function outscores(
  count: number,
  unlike: number,
  own: number,
  wild: number,
  copy: number,
  bestCount: number,
  bestUnlike: number,
  bestOwn: number,
  bestWild: number,
  bestCopy: number
): boolean {
  if (count !== bestCount) return count > bestCount;
  if (unlike !== bestUnlike) return unlike < bestUnlike;
  if (own !== bestOwn) return own < bestOwn;
  if (wild !== bestWild) return wild < bestWild;
  return copy < bestCopy;
}
