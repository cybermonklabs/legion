/**
 * Writes a strong, emphasis or strikethrough whose delimiter run cannot open or close with U+000B
 * or U+0085 right inside it as no mark: its words stay, unmarked by it, and every other mark stays.
 *
 * Neither character can be written as a numeric character reference: both readers decode `&#11;`
 * and `&#133;` as U+FFFD, so the writers write each as itself, and its class beside a run is
 * fixed. goldmark, Go's reader, takes both for whitespace. micromark, the browser editor's engine,
 * takes U+000B for whitespace and U+0085 for neither whitespace nor punctuation
 * (micromark-util-character's `unicodeWhitespace` is `/\s/`, its `unicodePunctuation` is
 * `\p{P}|\p{S}`). A run of `~~` opens and closes by the same flanking rules as a run of `*` in both
 * readers, so the rule covers all three marks.
 *
 * Each run is judged as the writer writes it (`failingRuns`): beside the character, the run or the
 * syntax that stands next to it in the Markdown, and a run of one character joined with the runs
 * of that character beside it into the one run the readers see. A run fails where U+000B or U+0085
 * stands right inside it, after an opening run or before a closing one: goldmark opens no run right
 * before whitespace and closes none right after it.
 *
 * U+0085 right outside a run may keep the engine alone from opening or closing it. That does not
 * ask for an isolated mark to be removed: goldmark can still read it, and the writer keeps that
 * reading. Where the mark overlaps another, its run may pair with that mark's run instead and
 * change the other's range, so such a run is still prevented.
 * U+000B outside a run is whitespace to both readers, as a space is, and fails nothing; so does
 * anything the writer writes between the run and the character, such as a link's syntax or the run
 * of a mark written with another delimiter character.
 *
 * Touching marks of one type are one mark to the readers, but the writers write each with the
 * marker it holds, so a junction between two held with `*` and `_` is a run of its own, and a mark
 * held with `_` keeps `_` beside the other. Where U+000B or U+0085 stands at one of the boundaries
 * of such marks (`oneMarkerBesideRawControls`), they are given the first one's marker, so the
 * writer writes them as one mark, whose marker its own rules then choose (./inline-attention.ts):
 * a `_` that cannot open or close is written with `*`.
 *
 * Where a run still fails, the pass changes the marks of the paragraph's words, as the editor
 * holds them, and writes the paragraph again, until none fails (`repaired`):
 *
 * - Touching marks of one type over a failing run that hold more than one marker are given the
 *   first one's marker, as above.
 * - Else, where a run that fails opens or closes the mark the readers read, at the first or last
 *   of its words, the mark is written as no mark. Its delimiters, written, would read as text, or
 *   join another mark's run or pair with another run, and so lose or move other marks and change
 *   the text; and the readers read it over no writing, as each such run stands right beside the
 *   character in the text.
 *
 * Milkdown's serializer nests the marks of a run of words as it opens them: the marks it already
 * holds outside, then the others in the schema's order (`milkdownOrder`). Where a mark that goes
 * on past another opens inside it, it is closed and opened again where the other ends, a junction
 * whose runs stand beside the character where it stands there. So each writing is also tried with
 * a mark that goes on past such a boundary outside the one that ends there (`guardedOrder`), and
 * the one with fewer failing runs is kept; where both have as many, Milkdown's.
 *
 * A paragraph that needs neither change is written as it is.
 *
 * Writer only: `./without-empty-texts` runs it on each paragraph, heading and table cell of the
 * tree it hands remark-stringify, in both the live editor's writer and the headless engine's.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import { engineKind, PUNCTUATION_EDGE, underscoreForms } from "./inline-attention.js";

/** The marks written as a delimiter run around their words. */
export const DELIMITER_MARKS: readonly string[] = ["strong", "emphasis", "delete"];

/** The mdast nodes whose children are a paragraph's inline content: mdast's phrasing parents
 *  other than the inline nodes themselves. */
const TEXTBLOCKS: readonly string[] = ["paragraph", "heading", "tableCell"];

