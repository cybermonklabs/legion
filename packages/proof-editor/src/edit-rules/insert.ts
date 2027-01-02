import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withBlockIds } from "../editor/schema/block-ids.js";
import { withoutUnwrittenMarks } from "../read-back.js";
import { blockNoun } from "../typed-content.js";
import {
  type Anchor,
  type Boundary,
  blockBoundary,
  findAnchor,
  listBoundary,
  requireWholeBlockAt,
} from "./anchors.js";
import { withChildren } from "./copies.js";
import { admitsAfterContent, introducedBreak } from "./fits.js";
import { readFragment, readSent, repeatedId } from "./fragment.js";
import type { AgentChange, Cause, Step } from "./messages.js";
import { quoted } from "./quoted.js";
import { blockNotFound } from "./quotes.js";
import { readAtTheEnd, refersAhead, refuseMisread } from "./read-back.js";
import { isBodyRow } from "./reader-refusals.js";
import { idsIn, LISTS } from "./removal.js";
import { EditRefused, type HeldBlock, invalidOp, type Run } from "./run.js";
import { outsideSchema, shapeRefusal, typedBlockOf, typedContentRefusal } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

const FIELD = "markdown";

const TABLE_TOO_WIDE = "table row exceeds table width";

const HOLDS_BLOCKS: ReadonlySet<string> = new Set([
  "blockquote",
  "footnote_definition",
  "list_item",
]);

const NUMBERED_LINE = /((?:^|: |that at )line )([0-9]+)/;

interface Landing {
  readonly next: ProseMirrorNode;
  readonly written: Nodes;
  readonly holder?: ProseMirrorNode;
  readonly field?: string;
}

function isEmptyParagraph(node: ProseMirrorNode | null): boolean {
  return node?.type.name === "paragraph" && node.childCount === 0;
}

function isBlankLine(line: string | undefined): boolean {
  return line !== undefined && /^[ \t\r]*$/.test(line);
}

function unfit(refusal: Cause | undefined, field = FIELD): void {
  if (refusal !== undefined) throw invalidOp(field, refusal.message);
}

function refuseHeldIds(run: Run, ids: readonly string[], field = FIELD): void {
  const held = ids.find((id) => run.holds(id));
  if (held !== undefined) throw invalidOp(field, repeatedId(held));
}

function landed(run: Run, { next, written, holder, field = FIELD }: Landing): Step {
  const before = run.doc;
  const step = run.step(next);
  for (const id of written.flatMap(idsIn)) run.wrote.add(id);
  if (refersAhead(run, written)) readAtTheEnd(run, field);
  else refuseMisread(run, before, { field, inAnItem: holder?.type.name === "list_item" });
  return step;
}

function rowAround(run: Run, { from, to }: Anchor): HeldBlock | undefined {
  const $from = run.doc.resolve(from);
  for (let depth = 1; depth <= $from.sharedDepth(to); depth++) {
    const node = $from.node(depth);
    const isRow = node.type.name === "table_row" || node.type.name === "table_header_row";
    if (isRow) return { node, pos: $from.before(depth) };
  }
  return undefined;
}

