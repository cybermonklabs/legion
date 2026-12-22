/**
 * The token alignment of the structural carry (./structural-carry.ts): a replaced unit's
 * characters as they stood before the transaction, aligned with its target's after it. An element
 * whose whole table is within the size bound is aligned by the whole table; one above it by a band
 * of the table's diagonals (`alignTokensBanded`), widened until it holds the whole table's best
 * alignment, so that both give the same matches. The replacer's characters the page's logged
 * deletes explain are read after it (./structural-carry-explain.ts). It reads no Yjs document:
 * the planner hands it the tokens it read.
 */

import type { ItemId } from "./item-ranges";
import type { Member } from "./structural-carry-types";

/**
 * The key of a target character that arrived as a collected tombstone (`ContentDeleted`): its
 * content is gone, so it can match any character the replacer had, and the alignment pairs it
 * only with one the delete set of the frame that brought it names, where the planner knows that
 * set (`alignTokens`). No character's key is empty. A tombstone stands inside a text, so it never
 * held an inline node: an inline node's key, `<name attributes>`, is longer than any character's,
 * and a wildcard does not match it.
 */
export const WILDCARD = "";

/**
 * The key of a member that is a child of the replaced element Yjs collected whole: a text whose
 * characters are gone, or an inline node. No character's or inline node's key is this one.
 */
export const COLLECTED = "\u0000";

/** Whether `key` is an inline node's rather than a character's. */
export function isInlineKey(key: string): boolean {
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
  /**
   * The marks its writer, another client than the page's, wrote it with, where they differ from
   * `marks`: read with each format item the page's own edit removed
   * (`DeletionLog.removedFormats`) standing where it stood, since y-prosemirror's diff, deleting a
   * letter by place, can delete an equal letter's item instead and leave the deleted letter's look
   * on the one it keeps.
   */
  readonly wroteMarks?: string;
}

/** `token`'s look as its writer wrote it. */
export function wroteLook(token: UnitToken): string | undefined {
  return token.wroteMarks ?? token.marks;
}

/** `token`'s look as its writer wrote it: a copy token's as the copy wrote it. */
export function copyLook(token: TargetToken): string | undefined {
  return token.copyMarks ?? token.marks;
}

/**
 * The look the alignment pairs `token` by: as its writer wrote it, or its live look where nothing
 * readable tells the copy's (`TargetToken.known`), whose known keys alone would read as a look.
 */
export function pairingLook(token: TargetToken): string | undefined {
  return token.known === undefined ? copyLook(token) : token.marks;
}

/**
 * Whether a token of `client` is of `replacer`'s copy: one she inserted in this transaction
 * (`fresh`) and did not write into the copy after it (`later`).
 */
export function ofCopy(
  fresh: boolean,
  client: number,
  later: boolean,
  replacer: number | undefined
): boolean {
  return fresh && client === replacer && !later;
}

/** Whether `token` is of the replacer's copy (`ofCopy`). */
export function inCopy(token: TargetToken, replacer: number | undefined): boolean {
  return ofCopy(token.fresh, token.client, token.later === true, replacer);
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
   * Whether its writer wrote it, or its text, before an item of its own already there, or before
   * another client's that the transaction brought: after its copy, where the replacer typed into
   * the copy it had written. In an element y-prosemirror reuses, a text of the copy can stand
   * before the tombstone of her own deleted text and read `later`, as on a header-row promotion
   * that reuses the header paragraph: its letters leave the copy, so the logged deletes there are
   * explained by none of them and come back, and no node reads absent that is not.
   */
  readonly later?: boolean;
  /**
   * Whether the page proves the replacing frame wrote it, its writer's, in one copy run of the
   * element that holds it (`copyRunProof` in ./structural-carry-target.ts). Only such a token of
   * the copy is held to the replaced element's members (`absentNodes`): one she typed after her
   * copy, and one in an element y-prosemirror reuses, which may follow another writer's item or
   * a tombstone, stand free, which can withdraw an absence but never show one.
   */
  readonly copyRun?: boolean;
  /**
   * Its marks as the copy wrote them, as the planner reads them, where they can differ from
   * `marks`: a format item written later, or by another writer, sets marks on the copy by place.
   */
  readonly copyMarks?: string;
  /**
   * Where one of the replacer's fresh items before it came in collected: the keys a readable
   * format item of hers set again since, the only ones whose value in the copy is known.
   */
  readonly known?: readonly string[];
  /** Whether a live format item of another writer than the replacer sets a key of its look. */
  readonly foreign?: boolean;
}