/** U+000B and U+0085, the two characters whose class beside a run no writing changes. */
const RAW_CONTROLS = /[\v\u0085]/;

const LINE_TABULATION = 0x0b;
const NEXT_LINE = 0x85;
const ASTERISK = 0x2a;
const UNDERSCORE = 0x5f;
const TILDE = 0x7e;
const BACKSLASH = 0x5c;

/** The mdast types of the schema's marks in the schema's order (`createProofSchema`, and the
 *  live editor's `use` calls): `link` first, commonmark's emphasis and strong, GFM's
 *  strikethrough, then Proof's marks and Dispatch's ask. A mark of a type not named here comes
 *  after them. */
const SCHEMA_ORDER: readonly string[] = [
  "link",
  "emphasis",
  "strong",
  "delete",
  "proofMark",
  "dispatchMark",
];

/** A mark of a paragraph's words: its node without its children, and that node as JSON, which is
 *  the same for two marks Milkdown's serializer writes as one (`Mark.eq`). */
interface Mark {
  readonly key: string;
  readonly node: MarkdownNode;
}

/** One of a paragraph's leaves, a node that is no mark (a text, inline code, a hard break, an
 *  image, HTML), with the marks over it, outermost first. */
interface Leaf {
  readonly node: MarkdownNode;
  readonly marks: readonly Mark[];
}

/** What the readers take a character beside a run for: a character of the words, a delimiter
 *  run, or syntax, punctuation to both. */
type TokenKind = "text" | "run" | "syntax";

/** One character of a paragraph's Markdown as far as the runs in it are judged. */
interface Token {
  readonly code: number;
  readonly kind: TokenKind;
}

/** A strong, emphasis or strikethrough node as written: its delimiter character, the tokens of
 *  its opening and closing runs, and the first and last of the leaves it holds. */
interface Run {
  readonly node: MarkdownNode;
  readonly char: number;
  readonly open: number;
  readonly close: number;
  readonly first: number;
  readonly last: number;
  /** Whether a mark of its own kind held with `*` stands right before or right after it. */
  readonly ownKindWithStar: boolean;
}

/** A run that fails (`failingRuns`): the node, and whether it is the node's opening run. */
interface Failure {
  readonly run: Run;
  readonly opening: boolean;
}

/** Whether `node` or any node inside it is a text that holds U+000B or U+0085. */
function holdsRawControl(node: MarkdownNode): boolean {
  if (node.type === "text") return typeof node.value === "string" && RAW_CONTROLS.test(node.value);
  return node.children?.some(holdsRawControl) === true;
}

/** Whether `node` is a mark: Milkdown's serializer writes each mark as a node that holds the words
 *  under it and is marked `isMark`. */
function isMark(node: MarkdownNode): node is MarkdownNode & { children: MarkdownNode[] } {
  return node.isMark === true && node.children !== undefined;
}

/** The marker a strong or emphasis holds, `*` where it holds none, as the writers' own option
 *  gives it. */
function heldMarker(node: MarkdownNode | undefined): string {
  return typeof node?.marker === "string" && node.marker !== "" ? node.marker : "*";
}

/** Whether `token` is U+000B or U+0085 of the words. */
function isRawControl(token: Token | undefined): boolean {
  return token?.kind === "text" && (token.code === LINE_TABULATION || token.code === NEXT_LINE);
}

/** The character the writer's rule for `_` (`underscoreForms` in ./inline-attention.ts) sees for
 *  `token` beside a run: a character of the words as it is, a run's own character, PUNCTUATION_EDGE
 *  for syntax, and NaN for the paragraph's edge. */
function seenByUnderscoreRule(token: Token | undefined): number {
  if (token === undefined) return Number.NaN;
  return token.kind === "syntax" ? PUNCTUATION_EDGE : token.code;
}

