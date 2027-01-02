import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { RemarkParser } from "@milkdown/transformer";
import type { BlockSchema } from "./block-schema.js";
import type { HeadlessProofEditor } from "./lib-headless.js";
import { lineFeedText } from "./line-feeds.js";
import { type Counts, MarkdownCount } from "./markdown-counts.js";
import { withEvenRows } from "./part-reading.js";
import type { MarkdownParsedSpec } from "./proof-schema.js";
import { BlockRecord } from "./read-blocks.js";
import { closingFenceOf, type MdastNode, openingLineOf } from "./typed-block-drawing.js";
import { contentBreak } from "./typed-content.js";
import { utf8Offsets } from "./utf8-offsets.js";

export type Place = "whole" | "opening" | "inside";

export interface Context {
  readonly place: Place;
  readonly footnotes?: readonly string[];
}

export interface PieceOfText extends Context {
  readonly markdown: string;
  readonly source: "sent" | "stored";
}

export interface SourceBlock {
  readonly path: string;
  readonly type: string;
  readonly id: string | null;
  readonly from: number;
  readonly to: number;
  readonly attributes?: Readonly<Record<string, string>>;
}

export interface BrokenBlock {
  readonly type: string;
  readonly id: string | null;
  readonly line: number;
  readonly rule: string;
  readonly broke: string;
}

interface TreeFacts {
  readonly links: boolean;
  readonly counts: Counts;
  readonly broken: readonly BrokenBlock[];
}

interface ReadText extends TreeFacts {
  readonly blocks: readonly ProseMirrorNode[];
  readonly starts: readonly number[];
  readonly source: readonly SourceBlock[];
}

export type PieceReading =
  | (ReadText & { readonly kind: "answered" })
  | (ReadText & { readonly kind: "open"; readonly reason?: string })
  | (ReadText & { readonly kind: "refused"; readonly reason: string });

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
  paragraph: "paragraph",
  table: "table",
  thematicBreak: "hr",
};

