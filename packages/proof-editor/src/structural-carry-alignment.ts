/**
 * The token alignment of the structural carry (./structural-carry.ts, section "The boundary and
 * the alignment" of its plan): a replaced unit's characters as they stood before the transaction,
 * aligned with its target's after it, and the replacer's characters the page's logged deletes in
 * the unit explain. An element whose whole table is above the size bound has its common prefix
 * and suffix trimmed first, as diff libraries do, and only the middle between them is aligned by
 * the table; within the bound the table aligns the whole element, so the trim changes no result
 * there. It reads no Yjs document: the planner hands it the tokens it read.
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
 * is past it. The planner aligns an element within the bound whole, untrimmed. Past it, the
 * planner trims the common prefix and suffix (`trimTokens`) and holds the middle's table to the
 * same bound; it allocates no table for an element whose middle needs a larger one: that element
 * takes the fallback, whose matches are the trimmed pairs alone, which keeps one alignment short
 * and the apply of an update clear of a failed allocation.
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
 * The replacer's characters the page's logged deletes in a unit explain, aligned once every
 * visible character is: a logged character stands where its neighbours put it among the unit's
 * characters, or anywhere in the run of characters equal to it there, which no reader can tell
 * apart. It explains one live character the replacer inserted that the first alignment left
 * over, between the counterparts of the nearest matched characters on either side, and that
 * character is deleted by its id (case 8). A character the update kept explains nothing (case
 * 7), and a copy that already lacks the logged character leaves nothing over to explain.
 */
export function explainLogged(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  replacer: number | undefined,
  logged: readonly LoggedPlace[]
): ItemRange[] {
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
      const gap = gapOf(character, index, count);
      return gap === undefined ? [] : [{ character, gap, order }];
    })
    .sort((a, b) => a.gap - b.gap || a.order - b.order);
  const explained: ItemRange[] = [];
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
      explained.push({ id: { client: token.client, clock: token.clock }, length: token.length });
      break;
    }
  }
  return explained;
}

/**
 * The gap among a unit's characters, `index` by id, where a logged character stood: after the
 * neighbour before it, or before the one after it, or at the unit's start or end where it stood
 * there. Undefined where neither neighbour is in the unit any longer.
 */
function gapOf(
  character: LoggedPlace,
  index: ReadonlyMap<string, number>,
  count: number
): number | undefined {
  const { before, after } = character;
  const left = before === null ? undefined : index.get(`${before.client}:${before.clock}`);
  if (left !== undefined) return left + 1;
  const right = after === null ? undefined : index.get(`${after.client}:${after.clock}`);
  if (right !== undefined) return right;
  if (before === null) return 0;
  return after === null ? count : undefined;
}

/**
 * How many tokens `unit` and `target` share at their start, and then at their end, by content, a
 * wildcard matching any key: the common prefix pairs unit token i with target token i, and the
 * common suffix pairs them counted from the ends. Neither ends inside a run of one repeated key
 * that goes on into the middle on either side: each backs off to the start of that run, so that
 * the alignment's own preference rules, not the trim, choose which of those equal characters
 * match (case 1, a third writer's duplicate character, at the trim's edge). The planner trims
 * only an element whose whole table is above `ALIGNMENT_BOUND`: it counts these pairs as matches
 * and aligns only the middle between them, the part the size bound then applies to.
 */
export function trimTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[]
): { readonly prefix: number; readonly suffix: number } {
  const shorter = Math.min(unit.length, target.length);
  let prefix = 0;
  while (prefix < shorter && matchable(unit[prefix], target[prefix])) prefix++;
  // Back off while the prefix's last run goes on into the middle: the unit token after it has its
  // key, or the target token after it can be matched with it.
  while (prefix > 0) {
    const edge = unit[prefix - 1];
    const goesOn =
      (prefix < unit.length && unit[prefix].key === edge.key) ||
      (prefix < target.length && matchable(edge, target[prefix]));
    if (!goesOn) break;
    while (prefix > 0 && unit[prefix - 1].key === edge.key) prefix--;
  }
  let suffix = 0;
  while (
    suffix < shorter - prefix &&
    matchable(unit[unit.length - 1 - suffix], target[target.length - 1 - suffix])
  ) {
    suffix++;
  }
  // The same for the suffix's first run, against the tokens before it that are in the middle.
  while (suffix > 0) {
    const edge = unit[unit.length - suffix];
    const unitBefore = unit.length - suffix - 1;
    const targetBefore = target.length - suffix - 1;
    const goesOn =
      (unitBefore >= prefix && unit[unitBefore].key === edge.key) ||
      (targetBefore >= prefix && matchable(edge, target[targetBefore]));
    if (!goesOn) break;
    while (suffix > 0 && unit[unit.length - suffix].key === edge.key) suffix--;
  }
  return { prefix, suffix };
}

