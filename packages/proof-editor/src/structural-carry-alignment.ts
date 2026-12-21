/**
 * The token alignment of the structural carry (./structural-carry.ts): a replaced unit's
 * characters as they stood before the transaction, aligned with its target's after it, and the
 * replacer's characters the page's logged deletes in the unit explain. An element whose whole
 * table is within the size bound is aligned by the whole table; one above it by a band of the
 * table's diagonals (`alignTokensBanded`), widened until it holds the whole table's best
 * alignment, so that both give the same matches. It reads no Yjs document: the planner hands it
 * the tokens it read.
 */

import { type ItemId, type ItemRange, itemKey } from "./item-ranges";
import { type LoggedPlace, ownGap, unmatchedSpan } from "./structural-carry-place";
import type { Member, Refusal, UnitOrder } from "./structural-carry-types";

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

/** Whether `key` is one whose content is gone: a collected character's or a collected child's. */
function contentGone(key: string): boolean {
  return key === WILDCARD || key === COLLECTED;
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
function wroteLook(token: UnitToken): string | undefined {
  return token.wroteMarks ?? token.marks;
}

/** `token`'s look as its writer wrote it: a copy token's as the copy wrote it. */
function copyLook(token: TargetToken): string | undefined {
  return token.copyMarks ?? token.marks;
}

/**
 * The look the alignment pairs `token` by: as its writer wrote it, or its live look where nothing
 * readable tells the copy's (`TargetToken.known`), whose known keys alone would read as a look.
 */
function pairingLook(token: TargetToken): string | undefined {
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
   * that reuses the header paragraph: its letters leave the copy, so the logged deletes there come
   * back, as at `main`, and no node reads absent that is not.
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
 * The replacer's characters the page's logged deletes in a unit explain, aligned once every
 * visible character is. Three rules place a logged character in the copy, each deciding what the
 * ones before it leave: the copy's one embedding into the replaced element's `members`
 * (`placeByEmbedding`), the copy's order in the logged character's window (`orderPairs`), and the
 * count of equal candidates in that window. Without `members`, the count rule alone decides. A
 * character the update kept explains nothing (case 7), and a copy that already lacks the logged
 * character leaves nothing over to explain. Answers each explained character with the logged one
 * that explains it and its index in `target`, and puts in `refused`, where given, each placed
 * logged character that explains nothing, with the rule that refused it. `held` answers, for a
 * client, the highest clock of it the replacer is shown to have held when she copied, or -1.
 *
 * A logged character the embedding leaves has a window only where its place is certain: at the
 * gap its own item gives it where Yjs origins order every token between its neighbours against
 * that item (`ownGap`), or between its two neighbours where no token between them has a
 * counterpart in the target (`unmatchedSpan`). One whose place is not certain explains nothing
 * and comes back, as at `main`. Nor has one a character around whose place equals it (`around`).
 * Its window is the target between the counterparts of the nearest matched characters on either
 * side of its place.
 *
 * The count rule explains one live character the replacer inserted that the first alignment left
 * over, equal to the logged one in content and marks, in its window, and that character is
 * deleted by its id (case 8). A character the replacer wrote into its copy afterwards (`later`)
 * is never the copy of a logged one, so it is no candidate. A candidate's marks are compared,
 * exactly, as the copy wrote them (`TargetToken.copyMarks`). It explains nothing where the
 * window's candidates number otherwise than the logged characters sharing it (`count`), where
 * an equal token of the replacer's there has a look the copy wrote that is not known (`look`), or
 * where a bound of the window is a matched character in the content and look of a logged one that
 * an equal character around its place refused, and past that bound the copy holds a letter of the
 * window's content and look and, beyond it, a letter of the bound's content (`bound`): the
 * alignment may have paired the bound with the logged one's copy while its own copy stands beyond,
 * so the window can lie between the wrong counterparts and miss the logged letter's copy.
 * Where a window's one candidate and the equal letter the alignment matched at the window's bound
 * beside it wear each other's look as the copy wrote it, live, the replacer's later typing
 * swapped their looks by place (`swappedBound`): the one whose live look is the logged one is
 * deleted, so each look stays where it stands, and the candidate becomes the kept letter's
 * counterpart in `matches`.
 *
 * Every placement of a logged character, the embedding, the order rule, the count rule and the
 * swapped pair, rests on causal delivery: each reads the copy against the page's element as it
 * holds it, and the count rule, which checks no evidence of what the replacer held, decides alone
 * wherever no `members` are built. A replacement delivered before an update it was built on
 * brings the copy without that update, and any of them can then delete a letter of another
 * writer, the replacer's included: no rule sees a letter the page never received.
 */
export function explainLogged<Logged extends LoggedPlace>(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  replacer: number,
  logged: readonly Logged[],
  order: UnitOrder,
  members: readonly Member[] | undefined,
  held: (client: number) => number,
  refused?: Refusal[]
): { readonly logged: Logged; readonly at: number; readonly range: ItemRange }[] {
  if (logged.length === 0) return [];
  const count = unit.length;
  const index = new Map(unit.map((token, at): [string, number] => [itemKey(token), at]));
  const used = new Uint8Array(target.length);
  for (const matched of matches) if (matched >= 0) used[matched] = 1;
  const explained: { logged: Logged; at: number; range: ItemRange }[] = [];
  const explain = (character: Logged, at: number) => {
    const token = target[at];
    used[at] = 1;
    const range = { id: { client: token.client, clock: token.clock }, length: token.length };
    explained.push({ at, logged: character, range });
  };
  const placedIn = new Map<string, number>();
  let rest = logged;
  let pairByOrder: ((window: LoggedWindow<Logged>) => OrderAnswer) | undefined;
  if (members !== undefined) {
    rest = placeByEmbedding(unit, target, matches, replacer, logged, members, explain);
    const memberAt = new Map(members.map((member, at): [string, number] => [itemKey(member), at]));
    const loggedIds = new Set(logged.map(({ id }) => itemKey(id)));
    pairByOrder = (window) =>
      orderPairs(window, members, memberAt, loggedIds, placedIn, unit, target, replacer, held);
  }
  // For each gap between unit characters, the nearest matched character before it, or -1, and the
  // nearest one after it, or `count`.
  const left = new Int32Array(count + 1).fill(-1);
  for (let gap = 1; gap <= count; gap++) {
    left[gap] = matches[gap - 1] >= 0 ? gap - 1 : left[gap - 1];
  }
  const right = new Int32Array(count + 1).fill(count);
  for (let gap = count - 1; gap >= 0; gap--) {
    right[gap] = matches[gap] >= 0 ? gap : right[gap + 1];
  }
  const placed = rest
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
  // character, and the equal character it leaves over may be another's. And so does one equal in
  // content that the alignment paired with a character in other marks: y-prosemirror's diff sets
  // looks by place, so the equal character it leaves over, in the logged look, may be its copy.
  const windows = new Map<string, LoggedWindow<Logged>>();
  // The content and look of each logged character an equal character around its place refused.
  const refusedAround = new Set<string>();
  for (const { character, gap, hi, lo } of placed) {
    const { content, marks } = character;
    const start = Math.max(lo, 0);
    const around = unit.slice(start, hi + 1);
    // An equal letter in other marks that the alignment matched in its own look took no copy of
    // the logged letter: were its look and that copy's swapped by y-prosemirror's diff, deleting
    // the token left in the logged look leaves its look standing at that place, so the document
    // reads the same.
    const uncertain = around.some((token, at) => {
      if (token.key !== content) return false;
      const look = wroteLook(token);
      const matched = matches[start + at];
      return look === marks || (matched >= 0 && pairingLook(target[matched]) !== look);
    });
    if (uncertain) {
      refused?.push({ id: character.id, rule: "around" });
      refusedAround.add(`${content}\n${marks}`);
      continue;
    }
    const from = left[gap] < 0 ? 0 : matches[left[gap]] + 1;
    const to = right[gap] === count ? target.length : matches[right[gap]];
    const id = `${from} ${to} ${content} ${marks}`;
    const window = windows.get(id) ?? {
      content,
      from,
      left: left[gap],
      logged: [],
      marks,
      right: right[gap],
      to,
    };
    window.logged.push(character);
    windows.set(id, window);
    const place = `${from} ${to} ${content}`;
    placedIn.set(place, (placedIn.get(place) ?? 0) + 1);
  }
  for (const window of windows.values()) {
    const { content, from, logged: sharing, marks, to } = window;
    const paired = pairByOrder?.(window);
    if (paired !== undefined) {
      for (const character of sharing) {
        const at = paired === "refused" ? undefined : paired.get(itemKey(character.id));
        if (at === undefined) refused?.push({ id: character.id, rule: "order" });
        else if (target[at].live && used[at] === 0) explain(character, at);
      }
      continue;
    }
    if (uncertainBound(unit, target, matches, used, replacer, window, refusedAround)) {
      for (const { id } of sharing) refused?.push({ id, rule: "bound" });
      continue;
    }
    const candidates: number[] = [];
    let unsure = false;
    for (let at = from; at < to && !unsure; at++) {
      const token = target[at];
      if (used[at] === 1 || !token.live || !inCopy(token, replacer) || token.key !== content) {
        continue;
      }
      // Nothing readable tells its look in the copy: it may copy the logged character whatever its
      // live look, so no token there is certainly the copy.
      unsure = token.known !== undefined;
      if (copyLook(token) === marks) candidates.push(at);
    }
    if (unsure || candidates.length !== sharing.length) {
      const rule = unsure ? "look" : "count";
      for (const { id } of sharing) refused?.push({ id, rule });
      continue;
    }
    if (candidates.length === 1) {
      const [at] = candidates;
      const bound = swappedBound(unit, target, replacer, at, window, matches, marks);
      if (bound !== undefined) {
        matches[bound.token] = at;
        used[at] = 1;
        explain(sharing[0], bound.at);
        continue;
      }
    }
    for (const [rank, at] of candidates.entries()) explain(sharing[rank], at);
  }
  return explained;
}

/**
 * The logged characters placed between the same matched characters, in one content and marks:
 * the target from `from` to `to`, between the counterparts of unit tokens `left` and `right`, -1
 * and the unit's length standing for its start and end.
 */
interface LoggedWindow<Logged extends LoggedPlace> {
  readonly from: number;
  readonly to: number;
  readonly left: number;
  readonly right: number;
  readonly content: string;
  readonly marks: string;
  readonly logged: Logged[];
}

/**
 * What the order rule answers of a window: a pairing by item, a refusal, or undefined where it
 * does not apply.
 */
type OrderAnswer = ReadonlyMap<string, number> | "refused" | undefined;

/**
 * The embedding rule: where the copy embeds into the replaced element's `members` in exactly one
 * way (`uniqueEmbedding`), and that way pairs each of the page's own characters as the alignment
 * does, a logged character whose item is a member is placed by it: it explains the copy token the
 * embedding pairs its item with, and nothing where it pairs it with none or with a token the copy
 * already deleted. A page's own character the embedding pairs otherwise than the alignment, whose
 * matches carry the page's own characters, leaves one of the two wrong: the embedding then
 * decides nothing. Hands `explain` each logged character it explains, and answers the logged
 * characters it does not place.
 */
function placeByEmbedding<Logged extends LoggedPlace>(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  replacer: number,
  logged: readonly Logged[],
  members: readonly Member[],
  explain: (character: Logged, at: number) => void
): readonly Logged[] {
  const embedding = uniqueEmbedding(target, replacer, members);
  if (embedding === undefined) return logged;
  for (const [at, token] of unit.entries()) {
    const paired = token.own ? embedding.get(itemKey(token)) : undefined;
    if (paired !== undefined && paired !== matches[at]) return logged;
  }
  return logged.filter((character) => {
    const at = embedding.get(itemKey(character.id));
    if (at === undefined) return true;
    if (at >= 0 && target[at].live) explain(character, at);
    return false;
  });
}

/**
 * The order rule: y-prosemirror's diff writes a letter typed before a run of letters equal to it
 * after the run, and sets the run's looks by place: the run's first letter takes the typed look,
 * and the typed letter's item that of the run's last. So where a letter of the replacer's own,
 * equal to the logged one, follows an equal letter, or one whose content is gone, among the
 * `members` between `window`'s matched characters, her copy of the logged letter can wear her look
 * and her letter's copy the logged one: the copy's order decides which copies the logged letter,
 * not its looks (`pairsInOrder`). Where the order cannot, and the window holds more copies of that
 * content than logged letters of it, whatever their marks (`placedIn`, by window and content),
 * nothing tells which, and the window's logged letters explain nothing: the rule refuses them.
 * `memberAt` gives each member's index by its item, and `loggedIds` the logged characters' items.
 */
function orderPairs<Logged extends LoggedPlace>(
  window: LoggedWindow<Logged>,
  members: readonly Member[],
  memberAt: ReadonlyMap<string, number>,
  loggedIds: ReadonlySet<string>,
  placedIn: ReadonlyMap<string, number>,
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number,
  held: (client: number) => number
): OrderAnswer {
  const { content, from, to } = window;
  const span = between(members, memberAt, unit, window.left, window.right);
  if (span === undefined) return undefined;
  let hers = false;
  for (let at = span.start + 1; at < span.end && !hers; at++) {
    const member = members[at];
    if (member.client !== replacer || member.key !== content || loggedIds.has(itemKey(member))) {
      continue;
    }
    const previous = members[at - 1];
    hers = previous !== undefined && (previous.key === content || contentGone(previous.key));
  }
  if (!hers) return undefined;
  const range = members.slice(span.start + 1, span.end);
  const paired = pairsInOrder(target, replacer, held, range, from, to, content);
  if (paired !== undefined) return paired;
  let equal = 0;
  for (let at = from; at < to; at++) {
    const token = target[at];
    if (token.live && inCopy(token, replacer) && token.key === content) equal++;
  }
  return equal > (placedIn.get(`${from} ${to} ${content}`) ?? 0) ? "refused" : undefined;
}

/**
 * Whether a bound of `window` is a matched unit character in the content and look of a logged one
 * that an equal character around its place refused (`refusedAround`, content and look joined by
 * a line feed), and the copy holds, past that bound's counterpart and before the next matched
 * character's on that side, an unmatched letter of the window's content and look followed by an
 * unmatched letter of the bound's content in any look. The alignment may then have paired the
 * bound with a logged character's copy while its own copy, given another look by place by a third
 * writer's diff, stands beyond: the window then misses the logged letter's copy, and its one
 * candidate can be a letter that copies none.
 */
export function uncertainBound(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  matches: Int32Array,
  used: Uint8Array,
  replacer: number,
  window: {
    readonly left: number;
    readonly right: number;
    readonly from: number;
    readonly to: number;
    readonly content: string;
    readonly marks: string;
  },
  refusedAround: ReadonlySet<string>
): boolean {
  const unmatched = (at: number, key: string) => {
    const token = target[at];
    return used[at] === 0 && token.live && inCopy(token, replacer) && token.key === key;
  };
  const passed = (bound: number, start: number, end: number, step: 1 | -1) => {
    const kept = unit[bound];
    if (kept === undefined || !refusedAround.has(`${kept.key}\n${wroteLook(kept)}`)) return false;
    let candidate = false;
    for (let at = start; at !== end; at += step) {
      if (unmatched(at, window.content) && copyLook(target[at]) === window.marks) candidate = true;
      else if (candidate && unmatched(at, kept.key)) return true;
    }
    return false;
  };
  let next = target.length;
  for (let k = window.right + 1; k < unit.length; k++) {
    if (matches[k] >= 0) {
      next = matches[k];
      break;
    }
  }
  let previous = -1;
  for (let k = window.left - 1; k >= 0; k--) {
    if (matches[k] >= 0) {
      previous = matches[k];
      break;
    }
  }
  return (
    passed(window.right, window.to + 1, next, 1) ||
    passed(window.left, window.from - 2, previous, -1)
  );
}

/**
 * The unit token matched at a bound of `window` right beside its one candidate `at`, and that
 * bound's target index, where the replacer's later typing swapped the two letters' looks by place:
 * a letter typed beside equal ones has y-prosemirror's diff set the run's looks by place, so her
 * copy of the logged letter can wear the kept one's look, and her copy of the kept one the logged
 * look. Deleting the bound instead keeps every look where the document shows it. The swap must
 * be proven, and nothing else may explain the crossed looks:
 * - both are copies, live and of her copy, not letters she typed after it (`later`), so no letter
 *   of her own typing is deleted;
 * - the candidate's copy look is the logged look, the bound's is the kept unit letter's, and
 *   their live looks are exactly crossed;
 * - they stand side by side, equal in content, and are the only copies in their run of letters of
 *   that content;
 * - no live format item of another writer sets either live look (`TargetToken.foreign`), one
 *   added in this transaction or one that stood before it, as in an element a promotion rewrote in
 *   place: their live looks come from the replacer's format items alone.
 * The kept letter is a unit token, so it was live in the page's unit. A format item this
 * transaction deleted over either is not refused: 1262's swap needs the deletes her own diff makes
 * of her copy's format items in the frame that writes it, and the page cannot tell them from
 * another writer's. Since that writer could only delete, and deletes alone cross no two looks,
 * only such deletes together with her own diff could fool this. Undefined otherwise.
 */
function swappedBound(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number,
  at: number,
  window: { readonly left: number; readonly right: number },
  matches: Int32Array,
  marks: string
): { readonly token: number; readonly at: number } | undefined {
  const copy = (token: TargetToken) =>
    token.live &&
    inCopy(token, replacer) &&
    token.copyMarks !== undefined &&
    token.known === undefined &&
    token.foreign !== true;
  const candidate = target[at];
  if (!copy(candidate) || candidate.copyMarks !== marks) return undefined;
  for (const token of [window.left, window.right]) {
    if (token < 0 || token >= unit.length) continue;
    const bound = matches[token];
    if (bound !== at - 1 && bound !== at + 1) continue;
    const kept = target[bound];
    if (!copy(kept) || kept.key !== candidate.key || unit[token].key !== candidate.key) continue;
    if (kept.copyMarks !== wroteLook(unit[token]) || kept.copyMarks === marks) continue;
    if (kept.marks !== candidate.copyMarks || candidate.marks !== kept.copyMarks) continue;
    let start = Math.min(at, bound);
    while (start > 0 && target[start - 1].key === candidate.key) start--;
    let copies = 0;
    for (let each = start; each < target.length && target[each].key === candidate.key; each++) {
      const other = target[each];
      if (other.live && inCopy(other, replacer)) copies++;
    }
    if (copies === 2) return { at: bound, token };
  }
  return undefined;
}

/**
 * Where the members between unit tokens `left` and `right` lie: after index `start` and before
 * `end`, -1 and the unit's length standing for its start and end. Undefined where either token is
 * no member.
 */
function between(
  members: readonly Member[],
  memberAt: ReadonlyMap<string, number>,
  unit: readonly UnitToken[],
  left: number,
  right: number
): { readonly start: number; readonly end: number } | undefined {
  const start = left < 0 ? -1 : memberAt.get(itemKey(unit[left]));
  const end = right >= unit.length ? members.length : memberAt.get(itemKey(unit[right]));
  if (start === undefined || end === undefined || end <= start) return undefined;
  return { end, start };
}

/**
 * Each member of `range` with content `content`, by its id, paired in order with the copy's
 * tokens of `target` from `from` to `to` that hold it: the replacer's fresh tokens that are not
 * `later`, live or ghosts, the copy keeping the order of what it copied. Undefined where the
 * order does not decide: the two counts differ, since the copy lacks a member or holds what the
 * range does not, or a member or a copy token is a wildcard, which may hold that content. Also
 * where an equal member is uncertain in the replacer's view: one deleted earlier that the page's
 * log does not hold (`Member.unlogged`), which she may have deleted before she copied, or another
 * writer's that she is not shown to have held (`held`). Such a member and a copy token of a letter
 * the page never received, a third writer's she saw, would balance the counts and shift every
 * pairing after them. With every equal member one she held and kept, a token of such a letter
 * leaves the copy one over. With updates out of causal order, as when a replacement arrives
 * before an update it was built on, this order rule can delete a letter of another writer, the
 * replacer's included, as can every other placement of a logged character: the embedding
 * (`uniqueEmbedding`), the window's count rule and the swapped pair (`swappedBound`).
 */
function pairsInOrder(
  target: readonly TargetToken[],
  replacer: number,
  held: (client: number) => number,
  range: readonly Member[],
  from: number,
  to: number,
  content: string
): ReadonlyMap<string, number> | undefined {
  const equal: Member[] = [];
  for (const member of range) {
    if (contentGone(member.key)) return undefined;
    if (member.key !== content) continue;
    if (member.unlogged === true) return undefined;
    if (member.client !== replacer && member.clock > held(member.client)) return undefined;
    equal.push(member);
  }
  const copy: number[] = [];
  for (let at = from; at < to; at++) {
    const token = target[at];
    if (!inCopy(token, replacer)) continue;
    if (token.key === WILDCARD) return undefined;
    if (token.key === content) copy.push(at);
  }
  if (copy.length !== equal.length) return undefined;
  return new Map(equal.map((member, rank): [string, number] => [itemKey(member), copy[rank]]));
}

/**
 * Whether `token`'s marks as the copy wrote them (`TargetToken.copyMarks`) equal `marks`, every
 * format key holding the same value but those `unknown` names and those not `TargetToken.known`.
 * Undefined `marks` match any. `read` parses a marks string, as often as the caller lets it.
 */
function sameLook(
  token: TargetToken,
  marks: string | undefined,
  unknown: readonly string[] | undefined,
  read: (marks: string) => Readonly<Record<string, unknown>>
): boolean {
  if (marks === undefined) return true;
  const copied = copyLook(token) ?? "{}";
  const { known } = token;
  if (unknown === undefined && known === undefined) return copied === marks;
  const ours = read(copied);
  const theirs = read(marks);
  for (const name of new Set([...Object.keys(ours), ...Object.keys(theirs)])) {
    if (unknown?.includes(name) === true || known?.includes(name) === false) continue;
    if (JSON.stringify(ours[name]) !== JSON.stringify(theirs[name])) return false;
  }
  return true;
}

/**
 * The indexes in `target` of the replacer's copy (`inCopy`), in order, or undefined where its
 * table against `members` members, a row and a column more, would pass `ALIGNMENT_BOUND`.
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

/**
 * Where the copy, the replacer's fresh tokens of `target` that are not `later`, in order, embeds
 * into the replaced element's `members` in exactly one way: each copy token paired, in order, with
 * a member of equal content whose look `sameLook` matches, any member free to pair with none.
 * Answers each member's paired target index, or -1, by its id. Undefined where the copy embeds in
 * no way or in more than one, or where its table would pass `ALIGNMENT_BOUND`.
 * Unknown keys only add ways, so one way alone stays a proof. A wildcard never pairs, so it is
 * never what makes a way the only one: a copy character may pair with none where a wildcard
 * stands after the members its earlier tokens took, since it may copy what the wildcard held, and
 * so may a token no member could pair with, which may copy a letter the page never had. With
 * updates out of causal order, as when a replacement arrives before an update it was built on,
 * the embedding can delete a letter of another writer, the replacer's included, as can every
 * other placement of a logged character: the order rule (`pairsInOrder`), the window's count rule
 * and the swapped pair (`swappedBound`).
 */
function uniqueEmbedding(
  target: readonly TargetToken[],
  replacer: number,
  members: readonly Member[]
): ReadonlyMap<string, number> | undefined {
  const copy = copyIndexes(target, replacer, members.length);
  if (copy === undefined) return undefined;
  const parsed = new Map<string, Readonly<Record<string, unknown>>>();
  const read = (marks: string) => {
    let value = parsed.get(marks);
    if (value === undefined) {
      value = JSON.parse(marks) as Record<string, unknown>;
      parsed.set(marks, value);
    }
    return value;
  };
  const n = copy.length;
  const m = members.length;
  const width = m + 1;
  const pairs = (i: number, j: number): boolean => {
    const token = target[copy[i]];
    const member = members[j];
    if (contentGone(member.key) || token.key === WILDCARD) return false;
    if (isInlineKey(token.key) || isInlineKey(member.key)) return token.key === member.key;
    return token.key === member.key && sameLook(token, member.marks, member.unknown, read);
  };
  // For each place after `L` members, as `L + 1`: whether a wildcard stands later, one that held
  // characters, and one that may have held an inline node.
  const characterLater = new Uint8Array(width);
  const nodeLater = new Uint8Array(width);
  for (let j = m - 1; j >= 0; j--) {
    characterLater[j] = characterLater[j + 1] | (contentGone(members[j].key) ? 1 : 0);
    nodeLater[j] = nodeLater[j + 1] | (members[j].key === COLLECTED ? 1 : 0);
  }
  const unpaired = new Uint8Array(n);
  for (let i = 0; i < n; i++) {
    let partner = false;
    for (let j = 0; j < m && !partner; j++) partner = pairs(i, j);
    unpaired[i] = partner ? 0 : 1;
  }
  const free = (i: number, place: number): boolean =>
    unpaired[i] === 1 ||
    (isInlineKey(target[copy[i]].key) ? nodeLater[place] === 1 : characterLater[place] === 1);
  // ways[i * width + place]: in how many ways, counted up to two, the copy's tokens from i on
  // embed into the members after the first `place`.
  const ways = new Uint8Array((n + 1) * width);
  for (let place = 0; place < width; place++) ways[n * width + place] = 1;
  for (let i = n - 1; i >= 0; i--) {
    let later = 0;
    for (let place = m; place >= 0; place--) {
      if (place < m && pairs(i, place))
        later = Math.min(2, later + ways[(i + 1) * width + place + 1]);
      const skipped = free(i, place) ? ways[(i + 1) * width + place] : 0;
      ways[i * width + place] = Math.min(2, skipped + later);
    }
  }
  if (ways[0] !== 1) return undefined;
  const embedding = new Map<string, number>(members.map((member) => [itemKey(member), -1]));
  let place = 0;
  for (let i = 0; i < n; i++) {
    if (free(i, place) && ways[(i + 1) * width + place] === 1) continue;
    let j = place;
    while (!(pairs(i, j) && ways[(i + 1) * width + j + 1] === 1)) j++;
    embedding.set(itemKey(members[j]), copy[i]);
    place = j + 1;
  }
  return embedding;
}

/**
 * For each token of the copy (`copyIndexes`), by its target index, the indexes of the `members` it
 * may copy, in ascending order: each member of equal content, whatever its look, since an edit can
 * write a letter again in another look. Any copy token may also copy a letter the page never had.
 * Where `frameDeleted` is given, a collected copy token may copy a character member it names, what
 * the frame itself deleted. Undefined where the copy and the members would pass `ALIGNMENT_BOUND`.
 */
export function copyOptions(
  target: readonly TargetToken[],
  replacer: number,
  members: readonly Member[],
  frameDeleted?: (id: ItemId) => boolean
): ReadonlyMap<number, readonly number[]> | undefined {
  const copy = copyIndexes(target, replacer, members.length);
  if (copy === undefined) return undefined;
  const options = new Map<number, readonly number[]>();
  for (const at of copy) {
    const { key } = target[at];
    const places: number[] = [];
    for (const [j, member] of members.entries()) {
      const copies =
        key === WILDCARD
          ? frameDeleted !== undefined &&
            !isInlineKey(member.key) &&
            member.key !== COLLECTED &&
            frameDeleted(member)
          : !contentGone(member.key) && key === member.key;
      if (copies) places.push(j);
    }
    options.set(at, places);
  }
  return options;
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
