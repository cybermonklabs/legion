/**
 * The band of the structural carry's alignment (src/structural-carry-alignment.ts): on seeded
 * pseudo-random units and targets whose whole table is within the size bound, `alignTokensBanded`
 * and `alignTokens` give the matches of the whole table as `alignTokens` filled it at 3c9dda41,
 * with the fewest wildcard matches ranked before the replacer's clocks, the fewest matches in
 * other marks after the matches of other clients, and a wildcard matching characters only, kept
 * here as the oracle,
 * since the band and `alignTokens` now share one scoring step; and how long an element the band
 * aligns within the cell limit of `ALIGNMENT_BOUND`.
 */

import { describe, expect, test } from "bun:test";
import {
  ALIGNMENT_BOUND,
  alignTokens,
  alignTokensBanded,
  type TargetToken,
  type UnitToken,
  WILDCARD,
} from "../src/structural-carry-alignment";

/** The page, whose characters are its own; two other writers; and the writer of the copy. */
const PAGE = 1;
const WRITER = 2;
const OTHER = 3;
const REPLACER = 4;

/** The marks a token may have, as the planner writes them. */
const MARKS = [undefined, "{}", '{"strong":{}}'] as const;

/** The key of a hard break, an inline node, as the planner writes it. */
const BREAK = '<hardbreak {"isInline":false}>';

/** The seeds of the differential row, one case each. */
const SEEDS = 3_000;

/**
 * How many of them must hold a hard break that a wildcard would take if it took breaks; the row
 * stops looking for more there, since each look fills a second whole table.
 */
const WILDCARD_BREAKS = 300;

