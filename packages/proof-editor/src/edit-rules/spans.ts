import type { Mark, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { endsInSpace, type Range, type Spelling, spaceAtTheStart, spellsMark } from "./matches.js";
import type { FoundQuote } from "./quotes.js";

const WRITTEN_MARKS = ["link", "strong", "emphasis", "strike_through", "inlineCode"] as const;
const WRITTEN: ReadonlySet<string> = new Set(WRITTEN_MARKS);
const CELLS: ReadonlySet<string> = new Set(["table_cell", "table_header"]);
const ANCHORS: ReadonlySet<string> = new Set(["proofComment", "proofSuggestion", "dispatchAsk"]);

// biome-ignore lint/suspicious/noControlCharactersInRegex: CommonMark refuses ASCII control characters in an autolink.
const ADDRESS = /^[A-Za-z][A-Za-z0-9+.-]{1,32}:[^\x00-\x20<>]*$/;
const WEB_ADDRESS = /^www\..+$/is;
const MAIL_ADDRESS =
  /^[\w.!#$%&'*+/=?^`{|}~-]+@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$/;
const BARE_MAIL_ADDRESS = /^[\w.+-]+@[\w-]+(?:\.[\w-]+)*\.[\w-]*[A-Za-z]$/;
const BARE_ADDRESS = /^(?:(?:https?|ftp):\/\/|www\.)[^ \t\n<>]+$/i;

export type Textblock = Pick<FoundQuote, "block" | "start">;

export interface MarkedSpan extends Range {
  readonly mark: Mark;
  readonly runs: readonly ProseMirrorNode[];
}

export interface WrittenOver {
  readonly first: readonly Mark[];
  readonly last: readonly Mark[];
  readonly empty: boolean;
  readonly blocksOver?: Range;
}

export function covers(outer: Range, inner: Range): boolean {
  return outer.from <= inner.from && inner.to <= outer.to;
}

export function inlineIn(
  { block, start }: Textblock,
  { from, to }: Range
): readonly ProseMirrorNode[] {
  const inside = (pos: number) => Math.min(Math.max(pos - start, 0), block.content.size);
  return block.cut(inside(from), inside(to)).children;
}

export function spansOver({ block, start }: Textblock, range: Range): readonly MarkedSpan[] {
  const closed: MarkedSpan[] = [];
  let open: { from: number; mark: Mark; runs: ProseMirrorNode[] }[] = [];
  let pos = start;
  const close = (still: (mark: Mark) => boolean) => {
    closed.push(...open.filter(({ mark }) => !still(mark)).map((span) => ({ ...span, to: pos })));
    open = open.filter(({ mark }) => still(mark));
  };
  for (const run of block.children) {
    close((mark) => mark.isInSet(run.marks));
    for (const span of open) span.runs.push(run);
    const opening = run.marks.filter(
      (mark) => WRITTEN.has(mark.type.name) && !open.some((span) => span.mark.eq(mark))
    );
    opening.sort((one, other) => (one.type.name < other.type.name ? -1 : 1));
    open.push(...opening.map((mark) => ({ from: pos, mark, runs: [run] })));
    pos += run.nodeSize;
  }
  close(() => false);
  return closed.filter(({ from, to }) => range.from < to && from < range.to);
}

export function writtenAsItsText({ mark, runs }: MarkedSpan): boolean {
  if (mark.type.name !== "link") return false;
  const { href, title } = mark.attrs as { readonly href: string; readonly title?: string | null };
  if (title || !runs.every((run) => run.isText)) return false;
  const text = runs.map((run) => run.text).join("");
  if (href === text) return ADDRESS.test(text);
  if (href === `http://${text}`) return WEB_ADDRESS.test(text);
  return href === `mailto:${text}` && (MAIL_ADDRESS.test(text) || BARE_MAIL_ADDRESS.test(text));
}

export interface CoveringMarks {
  readonly anchors: readonly Mark[];
  readonly written: readonly Mark[];
}

function onEach(runs: readonly ProseMirrorNode[]): readonly Mark[] {
  const [first, ...others] = runs;
  return (first?.marks ?? []).filter((mark) => others.every((run) => mark.isInSet(run.marks)));
}

export function textblocksIn(doc: ProseMirrorNode, { from, to }: Range): readonly Textblock[] {
  const found: Textblock[] = [];
  doc.nodesBetween(from, to, (node, pos) => {
    if (node.isTextblock) found.push({ block: node, start: pos + 1 });
    return !node.isTextblock;
  });
  return found;
}

export function marksKept(
  places: readonly Textblock[],
  match: Range,
  spelled: Spelling = [],
  isAnchored: (run: ProseMirrorNode) => boolean = () => true
): CoveringMarks {
  const runs = places.flatMap((place) => inlineIn(place, match)).filter((run) => run.isText);
  const isReplaced = (link: Mark) => {
    const spans = places
      .flatMap((place) => spansOver(place, match))
      .filter(({ mark }) => mark.eq(link));
    return spans.every((span) => covers(match, span) && writtenAsItsText(span));
  };
  return {
    anchors: onEach(runs.filter(isAnchored)).filter(({ type }) => ANCHORS.has(type.name)),
    written: onEach(runs).filter(
      (mark) =>
        WRITTEN.has(mark.type.name) &&
        !spellsMark(spelled, mark.type.name, match) &&
        !(mark.type.name === "link" && isReplaced(mark))
    ),
  };
}

function marksWritten(node: ProseMirrorNode, inACell: boolean): readonly Mark[] {
  if (!node.isText) return [];
  const text = node.text ?? "";
  const isBare = ({ type, attrs }: Mark) =>
    type.name === "link" &&
    !attrs.title &&
    (attrs.href === text || attrs.href === `http://${text}`) &&
    BARE_ADDRESS.test(text) &&
    !(inACell && text.includes("|"));
  return node.marks.filter((mark) => WRITTEN.has(mark.type.name) && !isBare(mark));
}

export function isInACell({ doc }: { doc: ProseMirrorNode }, start: number): boolean {
  const $start = doc.resolve(start);
  return $start.depth > 1 && CELLS.has($start.node(-1).type.name);
}

export function writtenBy(nodes: readonly ProseMirrorNode[], inACell: boolean): WrittenOver {
  const [first] = nodes;
  const last = nodes.at(-1);
  if (first === undefined || last === undefined) return { first: [], last: [], empty: true };
  const [opening, ending] = [first, last].map((node) => marksWritten(node, inACell));
  return { first: opening, last: ending, empty: false };
}

function rankOf({ type }: Mark): number {
  return (WRITTEN_MARKS as readonly string[]).indexOf(type.name);
}

function joins(mark: Mark, written: readonly Mark[], kept: readonly Mark[]): boolean {
  const outside = (to: readonly Mark[], from: readonly Mark[]) =>
    from.every((each) => rankOf(each) >= rankOf(mark) || each.isInSet(to));
  return mark.isInSet(written) && outside(kept, written) && outside(written, kept);
}

export function keptOnSpace(
  place: Textblock & { readonly inACell: boolean },
  { mark, from, to }: MarkedSpan,
  named: Range,
  written: WrittenOver,
  textOf: (nodes: readonly ProseMirrorNode[]) => string
): readonly string[] {
  if ((mark.type.name !== "strong" && mark.type.name !== "emphasis") || written.empty) return [];
  const over = written.blocksOver ?? named;
  const kept: string[] = [];
  if (from < over.from && over.from < to) {
    const before = inlineIn(place, { from, to: over.from });
    const text = textOf(before);
    const beside = marksWritten(before[before.length - 1], place.inACell);
    if (endsInSpace(text) && !joins(mark, written.first, beside)) kept.push(text);
  }
  if (from < over.to && over.to < to) {
    const behind = inlineIn(place, { from: over.to, to });
    const text = textOf(behind);
    const beside = marksWritten(behind[0], place.inACell);
    if (spaceAtTheStart(text) !== "" && !joins(mark, written.last, beside)) kept.push(text);
  }
  return kept;
}
