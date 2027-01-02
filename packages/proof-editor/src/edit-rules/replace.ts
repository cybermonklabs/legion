import { Fragment, Mark, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { Transform } from "@milkdown/prose/transform";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { blockNoun } from "../typed-content.js";
import { brokenBy, readAlone } from "./alone.js";
import { requireWholeBlockAt } from "./anchors.js";
import { codePipeProblem } from "./cells.js";
import { refuseCrossing } from "./crossing.js";
import { readFragment, repeatedId } from "./fragment.js";
import type { Range } from "./matches.js";
import type { AgentChange, Step } from "./messages.js";
import {
  matchedText,
  type NewText,
  opensTheDocument,
  readNewText,
  withoutDroppedSpace,
} from "./new-text.js";
import { type Placing, placeBlocks, rewrites } from "./placing.js";
import { quoted } from "./quoted.js";
import { blockIdAround, type FoundQuote, findQuote } from "./quotes.js";
import { readAtTheEnd, refersAhead, refuseMisread } from "./read-back.js";
import { idsIn, withInstead } from "./removal.js";
import { EditRefused, invalidOp, type Rule, type Run } from "./run.js";
import { shapeRefusal, typedBlockOf } from "./shape.js";
import { type CoveringMarks, isInACell, marksKept, type WrittenOver, writtenBy } from "./spans.js";

type Nodes = readonly ProseMirrorNode[];

const FIELD = "with";
const MARKDOWN_SPACE = " \t\n";
const COUNTS = ["two", "three", "four", "five", "six", "seven", "eight", "nine"];
const BLOCK_HTML = "outside Proof schema: block HTML is not accepted by Proof";

export function marked(line: Nodes, { anchors, written }: CoveringMarks): Nodes {
  return line.map((node) => {
    if (!node.isText) return node;
    const types = new Set(node.marks.map(({ type }) => type));
    const added = written.filter(({ type }) => !types.has(type));
    return node.mark(Mark.setFrom([...node.marks, ...anchors, ...added]));
  });
}

function withSpaceBeside({ block, start, from, to }: FoundQuote): Range {
  const text = block.textBetween(0, block.content.size, undefined, "\uFFFC");
  const isSpace = (at: number) => at < text.length && MARKDOWN_SPACE.includes(text[at]);
  let [first, last] = [from - start, to - start];
  while (first > 0 && isSpace(first - 1)) first--;
  while (isSpace(last)) last++;
  return { from: start + first, to: start + last };
}

function writtenOver(run: Run, change: AgentChange, found: FoundQuote): WrittenOver {
  const spent = { ...run.spent };
  try {
    const marks = marksKept([found], found, found.spelled);
    const { line } = readNewText(run, change, found, marks.written);
    return line === undefined
      ? { first: [], last: [], empty: false, blocksOver: withSpaceBeside(found) }
      : writtenBy(marked(line, marks), isInACell(run, found.start));
  } catch (error) {
    if (!(error instanceof EditRefused)) throw error;
    return { first: [], last: [], empty: false };
  } finally {
    Object.assign(run.spent, spent);
  }
}

export function blockNames(blocks: Nodes): string {
  const types = blocks.map(({ type }) => type.name);
  const starts = [...types.keys()].filter((at) => types[at] !== types[at - 1]);
  const names = starts.map((at, index) => {
    const count = (starts[index + 1] ?? types.length) - at;
    const noun = blockNoun(types[at]);
    return count === 1 ? noun : `${COUNTS[count - 2] ?? count} ${noun.replace(/^an? /, "")}s`;
  });
  const last = names.pop() ?? "";
  return names.length === 0 ? last : `${names.join(", ")} and ${last}`;
}

function ancestorsOf(run: Run, { start }: FoundQuote): Nodes {
  const $start = run.doc.resolve(start);
  return Array.from({ length: $start.depth - 1 }, (_, above) => $start.node(-1 - above));
}

function holderOf(run: Run, found: FoundQuote): ProseMirrorNode | undefined {
  return ancestorsOf(run, found).find(({ type }) => typedBlockOf(type));
}

interface Judged {
  readonly before: ProseMirrorNode;
  readonly after: Nodes;
}

function changedBlocks(run: Run, next: ProseMirrorNode, { start }: FoundQuote): Judged {
  const index = run.doc.resolve(start).index(0);
  const grown = Math.max(0, next.childCount - run.doc.childCount);
  return { before: run.doc.child(index), after: next.children.slice(index, index + grown + 1) };
}

function refuseUnreadable(run: Run, next: ProseMirrorNode, found: FoundQuote, words: string): void {
  const { before, after } = changedBlocks(run, next, found);
  const pipes = codePipeProblem([before], after, { opening: FIELD, value: words });
  if (pipes !== undefined) throw invalidOp(FIELD, pipes);
  const held = [readAlone(run, run.doc, before)];
  const read = after.map((block) => readAlone(run, next, block));
  const unreadable = brokenBy((each) => each.unreadable, held, read)?.reason;
  if (unreadable?.startsWith(BLOCK_HTML)) {
    throw invalidOp(
      FIELD,
      `with ${quoted(words)} is HTML that opens a block where it lands, and the Proof schema carries no block HTML; keep the HTML inside a line, where it opens no block`
    );
  }
  if (unreadable !== undefined) {
    throw invalidOp(
      FIELD,
      `with ${quoted(words)} leaves markdown the document cannot read back where it lands (${unreadable}); write it inside a line of text, or insert the block you mean as its own block`
    );
  }
  const reshaped = brokenBy((each) => each.reshaped, held, read)?.reason;
  if (reshaped === undefined) return;
  throw invalidOp(
    FIELD,
    `with ${quoted(words)} is text the document reads back as another block where it lands (${reshaped}); write it inside a line of text`
  );
}

function refuseReshaping(run: Run, next: ProseMirrorNode, found: FoundQuote, words: string): void {
  const { before, after } = changedBlocks(run, next, found);
  const reshaped = brokenBy(
    (each) => each.reshaped,
    [readAlone(run, run.doc, before)],
    after.map((block) => readAlone(run, next, block))
  )?.reason;
  if (reshaped === undefined) return;
  const holder = holderOf(run, found)?.type.name ?? "block";
  throw invalidOp(
    FIELD,
    `with ${quoted(words)} changes how the ${holder} holding this code block reads back (${reshaped}); move the code block out of the ${holder}`
  );
}

export function withLine(
  run: Run,
  { block, start, from, to }: FoundQuote,
  line: Nodes,
  level?: number
): ProseMirrorNode {
  const content = block.content
    .cut(0, from - start)
    .append(Fragment.fromArray([...line]))
    .append(block.content.cut(to - start));
  const attrs = level === undefined ? block.attrs : { ...block.attrs, level };
  const next = withInstead(run, start - 1, [block.type.create(attrs, content, block.marks)]);
  const refusal = shapeRefusal(run.doc, next);
  if (refusal !== undefined) throw invalidOp(FIELD, refusal.message);
  return next;
}

function ticked(
  run: Run,
  next: ProseMirrorNode,
  { start }: FoundQuote,
  checked: boolean | undefined
): ProseMirrorNode {
  if (checked === undefined) return next;
  const item = run.doc.resolve(start).before(-1);
  return new Transform(next).setNodeAttribute(item, "checked", checked).doc;
}

function replaceCode(
  run: Run,
  { find = "", with: words = "" }: AgentChange,
  found: FoundQuote
): Step {
  const text = withoutDroppedSpace(find, words, matchedText(found));
  const line = text === "" ? [] : [run.schema.text(text)];
  const next = withLine(run, found, marked(line, marksKept([found], found, found.spelled)));
  refuseReshaping(run, next, found, words);
  return run.step(next);
}

function replaceLine(
  run: Run,
  { with: words = "" }: AgentChange,
  found: FoundQuote,
  { line = [], level, checked }: NewText,
  marks: CoveringMarks
): Step {
  const onOneLine = found.block.type.name === "heading" || isInACell(run, found.start);
  if (onOneLine && line.some(({ type }) => type.name === "hardbreak")) {
    throw invalidOp(
      FIELD,
      `with ${quoted(words)} carries a hard break, which a heading or a table cell cannot hold: it is written on one line, so the break would end the block there; write the text without the break, or insert a new block after this one`
    );
  }
  const next = ticked(run, withLine(run, found, marked(line, marks), level), found, checked);
  refuseUnreadable(run, next, found, words);
  const step = run.step(next);
  const written = run.schema.nodes.paragraph.create(null, [...line]);
  if (refersAhead(run, [written])) readAtTheEnd(run, FIELD);
  return step;
}

function anchored(blocks: Nodes, anchors: readonly Mark[]): Nodes | undefined {
  for (const [index, block] of blocks.entries()) {
    const { name } = block.type;
    if (name === "table") continue;
    const isLine = name === "paragraph" || name === "heading";
    const children =
      isLine && block.children.some(({ isText }) => isText)
        ? marked(block.children, { anchors, written: [] })
        : anchored(block.children, anchors);
    if (children === undefined) continue;
    const carrying = block.copy(Fragment.fromArray([...children]));
    return [...blocks.slice(0, index), carrying, ...blocks.slice(index + 1)];
  }
  return undefined;
}

function withAnchors(blocks: Nodes, { anchors }: CoveringMarks, opening: string): Nodes {
  if (anchors.length === 0) return blocks;
  const carrying = anchored(blocks, anchors);
  if (carrying !== undefined) return carrying;
  throw invalidOp(
    FIELD,
    `${opening}, and the match is inside an open comment or ask, which quotes the words being rewritten; ${blockNames(blocks)} holds no line of text to carry that quote; write a line of text with the blocks, or insert the blocks beside this block and leave the quoted text alone`
  );
}

function timesIn(doc: ProseMirrorNode, id: string): number {
  return idsIn(doc).filter((each) => each === id).length;
}

export function idRepeated(
  run: Run,
  next: ProseMirrorNode,
  ids: readonly string[]
): string | undefined {
  return ids.find((id) => {
    const added = timesIn(next, id) - timesIn(run.doc, id);
    return added > 1 || (added > 0 && run.holds(id));
  });
}

function standsIn(next: ProseMirrorNode, holder: ProseMirrorNode, written: Nodes): boolean {
  let held: readonly string[] | undefined;
  next.descendants((node) => {
    if (node.type === holder.type && blockIdOf(node) === blockIdOf(holder)) held ??= idsIn(node);
    return held === undefined && !node.isTextblock;
  });
  return written.every((block) => {
    const id = blockIdOf(block);
    return id === null || held?.includes(id);
  });
}

function placed(placing: Placing, words: string, opening: string) {
  if (placing.is === "placed") return placing;
  throw invalidOp(
    FIELD,
    placing.is === "no room"
      ? `${opening}, which no part of the document can hold where the match sits; write the match's new text alone, or insert the blocks beside the block the match is in`
      : `with ${quoted(words)} replaces a match running across blocks that writing it would join, which the document cannot hold together (${placing.refusal.message}); match text inside one block`
  );
}

function replaceByBlocks(
  run: Run,
  change: AgentChange,
  found: FoundQuote,
  { markdown, checked }: NewText,
  marks: CoveringMarks
): Step {
  const { with: words = "" } = change;
  const removed = withSpaceBeside(found);
  const writes = (asked: AgentChange, at: FoundQuote) => writtenOver(run, asked, at);
  refuseCrossing(run, change, found, { removed, writes });
  const opensDocument = opensTheDocument(run, found);
  const read = readFragment(run, markdown, { parent: undefined, opensDocument }, FIELD);
  const opening = `with ${quoted(words)} writes ${blockNames(read.blocks)}`;
  const blocks = withAnchors(read.blocks, marks, opening);
  if (found.block.type.name === "heading") {
    throw invalidOp(
      FIELD,
      `${opening}, and the match is in a heading, which holds one line of text and no block of its own; write the heading's new text alone, or insert the blocks after the heading`
    );
  }
  if (isInACell(run, found.start)) {
    throw invalidOp(
      FIELD,
      `${opening}, and the match is in a table cell, which holds one paragraph of text; write the cell's new text alone, or insert the blocks after the table`
    );
  }
  const { next: spliced, written } = placed(
    placeBlocks(run, found, removed, blocks),
    words,
    opening
  );
  const holder = holderOf(run, found);
  if (holder && !rewrites(blocks, holder) && !standsIn(spliced, holder, written)) {
    const name = holder.type.name.replaceAll("_", " ");
    throw invalidOp(
      FIELD,
      `${opening}, and the ${name} holding the match cannot hold them, so they would stand outside it; write the new text as paragraphs, which the ${name} holds, or insert the blocks after it`
    );
  }
  const next = ticked(run, spliced, found, checked);
  const repeated = idRepeated(run, next, read.ids);
  if (repeated !== undefined) throw invalidOp(FIELD, repeatedId(repeated));
  refuseUnreadable(run, next, found, words);
  const before = run.doc;
  const step = run.step(next);
  if (refersAhead(run, written)) readAtTheEnd(run, FIELD);
  else refuseMisread(run, before, { field: FIELD, inAnItem: true });
  return step;
}

function rewrittenBlock(run: Run, found: FoundQuote, blocks: Nodes): string | undefined {
  let rewritten: string | undefined;
  for (const ancestor of ancestorsOf(run, found)) {
    if (!typedBlockOf(ancestor.type) || !rewrites(blocks, ancestor)) break;
    rewritten = blockIdOf(ancestor) ?? undefined;
  }
  return rewritten;
}

export const replaceText: Rule<AgentChange> = (run, change) => {
  const { find, occurrence } = change;
  if (!find) throw invalidOp("find");
  const found = findQuote(run, "find", find, occurrence);
  const { block, start } = found;
  const writes = (asked: AgentChange, at: FoundQuote) => writtenOver(run, asked, at);
  refuseCrossing(run, change, found, { removed: found, writes });
  const quoteBlock = blockIdAround(run, found);
  const guard = quoteBlock === undefined ? {} : { quoteBlock };
  const isInATypedBlock =
    block.type.name === "paragraph" && typedBlockOf(run.doc.resolve(start).node(-1).type);
  if (!isInATypedBlock) run.guard = guard;
  requireWholeBlockAt(run, run.doc.resolve(start).before(1));
  if (block.type.name === "code_block") return replaceCode(run, change, found);
  const marks = marksKept([found], found, found.spelled);
  const words = readNewText(run, change, found, marks.written);
  const rewritten = isInATypedBlock && rewrittenBlock(run, found, words.blocks ?? []);
  run.guard = { ...guard, ...(rewritten && { rewrites: rewritten }) };
  return words.line === undefined
    ? replaceByBlocks(run, change, found, words, marks)
    : replaceLine(run, change, found, words, marks);
};