function rowsRead(run: Run, markdown: string, header: ProseMirrorNode): Nodes | undefined {
  const lines = markdown.split("\n");
  let first = 0;
  while (isBlankLine(lines[first])) first++;
  while (isBlankLine(lines.at(-1)) && lines.length > first) lines.pop();
  const rows = lines.slice(first);
  if (rows.length === 0 || header.childCount === 0 || !rows.every(isBodyRow)) return undefined;
  const headerLines = ["header", "---"].map(
    (cell) => `| ${header.children.map(() => cell).join(" | ")} |`
  );
  const spent = { ...run.spent };
  const reading = readSent(
    run,
    { markdown: `${[...headerLines, ...rows].join("\n")}\n`, place: "inside" },
    ({ wraps, message }, { row, block }) => {
      if (row !== undefined && block?.index === 0) {
        const reason = `${TABLE_TOO_WIDE}: got ${row.cells} cells, table has ${row.width}`;
        return new EditRefused({ kind: "error", wraps: TABLE_TOO_WIDE, message: reason });
      }
      const sentence = message.replace(
        NUMBERED_LINE,
        (_, before, line) => `${before}${Number(line) + first - headerLines.length}`
      );
      return wraps === "outside Proof schema"
        ? invalidOp(FIELD, sentence)
        : new EditRefused({ kind: "error", wraps, message: sentence });
    }
  );
  const [table, ...others] = reading.blocks;
  if (table?.type.name !== "table" || others.length > 0 || table.childCount !== rows.length + 1) {
    Object.assign(run.spent, spent);
    return undefined;
  }
  return table.children.slice(1);
}

function insertRows(run: Run, anchor: Anchor, markdown: string): Step | undefined {
  const row = rowAround(run, anchor);
  if (row === undefined) return undefined;
  requireWholeBlockAt(run, row.pos);
  const $row = run.doc.resolve(row.pos);
  const header = $row.parent.child(0);
  const read = rowsRead(run, markdown, header);
  if (read === undefined) return undefined;
  const aligned = read.map((each) => {
    const cells = withoutUnwrittenMarks(each).children.map((cell, column) => {
      const { alignment } = header.child(column).attrs;
      return cell.type.create({ ...cell.attrs, alignment }, cell.content);
    });
    return each.copy(Fragment.fromArray(cells));
  });
  const holder = $row.parent.copy(Fragment.fromArray(aligned));
  run.read = withBlockIds(holder, () => run.freshId()).children;
  const rows = run.read;
  const index = $row.index() + (anchor.field === "after" ? 1 : 0);
  const next = withChildren(run.doc, $row.before(), (children) => [
    ...children.slice(0, index),
    ...rows,
    ...children.slice(index),
  ]);
  unfit(shapeRefusal(run.doc, next));
  return landed(run, { next, written: rows });
}

function enclosingItem(run: Run, pos: number): ProseMirrorNode | undefined {
  const $pos = run.doc.resolve(pos);
  let depth = $pos.depth;
  while (depth > 0 && $pos.node(depth).type.name !== "list_item") depth--;
  return depth === 0 ? undefined : $pos.node(depth);
}

function asItems(run: Run, { node: list, pos }: HeldBlock, written: Nodes): Nodes {
  if (written.length === 1 && written[0].type === list.type) return written[0].children;
  const { list_item, paragraph } = run.schema.nodes;
  const attrs = { spread: false, ...enclosingItem(run, pos)?.attrs, blockId: null };
  return written.map((block) => list_item.create(attrs, [paragraph.create(), block]));
}

function fitted(run: Run, holder: HeldBlock | undefined, index: number, written: Nodes): Nodes {
  if (written.length === 1 && isEmptyParagraph(written[0])) return [];
  if (holder === undefined) return written;
  if (LISTS.has(holder.node.type.name)) return asItems(run, holder, written);
  const lacksText =
    holder.node.type.name === "list_item" &&
    index === 0 &&
    written.length > 0 &&
    written[0].type.name !== "paragraph";
  return lacksText ? [run.schema.nodes.paragraph.create(), ...written] : written;
}

function boundaryOf(run: Run, anchor: Anchor): Boundary {
  if (!anchor.edge) return blockBoundary(run, anchor);
  return { holder: undefined, index: anchor.written === "end" ? run.doc.childCount : 0 };
}

function opensTheDocument(run: Run, { holder, index }: Boundary): boolean {
  if (holder !== undefined || index > 0) return false;
  return run.doc.childCount === 0 || run.pathTo(0)[0] === 0;
}

function holderAt(run: Run, { holder }: Boundary): HeldBlock | undefined {
  if (holder === undefined) return undefined;
  requireWholeBlockAt(run, holder);
  return { node: run.doc.nodeAt(holder) as ProseMirrorNode, pos: holder };
}

