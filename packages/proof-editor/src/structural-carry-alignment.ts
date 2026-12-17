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
 * content is gone, so it matches any character. No character's key is empty.
 */
export const WILDCARD = "";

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

/** A character or inline node of a unit as it stood before the transaction. */
export interface UnitToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly own: boolean;
}

/**
 * A character or inline node of a target after the transaction: live, or inserted by this
 * transaction and deleted by it (a ghost, with its content, or a wildcard where it arrived
 * collected). `offset` is where it stands in the target's content; a ghost takes no room.
 */
export interface TargetToken {
  readonly key: string;
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly offset: number;
  readonly live: boolean;
  readonly fresh: boolean;
}

/**
 * Where a character the page deliberately deleted stood: its content, and the characters or inline
 * nodes it stood between that stayed visible, `null` at the unit's start or end.
 */
export interface LoggedPlace {
  readonly content: string;
  readonly before: ItemId | null;
  readonly after: ItemId | null;
}

/**
 * Characters or inline nodes of a unit that were not visible before the transaction, deleted
 * earlier or by a compensating delete not written yet: `length` code units from `client` at
 * `clock`, with `at` tokens of the unit before them. A logged character whose neighbour is among
 * them stood there.
 */
export interface GoneRun {
  readonly client: number;
  readonly clock: number;
  readonly length: number;
  readonly at: number;
}

/**
 * The replacer's characters the page's logged deletes in a unit explain, aligned once every
 * visible character is: a logged character stands where its neighbours put it among the unit's
 * characters, or anywhere in the run of characters equal to it there, which no reader can tell
 * apart. It explains one live character the replacer inserted that the first alignment left
 * over, between the counterparts of the nearest matched characters on either side, and that
 * character is deleted by its id (case 8). A character the update kept explains nothing (case
 * 7), and a copy that already lacks the logged character leaves nothing over to explain. Answers
 * each explained character with the logged one that explains it and its index in `target`.
 * `gone` places a logged character whose neighbours both left the unit before the transaction.
 */
