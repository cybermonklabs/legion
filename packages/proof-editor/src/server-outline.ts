import type { RemarkParser } from "@milkdown/transformer";
import type { CompileContext, Extension } from "mdast-util-from-markdown";
import type { Processor } from "unified";
import {
  type Nodes,
  placesInTree,
  type Root,
  type RootContent,
  remarkNotePlaces,
  type TextPlaces,
  wordsEnd,
} from "./text-places.js";

type Parents = Extract<Nodes, { readonly children: unknown }>;

interface Span {
  readonly start: number;
  readonly end: number;
}

export interface Outline extends Pick<TextPlaces, "code" | "links"> {
  readonly marks: readonly { readonly open: Span; readonly close: Span }[];
  readonly addresses: readonly Span[];
  readonly comments: readonly (Span & { readonly form: boolean; readonly closed: boolean })[];
  readonly blocks: readonly number[];
  readonly prose: readonly Span[];
  readonly images: readonly number[];
  readonly markers: readonly number[];
}

export interface ShownBlock {
  readonly block: RootContent;
  readonly lines?: string;
}

const TASK_FORM_COMMENT = "<!-- -->";

const SIGNS: ReadonlyMap<string, number> = new Map([
  ["strong", 2],
  ["emphasis", 1],
  ["delete", 1],
]);

const PROSE: ReadonlySet<string> = new Set(["paragraph", "heading", "tableCell"]);

const QUOTES: ReadonlySet<string> = new Set(["blockquote", "footnoteDefinition"]);

const NO_TYPES: ReadonlySet<string> = new Set();

const wordsOf = new WeakMap<object, Span>();

const addressStart = new WeakMap<object, number>();

type Note = NonNullable<Extension["enter"]>[string];

const noteWords: Note = function (this: CompileContext, { start, end }) {
  wordsOf.set(this.stack.at(-1) as object, { start: start.offset, end: end.offset });
};

const noteOutline: Extension = {
  enter: {
    atxHeadingText: noteWords,
    setextHeadingText: noteWords,
    tableContent: noteWords,
    definitionDestination({ start }) {
      addressStart.set(this.stack.at(-1) as object, start.offset);
    },
  },
};

function remarkNoteOutline(this: Processor): void {
  const data = this.data();
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push(noteOutline);
}

export function withOutlineNotes(remark: RemarkParser): RemarkParser {
  const processor = remark as unknown as Processor;
  return processor.use(remarkNotePlaces).use(remarkNoteOutline) as unknown as RemarkParser;
}

function spanOf({ position }: Nodes): Span | undefined {
  if (position?.start.offset === undefined || position.end.offset === undefined) return undefined;
  return { start: position.start.offset, end: position.end.offset };
}

function addressOf(node: Nodes, { start, end }: Span): Span | undefined {
  if (node.type === "definition") return { start: addressStart.get(node) ?? start, end };
  if (node.type !== "link" && node.type !== "image") return undefined;
  const words = wordsEnd.get(node);
  return words === undefined ? { start, end } : { start: words + "](".length, end: end - 1 };
}

function commentOf(parents: readonly Parents[], text: string) {
  const [paragraph, item] = parents;
  const form =
    paragraph.type === "paragraph" &&
    paragraph.children.length === 1 &&
    item?.type === "listItem" &&
    typeof item.checked === "boolean" &&
    item.children[0] === paragraph;
  if (!form) return { form, closed: false };
  const lineEnd = text.indexOf("\n", spanOf(paragraph)?.end);
  return { form, closed: lineEnd >= 0 && text.includes("\n", lineEnd + 1) };
}

function signsIn(blocks: readonly ShownBlock[], text: string): number[] {
  const [{ block }] = blocks;
  if (blocks.length > 1 || block.type !== "list") return [];
  return block.children.flatMap((item) => {
    const start = spanOf(item)?.start;
    if (start === undefined) return [];
    return [start + (/^\d*/.exec(text.slice(start, start + 10))?.[0].length ?? 0)];
  });
}

export function outlineOf(
  blocks: readonly ShownBlock[],
  text: string,
  at: (offset: number) => number
): Outline {
  const read = blocks.filter(({ lines }) => lines === undefined).map(({ block }) => block);
  const { code, links } = placesInTree({ type: "root", children: read } as Root, NO_TYPES, at);
  const marks: Outline["marks"][number][] = [];
  const addresses: Span[] = [];
  const comments: Outline["comments"][number][] = [];
  const prose: Span[] = [];
  const images: number[] = [];
  const range = (start: number, end: number): Span => ({ start: at(start), end: at(end) });

  const look = (node: Nodes, parents: readonly Parents[], asLines: boolean): void => {
    const span = spanOf(node);
    if (span !== undefined) {
      const { start, end } = span;
      const isWithinProse = parents.some(({ type }) => PROSE.has(type));
      if (PROSE.has(node.type) && !parents.some(({ type }) => QUOTES.has(type))) {
        const words = wordsOf.get(node) ?? span;
        prose.push(range(words.start, words.end));
      }
      if (node.type === "html" && node.value === TASK_FORM_COMMENT && isWithinProse) {
        comments.push({ ...range(start, end), ...commentOf(parents, text) });
      }
      const sign = asLines ? undefined : SIGNS.get(node.type);
      if (sign !== undefined) {
        const width = text.startsWith("~~", start) ? 2 : sign;
        marks.push({ open: range(start, start + width), close: range(end - width, end) });
      }
      const address = asLines ? undefined : addressOf(node, span);
      if (address !== undefined) addresses.push(range(address.start, address.end));
      if (node.type === "imageReference" && !asLines) images.push(at(start));
    }
    if (!("children" in node)) return;
    const within = [node, ...parents];
    for (const child of node.children) look(child, within, asLines);
  };

  for (const { block, lines } of blocks) look(block, [], lines !== undefined);
  return {
    code,
    links,
    marks,
    addresses,
    comments,
    blocks: blocks.flatMap(({ block }) => {
      const span = spanOf(block);
      return span === undefined ? [] : [at(span.start)];
    }),
    prose,
    images,
    markers: blocks.length === 0 ? [] : signsIn(blocks, text).map(at),
  };
}