/** The tokens of `nodes` as the writer writes them, and the runs among them, with the leaves each
 *  holds, counted in order: each character of a text, a backslash before each `*`, `_` and `~`,
 *  which the writer escapes; a hard break's line feed; a delimiter mark's runs around its words,
 *  with the character `written` gives it, else `~` for a strikethrough and a strong's or
 *  emphasis's held marker; and PUNCTUATION_EDGE for any other node's syntax, around its words where
 *  it holds some. */
function tokenize(
  nodes: readonly MarkdownNode[],
  written: ReadonlyMap<MarkdownNode, number> = new Map()
): { tokens: Token[]; runs: Run[] } {
  const tokens: Token[] = [];
  const runs: Run[] = [];
  let leaves = 0;
  const visit = (list: readonly MarkdownNode[]): void => {
    list.forEach((node, index) => {
      if (isMark(node)) {
        const delimited = DELIMITER_MARKS.includes(node.type);
        const held = node.type === "delete" ? TILDE : (heldMarker(node).codePointAt(0) ?? ASTERISK);
        const char = written.get(node) ?? held;
        const edge: Token = delimited
          ? { code: char, kind: "run" }
          : { code: PUNCTUATION_EDGE, kind: "syntax" };
        const open = tokens.length;
        const first = leaves;
        tokens.push(edge);
        visit(node.children);
        const close = tokens.length;
        tokens.push(edge);
        if (delimited) {
          const ownKindWithStar = [list[index - 1], list[index + 1]].some(
            (other) => other?.type === node.type && heldMarker(other) === "*"
          );
          runs.push({ node, char, open, close, first, last: leaves - 1, ownKindWithStar });
        }
        return;
      }
      leaves++;
      if (node.type === "break") {
        tokens.push({ code: 0x0a, kind: "text" });
      } else if (node.type === "text") {
        for (const char of String(node.value)) {
          const code = char.codePointAt(0) ?? 0;
          if (code === ASTERISK || code === UNDERSCORE || code === TILDE) {
            tokens.push({ code: BACKSLASH, kind: "text" });
          }
          tokens.push({ code, kind: "text" });
        }
      } else {
        tokens.push({ code: PUNCTUATION_EDGE, kind: "syntax" });
      }
    });
  };
  visit(nodes);
  return { tokens, runs };
}

/**
 * The tokens and runs of `nodes` (`tokenize`) with each mark held with `_` written with the
 * character the writer writes it with: `_` where its runs of `_` open and close where they stand
 * (`underscoreForms` in ./inline-attention.ts), and also where a mark of its own kind held with `*`
 * stands beside it, beside which the writer keeps `_` (`keepsUnderscore`), save where U+000B or
 * U+0085 stands right outside one of its runs; `*` otherwise.
 */
function asWritten(nodes: readonly MarkdownNode[]): { tokens: Token[]; runs: Run[] } {
  const held = tokenize(nodes);
  const { tokens } = held;
  const written = new Map<MarkdownNode, number>();
  for (const run of held.runs) {
    if (run.char !== UNDERSCORE) continue;
    const [before, after] = [tokens[run.open - 1], tokens[run.close + 1]];
    const forms =
      underscoreForms(seenByUnderscoreRule(before), seenByUnderscoreRule(tokens[run.open + 1])) &&
      underscoreForms(seenByUnderscoreRule(after), seenByUnderscoreRule(tokens[run.close - 1]));
    const kept = run.ownKindWithStar && !isRawControl(before) && !isRawControl(after);
    if (!forms && !kept) written.set(run.node, ASTERISK);
  }
  return written.size === 0 ? held : tokenize(nodes, written);
}

/** The runs of `judged` that fail, each judged with the runs of its character that touch it, which
 *  the reader reads as one run: a run with U+000B right inside it, whitespace that keeps it from
 *  opening or closing, and a run with U+0085 right outside it that the reader cannot open or close
 *  there, of a mark whose leaves another mark shares. U+0085 is neither whitespace nor punctuation
 *  to the reader, so the run is judged as beside a letter: a run of `*` or `~` fails where the
 *  character on its other side is not a letter either, and a run of `_` always does. The reader
 *  opens and closes a run of `*` also after a `*`, `_` or `~` or beside another run (micromark's
 *  attention markers). Where the mark overlaps another, its run left as text could pair with that
 *  mark's run and move it, so the run is prevented. U+0085 right inside a run is a letter beside it
 *  and fails nothing. */
