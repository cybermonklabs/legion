import type { Attrs, Mark, Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { RemarkParser } from "@milkdown/transformer";
import type { BlockSchema, BlockTypeSchema } from "./block-schema.js";
import type { HeadlessProofEditor } from "./lib-headless.js";
import { type LineFeedText, lineFeedText } from "./line-feeds.js";
import { MarkdownCount } from "./markdown-counts.js";
import type { RawHtml, SoftBreaks, TypedBlocks } from "./markdown-policies.js";
import { withEvenRows } from "./part-reading.js";
import { type Outline, outlineOf, type ShownBlock } from "./server-outline.js";
import type { RootContent } from "./text-places.js";
import type { MdastNode } from "./typed-block-drawing.js";
import { utf8Offsets } from "./utf8-offsets.js";

export type DisplayMode = "latest" | "version" | "body" | "answer";

export interface TextForDisplay {
  readonly markdown: string;
  readonly mode: DisplayMode;
}

const SETTINGS: Readonly<Record<DisplayMode, readonly [SoftBreaks, RawHtml, TypedBlocks]>> = {
  latest: ["space", "refuse", "draw"],
  version: ["space", "refuse", "draw with server attributes"],
  body: ["space", "text", "draw"],
  answer: ["line", "refuse", "draw"],
};

const MOST_ELEMENTS = 65_536;

const MOST_ADDRESS_BYTES = 3 << 20;

const BYTE_ORDER_MARK = "\ufeff";

const ALWAYS_WRITTEN: Readonly<Record<string, string>> = {
  emphasis: "marker",
  list_item: "spread",
  strong: "marker",
  table_cell: "alignment",
  table_header: "alignment",
};

interface TreeJSON {
  readonly type: string;
  readonly attrs?: Attrs;
  readonly content?: readonly TreeJSON[];
  readonly marks?: readonly TreeJSON[];
  readonly text?: string;
}

function linesOf(text: string): MdastNode {
  const children = text
    .split("\n")
    .flatMap((line, index): MdastNode[] => [
      ...(index > 0 ? [{ type: "break" }] : []),
      ...(line === "" ? [] : [{ type: "text", value: line }]),
    ]);
  return { type: "paragraph", children };
}

function partsOf(markdown: string): MdastNode[] {
  const parts = markdown.split(/^[ \t]*(?:\n|$)/m);
  return parts.flatMap((part) => (part === "" ? [] : [linesOf(part.replace(/\n$/, ""))]));
}

function definitionsIn(node: MdastNode): MdastNode[] {
  if (node.type === "definition") return [node];
  return (node.children ?? []).flatMap(definitionsIn);
}

function wordsOfDefinition({ position, url = "" }: MdastNode, markdown: string): MdastNode {
  const words = markdown
    .slice(position?.start?.offset, position?.end?.offset)
    .replace(/[ \t]*\n\s*/g, " ");
  const at = /^https?:\/\//i.test(url) ? words.indexOf(url) : -1;
  const text = (value: string): MdastNode => ({ type: "text", value });
  const children: MdastNode[] =
    at < 0
      ? [text(words)]
      : [
          text(words.slice(0, at)),
          { type: "link", url, children: [text(url)] },
          text(words.slice(at + url.length)),
        ];
  return { type: "paragraph", children: children.filter(({ value }) => value !== "") };
}

function withWordsOfDefinitions(node: MdastNode, markdown: string): MdastNode[] {
  if (node.type === "definition") return [node, wordsOfDefinition(node, markdown)];
  if (node.children === undefined) return [node];
  const children = node.children.flatMap((child) => withWordsOfDefinitions(child, markdown));
  return [children.length === node.children.length ? node : { ...node, children }];
}

function shown({ block, lines }: ShownBlock, markdown: string): MdastNode[] {
  const node = block as unknown as MdastNode;
  if (lines === undefined) return withWordsOfDefinitions(node, markdown);
  return [linesOf(lines), ...definitionsIn(node)];
}

function readable(markdown: string): LineFeedText {
  const mark = markdown.startsWith(BYTE_ORDER_MARK) ? 1 : 0;
  const { text, at, sourceAt } = lineFeedText(markdown.slice(mark));
  return {
    text: text.replaceAll("\0", "\ufffd"),
    at,
    sourceAt: (offset) => sourceAt(offset) + mark,
  };
}

function isWiderThanItsHeading(table: MdastNode): boolean {
  const [heading, ...rows] = table.children ?? [];
  const width = heading.children?.length ?? 0;
  return rows.some(({ children = [] }) =>
    children.slice(width).some((cell) => (cell.children?.length ?? 0) > 0)
  );
}

function holdsARefusedBlock(node: MdastNode): boolean {
  if (node.type === "table") return isWiderThanItsHeading(node);
  return node.children?.some(holdsARefusedBlock) ?? false;
}

function isTooLarge(tree: MdastNode, markdown: string): boolean {
  const counts = new MarkdownCount(markdown);
  for (const block of tree.children ?? []) counts.add(block);
  return counts.elements > MOST_ELEMENTS;
}

type AsLines = readonly number[] | "the whole text";

class StrayBlocks extends Error {
  readonly starts: readonly number[];

  constructor(starts: readonly number[]) {
    super("a typed block stands outside the types that may hold it");
    this.starts = starts;
  }
}

type See = (blocks: readonly ShownBlock[], text: string) => void;

export class DisplayReader {
  readonly #types: ReadonlyMap<string, BlockTypeSchema>;
  #asLines: AsLines = [];
  #see: See = () => {};

  constructor({ types }: BlockSchema) {
    this.#types = new Map(types.map((type) => [type.name, type]));
  }

  readonly wrapRemark = (remark: RemarkParser): RemarkParser => {
    const parse = (markdown: string) => {
      const tree = remark.parse(BYTE_ORDER_MARK + markdown) as MdastNode;
      const blocks = this.#blocksOf(tree, markdown);
      this.#see(blocks ?? [], markdown);
      return {
        ...tree,
        children: blocks?.flatMap((block) => shown(block, markdown)) ?? partsOf(markdown),
      };
    };
    const runSync = (...args: Parameters<RemarkParser["runSync"]>) => {
      const tree = remark.runSync(...args);
      const strays = this.#straysIn(tree as MdastNode);
      if (strays.length > 0) throw new StrayBlocks(strays);
      return tree;
    };
    return { parse, runSync } as unknown as RemarkParser;
  };

  trees(editor: HeadlessProofEditor, texts: readonly TextForDisplay[]): string[] {
    return texts.map(({ markdown, mode }) => {
      if (markdown === "") return "";
      return this.#tree(editor, readable(markdown).text, mode);
    });
  }

  outlines(editor: HeadlessProofEditor, texts: readonly TextForDisplay[]): Outline[] {
    return texts.map(({ markdown, mode }) => {
      const { text, sourceAt } = readable(markdown);
      const bytes = utf8Offsets(markdown);
      const at = (offset: number) => bytes(sourceAt(offset));
      let outline = outlineOf([], text, at);
      this.#see = (blocks) => {
        outline = outlineOf(blocks, text, at);
      };
      try {
        this.#tree(editor, text, mode);
      } finally {
        this.#see = () => {};
      }
      return outline;
    });
  }

  #tree(editor: HeadlessProofEditor, text: string, mode: DisplayMode): string {
    return this.#draw(() => {
      const tree = withEvenRows(editor.parseMarkdown(text, ...SETTINGS[mode]));
      return JSON.stringify(new TreeWriter(this.#types).json(tree));
    });
  }

  #draw(draw: () => string, asLines: AsLines = []): string {
    this.#asLines = asLines;
    try {
      return draw();
    } catch (error) {
      if (asLines === "the whole text") throw error;
      const again = error instanceof StrayBlocks && asLines.length === 0;
      return this.#draw(draw, again ? error.starts : "the whole text");
    }
  }

  #straysIn(parent: MdastNode): number[] {
    return (parent.children ?? []).flatMap((child) => {
      const within = this.#straysIn(child);
      if (child.type !== "containerDirective") return within;
      const parents = this.#types.get(child.name ?? "")?.parents ?? [];
      const fits = parents.length === 0 || parents.includes(parent.name ?? "");
      return fits ? within : [child.position?.start?.offset ?? 0, ...within];
    });
  }

  #blocksOf(tree: MdastNode, markdown: string): ShownBlock[] | undefined {
    const asLines = this.#asLines;
    if (asLines === "the whole text" || isTooLarge(tree, markdown)) return undefined;
    const blocks = tree.children ?? [];
    return blocks.map((node, index) => {
      const block = node as unknown as RootContent;
      const from = node.position?.start?.offset ?? 0;
      const to = blocks[index + 1]?.position?.start?.offset ?? markdown.length;
      const isRefused =
        asLines.some((start) => start >= from && start < to) || holdsARefusedBlock(node);
      if (!isRefused) return { block };
      return { block, lines: markdown.slice(from, to).replace(/^\n+|\n+$/g, "") };
    });
  }
}

