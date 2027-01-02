import type { CompileContext, Extension, fromMarkdown } from "mdast-util-from-markdown";
import remarkParse from "remark-parse";
import { type Processor, unified } from "unified";
import type { BlockSchema } from "./block-schema.js";
import { applyParseRemarkPlugins } from "./remark-plugins.js";
import type { Place } from "./server-text.js";
import { utf8Offsets } from "./utf8-offsets.js";

export type Root = ReturnType<typeof fromMarkdown>;
export type RootContent = Root["children"][number];
export type Nodes = Root | RootContent;

interface Span {
  readonly start: number;
  readonly end: number;
}

export interface TextPiece {
  readonly markdown: string;
  readonly place: Place;
}

export interface TextPlaces {
  readonly code: readonly (Span & { readonly block: boolean })[];
  readonly links: readonly {
    readonly open: number;
    readonly words: number;
    readonly close: number;
  }[];
  readonly questions: readonly { readonly id: string; readonly copiedFrom: string }[];
  readonly answers: readonly Span[];
  readonly decision?: { readonly position: number; readonly type: string };
}

const ANSWERS: ReadonlySet<string> = new Set(["selected", "answer"]);

const LINKS: ReadonlySet<string> = new Set(["link", "image", "linkReference", "imageReference"]);

export const wordsEnd = new WeakMap<object, number>();

const answersOf = new WeakMap<object, Span[]>();

function nodeWritten(context: CompileContext): object {
  return context.stack.at(-2) as object;
}

const notePlaces: Extension = {
  enter: {
    labelMarker(token) {
      wordsEnd.set(nodeWritten(this), token.start.offset);
    },
    directiveContainerAttributeValue(token) {
      const attribute = this.data.directiveAttributes?.at(-1)?.[0];
      if (attribute === undefined || !ANSWERS.has(attribute)) return;
      const node = nodeWritten(this);
      const answers = answersOf.get(node) ?? [];
      answers.push({ start: token.start.offset, end: token.end.offset });
      answersOf.set(node, answers);
    },
  },
};

export function remarkNotePlaces(this: Processor): void {
  const data = this.data();
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push(notePlaces);
}

function blockType(block: RootContent): string {
  switch (block.type) {
    case "containerDirective":
      return block.name;
    case "footnoteDefinition":
      return "footnote_definition";
    case "list":
      return block.ordered ? "ordered_list" : "bullet_list";
    default:
      return block.type;
  }
}

export function placesInTree(
  { children }: Root,
  waiting: ReadonlySet<string>,
  at: (offset: number) => number
): TextPlaces {
  const code: TextPlaces["code"][number][] = [];
  const links: TextPlaces["links"][number][] = [];
  const questions = new Map<string, TextPlaces["questions"][number]>();
  const answers: Span[] = [];
  let decision: TextPlaces["decision"];

  const find = (node: Nodes, block: RootContent, position: number): void => {
    const start = node.position?.start.offset as number;
    const end = node.position?.end.offset as number;
    const words = wordsEnd.get(node);
    if (node.type === "code" || node.type === "inlineCode") {
      code.push({ start: at(start), end: at(end), block: node.type === "code" });
    } else if (words !== undefined && LINKS.has(node.type)) {
      links.push({ open: at(start), words: at(words), close: at(end) });
    } else if (node.type === "containerDirective" && waiting.has(node.name)) {
      decision ??= { position, type: blockType(block) };
      const { id, copied_from } = node.attributes ?? {};
      if (id && !questions.has(id)) questions.set(id, { id, copiedFrom: copied_from ?? "" });
      for (const answer of answersOf.get(node) ?? []) {
        answers.push({ start: at(answer.start), end: at(answer.end) });
      }
    }
    if (!("children" in node)) return;
    for (const child of node.children) find(child, block, position);
  };

  const blocks = children.filter(({ type }) => type !== "definition");
  for (const [index, block] of blocks.entries()) find(block, block, index + 1);
  return {
    code,
    links,
    questions: [...questions.values()],
    answers,
    ...(decision && { decision }),
  };
}

export function textPlaces(
  blockSchema: BlockSchema
): (pieces: readonly TextPiece[]) => TextPlaces[] {
  const waiting = new Set(
    blockSchema.types.filter((type) => type.waits_on_person).map(({ name }) => name)
  );
  const parser = applyParseRemarkPlugins(unified().use(remarkParse), {
    rawHtml: "text",
    softBreaks: "space",
    typedBlocks: { mode: "none" },
  }).use(remarkNotePlaces);

  return (pieces) =>
    pieces.map(({ markdown, place }) => {
      const before = place === "inside" ? "\n" : "";
      const dropped = before === "" && markdown.startsWith("\ufeff") ? 1 : 0;
      const bytes = utf8Offsets(markdown);
      const at = (offset: number) => bytes(offset + dropped - before.length);
      return placesInTree(parser.parse(before + markdown) as Root, waiting, at);
    });
}