function failingRuns({ tokens, runs }: { tokens: Token[]; runs: Run[] }): Failure[] {
  const sameRun = (at: number, char: number): boolean =>
    tokens[at]?.kind === "run" && tokens[at].code === char;
  const failures: Failure[] = [];
  for (const run of runs) {
    for (const opening of [true, false]) {
      let from = opening ? run.open : run.close;
      let to = from;
      while (sameRun(from - 1, run.char)) from--;
      while (sameRun(to + 1, run.char)) to++;
      const before = tokens[from - 1];
      const after = tokens[to + 1];
      const inside = opening ? after : before;
      const outside = opening ? before : after;
      if (inside?.kind === "text" && inside.code === LINE_TABULATION) {
        failures.push({ run, opening });
      } else if (
        outside?.kind === "text" &&
        outside.code === NEXT_LINE &&
        runs.some((other) => other !== run && other.first <= run.last && other.last >= run.first)
      ) {
        const afterAttention =
          run.char === ASTERISK &&
          (inside?.kind === "run" ||
            (!opening &&
              (inside?.code === ASTERISK ||
                inside?.code === UNDERSCORE ||
                inside?.code === TILDE)));
        if (
          !afterAttention &&
          (run.char === UNDERSCORE ||
            inside?.kind !== "text" ||
            engineKind(inside.code) !== "other")
        ) {
          failures.push({ run, opening });
        }
      }
    }
  }
  return failures;
}

/** The leaves of `nodes`, each with the marks of the nodes around it inside `nodes`, after
 *  `marks`. */
function flatten(nodes: readonly MarkdownNode[], marks: readonly Mark[] = []): Leaf[] {
  return nodes.flatMap((node) => {
    if (!isMark(node)) return [{ node, marks }];
    const { children, ...own } = node;
    return flatten(children, [...marks, { key: JSON.stringify(own), node: own }]);
  });
}

/** The keys of `leaf`'s marks in one order, which two leaves under the same marks share. */
function markSet(leaf: Leaf): string {
  return leaf.marks
    .map(({ key }) => key)
    .sort()
    .join("\n");
}

/** `leaves` with each two neighbouring texts under the same marks joined into one text, as the
 *  editor holds them. */
function joinedTexts(leaves: readonly Leaf[]): Leaf[] {
  const joined: Leaf[] = [];
  for (const leaf of leaves) {
    const last = joined.at(-1);
    if (
      last?.node.type === "text" &&
      leaf.node.type === "text" &&
      markSet(last) === markSet(leaf)
    ) {
      joined[joined.length - 1] = {
        node: { ...last.node, value: String(last.node.value) + String(leaf.node.value) },
        marks: last.marks,
      };
    } else {
      joined.push(leaf);
    }
  }
  return joined;
}

/** Where `mark` stands in the schema's order (SCHEMA_ORDER). */
function schemaRank(mark: Mark): number {
  const rank = SCHEMA_ORDER.indexOf(mark.node.type);
  return rank < 0 ? SCHEMA_ORDER.length : rank;
}

/** How a writing nests the marks a leaf opens and keeps: given the leaf, its index, and the keys
 *  of the marks open before it, outermost first, the leaf's marks in the order they stand around
 *  it, outermost first. */
type Nesting = (leaf: Leaf, index: number, open: readonly string[]) => Mark[];

/** Milkdown's serializer's order (`SerializerState`'s `#closeEndedMarks` and `#orderMarks`): the
 *  marks open before the leaf, as far as each of them, from the outermost, goes on over it, then
 *  its other marks in the schema's order. */
const milkdownOrder: Nesting = (leaf, _index, open) => {
  const kept: Mark[] = [];
  for (const key of open) {
    const mark = leaf.marks.find((one) => one.key === key);
    if (mark === undefined) break;
    kept.push(mark);
  }
  const rest = leaf.marks
    .filter((mark) => !kept.includes(mark))
    .sort((one, other) => schemaRank(one) - schemaRank(other));
  return [...kept, ...rest];
};

