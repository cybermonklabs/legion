import type {
  BrokenBlock,
  SourceBlock,
  TextContext,
  TextCounts,
  TextPiece,
  TextPlace,
  TextReading,
  TextRefusal,
} from "@legion/contracts/dispatch-editor-text";
import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import type { RemarkParser } from "@milkdown/transformer";
import type { BlockSchema } from "./block-schema.js";
import { Lines } from "./block-seats.js";
import type { HeadlessProofEditor } from "./lib-headless.js";
import { lineFeedText } from "./line-feeds.js";
import { MarkdownCount } from "./markdown-counts.js";
import { withEvenRows } from "./part-reading.js";
import type { MarkdownParsedSpec } from "./proof-schema.js";
import { BlockRecord, type ReadBlock } from "./read-blocks.js";
import {
  type Definition,
  definitionsIn,
  referencesIn,
  spellDefinitionsInline,
} from "./server-definitions.js";
import {
  opensHtmlBeforeDefinitions,
  refusedBlocks,
  refusedNesting,
  refusedReference,
  refusedSize,
  refusedSpacing,
  ServerRefusal,
} from "./server-refusals.js";
import {
  closingFenceOf,
  fitsContentRule,
  type MdastNode,
  openingLineOf,
} from "./typed-block-drawing.js";
import { contentBreak } from "./typed-content.js";
import { utf8Offsets } from "./utf8-offsets.js";

interface TreeFacts {
  readonly links: boolean;
  readonly counts: TextCounts;
  readonly broken: readonly BrokenBlock[];
}

type PieceReading = TextReading<ProseMirrorNode>;
type ReadText = Omit<Extract<PieceReading, { kind: "answered" }>, "kind" | "written">;

export const STAND_IN = "x";

const BYTE_ORDER_MARK = "\ufeff";

const HOLDS_LINES_OF_A_QUOTE = new Set([
  "containerDirective",
  "footnoteDefinition",
  "list",
  "listItem",
]);

const UNREAD: TreeFacts = {
  links: false,
  counts: { elements: 0, nodes: 0, cells: 0 },
  broken: [],
};

const BLOCK_TYPES: Readonly<Record<string, string>> = {
  blockquote: "blockquote",
  code: "code_block",
  footnoteDefinition: "footnote_definition",
  heading: "heading",
  html: "paragraph",
  listItem: "list_item",
  paragraph: "paragraph",
  table: "table",
  thematicBreak: "hr",
};

function refusalOf(error: unknown): TextRefusal {
  if (error instanceof ServerRefusal) {
    return { kind: error.kind, reason: error.message, ...error.form };
  }
  if (error instanceof Error && error.constructor === Error) {
    return { kind: "schema", reason: error.message };
  }
  throw error;
}

export function refusalReason(error: unknown): string {
  return refusalOf(error).reason;
}

function blockTypeOf(node: MdastNode): string | undefined {
  if (node.type === "containerDirective") return node.name;
  if (node.type === "list") {
    return (node as { ordered?: boolean | null }).ordered ? "ordered_list" : "bullet_list";
  }
  return BLOCK_TYPES[node.type];
}

function opensFrontMatterAlone(text: string): boolean {
  const [first, ...rest] = text.split("\n");
  const fence = /^---[ \t]*$/;
  return fence.test(first) && !rest.some((line) => fence.test(line));
}

const FOOTNOTE_LABEL = /\[\^((?:[^\\[\]\s]|\\[^\s])+)\]/g;

export function labelKey(label: string): string {
  return label.toLowerCase().toUpperCase();
}

class TextOfAPiece {
  readonly text: string;
  readonly lead: readonly string[];
  readonly #given: string;
  readonly #mark: number;
  readonly #source: TextPiece["source"];
  readonly #sourceAt: (offset: number) => number;
  #bytes: ((offset: number) => number) | undefined;