/** Whether a unit token and a target token can be matched: equal keys, or a wildcard target. */
function matchable(token: UnitToken, matched: TargetToken): boolean {
  return matched.key === WILDCARD || matched.key === token.key;
}

/** Which of the three moves a cell of the alignment took. */
const UP = 1;
const LEFT = 2;
const DIAGONAL = 3;

/**
 * The longest common subsequence of `unit` and `target` by content, a wildcard matching any
 * character, scored in this order: the most matched characters; then the most matched
 * characters of other clients than the page's; then the page's own characters matched with the
 * lowest clocks; then the replacer's characters matched with the lowest clocks. Among equal
 * alignments it matches each character as early in the unit as it can. Answers, for each unit
 * token, the index of the target token it is matched to, or -1. Its table holds
 * `(unit.length + 1) * (target.length + 1)` entries: the planner hands it a whole element within
 * `ALIGNMENT_BOUND`, or above it the middle `trimTokens` leaves, and holds that table to the bound.
 */
export function alignTokens(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined
): Int32Array {
  const width = target.length + 1;
  const moves = new Uint8Array((unit.length + 1) * width);
  const row = () => ({
    copy: new Float64Array(width),
    count: new Float64Array(width),
    others: new Float64Array(width),
    own: new Float64Array(width),
  });
  let previous = row();
  let current = row();
  for (let i = 1; i <= unit.length; i++) {
    const token = unit[i - 1];
    current.count[0] = 0;
    current.others[0] = 0;
    current.own[0] = 0;
    current.copy[0] = 0;
    for (let j = 1; j <= target.length; j++) {
      let move = UP;
      let count = previous.count[j];
      let others = previous.others[j];
      let own = previous.own[j];
      let copy = previous.copy[j];
      if (
        outscores(
          current.count[j - 1],
          current.others[j - 1],
          current.own[j - 1],
          current.copy[j - 1],
          count,
          others,
          own,
          copy
        )
      ) {
        move = LEFT;
        count = current.count[j - 1];
        others = current.others[j - 1];
        own = current.own[j - 1];
        copy = current.copy[j - 1];
      }
      const matched = target[j - 1];
      if (matchable(token, matched)) {
        const c = previous.count[j - 1] + 1;
        const o = previous.others[j - 1] + (token.own ? 0 : 1);
        const w = previous.own[j - 1] + (token.own ? token.clock : 0);
        const p =
          previous.copy[j - 1] + (matched.fresh && matched.client === replacer ? matched.clock : 0);
        if (outscores(c, o, w, p, count, others, own, copy)) {
          move = DIAGONAL;
          count = c;
          others = o;
          own = w;
          copy = p;
        }
      }
      current.count[j] = count;
      current.others[j] = others;
      current.own[j] = own;
      current.copy[j] = copy;
      moves[i * width + j] = move;
    }
    [previous, current] = [current, previous];
  }
  const matches = new Int32Array(unit.length).fill(-1);
  for (let i = unit.length, j = target.length; i > 0 && j > 0; ) {
    const move = moves[i * width + j];
    if (move === DIAGONAL) {
      matches[i - 1] = j - 1;
      i--;
      j--;
    } else if (move === UP) {
      i--;
    } else {
      j--;
    }
  }
  return matches;
}

/**
 * Whether the score (matched, of other clients, sum of own clocks, sum of the replacer's clocks)
 * beats the second: more matched, then more of other clients, then lower own clocks, then lower
 * clocks of the replacer.
 */
function outscores(
  count: number,
  others: number,
  own: number,
  copy: number,
  bestCount: number,
  bestOthers: number,
  bestOwn: number,
  bestCopy: number
): boolean {
  if (count !== bestCount) return count > bestCount;
  if (others !== bestOthers) return others > bestOthers;
  if (own !== bestOwn) return own < bestOwn;
  return copy < bestCopy;
}