export function refusalReason(error: unknown): string {
  if (error instanceof Error && error.constructor === Error) return error.message;
  throw error;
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
  readonly #sourceAt: (offset: number) => number;
  #bytes: ((offset: number) => number) | undefined;

  constructor({ markdown, place, source }: PieceOfText) {
    const dropsMark = place === "whole" || (place === "opening" && source === "stored");
    this.#given = markdown;
    this.#mark = dropsMark && markdown.startsWith(BYTE_ORDER_MARK) ? 1 : 0;
    const { text, sourceAt } = lineFeedText(markdown.slice(this.#mark));
    this.text = text;
    this.#sourceAt = sourceAt;
    const reads = text.startsWith(BYTE_ORDER_MARK) || (place === "inside" && /^---/.test(text));
    this.lead = reads ? [STAND_IN] : [];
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

function spanOf(node: MdastNode | undefined, source: string): { from: number; to: number } {
  const start = node?.position?.start?.offset;
  if (node === undefined || start === undefined) return { from: -1, to: -1 };
  const to = endOf(node, source);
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

function ownBlocksOf(tree: MdastNode, within: Within): readonly MdastNode[] {
  const from = textStartsAt(within);
  return (tree.children ?? []).filter((child) => {
    const start = child.position?.start?.offset ?? 0;
    return start >= from && start < from + within.text.length;
  });
}

function swallowsTheStandIn(tree: MdastNode, within: Within): boolean {
  if (within.notes.length === 0) return false;
  const stands = composed(within).length - STAND_IN.length;
  return tree.children?.at(-1)?.position?.start?.offset !== stands;
}

export class PieceReader {
  readonly #schema: BlockSchema;
  readonly #record: BlockRecord;
  #within: Within = { lead: [], text: "", notes: [] };
  #facts: TreeFacts = UNREAD;
  #endsOpen = false;
  #swallowed = false;

  constructor(schema: BlockSchema) {
    this.#schema = schema;
    this.#record = new BlockRecord((tree) => {
      const own = ownBlocksOf(tree, this.#within);
      this.#facts = this.#factsOf(own, this.#within);
      this.#endsOpen = endsInAnOpenBlock(own, composed(this.#within));
      this.#swallowed = swallowsTheStandIn(tree, this.#within);
    });
  }

  readonly wrapSpec = <Spec extends MarkdownParsedSpec>(spec: Spec): Spec =>
    this.#record.wrapSpec(spec);

  readonly wrapRemark = (remark: RemarkParser): RemarkParser => this.#record.wrapRemark(remark);

  readonly withoutRecord = (remark: RemarkParser): RemarkParser =>
    this.#record.withoutRecord(remark);

  countsOf(markdown: string, place: Place): Counts {
    const piece = new TextOfAPiece({ markdown, place, source: "stored" });
    const within = { lead: piece.lead, text: piece.text, notes: [] };
    const tree = this.#record.treeOf(composed(within));
    return this.#factsOf(ownBlocksOf(tree, within), within).counts;
  }

  blocksOf(editor: HeadlessProofEditor, piece: PieceOfText): readonly ProseMirrorNode[] {
    const text = new TextOfAPiece(piece);
    const blocks = this.#parse(editor, this.#withinItsDocument(text, piece));
    return blocks.length > 0 ? blocks : [editor.schema.nodes.paragraph.create()];
  }

  read(editor: HeadlessProofEditor, piece: PieceOfText): PieceReading {
    const text = new TextOfAPiece(piece);
    const within = this.#withinItsDocument(text, piece);
    const unclosed = piece.place === "opening" && opensFrontMatterAlone(text.text);
    const isOpen = () => piece.place !== "whole" && (unclosed || this.#endsOpen);
    try {
      const blocks = this.#parse(editor, within);
      const read = blocks.length > 0 ? this.#readText(text, blocks) : this.#emptyText(editor);
      return { kind: isOpen() ? "open" : "answered", ...read };
    } catch (error) {
      const reason = refusalReason(error);
      const facts = { ...this.#facts, blocks: [], starts: [], source: [] };
      return { kind: isOpen() ? "open" : "refused", reason, ...facts };
    }
  }

  #withinItsDocument({ lead, text }: TextOfAPiece, { place, footnotes = [] }: Context): Within {
    if (place === "whole") return { lead, text, notes: [] };
    return { lead, text, notes: [...this.#definitionsFor(text, footnotes), STAND_IN] };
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

  #parse(editor: HeadlessProofEditor, piece: Within): readonly ProseMirrorNode[] {
    const parse = (within: Within) => {
      this.#facts = UNREAD;
      this.#endsOpen = false;
      this.#swallowed = false;
      this.#within = within;
      return withEvenRows(editor.parseMarkdown(composed(within))).children;
    };
    const { lead, text, notes } = piece;
    const all = parse({ lead, text, notes });
    if (!this.#swallowed && !(notes.length > 0 && this.#endsOpen)) {
      return all.slice(lead.length, all.length - notes.length);
    }
    const before = lead.length === 0 && text.startsWith("---") ? [] : [...lead, ...notes];
    return parse({ lead: before, text, notes: [] }).slice(before.length);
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

  #readText(piece: TextOfAPiece, blocks: readonly ProseMirrorNode[]): ReadText {
    const text = composed(this.#within);
    const offset = textStartsAt(this.#within);
    const source = this.#record
      .blocksOf(blocks, this.#within.lead.length)
      .map((block): SourceBlock => {
        const { path, type, id, node } = block;
        const span = spanOf(node, text);
        const from = span.from < 0 ? -1 : piece.byteAt(span.from - offset);
        const to = span.to < 0 ? -1 : piece.byteAt(span.to - offset);
        if (node?.type !== "containerDirective") return { path, type, id, from, to };
        const { id: _, ...attributes } = node.attributes ?? {};
        return { path, type, id, from, to, attributes };
      });
    const starts = source.filter(({ path }) => !path.includes(".")).map(({ from }) => from);
    return { ...this.#facts, blocks, starts, source };
  }

  #factsOf(blocks: readonly MdastNode[], within: Within): TreeFacts {
    const counts = new MarkdownCount(composed(within));
    const broken: BrokenBlock[] = [];
    let links = false;
    const linesBefore = 2 * within.lead.length;
    const look = (node: MdastNode) => {
      if (node.type === "definition") links = true;
      if (node.type === "containerDirective") {
        const children = (node.children ?? []).flatMap((child) => blockTypeOf(child) ?? []);
        const type = node.name ?? "";
        const wrong = contentBreak(this.#schema, type, children);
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