  constructor({ markdown, place, source }: TextPiece) {
    const dropsMark = place === "whole" || (place === "opening" && source === "stored");
    this.#given = markdown;
    this.#source = source;
    this.#mark = dropsMark && markdown.startsWith(BYTE_ORDER_MARK) ? 1 : 0;
    const { text, sourceAt } = lineFeedText(markdown.slice(this.#mark));
    this.text = text;
    this.#sourceAt = sourceAt;
    const reads = text.startsWith(BYTE_ORDER_MARK) || (place === "inside" && /^---/.test(text));
    this.lead = reads ? [STAND_IN] : [];
  }

  endsInCr(offset: number): boolean {
    if (this.#source === "sent") return false;
    const at = this.#sourceAt(offset) + this.#mark;
    return this.#given[at] === "\r" && this.#given[at + 1] === "\n";
  }

  byteAt(offset: number): number {
    const own = Math.min(Math.max(offset, 0), this.text.length);
    this.#bytes ??= utf8Offsets(this.#given);
    return this.#bytes(this.#sourceAt(own) + this.#mark);
  }
}

interface Within {
  readonly lead: readonly string[];
  readonly text: string;
  readonly piece: TextOfAPiece;
  readonly notes: readonly string[];
}

function offsetsOf({ position }: MdastNode): { start: number; end: number } {
  return { start: position?.start?.offset as number, end: position?.end?.offset as number };
}

function endsInAnOpenBlock(blocks: readonly MdastNode[], source: string): boolean {
  let block = blocks.at(-1);
  while (block !== undefined) {
    if (block.type === "containerDirective") {
      return closingFenceOf(block, source, openingLineOf(block, source)) === undefined;
    }
    if (block.type === "code") return !closesItsFence(block, source);
    block = block.children?.at(-1);
  }
  return false;
}

function endBeforeBlankLines(source: string, from: number, to: number): number {
  let end = to;
  for (let at = to - 1; at >= from && " \t>\n".includes(source[at]); at--) {
    if (source[at] === "\n") end = at;
  }
  return end;
}

function closesItsFence(code: MdastNode, source: string): boolean {
  const { start, end } = offsetsOf(code);
  const lines = source.slice(start, endBeforeBlankLines(source, start, end)).split("\n");
  if (!/^(?:`{3}|~{3})/.test(lines[0])) return true;
  if (code.value) return lines.length >= code.value.trimEnd().split("\n").length + 2;
  return lines.length > 1 && /(?:`{3}|~{3})$/.test(lines[lines.length - 1]);
}

function endOf(node: MdastNode, source: string): number {
  const { start, end } = offsetsOf(node);
  const runsOn = node.type === "code" && !closesItsFence(node, source);
  if (!runsOn && !HOLDS_LINES_OF_A_QUOTE.has(node.type)) return end;
  const last = node.children?.at(-1);
  const floor = last?.position?.end?.offset === undefined ? 0 : endOf(last, source);
  return Math.max(endBeforeBlankLines(source, start, end), floor);
}

interface Span {
  readonly from: number;
  readonly to: number;
}

const NOWHERE: Span = { from: -1, to: -1 };

const CLOSING_BAR = /(?:^|[^\\])(?:\\\\)*\|$/;

function cellSpan(cell: MdastNode, source: string): Span {
  const { start, end } = offsetsOf(cell);
  const opened = source.slice(start, end).replace(/^\|?[ \t]*/, "");
  const words = opened.replace(CLOSING_BAR, (bar) => bar.slice(0, -1)).replace(/[ \t]*$/, "");
  const from = end - opened.length;
  return words === "" ? NOWHERE : { from, to: from + words.length };
}

const OPENS_WITH_A_PARAGRAPH = new Set([
  "blockquote",
  "containerDirective",
  "footnoteDefinition",
  "listItem",
]);

function emptyPlaceIn(container: MdastNode, source: string): Span {
  if (!OPENS_WITH_A_PARAGRAPH.has(container.type)) return NOWHERE;
  const lineEnd = source.indexOf("\n", offsetsOf(container).start);
  let at = lineEnd < 0 ? source.length : lineEnd;
  if (container.type === "containerDirective") {
    at += /^\n?[> \t]*/.exec(source.slice(at))?.[0].length ?? 0;
  }
  const [first] = container.children ?? [];
  const from = first === undefined ? at : spanOf({ node: first }, source).from;
  const place = Math.min(at, from < 0 ? at : from);
  return { from: place, to: place };
}

function spanOf({ node, within }: Pick<ReadBlock, "node" | "within">, source: string): Span {
  if (node === undefined) return within === undefined ? NOWHERE : emptyPlaceIn(within, source);
  const start = node.position?.start?.offset;
  if (start === undefined) return NOWHERE;
  if (node.type === "tableCell") return cellSpan(node, source);
  const lastInItem = node.type === "listItem" ? node.children?.at(-1) : undefined;
  const to = endOf(lastInItem ?? node, source);
  if (node.type === "paragraph" && /^\[[ xX]\]/.test(source.slice(start, start + 3))) {
    return { from: node.children?.[0]?.position?.start?.offset ?? start, to };
  }
  return { from: start + source.slice(start).search(/[^ \t]|$/), to };
}

function composed({ lead, text, notes }: Within): string {
  return [...lead, text, ...notes].join("\n\n");
}

function textStartsAt({ lead }: Within): number {
  return lead.reduce((length, block) => length + block.length + 2, 0);
}

function startsIn(within: Within): (node: MdastNode) => boolean {
  const from = textStartsAt(within);
  return ({ position }) => {
    const start = position?.start?.offset ?? 0;
    return start >= from && start < from + within.text.length;
  };
}

function ownBlocksOf(tree: MdastNode, within: Within): readonly MdastNode[] {
  return (tree.children ?? []).filter(startsIn(within));
}

function swallowsTheStandIn(tree: MdastNode, within: Within): boolean {
  if (within.notes.length === 0) return false;
  const stands = composed(within).length - STAND_IN.length;
  return tree.children?.at(-1)?.position?.start?.offset !== stands;
}

function linesOf(
  within: Within,
  endsInCr = (offset: number) => within.piece.endsInCr(offset - textStartsAt(within))
): Lines {
  return new Lines(composed(within), 2 * within.lead.length, endsInCr);
}

function isDrawnAsText(schema: Schema, { type, name = "", children = [] }: MdastNode): boolean {
  return type === "containerDirective" && !fitsContentRule(schema, name, children);
}

interface ReadApart {
  readonly block: ProseMirrorNode;
  readonly read: readonly ReadBlock[];
}

function underPath(path: string, read: readonly ReadBlock[]): ReadBlock[] {
  return read.map((block) => ({ ...block, path: `${path}${block.path.slice(1)}` }));
}

function nodesIn(blocks: readonly MdastNode[]): MdastNode[] {
  return blocks.flatMap((node) => [node, ...nodesIn(node.children ?? [])]);
}

export class PieceReader {
  readonly #schema: BlockSchema;
  readonly #record: BlockRecord;
  #within: Within | undefined;
  #origin: TextPiece["source"] | "old" = "stored";
  #facts: TreeFacts = UNREAD;
  #endsOpen = false;
  #swallowed = false;

  constructor(schema: BlockSchema) {
    this.#schema = schema;
    this.#record = new BlockRecord((tree) => this.#inspect(tree));
  }

  readonly wrapSpec = <Spec extends MarkdownParsedSpec>(spec: Spec): Spec =>
    this.#record.wrapSpec(spec);

  readonly wrapRemark = (remark: RemarkParser): RemarkParser => this.#record.wrapRemark(remark);

  countsOf(markdown: string, place: TextPlace): TextCounts {
    const piece = new TextOfAPiece({ markdown, place, source: "stored" });
    const within = { piece, lead: piece.lead, text: piece.text, notes: [] };
    const tree = this.#record.treeOf(composed(within));
    return this.#factsOf(ownBlocksOf(tree, within), within).counts;
  }

  blocksOf(
    editor: HeadlessProofEditor,
    piece: TextPiece
  ): { readonly blocks: readonly ProseMirrorNode[]; readonly counts: TextCounts } {
    const text = new TextOfAPiece(piece);
    try {
      const read = this.#parse(editor, this.#withinItsDocument(text, piece), piece.source);
      const blocks = read.length > 0 ? read : [editor.schema.nodes.paragraph.create()];
      return { blocks, counts: this.#facts.counts };
    } finally {
      this.#within = undefined;
    }
  }

  read(editor: HeadlessProofEditor, piece: TextPiece): PieceReading {
    const text = new TextOfAPiece(piece);
    const within = this.#withinItsDocument(text, piece);
    const unclosed = piece.place === "opening" && opensFrontMatterAlone(text.text);
    const isOpen = () => piece.place !== "whole" && (unclosed || this.#endsOpen);
    try {
      const blocks = this.#parse(editor, within, piece.source);
      const read =
        blocks.length > 0 ? this.#readText(editor, text, blocks) : this.#emptyText(editor);
      return { kind: isOpen() ? "open" : "answered", ...read };
    } catch (error) {
      const wasOpen = isOpen();
      const { isUnread, ...read } = this.#readRefused(editor, text, piece, refusalOf(error));
      return { kind: (isUnread ? unclosed : wasOpen) ? "open" : "refused", ...read };
    } finally {
      this.#within = undefined;
    }
  }

  #inspect(tree: MdastNode): void {
    const within = this.#within;
    if (within === undefined) return;
    const lines = linesOf(within);
    let own = ownBlocksOf(tree, within);
    this.#facts = this.#factsOf(own, within);
    this.#endsOpen = endsInAnOpenBlock(own, lines.text);
    this.#swallowed = swallowsTheStandIn(tree, within);
    if (this.#isReadAgain(within)) return;
    const refuse = (refusal: ServerRefusal | undefined) => {
      if (refusal !== undefined) throw refusal;
    };
    refuse(refusedNesting(own, lines, this.#origin === "sent"));
    if (this.#origin === "sent") refuse(refusedSize(this.#facts.counts));
    if (this.#origin === "sent" && this.#facts.links && !opensHtmlBeforeDefinitions(own, lines)) {
      const { counts } = this.#facts;
      spellDefinitionsInline(tree, lines);
      own = ownBlocksOf(tree, within);
      const spelled = this.#factsOf(own, within);
      refuse(refusedSize(spelled.counts));
      const elements = Math.max(counts.elements, spelled.counts.elements);
      this.#facts = { ...spelled, links: true, counts: { ...spelled.counts, elements } };
    }
    refuse(refusedSpacing(own, lines));
    const readsOldTexts = this.#origin === "old";
    const first = refusedBlocks(own, lines, this.#schema).find(
      ({ readInOldTexts }) => !(readsOldTexts && readInOldTexts)
    );
    refuse(first?.refusal ?? refusedReference(tree, labelKey));
  }

  #own(): Within {
    if (this.#within === undefined) throw new TypeError("no piece is read");
    return this.#within;
  }

  #isReadAgain({ notes }: Within): boolean {
    return this.#swallowed || (notes.length > 0 && this.#endsOpen);
  }

  #withinItsDocument(piece: TextOfAPiece, { place, footnotes = [] }: TextContext): Within {
    const { lead, text } = piece;
    if (place === "whole") return { piece, lead, text, notes: [] };
    return { piece, lead, text, notes: [...this.#definitionsFor(text, footnotes), STAND_IN] };
  }

  #definitionsFor(text: string, footnotes: readonly string[]): string[] {
    if (footnotes.length === 0) return [];
    const spelled = new Set(Array.from(text.matchAll(FOOTNOTE_LABEL), ([, label]) => label));
    if (spelled.size === 0) return [];
    const defined = new Set(footnotes.map(labelKey));
    const definitions = Array.from(spelled, (label) => `[^${label}]: ${STAND_IN}`).join("\n\n");
    const read = this.#record.treeOf(definitions).children ?? [];
    return read.flatMap((node) => {
      const { label } = node as { label?: string };
      if (node.type !== "footnoteDefinition" || !defined.has(labelKey(label ?? ""))) return [];
      const { start, end } = offsetsOf(node);
      return [definitions.slice(start, end)];
    });
  }

  #parse(
    editor: HeadlessProofEditor,
    piece: Within,
    source: TextPiece["source"] | "old"
  ): readonly ProseMirrorNode[] {
    this.#origin = source;
    const parse = (within: Within) => {
      this.#facts = UNREAD;
      this.#endsOpen = false;
      this.#swallowed = false;
      this.#within = within;
      return withEvenRows(editor.parseMarkdown(composed(within))).children;
    };
    const { lead, text, notes } = piece;
    const all = parse(piece);
    if (!this.#isReadAgain(piece)) return all.slice(lead.length, all.length - notes.length);
    const before = lead.length === 0 && text.startsWith("---") ? [] : [...lead, ...notes];
    return parse({ ...piece, lead: before, notes: [] }).slice(before.length);
  }

  #emptyText(editor: HeadlessProofEditor): ReadText {
    const source = [{ path: "0", type: "paragraph", id: null, from: -1, to: -1 }];
    return {
      ...this.#facts,
      blocks: [editor.schema.nodes.paragraph.create()],
      starts: [-1],
      source,
    };
  }

  #readText(
    editor: HeadlessProofEditor,
    piece: TextOfAPiece,
    blocks: readonly ProseMirrorNode[]
  ): ReadText {
    const facts = this.#facts;
    const source = this.#placesOf(piece, this.#record.blocksOf(blocks, this.#own().lead.length));
    const starts = source.filter(({ path }) => !path.includes(".")).map(({ from }) => from);
    const written = facts.broken.length > 0 ? this.#blocksAsWritten(editor) : undefined;
    return {
      ...facts,
      blocks,
      starts,
      source: written === undefined ? source : this.#placesOf(piece, written),
    };
  }

  #blocksAsWritten(editor: HeadlessProofEditor): readonly ReadBlock[] | undefined {
    const { own, readable, itemOf } = this.#apart(editor);
    const drawn = new Set(nodesIn(own).filter((node) => isDrawnAsText(editor.schema, node)));
    if (drawn.size === 0) return undefined;
    const holdsDrawn = (node: MdastNode) => nodesIn([node]).some((inside) => drawn.has(inside));
    const listed = (node: MdastNode): (readonly ReadBlock[])[] => {
      if (!holdsDrawn(node)) {
        return readable(node).map(({ read }) => read);
      }
      const inside = (node.children ?? []).flatMap((child) => {
        const isWhole = node.type === "list" && !holdsDrawn(child);
        return isWhole ? [itemOf(node, child).read] : listed(child);
      });
      const type = blockTypeOf(node) as string;
      const { nodes } = editor.schema;
      const opensWith = inside[0] && nodes[inside[0][0].type];
      if (opensWith === undefined || !nodes[type].contentMatch.matchType(opensWith)) {
        inside.unshift([{ path: "0", type: "paragraph", id: null, within: node }]);
      }
      const block = { path: "0", type, id: node.attributes?.id ?? null, node };
      return [[block, ...inside.flatMap((read, index) => underPath(`0.${index}`, read))]];
    };
    return own.flatMap(listed).flatMap((read, index) => underPath(`${index}`, read));
  }

  #placesOf(piece: TextOfAPiece, read: readonly ReadBlock[]): SourceBlock[] {
    return read.map((block) => {
      const { path, type, id, node } = block;
      const { from, to } = this.#bytesOf(piece, block);
      if (node?.type !== "containerDirective") return { path, type, id, from, to };
      const { id: _, ...attributes } = node.attributes ?? {};
      return { path, type, id, from, to, attributes };
    });
  }

  #bytesOf(piece: TextOfAPiece, block: Pick<ReadBlock, "node" | "within">): Span {
    const within = this.#own();
    const span = spanOf(block, composed(within));
    const offset = textStartsAt(within);
    const byteAt = (at: number) => (at < 0 ? -1 : piece.byteAt(at - offset));
    return { from: byteAt(span.from), to: byteAt(span.to) };
  }

  #readRefused(
    editor: HeadlessProofEditor,
    piece: TextOfAPiece,
    { source: origin }: TextPiece,
    given: TextRefusal
  ): ReadText & { readonly refused: TextRefusal; readonly isUnread: boolean } {
    const facts = this.#facts;
    if (given.kind === "elements" || given.kind === "cells") {
      return { ...facts, refused: given, isUnread: true, blocks: [], starts: [], source: [] };
    }
    const { own, isRefused, readable } = this.#apart(editor);
    const lines = linesOf(this.#own());
    const nesting = (nodes: readonly MdastNode[]) =>
      refusedNesting(nodes, lines, origin === "sent");
    const isTooDeep = nesting(own) !== undefined;
    const index = own.findIndex((node) =>
      isTooDeep ? nesting([node]) !== undefined : isRefused(node)
    );
    const block = own[index] && { index, ...this.#bytesOf(piece, { node: own[index] }) };
    const refused = block === undefined ? given : { ...given, block };
    if (origin === "sent" || isTooDeep) {
      return { ...facts, refused, isUnread: isTooDeep, blocks: [], starts: [], source: [] };
    }
    const blocks: ProseMirrorNode[] = [];
    const starts: number[] = [];
    const read: ReadBlock[] = [];
    for (const node of own) {
      for (const apart of readable(node)) {
        read.push(...underPath(`${blocks.length}`, apart.read));
        blocks.push(apart.block);
        starts.push(this.#bytesOf(piece, apart.read[0]).from);
      }
    }
    const source = this.#sourceOfAnOldText(editor, piece) ?? this.#placesOf(piece, read);
    return { ...facts, refused, isUnread: false, blocks, starts, source };
  }

  #treeWithoutDefinitions(within: Within): MdastNode | undefined {
    if (this.#origin !== "sent") return undefined;
    const tree = this.#record.treeOf(composed(within));
    try {
      spellDefinitionsInline(tree, linesOf(within));
      return tree;
    } catch (error) {
      refusalOf(error);
      return undefined;
    }
  }

  #apart(editor: HeadlessProofEditor) {
    const within = this.#own();
    const text = composed(within);
    const tree = this.#treeWithoutDefinitions(within) ?? this.#record.treeOf(text);
    const own = ownBlocksOf(tree, within);
    const holdsOneOf = (lines: Lines) => {
      const refused = new Set(refusedBlocks(own, lines, this.#schema).map(({ seat }) => seat.node));
      return (node: MdastNode) => nodesIn([node]).some((inside) => refused.has(inside));
    };
    const holdsRefused = holdsOneOf(linesOf(within));
    const holdsUnread = holdsOneOf(linesOf(within, () => false));
    const isOwn = startsIn(within);
    const definitions = definitionsIn(tree.children ?? []).map(({ node }): Definition => node);
    const parse = (children: readonly MdastNode[]): ReadApart[] => {
      const named = new Set(
        referencesIn({ type: "root", children: [...children] }).map(({ identifier }) => identifier)
      );
      const used = definitions.filter(({ identifier }) => named.has(identifier));
      const copy: MdastNode = JSON.parse(
        JSON.stringify({ type: "root", children: [...children, ...used] })
      );
      const read = this.#record.insteadOfTheText(copy, () => editor.parseMarkdown(text));
      const tops = withEvenRows(read).children;
      const all = this.#record.blocksOf(tops);
      return tops.map((block, index) => {
        const inside = all.filter(({ path }) => path.split(".")[0] === `${index}`);
        return {
          block,
          read: inside.map((own) => ({ ...own, path: own.path.replace(/^\d+/, "0") })),
        };
      });
    };
    const alone = (node: MdastNode): ReadApart[] | undefined => {
      if (holdsUnread(node)) return undefined;
      try {
        return parse([node]);
      } catch (error) {
        refusalOf(error);
        return undefined;
      }
    };
    const shell = (node: MdastNode, type: string, attrs: object, inside: readonly ReadApart[]) => {
      const block = editor.schema.nodes[type].create(
        attrs,
        inside.map(({ block }) => block)
      );
      const own = { path: "0", type, id: null, node };
      const read = [own, ...inside.flatMap(({ read }, index) => underPath(`0.${index}`, read))];
      return { block, read };
    };
    const itemOf = (list: MdastNode, item: MdastNode): ReadApart => {
      const [read] = alone({ ...list, children: [item] }) ?? [];
      if (read !== undefined) {
        const inside = read.read.filter(({ path }) => path.startsWith("0.0"));
        return {
          block: read.block.child(0),
          read: inside.map((own) => ({ ...own, path: own.path.slice(2) })),
        };
      }
      const { checked = null } = item as { checked?: boolean | null };
      const attrs = { checked, label: "•", listType: "bullet", spread: false };
      return shell(item, "list_item", attrs, (item.children ?? []).flatMap(readable));
    };
    const readable = (node: MdastNode): ReadApart[] => {
      if (!isOwn(node)) return [];
      const read = alone(node);
      if (read !== undefined) return read;
      const { children = [] } = node;
      switch (node.type) {
        case "list":
          return [
            shell(
              node,
              blockTypeOf(node) as string,
              { order: null, spread: null },
              children.map((item) => itemOf(node, item))
            ),
          ];
        case "containerDirective":
          return children.flatMap(readable);
        case "blockquote":
        case "footnoteDefinition": {
          const inside = children.flatMap(readable);
          if (inside.length === 0) return [];
          const { label = null } = node as { label?: string | null };
          const attrs = node.type === "blockquote" ? {} : { label };
          return [shell(node, blockTypeOf(node) as string, attrs, inside)];
        }
      }
      return [];
    };
    const isRefused = (node: MdastNode) => holdsRefused(node) || alone(node) === undefined;
    return { own, isRefused, readable, itemOf };
  }

  #sourceOfAnOldText(
    editor: HeadlessProofEditor,
    piece: TextOfAPiece
  ): readonly SourceBlock[] | undefined {
    try {
      return this.#readText(editor, piece, this.#parse(editor, this.#own(), "old")).source;
    } catch (error) {
      refusalOf(error);
      return undefined;
    }
  }

  #factsOf(blocks: readonly MdastNode[], within: Within): TreeFacts {
    const counts = new MarkdownCount(composed(within));
    const broken: BrokenBlock[] = [];
    let links = false;
    const linesBefore = 2 * within.lead.length;
    const look = (node: MdastNode) => {
      if (node.type === "definition") links = true;
      if (node.type === "containerDirective") {
        const own = (node.children ?? []).flatMap((child) => blockTypeOf(child) ?? []);
        const type = node.name ?? "";
        const wrong = contentBreak(
          this.#schema,
          type,
          own.length > 0 ? ["paragraph", ...own] : own
        );
        const line = (node.position?.start?.line ?? 1) - linesBefore;
        if (wrong !== undefined) {
          broken.push({ type, id: node.attributes?.id ?? null, line, ...wrong });
        }
      }
      node.children?.forEach(look);
    };
    for (const block of blocks) {
      counts.add(block);
      look(block);
    }
    const { elements, nodes, cells } = counts;
    return { links, counts: { elements, nodes, cells }, broken };
  }
}