function insertBeside(run: Run, anchor: Anchor, markdown: string): Step {
  let boundary = boundaryOf(run, anchor);
  let holder = holderAt(run, boundary);
  const replacesEverything =
    run.childCount(undefined) === 1 && isEmptyParagraph(run.doc.firstChild);
  const parent = holder && typedBlockOf(holder.node.type) && holder.node.type.name;
  const opensDocument = replacesEverything || opensTheDocument(run, boundary);
  const { blocks, ids } = readFragment(run, markdown, { parent, opensDocument }, FIELD);
  const allLists = blocks.length > 0 && blocks.every(({ type }) => LISTS.has(type.name));
  if (!anchor.edge && allLists) {
    boundary = listBoundary(run, anchor);
    holder = holderAt(run, boundary);
  }
  if (replacesEverything) {
    const holdsText = blocks.length > 0 && !(blocks.length === 1 && isEmptyParagraph(blocks[0]));
    const written = holdsText ? blocks : [run.schema.nodes.paragraph.create()];
    const next = withChildren(run.doc, undefined, () => written);
    unfit(shapeRefusal(run.doc, next));
    return landed(run, { next, written });
  }
  refuseHeldIds(run, ids);
  const { index, outer } = boundary;
  const children = (holder?.node ?? run.doc).children;
  const before = children.slice(0, index);
  const after = children.slice(index);
  const standsInside = blocks.find((block) => holder && admitsAfterContent(holder.node, block));
  const broken = holder && introducedBreak(holder.node, before, blocks, after);
  if (broken !== undefined) {
    throw new EditRefused({
      kind: "insert does not fit",
      op: "insert",
      field: anchor.field,
      anchor: anchor.written,
      ...broken,
      ...(outer && { outer }),
      ...(standsInside && { standsInside: standsInside.type.name }),
    });
  }
  const written = standsInside ? blocks : fitted(run, holder, index, blocks);
  const next =
    written.length === 0
      ? run.doc
      : withChildren(run.doc, holder?.pos, () => [...before, ...written, ...after]);
  const refusal = shapeRefusal(run.doc, next);
  unfit(refusal && !standsInside ? outsideSchema("replacement does not fit document") : refusal);
  return landed(run, { next, written, holder: holder?.node });
}

function insertInto(run: Run, change: AgentChange, id: string, markdown: string): Step {
  const held = run.block(id);
  if (held === undefined) throw blockNotFound(run, change, "into", id);
  const { type } = held.node;
  const typed = typedBlockOf(type);
  if (typed === undefined && !HOLDS_BLOCKS.has(type.name)) {
    throw invalidOp(
      "into",
      `block ${quoted(id)} is ${blockNoun(type.name)}, which holds no blocks: into names a block that holds others, such as a decision or an ask, and the markdown closes it; write beside this one with after or before`
    );
  }
  requireWholeBlockAt(run, held.pos);
  const { blocks, ids } = readFragment(
    run,
    markdown,
    { parent: type.name, opensDocument: false },
    FIELD
  );
  const next = withChildren(run.doc, held.pos, (children) => [...children, ...blocks]);
  const filled = next.nodeAt(held.pos) as ProseMirrorNode;
  unfit(shapeRefusal(held.node, filled));
  if (typed !== undefined) unfit(typedContentRefusal(filled));
  refuseHeldIds(run, ids);
  return landed(run, { next, written: blocks });
}

export function insertBlocks(run: Run, change: AgentChange): Step {
  const { markdown, into } = change;
  if (!markdown) throw invalidOp(FIELD);
  if (into) return insertInto(run, change, into.slice("block:".length), markdown);
  const anchor = findAnchor(run, change);
  return insertRows(run, anchor, markdown) ?? insertBeside(run, anchor, markdown);
}
