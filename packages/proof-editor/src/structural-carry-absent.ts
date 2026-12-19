/**
 * The page's own inline nodes a replacer's copy cannot hold, read from the replaced element's
 * members, for the carry of structural edits (./structural-carry.ts): the planner leaves each one
 * out of the alignment (`absentNodes`).
 */

import {
  COLLECTED,
  copyIndexes,
  isInlineKey,
  type TargetToken,
  WILDCARD,
} from "./structural-carry-alignment";
import type { UnitCharacter } from "./structural-carry-read";
import type { Member } from "./structural-carry-types";

/** The name of the inline node whose key is `key`, `<name attributes>`. */
function nodeName(key: string): string {
  return key.slice(1, key.indexOf(" "));
}

/**
 * Whether `token`, a unit's, is one `absentNodes` may read absent, which the planner then leaves
 * out of the alignment: an inline node of the page's own.
 */
export function absentCandidate({ node, own }: UnitCharacter): boolean {
  return own && node.kind === "element";
}

/**
 * The members at `asked`, the page's own inline nodes, that the copy cannot hold and that every
 * way of the copy into `members` leaves one place, by member index, each with that place: the
 * target index of the copy token it goes right after, or -1 for the copy's start. A member some
 * way holds, or the ways leave more than one place, is not in it. A way pairs the copy, the
 * replacer's fresh tokens that are not `later`, in order, with members that can hold them: a
 * character member a copy character of its content, an inline member a copy inline node of its
 * name, a wildcard one copy character, and a child Yjs collected whole (`COLLECTED`), which may
 * have been several texts and inline nodes, any run of copy tokens; a member may hold none. A copy
 * wildcard, which may have been a format item, and a copy token no member can hold, which may copy
 * a letter the page never had, may stand anywhere. Looks and attributes are not compared, and a
 * collected child holds anything, so that a member the copy may hold never reads as one it cannot.
 * Empty where the copy has no way into the members, or where its table would pass
 * `ALIGNMENT_BOUND`. A copy token the page cannot prove the replacing frame wrote in one copy
 * run (`TargetToken.copyRun`) may stand anywhere too, as one she typed after her copy would, but
 * only once the copy has a way with every token held: freeing a token only adds ways, which may
 * withdraw an absence the other ways show, and must not show one where they find no way at all.
 *
 * A proven copy token copies an item of the replaced element, so this rests, as every reading of
 * the copy against the members does, on causal delivery and on the members holding every such
 * item. A frame that brings structs its sender had collected breaks the latter: the copy may hold
 * what they held, anywhere, and the planner reads no members then. A second copy in one frame,
 * written from a first she typed into after it, is proven too, though it copies her later letter,
 * which no member holds: the proof holds on the live paths, where the room collects a first copy
 * in the frame before it encodes, so that frame brings collected structs.
 */
export function absentNodes(
  target: readonly TargetToken[],
  replacer: number,
  members: readonly Member[],
  asked: readonly number[]
): ReadonlyMap<number, number> {
  const absent = new Map<number, number>();
  const copy = copyIndexes(target, replacer, members.length);
  if (copy === undefined) return absent;
  const n = copy.length;
  const m = members.length;
  const width = m + 1;
  const collected = (j: number) => members[j].key === COLLECTED;
  const holds = (j: number, i: number): boolean => {
    const { key } = target[copy[i]];
    const member = members[j].key;
    if (key === WILDCARD || member === COLLECTED) return false;
    if (isInlineKey(key)) return isInlineKey(member) && nodeName(member) === nodeName(key);
    return member === WILDCARD || member === key;
  };
  const anyCollected = members.some(({ key }) => key === COLLECTED);
  // held[i]: whether some member can hold copy token i.
  const held = new Uint8Array(n);
  let unproven = false;
  for (let i = 0; i < n; i++) {
    const token = target[copy[i]];
    let holder = token.key !== WILDCARD && anyCollected;
    for (let j = 0; j < m && !holder; j++) holder = holds(j, i);
    held[i] = holder ? 1 : 0;
    unproven ||= token.copyRun !== true;
  }
  // before[i * width + j]: whether the copy's first i tokens have a way into the first j members,
  // where a token stands free when `free` says so.
  const waysBefore = (free: (i: number) => boolean): Uint8Array => {
    const table = new Uint8Array((n + 1) * width).fill(1, 0, width);
    for (let i = 1; i <= n; i++) {
      for (let j = 0; j <= m; j++) {
        const up = table[(i - 1) * width + j] === 1;
        const way =
          (free(i - 1) && up) ||
          (j > 0 &&
            (table[i * width + j - 1] === 1 ||
              (collected(j - 1) && up) ||
              (holds(j - 1, i - 1) && table[(i - 1) * width + j - 1] === 1)));
        table[i * width + j] = way ? 1 : 0;
      }
    }
    return table;
  };
  const strict = waysBefore((i) => held[i] === 0);
  if (strict[n * width + m] === 0) return absent;
  const isFree = (i: number): boolean => held[i] === 0 || target[copy[i]].copyRun !== true;
  const before = unproven ? waysBefore(isFree) : strict;
  // after[i * width + j]: whether the copy's tokens from i on have one into the members from j on.
  const after = new Uint8Array((n + 1) * width).fill(1, n * width);
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m; j >= 0; j--) {
      const down = after[(i + 1) * width + j] === 1;
      const way =
        (isFree(i) && down) ||
        (j < m &&
          (after[i * width + j + 1] === 1 ||
            (collected(j) && down) ||
            (holds(j, i) && after[(i + 1) * width + j + 1] === 1)));
      after[i * width + j] = way ? 1 : 0;
    }
  }
  for (const x of asked) {
    let wayHolds = false;
    for (let i = 0; i < n && !wayHolds; i++) {
      wayHolds = holds(x, i) && before[i * width + x] === 1 && after[(i + 1) * width + x + 1] === 1;
    }
    if (wayHolds) continue;
    let place: number | undefined;
    let more = false;
    for (let k = 0; k <= n && !more; k++) {
      if (before[k * width + x] === 1 && after[k * width + x + 1] === 1) {
        more = place !== undefined;
        place = k === 0 ? -1 : copy[k - 1];
      }
    }
    if (place !== undefined && !more) absent.set(x, place);
  }
  return absent;
}