/** Whether U+000B or U+0085 stands at the boundary right before `leaves[index]`: as the last
 *  character of the text before it or the first of the text it is. A run written at that boundary
 *  stands beside the character. */
function besideRawControl(leaves: readonly Leaf[], index: number): boolean {
  const before = leaves[index - 1]?.node;
  const after = leaves[index]?.node;
  const raw = (node: MarkdownNode | undefined, edge: "start" | "end"): boolean => {
    if (node?.type !== "text" || typeof node.value !== "string" || node.value === "") return false;
    return RAW_CONTROLS.test(edge === "start" ? node.value.slice(0, 1) : node.value.slice(-1));
  };
  return raw(before, "end") || raw(after, "start");
}

/**
 * Milkdown's order, but where a mark ends at a boundary beside U+000B or U+0085 (`besideRawControl`)
 * while another of the leaf's marks goes on past it, the one that goes on stands outside it, so it
 * is not closed and opened again there, a junction whose runs stand beside the character. Marks
 * that end elsewhere stand outside all of those, in Milkdown's order. A mark open before the leaf
 * is closed and opened again inside another only where the boundary before the leaf is beside no
 * such character; at such a boundary Milkdown's order keeps what it keeps.
 */
function guardedOrder(leaves: readonly Leaf[]): Nesting {
  const ends: Map<string, number>[] = leaves.map(() => new Map());
  for (let index = leaves.length - 1; index >= 0; index--) {
    for (const { key } of leaves[index].marks) {
      ends[index].set(key, ends[index + 1]?.get(key) ?? index);
    }
  }
  return (leaf, index, open) => {
    const base = milkdownOrder(leaf, index, open);
    const guard = (mark: Mark): number => {
      const end = ends[index].get(mark.key) ?? index;
      return end + 1 < leaves.length && besideRawControl(leaves, end + 1)
        ? end
        : Number.POSITIVE_INFINITY;
    };
    const byGuard = (one: Mark, other: Mark): number => {
      const [first, second] = [guard(one), guard(other)];
      return first === second ? base.indexOf(one) - base.indexOf(other) : first > second ? -1 : 1;
    };
    if (!besideRawControl(leaves, index)) return [...base].sort(byGuard);
    let kept = 0;
    while (kept < base.length && base[kept].key === open[kept]) kept++;
    return [...base.slice(0, kept), ...base.slice(kept).sort(byGuard)];
  };
}

/** `leaves` with each run of touching marks of one type that hold more than one marker given the
 *  first one's, where U+000B or U+0085 stands at one of its boundaries: before its first leaf,
 *  after its last, or where the marker changes (`besideRawControl`). The writers write each with
 *  its own marker, a junction between them a run of its own, and one held with `_` keeps `_`
 *  beside the other; given one marker, they are written as one mark. `leaves` itself where there
 *  is none. */
function oneMarkerBesideRawControls(leaves: readonly Leaf[]): readonly Leaf[] {
  let changed: Leaf[] | undefined;
  for (const type of DELIMITER_MARKS) {
    const ofType = (at: number): Mark | undefined =>
      (changed ?? leaves)[at]?.marks.find((mark) => mark.node.type === type);
    for (let from = 0; from < leaves.length; from++) {
      const first = ofType(from);
      if (first === undefined) continue;
      let to = from;
      let mixed = false;
      let raw = besideRawControl(leaves, from);
      while (ofType(to + 1) !== undefined) {
        to++;
        if (ofType(to)?.key !== ofType(to - 1)?.key) {
          mixed = true;
          raw ||= besideRawControl(leaves, to);
        }
      }
      raw ||= besideRawControl(leaves, to + 1);
      if (mixed && raw) {
        changed ??= [...leaves];
        for (let at = from; at <= to; at++) {
          const { node, marks } = changed[at];
          changed[at] = {
            node,
            marks: marks.map((mark) => (mark.node.type === type ? first : mark)),
          };
        }
      }
      from = to;
    }
  }
  return changed === undefined ? leaves : joinedTexts(changed);
}