/** A pseudo-random source of numbers in [0, 1), the same for the same seed (mulberry32). */
function randomOf(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

interface Case {
  readonly unit: UnitToken[];
  readonly target: TargetToken[];
  readonly replacer: number | undefined;
}

/**
 * The case of `seed`: a unit over a small alphabet or a large one, of the page's own characters,
 * other writers' or a mix, with varied clocks, and a target that copies it with a few
 * differences, with many, with none of it, with a few and a block more than 8 long on one side,
 * or shifted 4 or 8 tokens along it, which puts its best alignment on the edge of a band. The
 * target's characters are the replacer's fresh copies, the unit's own items kept, another
 * writer's fresh characters, ghosts (deleted by the transaction that added them) and wildcards
 * (ghosts that arrived collected). Characters have marks, and a fresh copy sometimes other marks.
 * Some of the unit's tokens are hard breaks, drawn from a source of their own, so the rest of each
 * case does not depend on them.
 */
function caseOf(seed: number): Case {
  const random = randomOf(seed);
  const breaks = randomOf(seed + 0x5bd1e995);
  const below = (bound: number) => Math.floor(random() * bound);
  const alphabet = ["a", "ab", "abc", "abcd", "abcdefghijklmnopqrstuvwxyz"][below(5)];
  const key = () => alphabet[below(alphabet.length)];
  const replacer = below(8) === 0 ? undefined : REPLACER;
  const ownShare = [0, 0.3, 0.7, 1][below(4)];
  const length = [below(4), below(30), below(120), below(320)][below(4)];
  const unit: UnitToken[] = [];
  const unitToken = (): UnitToken => {
    const own = random() < ownShare;
    const client = own ? PAGE : random() < 0.5 ? WRITER : OTHER;
    const drawn = key();
    const token = { client, clock: below(400), length: 1, marks: MARKS[below(3)], own };
    return { ...token, key: breaks() < 0.1 ? BREAK : drawn };
  };
  for (let at = 0; at < length; at++) unit.push(unitToken());
  const target: TargetToken[] = [];
  let offset = 0;
  const push = (token: Omit<TargetToken, "length" | "offset">): void => {
    target.push({ ...token, length: 1, offset });
    if (token.live) offset += 1;
  };
  const fresh = (content: string, marks: string | undefined = MARKS[below(3)]): void => {
    const ghost = below(10) === 0;
    const collected = ghost && below(2) === 0;
    push({
      client: replacer !== undefined && below(4) > 0 ? replacer : OTHER,
      clock: below(1_000),
      fresh: true,
      key: collected ? WILDCARD : content,
      live: !ghost,
      ...(collected ? {} : { marks }),
    });
  };
  /** `token` in the target with `content`: its own item kept, or a fresh copy. */
  const copy = (token: UnitToken, content: string): void => {
    if (below(3) === 0) {
      push({
        client: token.client,
        clock: token.clock,
        fresh: false,
        key: content,
        live: true,
        marks: token.marks,
      });
    } else {
      fresh(content, below(4) === 0 ? MARKS[below(3)] : token.marks);
    }
  };
  const mode = below(5);
  if (mode === 2) {
    // A target with none of the unit.
    const count = [below(4), below(30), below(200)][below(3)];
    for (let at = 0; at < count; at++) fresh(key());
    return { replacer, target, unit };
  }
  if (mode === 4) {
    // The unit's first or last `shift` tokens dropped, and as many fresh ones typed at the other
    // end: the best alignment runs `shift` diagonals off the middle one.
    const shift = 4 * (1 + below(2));
    const late = below(2) === 0;
    if (late) for (let count = 0; count < shift; count++) fresh(key());
    for (const token of late ? unit.slice(0, -shift) : unit.slice(shift)) copy(token, token.key);
    if (!late) for (let count = 0; count < shift; count++) fresh(key());
    return { replacer, target, unit };
  }
  // A few differences, or many; in the skewed mode, a few and a block more than 8 long that the
  // writer of the copy typed, or the page.
  const edits = mode === 1 ? 0.1 + random() * 0.5 : below(7) / (3 * Math.max(1, length));
  const block = mode === 3 ? 9 + below(60) : 0;
  const blockAt = below(length + 1);
  const pageTyped = below(2) === 0;
  for (let at = 0; at <= length; at++) {
    if (at === blockAt && !pageTyped) {
      for (let count = 0; count < block; count++) fresh(key());
    }
    if (at === length || random() < edits) continue;
    if (random() < edits) fresh(key());
    const token = unit[at];
    copy(token, random() < edits ? key() : token.key);
  }
  if (pageTyped) {
    const typed: UnitToken[] = [];
    for (let count = 0; count < block; count++) {
      typed.push({ ...unitToken(), client: PAGE, own: true });
    }
    unit.splice(blockAt, 0, ...typed);
  }
  return { replacer, target, unit };
}

/** Which of the three moves a cell of the oracle's table took. */
const UP = 1;
const LEFT = 2;
const DIAGONAL = 3;

/**
 * The whole table as `alignTokens` filled it at 3c9dda41, every cell kept: UP, then LEFT where it
 * strictly outscores, then DIAGONAL where the tokens match and it strictly outscores, ranked by
 * the most matches, then the most of other clients, then the fewest in other marks, then the
 * lowest own clocks, then the fewest matched to a wildcard, then the lowest clocks of the
 * replacer; traced back from the corner. A wildcard matches a character, never a hard break,
 * unless `wildcardTakesBreaks`, with which the row finds the cases that rule decides.
 */
function wholeTable(
  unit: readonly UnitToken[],
  target: readonly TargetToken[],
  replacer: number | undefined,
  wildcardTakesBreaks = false
): number[] {
  const width = target.length + 1;
  const size = (unit.length + 1) * width;
  const count = new Float64Array(size);
  const others = new Float64Array(size);
  const unlike = new Float64Array(size);
  const own = new Float64Array(size);
  const wild = new Float64Array(size);
  const copy = new Float64Array(size);
  const moves = new Uint8Array(size);
  const beats = (
    c: number,
    o: number,
    u: number,
    w: number,
    x: number,
    p: number,
    cell: number
  ): boolean => {
    if (c !== count[cell]) return c > count[cell];
    if (o !== others[cell]) return o > others[cell];
    if (u !== unlike[cell]) return u < unlike[cell];
    if (w !== own[cell]) return w < own[cell];
    if (x !== wild[cell]) return x < wild[cell];
    return p < copy[cell];
  };
  const take = (
    cell: number,
    c: number,
    o: number,
    u: number,
    w: number,
    x: number,
    p: number
  ): void => {
    count[cell] = c;
    others[cell] = o;
    unlike[cell] = u;
    own[cell] = w;
    wild[cell] = x;
    copy[cell] = p;
  };
  for (let i = 1; i <= unit.length; i++) {
    for (let j = 1; j <= target.length; j++) {
      const cell = i * width + j;
      const up = cell - width;
      const left = cell - 1;
      const diagonal = up - 1;
      take(cell, count[up], others[up], unlike[up], own[up], wild[up], copy[up]);
      moves[cell] = UP;
      if (beats(count[left], others[left], unlike[left], own[left], wild[left], copy[left], cell)) {
        take(cell, count[left], others[left], unlike[left], own[left], wild[left], copy[left]);
        moves[cell] = LEFT;
      }
      const token = unit[i - 1];
      const matched = target[j - 1];
      const wildcard = matched.key === WILDCARD && (wildcardTakesBreaks || token.key !== BREAK);
      if (wildcard || matched.key === token.key) {
        const c = count[diagonal] + 1;
        const o = others[diagonal] + (token.own ? 0 : 1);
        const otherMarks = matched.key !== WILDCARD && matched.marks !== token.marks;
        const u = unlike[diagonal] + (otherMarks ? 1 : 0);
        const w = own[diagonal] + (token.own ? token.clock : 0);
        const x = wild[diagonal] + (matched.key === WILDCARD ? 1 : 0);
        const fresh = matched.fresh && matched.client === replacer;
        const p = copy[diagonal] + (fresh ? matched.clock : 0);
        if (beats(c, o, u, w, x, p, cell)) {
          take(cell, c, o, u, w, x, p);
          moves[cell] = DIAGONAL;
        }
      }
    }
  }
  const matches: number[] = new Array(unit.length).fill(-1);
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

/** Whether two lists of matches are equal. */
function same(a: ArrayLike<number>, b: ArrayLike<number>): boolean {
  if (a.length !== b.length) return false;
  for (let at = 0; at < a.length; at++) if (a[at] !== b[at]) return false;
  return true;
}

test(`alignTokensBanded and alignTokens give the whole table's matches on ${SEEDS.toLocaleString("en-US")} seeded units and targets`, () => {
  const mismatched: number[] = [];
  const kinds = {
    edge: 0,
    empty: 0,
    ghost: 0,
    laterBand: 0,
    ownAndOther: 0,
    repeated: 0,
    replacerFresh: 0,
    skewedExact: 0,
    skewedInside: 0,
    wildcard: 0,
    wildcardBreak: 0,
    otherMarks: 0,
  };
  for (let seed = 1; seed <= SEEDS; seed++) {
    const { replacer, target, unit } = caseOf(seed);
    const m = unit.length;
    const n = target.length;
    expect((m + 1) * (n + 1)).toBeLessThanOrEqual(ALIGNMENT_BOUND);
    const expected = wholeTable(unit, target, replacer);
    const whole = alignTokens(unit, target, replacer);
    const banded = alignTokensBanded(unit, target, replacer, Number.POSITIVE_INFINITY);
    if (!same(whole, expected) || banded === undefined || !same(banded, expected)) {
      mismatched.push(seed);
    }
    // What the case holds: a character the unit repeats, the page's own characters beside other
    // writers', the replacer's fresh characters, ghosts and wildcards.
    if (new Set(unit.map(({ key }) => key)).size < m) kinds.repeated += 1;
    if (unit.some(({ own }) => own) && unit.some(({ own }) => !own)) kinds.ownAndOther += 1;
    if (target.some(({ client, fresh }) => fresh && client === replacer)) kinds.replacerFresh += 1;
    if (target.some(({ key, live }) => !live && key !== WILDCARD)) kinds.ghost += 1;
    if (target.some(({ key }) => key === WILDCARD)) kinds.wildcard += 1;
    // A hard break the alignment would match to a wildcard if a wildcard took breaks.
    const breakBesideWildcard =
      kinds.wildcardBreak < WILDCARD_BREAKS &&
      unit.some(({ key }) => key === BREAK) &&
      target.some(({ key }) => key === WILDCARD);
    if (breakBesideWildcard && !same(wholeTable(unit, target, replacer, true), expected)) {
      kinds.wildcardBreak += 1;
    }
    // A unit character with an equal one in the target in its marks and another in other marks,
    // where the marks decide which the alignment takes.
    const marksDecide = unit.some(({ key, marks }) => {
      const equal = target.filter((token) => token.key === key);
      return (
        equal.some((token) => token.marks === marks) && equal.some((token) => token.marks !== marks)
      );
    });
    if (marksDecide) kinds.otherMarks += 1;
    // What the case asks of the band: the tokens the best alignment leaves unmatched, against
    // the first band's width.
    const unmatched = m + n - 2 * expected.filter((index) => index >= 0).length;
    const skew = Math.abs(n - m);
    const first = Math.max(8, skew);
    if (m === 0 || n === 0) {
      kinds.empty += 1;
      continue;
    }
    if (unmatched === first) kinds.edge += 1;
    if (unmatched > first) kinds.laterBand += 1;
    if (skew > 8 && unmatched === skew) kinds.skewedExact += 1;
    if (skew > 8 && unmatched > skew && unmatched < 2 * skew) kinds.skewedInside += 1;
  }
  expect(mismatched).toEqual([]);
  // The seeds hold each kind of token: a repeated character, the page's own beside other
  // writers', the replacer's fresh characters, ghosts, wildcards, a hard break whose counterpart
  // a wildcard would be if it took breaks, and a character whose marks decide its counterpart.
  // They hold each kind the band can meet: a side with no token; and with both sides holding
  // some, a best alignment that leaves exactly the first band's width unmatched, on the band's
  // edge; one that needs a later band; and lengths more than 8 apart whose best alignment leaves
  // only their difference unmatched, or more, though less than twice it.
  expect(kinds.repeated).toBeGreaterThanOrEqual(1_200);
  expect(kinds.ownAndOther).toBeGreaterThanOrEqual(600);
  expect(kinds.replacerFresh).toBeGreaterThanOrEqual(1_200);
  expect(kinds.ghost).toBeGreaterThanOrEqual(800);
  expect(kinds.wildcard).toBeGreaterThanOrEqual(800);
  expect(kinds.wildcardBreak).toBe(WILDCARD_BREAKS);
  expect(kinds.otherMarks).toBeGreaterThanOrEqual(1_800);
  expect(kinds.empty).toBeGreaterThanOrEqual(200);
  expect(kinds.edge).toBeGreaterThanOrEqual(400);
  expect(kinds.laterBand).toBeGreaterThanOrEqual(350);
  expect(kinds.skewedExact).toBeGreaterThanOrEqual(400);
  expect(kinds.skewedInside).toBeGreaterThanOrEqual(150);
});

describe("how long an element the band aligns within the cell limit of ALIGNMENT_BOUND", () => {
  /** A unit token of `key`: the page's own where `own`, else the seed writer's. */
  const unitOf = (key: string, at: number, own: boolean): UnitToken => ({
    client: own ? PAGE : WRITER,
    clock: at,
    key,
    length: 1,
    own,
  });

  /**
   * A unit and its copy, the target, `size` long: the unit holds the page's `skew` characters N
   * at its start, then a's, with the page's K before each of the first `typed`; the target holds
   * the same a's, the replacer's fresh copies, with the writer's q before each of the first
   * `changed`. Every a matches; nothing else does.
   */
  function element(size: number, typed: number, changed: number, skew: number): Case {
    const unit: UnitToken[] = [];
    const target: TargetToken[] = [];
    for (let at = 0; at < skew; at++) unit.push(unitOf("N", unit.length, true));
    for (let at = 0; at < size - changed; at++) {
      if (at < typed) unit.push(unitOf("K", unit.length, true));
      unit.push(unitOf("a", unit.length, false));
      for (const key of at < changed ? ["q", "a"] : ["a"]) {
        const place = target.length;
        target.push({
          client: REPLACER,
          clock: place,
          fresh: true,
          key,
          length: 1,
          live: true,
          offset: place,
        });
      }
    }
    return { replacer: REPLACER, target, unit };
  }

  /** Each unit token's match where every a matches the a of the target in order. */
  function everyA({ target, unit }: Case): number[] {
    const as = target.flatMap(({ key }, at) => (key === "a" ? [at] : []));
    let next = 0;
    return unit.map(({ key }) => (key === "a" ? as[next++] : -1));
  }

  for (const [name, typed, changed, skew, size] of [
    ["even, the page's K against the writer's q", 1, 1, 0, 111_113],
    ["even, four differences on each side", 4, 4, 0, 111_113],
    ["even, five differences on each side", 5, 5, 0, 38_465],
    ["skewed, 22 characters the page typed", 0, 0, 22, 43_478],
    ["skewed, 22 characters the page typed and a q of the writer's", 0, 1, 22, 15_626],
  ] as const) {
    const units = (skew + typed + size - changed).toLocaleString("en-US");
    test(`${name}: ${units} characters against ${size.toLocaleString("en-US")} align in the band, and with one more a on each side the cells run out`, () => {
      const fits = element(size, typed, changed, skew);
      expect(fits.target).toHaveLength(size);
      const matches = alignTokensBanded(fits.unit, fits.target, REPLACER, ALIGNMENT_BOUND);
      expect(matches === undefined ? undefined : Array.from(matches)).toEqual(everyA(fits));
      const over = element(size + 1, typed, changed, skew);
      expect(alignTokensBanded(over.unit, over.target, REPLACER, ALIGNMENT_BOUND)).toBeUndefined();
    });
  }

  test("a 1,000 by 1,000 pair that differs in every 50th character aligns in the band, as the whole table does", () => {
    const unit: UnitToken[] = [];
    const target: TargetToken[] = [];
    for (let at = 0; at < 1_000; at++) {
      const key = String.fromCharCode(97 + (at % 26));
      unit.push(unitOf(key, at, false));
      target.push({
        client: REPLACER,
        clock: at,
        fresh: true,
        key: at % 50 === 49 ? "Z" : key,
        length: 1,
        live: true,
        offset: at,
      });
    }
    expect(1_001 * 1_001).toBeGreaterThan(ALIGNMENT_BOUND);
    const matches = alignTokensBanded(unit, target, REPLACER, ALIGNMENT_BOUND);
    expect(matches === undefined ? undefined : Array.from(matches)).toEqual(
      unit.map((_, at) => (at % 50 === 49 ? -1 : at))
    );
    expect(Array.from(matches ?? [])).toEqual(wholeTable(unit, target, REPLACER));
  });

  test("a skewed 9 by 199,999 pair takes the fallback with no cell computed", () => {
    const unit = Array.from({ length: 9 }, (_, at) => unitOf("a", at, at % 2 === 0));
    const tokens: TargetToken[] = Array.from({ length: 199_999 }, (_, at) => ({
      client: REPLACER,
      clock: at,
      fresh: true,
      key: "a",
      length: 1,
      live: true,
      offset: at,
    }));
    // Every cell the band computes reads its target token, so a target that counts its reads
    // shows whether any cell was computed: the first band is already past the cell limit.
    let reads = 0;
    const target = new Proxy(tokens, {
      get(array, key, receiver) {
        if (typeof key === "string" && /^\d+$/.test(key)) reads += 1;
        return Reflect.get(array, key, receiver);
      },
    });
    expect(alignTokensBanded(unit, target, REPLACER, ALIGNMENT_BOUND)).toBeUndefined();
    expect(reads).toBe(0);
  });
});
