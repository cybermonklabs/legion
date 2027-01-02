import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/prose/model";
import { admitsAfterContent, namedBlock } from "./fits.js";
import type { AgentChange, NamedBlock } from "./messages.js";
import { blockIdAround, blockNotFound, findQuote, nearestOf, textOf } from "./quotes.js";
import { LISTS } from "./removal.js";
import { EditRefused, invalidOp, Lacking, type Run } from "./run.js";

const NEAREST_HEADING_LENGTH = 120;

export interface Anchor {
  readonly field: "after" | "before";
  readonly written: string;
  readonly edge: boolean;
  readonly from: number;
  readonly to: number;
}

export interface Boundary {
  readonly holder: number | undefined;
  readonly index: number;
  readonly outer?: NamedBlock;
}

interface Found {
  readonly from: number;
  readonly to: number;
}

interface Heading extends Found {
  readonly text: string;
}

function headingsOf(run: Run): readonly Heading[] {
  const headings: Heading[] = [];
  run.doc.forEach((block, from) => {
    if (block.type.name !== "heading") return;
    headings.push({ from, to: from + block.nodeSize, text: textOf(block.children) });
  });
  return headings;
}

function headingNotFound(run: Run, title: string, headings: readonly Heading[]): Error {
  if (!run.whole) return new Lacking({ is: "document" });
  const nearest = nearestOf(
    title,
    headings.map(({ text }) => text),
    NEAREST_HEADING_LENGTH
  );
  return new EditRefused({ kind: "heading not found", title, nearest });
}

function headingNamed(run: Run, title: string, occurrence: number | undefined): Found {
  if (title === "") throw invalidOp("heading");
  if (!run.whole && !run.request.words.includes(title)) {
    throw new Lacking({ is: "blocks with words", words: [title] });
  }
  const headings = headingsOf(run);
  const named = headings.filter(({ text }) => text === title);
  const chosen = occurrence === undefined && named.length === 1 ? named[0] : named[occurrence ?? -1];
  if (chosen !== undefined) return chosen;
  if (named.length === 0 || occurrence !== undefined) throw headingNotFound(run, title, headings);
  throw new EditRefused({
    kind: "anchor ambiguous",
    names: "heading anchor",
    target: title,
    candidates: named.map(({ from, to, text }) => ({ ...run.spanOf(from, to), context: text })),
  });
}

function placeOf(run: Run, change: AgentChange, field: string, written: string): Found {
  if (written === "start" || written === "end") {
    const at = run.edge(written);
    return { from: at, to: at };
  }
  if (written.startsWith("heading:")) {
    return headingNamed(run, written.slice("heading:".length), change.occurrence);
  }
  if (!written.startsWith("block:")) {
    const quote = findQuote(run, field, written, change.occurrence);
    const quoteBlock = blockIdAround(run, quote);
    run.guard = quoteBlock === undefined ? {} : { quoteBlock };
    return quote;
  }
  const id = written.slice("block:".length);
  if (id === "") throw invalidOp("block");
  const block = run.block(id);
  if (block === undefined) throw blockNotFound(run, change, field, id);
  return { from: block.pos, to: block.pos + block.node.nodeSize };
}

export function findAnchor(run: Run, change: AgentChange): Anchor {
  const { op, after, before } = change;
  const written = after || before;
  if (!written || (after && before)) {
    throw op === "insert"
      ? invalidOp(
          "after, before or into",
          "an insert names exactly one of after, before and into"
        )
      : invalidOp("after or before");
  }
  const field = after ? "after" : "before";
  const { from, to } = placeOf(run, change, field, written);
  return { field, written, edge: written === "start" || written === "end", from, to };
}

function holdsAnInsert({ type }: ProseMirrorNode): boolean {
  return (
    type.name === "blockquote" || type.name === "list_item" || type.spec.typedBlock !== undefined
  );
}

function holdsAList(node: ProseMirrorNode): boolean {
  return LISTS.has(node.type.name) || (node.type.name !== "list_item" && holdsAnInsert(node));
}

function outerOf($from: ResolvedPos, depth: number): NamedBlock | undefined {
  const outer = $from.node(depth - 1);
  return admitsAfterContent(outer, $from.node(depth)) ? namedBlock(outer) : undefined;
}

function besideTheChild(
  run: Run,
  { from, to, field }: Anchor,
  holds: (node: ProseMirrorNode) => boolean
): Boundary {
  const $from = run.doc.resolve(from);
  let depth = $from.sharedDepth(to);
  while (depth > 0 && !holds($from.node(depth))) depth--;
  const index = $from.index(depth) + (field === "after" ? 1 : 0);
  if (depth === 0) return { holder: undefined, index };
  const outer = outerOf($from, depth);
  return { holder: $from.before(depth), index, ...(outer && { outer }) };
}

export function blockBoundary(run: Run, anchor: Anchor): Boundary {
  return besideTheChild(run, anchor, holdsAnInsert);
}

export function listBoundary(run: Run, anchor: Anchor): Boundary {
  const block = run.doc.resolve(anchor.from).nodeAfter;
  const isTheList =
    block !== null && LISTS.has(block.type.name) && anchor.from + block.nodeSize === anchor.to;
  if (!isTheList) return besideTheChild(run, anchor, holdsAList);
  return { holder: anchor.from, index: anchor.field === "after" ? block.childCount : 0 };
}

export function requireWholeBlockAt(run: Run, pos: number): void {
  const $pos = run.doc.resolve(pos);
  const top = $pos.depth === 0 ? pos : $pos.before(1);
  if (run.seatsAt(top) !== undefined) throw run.lacksBlockAt(top);
}