/** The inline nodes of `leaves`, each mark a node around the leaves under it, nested by
 *  `nesting`: a mark open before a leaf stays open over it where it and every mark outside it
 *  stand where `nesting` puts them, and is closed otherwise. */
function build(leaves: readonly Leaf[], nesting: Nesting): MarkdownNode[] {
  const root: MarkdownNode[] = [];
  const open: { key: string; children: MarkdownNode[] }[] = [];
  leaves.forEach((leaf, index) => {
    const order = nesting(
      leaf,
      index,
      open.map(({ key }) => key)
    );
    let kept = 0;
    while (kept < open.length && kept < order.length && open[kept].key === order[kept].key) kept++;
    open.length = kept;
    for (const mark of order.slice(kept)) {
      const children: MarkdownNode[] = [];
      (open.at(-1)?.children ?? root).push({ ...mark.node, children });
      open.push({ key: mark.key, children });
    }
    (open.at(-1)?.children ?? root).push(leaf.node);
  });
  return root;
}

/** The leaves from and to which the marks of `type` over `leaves[index]` go on unbroken: the mark
 *  the readers read over them. */
function markSpan(leaves: readonly Leaf[], type: string, index: number): [number, number] {
  const holds = (at: number): boolean =>
    leaves[at]?.marks.some((mark) => mark.node.type === type) === true;
  let from = index;
  let to = index;
  while (holds(from - 1)) from--;
  while (holds(to + 1)) to++;
  return [from, to];
}

/**
 * `leaves` changed where the runs of `failures` fail: the marks of each failing run's type over
 * the words the readers read it over (`markSpan`) given the first one's marker where they hold more
 * than one; else, where none does, each such mark whose failing run opens it at its first leaf or
 * closes it at its last written as no mark. Undefined where neither applies.
 */
function repaired(leaves: readonly Leaf[], failures: readonly Failure[]): Leaf[] | undefined {
  const ofType = (leaf: Leaf, type: string): Mark | undefined =>
    leaf.marks.find((mark) => mark.node.type === type);
  const spans = failures.map(({ run, opening }) => {
    const type = run.node.type;
    const [from, to] = markSpan(leaves, type, run.first);
    const markers = new Set(leaves.slice(from, to + 1).map((leaf) => ofType(leaf, type)?.key));
    const outer = opening ? run.first === from : run.last === to;
    return { type, from, to, mixed: markers.size > 1, outer };
  });
  const unify = spans.some(({ mixed }) => mixed);
  const changes = spans.filter(({ mixed, outer }) => (unify ? mixed : outer));
  if (changes.length === 0) return undefined;
  const changed = [...leaves];
  for (const { type, from, to } of changes) {
    const first = ofType(changed[from], type);
    for (let at = from; at <= to; at++) {
      const { node, marks } = changed[at];
      changed[at] = {
        node,
        marks: marks.flatMap((mark) => {
          if (mark.node.type !== type) return [mark];
          return unify && first !== undefined ? [first] : [];
        }),
      };
    }
  }
  return joinedTexts(changed);
}

/** A writing of a paragraph's leaves: its inline nodes and the runs in it that fail. */
interface Writing {
  readonly children: MarkdownNode[];
  readonly failures: Failure[];
}

/** Precomputed inclusive `[from, to]` leaf bounds of each mark type at every leaf index, in one
 *  forward and one backward pass per present mark type, so `splitAroundControl` reads each mark's
 *  span in O(1) instead of rescanning `leaves` inside a sort comparator. */