/**
 * The indexes in `target` of the replacer's copy (`inCopy`), in order, or undefined where its
 * table against `members` members, a row and a column more, would pass `ALIGNMENT_BOUND`: one
 * member for each character of a wildcard run (`memberCount`).
 */
export function copyIndexes(
  target: readonly TargetToken[],
  replacer: number,
  members: number
): number[] | undefined {
  const copy: number[] = [];
  for (const [at, token] of target.entries()) {
    if (inCopy(token, replacer)) copy.push(at);
  }
  return (copy.length + 1) * (members + 1) > ALIGNMENT_BOUND ? undefined : copy;
}

/** How many members `members` stands for: a wildcard run one for each of its characters. */
export function memberCount(members: readonly Member[]): number {
  let count = 0;
  for (const { length } of members) count += length ?? 1;
  return count;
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
 * character that `frameDeleted`, where given, names, scored in this order: the most matched
 * characters; then the most matched characters of other clients than the page's; then the fewest
 * matched characters in other marks, each compared as its writer wrote it (`wroteLook`,
 * `pairingLook`), since y-prosemirror's diff sets looks by place on either side; then the page's
 * own characters matched with the lowest clocks; then the fewest characters matched to a
 * wildcard; then the replacer's characters matched with the lowest clocks. Among equal
 * alignments it matches each character as early in the unit as it can. Answers, for each unit
 * token, the index of the target token it is matched to, or -1. It computes every cell of the
 * table: the planner hands it an element whose `(unit.length + 1) * (target.length + 1)` entries
 * are within `ALIGNMENT_BOUND`.
 */
export function alignTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined,
  frameDeleted?: (id: ItemId) => boolean
): Int32Array {
  const { length: m } = unit;
  const { length: n } = target;
  const marks = marksOf(unit, target);
  return alignBand(unit, target, replacer, frameDeleted, marks, -m, n, m * n).matches;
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
    target: Int32Array.from(target, (token) => idOf(pairingLook(token))),
    unit: Int32Array.from(unit, (token) => idOf(wroteLook(token))),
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
  limit: number,
  frameDeleted?: (id: ItemId) => boolean
): Int32Array | undefined {
  const { length: m } = unit;
  const { length: n } = target;
  let computed = 0;
  // Read once a band is computed: a pair past the cell limit takes the fallback reading nothing.
  let marks: MarkIds | undefined;
  for (let band = bandOf(m, n); ; band = bandOf(m, n, band.width * 2)) {
    const { cells, high, low, width } = band;
    if (computed + cells > limit) return undefined;
    computed += cells;
    marks ??= marksOf(unit, target);
    const { matches, unmatched } = alignBand(
      unit,
      target,
      replacer,
      frameDeleted,
      marks,
      low,
      high,
      cells
    );
    // Only a band whose best path leaves at most `width` unmatched certainly holds the whole
    // table's best path, the match count ranking first in `outscores`: another band's matches can
    // differ from the whole table's, so they are dropped.
    if (unmatched <= width) return matches;
  }
}

/**
 * Whether `m` unit tokens against `n` target tokens take the fallback before any token is read:
 * the whole table is above `ALIGNMENT_BOUND`, and the band's first width (`alignTokensBanded`)
 * already holds more cells than it, so `alignTokensBanded` answers undefined at once.
 */
export function fallsBackBySize(m: number, n: number): boolean {
  if (m === 0 || n === 0 || (m + 1) * (n + 1) <= ALIGNMENT_BOUND) return false;
  return bandOf(m, n).cells > ALIGNMENT_BOUND;
}

/**
 * The band of width `width` over `m` unit tokens and `n` target tokens (`alignTokensBanded`), by
 * default its first: its diagonals j - i from `low` to `high`, and the cells they hold.
 */
function bandOf(m: number, n: number, width = Math.max(FIRST_BAND, Math.abs(n - m))) {
  const skew = n - m;
  const low = Math.ceil((skew - width) / 2);
  const high = Math.floor((skew + width) / 2);
  return { cells: bandCells(m, n, low, high), high, low, width };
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
  frameDeleted: ((id: ItemId) => boolean) | undefined,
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
    // Whether a wildcard matches `token`, asked at the row's first wildcard alone: `frameDeleted`
    // reads a frame's delete set.
    let wildcardMatches: boolean | undefined;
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
      if (wildcard) wildcardMatches ??= !isInlineKey(token.key) && frameDeleted?.(token) !== false;
      if (wildcard ? wildcardMatches : matched.key === token.key) {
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