class TreeWriter {
  readonly #typed: ReadonlyMap<string, unknown>;
  #addressBytes = 0;

  constructor(typed: ReadonlyMap<string, unknown>) {
    this.#typed = typed;
  }

  json(node: ProseMirrorNode): TreeJSON {
    const { attrs, marks, text, type } = node;
    for (const { href, title } of marks.map((mark) => mark.attrs)) {
      if (href !== text) this.#spend(href, title);
    }
    if (type.name === "image") this.#spend(attrs.src, attrs.title, attrs.link, attrs.linkTitle);
    return {
      type: type.name,
      attrs: this.#typed.has(type.name) ? setAttributes(attrs) : ownAttributes(node),
      content: node.childCount > 0 ? node.children.map((child) => this.json(child)) : undefined,
      marks:
        marks.length > 0
          ? marks.map((mark) => ({ type: mark.type.name, attrs: ownAttributes(mark) }))
          : undefined,
      text,
    };
  }

  #spend(...addresses: readonly unknown[]): void {
    for (const address of addresses) {
      if (typeof address === "string") this.#addressBytes += utf8Offsets(address)(address.length);
    }
    if (this.#addressBytes > MOST_ADDRESS_BYTES) throw new Error("the addresses are too long");
  }
}

function setAttributes(attrs: Attrs): Attrs {
  return Object.fromEntries(Object.entries(attrs).filter(([, value]) => value !== null));
}

function ownAttributes({ attrs, type }: ProseMirrorNode | Mark): Attrs | undefined {
  const own = Object.entries(attrs).filter(
    ([name, value]) =>
      name === ALWAYS_WRITTEN[type.name] || value !== type.spec.attrs?.[name]?.default
  );
  return own.length > 0 ? Object.fromEntries(own) : undefined;
}