function markSpanBounds(
  leaves: readonly Leaf[]
): ReadonlyMap<string, { readonly from: Int32Array; readonly to: Int32Array }> {
  const types = new Set<string>();
  for (const leaf of leaves) {
    for (const mark of leaf.marks) types.add(mark.node.type);
  }
  const bounds = new Map<string, { readonly from: Int32Array; readonly to: Int32Array }>();
  const length = leaves.length;
  for (const type of types) {
    const from = new Int32Array(length);
    const to = new Int32Array(length);
    let start = -1;
    for (let index = 0; index < length; index++) {
      const held = leaves[index].marks.some((mark) => mark.node.type === type);
      if (held) {
        if (start < 0) start = index;
        from[index] = start;
      } else {
        start = -1;
        from[index] = -1;
      }
    }
    let end = -1;
    for (let index = length - 1; index >= 0; index--) {
      if (from[index] >= 0) {
        if (end < 0) end = index;
        to[index] = end;
      } else {
        end = -1;
        to[index] = -1;
      }
    }
    bounds.set(type, { from, to });
  }
  return bounds;
}

/** Writings of `leaves` with Milkdown's nesting, with the guarded one (`guardedOrder`), with
 *  links inside the delimiter marks, and with delimiter marks that cross a raw-control boundary
 *  nested inside the marks that open or close at that boundary (`splitAroundControl`). A link's
 *  brackets or a split enclosing mark's delimiter run (such as `~~`) lets a run that would
 *  otherwise stand beside U+0085 open or close beside punctuation instead, while keeping the
 *  split mark continuous in the reader. Fewer failing runs comes first; Milkdown's order wins a
 *  tie, then the guarded order. */
function writingsOf(leaves: readonly Leaf[]): Writing[] {
  const guarded = guardedOrder(leaves);
  const linksInside: Nesting = (leaf, index, open) =>
    guarded(leaf, index, open).sort(
      (one, other) => Number(one.node.type === "link") - Number(other.node.type === "link")
    );
  const spans = markSpanBounds(leaves);
  const atBoundary = leaves.map((_, index) => besideRawControl(leaves, index));
  const splitAroundControl: Nesting = (leaf, index, open) => {
    const base = guarded(leaf, index, open);
    const beforeControl = atBoundary[index];
    const afterControl = index + 1 < leaves.length && atBoundary[index + 1];
    const crosses = (mark: Mark): boolean => {
      const bound = spans.get(mark.node.type);
      if (bound === undefined) return false;
      return (
        (bound.from[index] < index && beforeControl) || (index < bound.to[index] && afterControl)
      );
    };
    return [...base].sort(
      (one, other) =>
        Number(crosses(one)) - Number(crosses(other)) || base.indexOf(one) - base.indexOf(other)
    );
  };
  return [milkdownOrder, guarded, linksInside, splitAroundControl]
    .map((nesting) => {
      const children = build(leaves, nesting);
      return { children, failures: failingRuns(asWritten(children)) };
    })
    .sort((one, other) => one.failures.length - other.failures.length);
}

/** `node`, where it is a paragraph, heading or table cell that holds U+000B or U+0085, written with
 *  touching marks of one type given one marker where the character stands at one of their
 *  boundaries (`oneMarkerBesideRawControls`), and then with its marks changed until no run fails,
 *  or until no change applies; any other node, and a textblock that needs neither, as it is. Each
 *  round changes the marks by the failures of the writing with fewer of them (`repaired`), or,
 *  where those call for no change, by the other writing's. Each change gives the marks of a run of
 *  words one marker or takes marks off, so the rounds end. */
export function withoutUndelimitableMarks(node: MarkdownNode): MarkdownNode {
  if (!TEXTBLOCKS.includes(node.type) || node.children === undefined || !holdsRawControl(node)) {
    return node;
  }
  const flat = joinedTexts(flatten(node.children));
  let leaves = oneMarkerBesideRawControls(flat);
  if (leaves === flat && failingRuns(asWritten(node.children)).length === 0) return node;
  for (;;) {
    const [kept, other] = writingsOf(leaves);
    if (kept.failures.length === 0) return { ...node, children: kept.children };
    const next = repaired(leaves, kept.failures) ?? repaired(leaves, other.failures);
    if (next === undefined) return { ...node, children: kept.children };
    leaves = next;
  }
}