export function explainLogged<Logged extends LoggedPlace>(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  replacer: number | undefined,
  logged: readonly Logged[],
  gone: readonly GoneRun[] = []
): { readonly logged: Logged; readonly at: number; readonly range: ItemRange }[] {
  if (logged.length === 0 || replacer === undefined) return [];
  const count = unit.length;
  const index = new Map(
    unit.map(({ client, clock }, at): [string, number] => [`${client}:${clock}`, at])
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
    .flatMap((character, order) => {
      const gap = gapOf(character, index, count, gone);
      return gap === undefined ? [] : [{ character, gap, order }];
    })
    .sort((a, b) => a.gap - b.gap || a.order - b.order);
  const explained: { logged: Logged; at: number; range: ItemRange }[] = [];
  for (const { character, gap } of placed) {
    let low = gap;
    let high = gap;
    while (low > 0 && unit[low - 1].key === character.content) low--;
    while (high < count && unit[high].key === character.content) high++;
    for (let at = before[low] + 1; at < after[high]; at++) {
      const token = target[at];
      if (used[at] === 1 || !token.live || !token.fresh || token.client !== replacer) continue;
      if (token.key !== character.content) continue;
      used[at] = 1;
      const range = { id: { client: token.client, clock: token.clock }, length: token.length };
      explained.push({ at, logged: character, range });
      break;
    }
  }
  return explained;
}

/**
 * The gap among a unit's characters, `index` by id, where a logged character stood: after the
 * neighbour before it, or before the one after it, or at the unit's start or end where it stood
 * there; where neither neighbour is a character of the unit any longer, where `gone` puts the one
 * before it, or else the one after it. Undefined where `gone` holds neither.
 */
function gapOf(
  character: LoggedPlace,
  index: ReadonlyMap<string, number>,
  count: number,
  gone: readonly GoneRun[]
): number | undefined {
  const { before, after } = character;
  const left = before === null ? undefined : index.get(`${before.client}:${before.clock}`);
  if (left !== undefined) return left + 1;
  const right = after === null ? undefined : index.get(`${after.client}:${after.clock}`);
  if (right !== undefined) return right;
  if (before === null) return 0;
  if (after === null) return count;
  return goneAt(gone, before) ?? goneAt(gone, after);
}

/** How many tokens of the unit stand before `id`, where `gone` holds it. */
function goneAt(gone: readonly GoneRun[], { client, clock }: ItemId): number | undefined {
  for (const run of gone) {
    if (run.client === client && clock >= run.clock && clock < run.clock + run.length)
      return run.at;
  }
  return undefined;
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
 * characters of other clients than the page's; then the page's own characters matched with the
 * lowest clocks; then the fewest characters matched to a wildcard; then the replacer's
 * characters matched with the lowest clocks. Among equal alignments it matches each character as
 * early in the unit as it can. Answers, for each unit token, the index of the target token it is
 * matched to, or -1. It computes every cell of the table: the planner hands it an element whose
 * `(unit.length + 1) * (target.length + 1)` entries are within `ALIGNMENT_BOUND`.
 */
export function alignTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined
): Int32Array {
  const { length: m } = unit;
  const { length: n } = target;
  return alignBand(unit, target, replacer, -m, n, m * n).matches;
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
  for (let width = Math.max(FIRST_BAND, Math.abs(skew)); ; width *= 2) {
    const low = Math.ceil((skew - width) / 2);
    const high = Math.floor((skew + width) / 2);
    const cells = bandCells(m, n, low, high);
    if (computed + cells > limit) return undefined;
    computed += cells;
    const { matches, unmatched } = alignBand(unit, target, replacer, low, high, cells);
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
  const owns = new Float64Array(span);
  const wilds = new Float64Array(span);
  const copies = new Float64Array(span);
  // Each row's moves, from its first cell on the diagonals to its last, after the row before's.
  const moves = new Uint8Array(cells);
  let at = 0;
  for (let i = 1; i <= m; i++) {
    const token = unit[i - 1];
    const first = Math.max(1, i + low);
    const last = Math.min(n, i + high);
    let k = first - i - low;
    // The LEFT neighbour is the cell this row scored last, and the DIAGONAL one is the score the
    // cell before read as its UP neighbour, so each cell reads the arrays once.
    let leftCount = k > 0 ? counts[k - 1] : -1;
    let leftOwn = k > 0 ? owns[k - 1] : 0;
    let leftWild = k > 0 ? wilds[k - 1] : 0;
    let leftCopy = k > 0 ? copies[k - 1] : 0;
    let diagCount = counts[k];
    let diagOwn = owns[k];
    let diagWild = wilds[k];
    let diagCopy = copies[k];
    for (let j = first; j <= last; j++, k++) {
      // A count of -1 is no neighbour yet: every cell on the diagonals outscores it.
      let move = 0;
      let count = -1;
      let own = 0;
      let wild = 0;
      let copy = 0;
      let upCount = -1;
      let upOwn = 0;
      let upWild = 0;
      let upCopy = 0;
      if (k + 1 < span) {
        move = UP;
        count = upCount = counts[k + 1];
        own = upOwn = owns[k + 1];
        wild = upWild = wilds[k + 1];
        copy = upCopy = copies[k + 1];
      }
      if (k > 0 && outscores(leftCount, leftOwn, leftWild, leftCopy, count, own, wild, copy)) {
        move = LEFT;
        count = leftCount;
        own = leftOwn;
        wild = leftWild;
        copy = leftCopy;
      }
      const matched = target[j - 1];
      const wildcard = matched.key === WILDCARD;
      if (wildcard || matched.key === token.key) {
        const c = diagCount + (token.own ? SCALE : SCALE + 1);
        const w = diagOwn + (token.own ? token.clock : 0);
        const x = diagWild + (wildcard ? 1 : 0);
        const p = diagCopy + (matched.fresh && matched.client === replacer ? matched.clock : 0);
        if (outscores(c, w, x, p, count, own, wild, copy)) {
          move = DIAGONAL;
          count = c;
          own = w;
          wild = x;
          copy = p;
        }
      }
      counts[k] = leftCount = count;
      owns[k] = leftOwn = own;
      wilds[k] = leftWild = wild;
      copies[k] = leftCopy = copy;
      diagCount = upCount;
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
 * Whether the score (matched count and its matches of other clients, as `SCALE` folds them; sum
 * of own clocks; matched to a wildcard; sum of the replacer's clocks) beats the second: more
 * matched, then more of other clients, then lower own clocks, then fewer matched to a wildcard,
 * then lower clocks of the replacer. The count decides first, strictly: no preference chooses a
 * path with fewer matches, which is what makes `alignTokensBanded` exact. A wildcard is a
 * collected character whose content is gone: an equal character that is still there is the
 * better counterpart, or a run typed after it is placed at the gone character instead of after
 * the one that stands.
 */
function outscores(
  count: number,
  own: number,
  wild: number,
  copy: number,
  bestCount: number,
  bestOwn: number,
  bestWild: number,
  bestCopy: number
): boolean {
  if (count !== bestCount) return count > bestCount;
  if (own !== bestOwn) return own < bestOwn;
  if (wild !== bestWild) return wild < bestWild;
  return copy < bestCopy;
}
