/**
 * The document service's own checks of a strict read, the one assembly's `serverChecks` option
 * (./lib-headless.ts): what the service refuses that the editor reads, and what it judges itself
 * on the parsed tree rather than letting the parse draw it.
 *
 * - An HTML block is refused: the document schema carries inline HTML only, and the editor's
 *   parse turns a block of HTML into a paragraph holding it (./html-blocks.ts), which the service
 *   never stores. The refusal carries the kind `blockHtml`.
 * - A link reference definition is refused: the service stores no definition, and the editor's
 *   parse would drop it and resolve the references to it into links.
 * - A typed block opens only on a line `:::name{…}` (`TYPED_BLOCK_OPENING`), as the service reads
 *   one; the directive tokenizer also opens one on a bare `:::name`, with a label or with spaces
 *   before its braces, which the service refuses as a malformed directive. A stored version's own
 *   bytes (`stored`) may hold a bare opening line of a type the block schema declares, which reads
 *   as that typed block holding no attributes.
 *   Its attributes, as the parse's facts of its `{…}` place them (./syntax-facts.ts), are refused
 *   as a malformed directive where the editor reads them otherwise than written
 *   (`attributesReadOtherwise`).
 * - A footnote definition inside another is refused. A footnote reference that matches its
 *   definition only by the label as written, not by the labels the parse decodes (`[^&AUML;]`
 *   beside `[^&auml;]: `), is refused: both are stored decoded and would no longer match once
 *   written.
 * - A table row holding text in a cell past its header is refused with the kind `wideRow`; its
 *   message is the row's cells, the table's width, its text and whether the table is the
 *   document's first block, which the service words itself.
 * - Nesting past the service's bounds is refused before anything else, as the service refuses it
 *   while it parses. Every other refusal here, of the strict reader's typed-block and
 *   paragraph-line rules included, is the first the tree holds in document order; under a read
 *   that weighs its elements against a write's budget it waits for that weight, which the service
 *   refuses first (./element-stop.ts). The parse counts inline marks before images flatten their
 *   labels, and builds no more delimiter marks than the refusal needs (`capInlineNesting`); the
 *   parse of a weighed read counts what it makes as it goes, and stops past the budget.
 * - A typed block whose content breaks its content rule is kept as written, and a node Milkdown
 *   cannot build around its children is built without the content check (`closeUnchecked`), so the
 *   service holds the tree to its rules itself and refuses it in its own words.
 *
 * A read without these checks may take the inline bound alone (`remarkInlineNestingRefusal`):
 * the engine host's display reads, which the service draws as literal text where they refuse.
 */

import type { NodeType, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { htmlBlockNames, htmlRawNames } from "micromark-util-html-tag-name";
import type { ParseContext } from "micromark-util-types";
import type { Processor } from "unified";
import { blockNestingRefusal } from "./block-nesting.js";
import { type BlockSchema, typedBlockRefusal, unsupportedDirectiveReason } from "./block-schema.js";
import { unopenedOpenings } from "./directive-container.js";
import { afterElementWeight, elementCountExtension } from "./element-stop.js";
import {
  firstRefusedParagraphLine,
  MALFORMED_OPENING,
  TYPED_BLOCK_OPENING,
} from "./paragraph-lines.js";
import {
  firstRefusedTypedDefinition,
  typedNestingBoundRefusal,
  unclosedTypedBlock,
} from "./strict-typed-refusals.js";
import type { DirectiveAttributesFacts } from "./syntax-facts.js";
import { markdownSource, openingLineOf } from "./typed-block-drawing.js";

/** The service's checks of one read: `stored` reads a stored version's own bytes. */
export interface ServerChecks {
  readonly stored: boolean;
}

/** The typed block whose children a fragment read's top-level blocks are (pmdoc's
 *  ParseFragmentInto), for the length of one read (./engine-host.ts); undefined for a document. */
let readWithin: string | undefined;

export function setWithin(parent: string | undefined): void {
  readWithin = parent;
}

/** A refusal of the read, with the kind a caller tells it apart by. The engine host answers a
 *  plain `Error` carrying a string `kind` as a refusal (./engine-host.ts). */
export function readRefusal(message: string, kind: string): Error {
  return Object.assign(new Error(message), { kind });
}

/** The message of the refusal of an HTML block, the words the document service refuses it in. */
export const BLOCK_HTML_REFUSAL = "block HTML is not accepted by Proof";

const DEFINITION_REFUSAL = "unsupported markdown block LinkReferenceDefinition";

const NESTED_DEFINITION_REFUSAL =
  "a footnote definition inside another footnote definition, where the browser editor reads a line of = or - continuing the inner one's paragraph as a heading's underline";

/** A footnote label holds no whitespace, so the parse reads `[^x y]: note` as a link reference
 *  definition whose label starts with `^`. */
const SPACED_FOOTNOTE_REFUSAL =
  "a footnote definition whose label holds whitespace, which the browser editor's parser reads as a paragraph";

/** A bare opening line of a stored version: three or more colons and a name, then nothing but
 *  spaces and tabs. */
const BARE_OPENING = /^:{3,}([A-Za-z0-9_-]+)[ \t]*$/;

type BlockNode = {
  type: string;
  name?: string;
  value?: string;
  label?: string | null;
  identifier?: string;
  attributes?: Record<string, string>;
  children?: BlockNode[];
  position?: { start?: { offset?: number }; end?: { offset?: number } };
  data?: { directiveLabel?: boolean; directiveAttributes?: DirectiveAttributesFacts };
};

/** The mdast nodes whose children are blocks. */
const BLOCK_CONTAINERS: Record<string, true> = {
  root: true,
  blockquote: true,
  list: true,
  listItem: true,
  footnoteDefinition: true,
  containerDirective: true,
};

/** How many inline marks a textblock may open inside one another: `maxInlineNesting` in
 *  packages/envoy/internal/dispatch/pmdoc/nesting.go. */
const MAX_INLINE_NESTING = 100;

/** The mdast inline nodes the document service counts toward the inline bound. */
const INLINE_MARKS: Record<string, true> = {
  emphasis: true,
  strong: true,
  delete: true,
  link: true,
  linkReference: true,
  image: true,
  imageReference: true,
  inlineCode: true,
};

/** The cap on nested marks the parse of a strict or display read sets (`capInlineNesting`): an
 *  emphasis, a strong or a strikethrough, by their token types, opened inside `depth` others builds
 *  no node. */
const INLINE_NESTING_CAP: {
  readonly depth: number;
  readonly tokens: Readonly<Record<string, true>>;
} = {
  depth: MAX_INLINE_NESTING + 1,
  tokens: { emphasis: true, strong: true, strikethrough: true },
};

/** Compiler token types counted before an image flattens its label into alternative text. */
const COUNTED_INLINE_TOKENS: Record<string, true> = {
  emphasis: true,
  strong: true,
  strikethrough: true,
  link: true,
  image: true,
  codeText: true,
};

/** The mdast blocks that hold inline content. */
const TEXTBLOCKS: Record<string, true> = { paragraph: true, heading: true, tableCell: true };

function lineAt(source: string, offset: number): number {
  return source.slice(0, offset).split(/\r?\n|\r/).length;
}

function inlineDepth(node: BlockNode): number {
  let deepest = 0;
  for (const child of node.children ?? []) {
    deepest = Math.max(deepest, inlineDepth(child) + (INLINE_MARKS[child.type] === true ? 1 : 0));
  }
  return deepest;
}

/**
 * The document service's nesting bounds, which it refuses and the editor reads otherwise: an
 * opener the parse refused past `maxBlockNesting` (./block-nesting.ts), and then a textblock whose
 * inline marks nest past `MAX_INLINE_NESTING` (`refuseInlineNesting`). The refusal names the line
 * of the opener or the textblock.
 */
function refuseNesting(
  tree: BlockNode,
  source: string,
  pastInlineBound: WeakSet<object>,
  parser: ParseContext | undefined
): void {
  const refusedAt = parser === undefined ? undefined : blockNestingRefusal(parser);
  if (refusedAt !== undefined) {
    throw readRefusal(
      `line ${lineAt(source, refusedAt)}: a block opens past the block bound`,
      "nesting"
    );
  }
  refuseInlineNesting(tree, source, pastInlineBound);
}

function refuseInlineNesting(
  tree: BlockNode,
  source: string,
  pastInlineBound: WeakSet<object>
): void {
  const visit = (node: BlockNode): void => {
    for (const child of node.children ?? []) {
      const at = child.position?.start?.offset;
      if (TEXTBLOCKS[child.type] === true) {
        if (pastInlineBound.has(child) || inlineDepth(child) > MAX_INLINE_NESTING) {
          throw readRefusal(
            `line ${lineAt(source, at ?? 0)}: text nested past the inline bound`,
            "inlineNesting"
          );
        }
        continue;
      }
      visit(child);
    }
  };
  visit(tree);
}

/** A footnote label as the service compares two: its whitespace runs one space, case folded. */
function labelKey(label: string): string {
  return label
    .replace(/[\t\n\r ]+/g, " ")
    .trim()
    .toLowerCase()
    .toUpperCase();
}

/**
 * Refuses a footnote reference that matches its definition only by the labels as written: the
 * parse matches a reference to a definition by the label as written (`identifier`) and decodes
 * each label's character references (`label`), and the service stores the decoded labels, which
 * must match on their own once written.
 */
function refuseLabelMatches(tree: BlockNode): void {
  const definitions = new Map<string, string>();
  const references: BlockNode[] = [];
  const visit = (node: BlockNode): void => {
    for (const child of node.children ?? []) {
      if (child.type === "footnoteDefinition" && child.identifier !== undefined) {
        if (!definitions.has(child.identifier))
          definitions.set(child.identifier, child.label ?? "");
      }
      if (child.type === "footnoteReference") references.push(child);
      visit(child);
    }
  };
  visit(tree);
  for (const reference of references) {
    const definition = definitions.get(reference.identifier ?? "");
    const label = reference.label ?? "";
    if (definition !== undefined && labelKey(label) !== labelKey(definition)) {
      throw readRefusal(
        `footnote reference ${JSON.stringify(label)} matches its definition ${JSON.stringify(definition)} only as written, before their character references are decoded, which the document's markdown cannot keep`,
        "unsupportedBlock"
      );
    }
  }
}

/**
 * Measures a read's inline nesting before images flatten their labels, and caps how deep it
 * builds emphasis, strong and strikethrough nodes. The compiler counts links, images, code and
 * those marks before either handler runs, so an image inside a link counts two, including all
 * marks inside the image's label. It records each textblock that passes the bound by identity.
 * `refuseInlineNesting` checks those blocks in document order, alongside its post-tree depth check.
 *
 * The compiler cap keeps 101 emphasis, strong or strikethrough ancestors and leaves out deeper
 * wrappers. The attention resolver also builds at most 101 levels from one matched pair of runs:
 * deeper inner markers become text inside those levels. Every changed textblock still passes the
 * measured bound and is refused. All other textblocks are unchanged. The two caps avoid building
 * millions of events or making recursive transforms walk the full depth before the refusal. The
 * element budget is weighed by `ReadTrace.enterRoot` after the nesting refusal.
 */
function capInlineNesting(processor: Processor): WeakSet<object> {
  const pastInlineBound = new WeakSet<object>();
  const data = processor.data();
  // `attentionNestingCap` is a hook read by the patched attention resolver.
  const syntax = data as { micromarkExtensions?: unknown[] };
  syntax.micromarkExtensions ??= [];
  syntax.micromarkExtensions.push({ attentionNestingCap: { null: [INLINE_NESTING_CAP.depth] } });
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push({
    inlineNestingCap: INLINE_NESTING_CAP,
    inlineNestingBound: {
      depth: MAX_INLINE_NESTING,
      tokens: COUNTED_INLINE_TOKENS,
      past(node): undefined {
        pastInlineBound.add(node);
      },
    },
  });
  return pastInlineBound;
}

/**
 * remark transformer: refuses the first textblock, in document order, whose inline marks nest
 * past the service's bound, under the caps of `capInlineNesting`, for a read that takes none of
 * the service's other checks. A run nested far past the bound is refused in a strict read's time,
 * rather than built and walked level by level.
 */
export function remarkInlineNestingRefusal(processor: Processor) {
  const pastInlineBound = capInlineNesting(processor);
  return (tree: BlockNode, file: { toString(): string }): void => {
    refuseInlineNesting(tree, markdownSource(file), pastInlineBound);
  };
}

/**
 * remark transformer: refuses the first block of the tree, in document order, that the service
 * refuses and the editor reads (the module's doc says which). It runs after the mark plugins,
 * which read a record mark's spans standing on lines of their own, and before
 * `remarkHtmlBlockParagraphs` and `remark-inline-links`, which would read an HTML block as a
 * paragraph and drop a definition. It caps the nesting `processor`'s parse builds
 * (`capInlineNesting`).
 */
export function remarkServerRefusals(
  processor: Processor,
  checks: ServerChecks,
  blockSchema: BlockSchema | undefined
) {
  const pastInlineBound = capInlineNesting(processor);
  const parses = new WeakMap<object, ParseContext>();
  const data = processor.data();
  // `elementCount` is a hook read by the patched tokenizers; the upstream extension type omits it.
  const syntax = data as { micromarkExtensions?: unknown[] };
  syntax.micromarkExtensions ??= [];
  syntax.micromarkExtensions.push(elementCountExtension, {
    blockNestingRefusal: {
      null: [
        (_at: number, line: number) => {
          throw readRefusal(`line ${line}: a block opens past the block bound`, "nesting");
        },
      ],
    },
  });
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push({
    parseContext(tree: object, parser: ParseContext): undefined {
      parses.set(tree, parser);
    },
  });
  const declared = new Set((blockSchema?.types ?? []).map((type) => type.name));
  return (tree: BlockNode, file: { toString(): string }): void => {
    const source = markdownSource(file);
    refuseNesting(tree, source, pastInlineBound, parses.get(tree));
    const bound = typedNestingBoundRefusal(tree, file);
    if (bound !== undefined) throw new Error(bound);
    afterElementWeight(() => {
      // unsupportedDirectiveReason, the typed opening and the block parser's reading refuse only a
      // line that opens with `:`, so markdown with no `:` has no paragraph line to refuse.
      const paragraph = source.includes(":")
        ? firstRefusedParagraphLine(
            tree,
            source,
            unsupportedDirectiveReason,
            undefined,
            unopenedOpenings(parses.get(tree))
          )
        : undefined;
      let paragraphOffset = Infinity;
      if (paragraph !== undefined) {
        const target = Number(/^line (\d+):/.exec(paragraph)?.[1]);
        let line = 1;
        paragraphOffset = 0;
        for (const ending of source.matchAll(/\r\n|\r|\n/g)) {
          if (line >= target) break;
          paragraphOffset = ending.index + ending[0].length;
          line++;
        }
      }
      const unclosed = unclosedTypedBlock(tree, file);
      const definition = firstRefusedTypedDefinition(tree, source);
      let refusedDefinition = tree;
      for (const index of definition?.path ?? [])
        refusedDefinition = refusedDefinition.children![index]!;
      const visit = (node: BlockNode, inDefinition: boolean): void => {
        for (const [index, child] of (node.children ?? []).entries()) {
          if (paragraph !== undefined && paragraphOffset <= (child.position?.start?.offset ?? -1)) {
            throw new Error(paragraph);
          }
          if (node === tree && unclosed?.index === index) throw new Error(unclosed.reason);
          if (definition !== undefined && child === refusedDefinition)
            throw new Error(definition.reason);
          if (child.type === "table") {
            const width = child.children?.[0]?.children?.length ?? 0;
            for (const row of child.children?.slice(1) ?? []) {
              if (row.children?.slice(width).some((cell) => (cell.children?.length ?? 0) > 0)) {
                const from = row.position?.start?.offset ?? 0;
                const to = row.position?.end?.offset ?? from;
                throw readRefusal(
                  JSON.stringify({
                    cells: row.children.length,
                    width,
                    written: source.slice(from, to).trim(),
                    firstBlock: node === tree && index === 0,
                  }),
                  "wideRow"
                );
              }
            }
          }
          if (child.type === "html" && !oneTagAlone(child.value ?? "")) {
            const line = lineAt(source, child.position?.start?.offset ?? 0);
            throw readRefusal(`line ${line}: ${BLOCK_HTML_REFUSAL}`, "blockHtml");
          }
          if (child.type === "definition") {
            const footnoteLike = (child.label ?? "").startsWith("^");
            throw readRefusal(
              footnoteLike ? SPACED_FOOTNOTE_REFUSAL : DEFINITION_REFUSAL,
              "unsupportedBlock"
            );
          }
          if (child.type === "footnoteDefinition" && inDefinition) {
            throw readRefusal(NESTED_DEFINITION_REFUSAL, "unsupportedBlock");
          }
          if (child.type === "containerDirective") {
            const line = openingLineOf(child, source);
            const bare = BARE_OPENING.exec(line)?.[1];
            const opens =
              TYPED_BLOCK_OPENING.test(line) ||
              (checks.stored && bare !== undefined && declared.has(bare));
            if (!opens) throw new Error(MALFORMED_OPENING);
            if (attributesReadOtherwise(child, source)) throw new Error(MALFORMED_OPENING);
            if (blockSchema !== undefined) {
              const reason = typedBlockRefusal(blockSchema, child);
              if (reason !== undefined) throw new Error(reason);
            }
          }
          if (BLOCK_CONTAINERS[child.type] === true) {
            visit(child, inDefinition || child.type === "footnoteDefinition");
          }
        }
      };
      visit(tree, false);
      if (paragraph !== undefined) throw new Error(paragraph);
      refuseLabelMatches(tree);
      if (blockSchema !== undefined) refuseMisplaced(tree, blockSchema);
    });
  };
}

/**
 * Whether a typed block's `{…}`, as the parse's facts place its attributes, uses a spelling the
 * service refuses as a malformed directive: a name written twice (the editor keeps the last;
 * `#…` and `id="…"` both name the id), an id
 * written with no value or an empty one (the editor mints one), a `#…` id holding `&` (the editor
 * decodes a character reference in it), or a value in other than double quotes.
 */
function attributesReadOtherwise(node: BlockNode, source: string): boolean {
  const attributes = node.data?.directiveAttributes?.attributes;
  if (attributes === undefined || attributes.length === 0) return false;
  const seen = new Set<string>();
  for (const { name, nameSpan, value } of attributes) {
    // Classes join, and the schema refuses `class` as undeclared in its own words.
    if (name !== "class" && seen.has(name)) return true;
    seen.add(name);
    const written = value === undefined ? undefined : source.slice(value.start, value.end);
    const marker = source[nameSpan.start];
    if (marker === "#" || marker === ".") {
      if (written?.includes("&")) return true;
      continue;
    }
    if (written === undefined) {
      if (name === "id") return true;
      continue;
    }
    if (!written.startsWith('"') || (name === "id" && written === '""')) return true;
  }
  return false;
}

/** A block type as the service names it in a refusal, with its article (pmdoc's blockName). */
function blockName(type: string): string {
  const name = type.replaceAll("_", " ");
  return /^[aeiou]/.test(name) ? `an ${name}` : `a ${name}`;
}

/**
 * Refuses the first typed block, in document order, of a type whose `parents` the block schema
 * names that stands in no block of one of those types: at the document's level, in a quote, a
 * list item, a footnote definition or a typed block of another type. Such a type is in no node
 * group, so Milkdown cannot build the block holding it and would drop that block, text and all;
 * the service refuses it in its own words (pmdoc's misplacedBlock).
 */
function refuseMisplaced(tree: BlockNode, blockSchema: BlockSchema): void {
  const parentsOf = new Map<string, readonly string[]>();
  for (const type of blockSchema.types) {
    if ((type.parents?.length ?? 0) > 0) parentsOf.set(type.name, type.parents ?? []);
  }
  if (parentsOf.size === 0) return;
  const visit = (node: BlockNode): void => {
    for (const child of node.children ?? []) {
      const parents =
        child.type === "containerDirective" ? parentsOf.get(child.name ?? "") : undefined;
      if (
        parents !== undefined &&
        !(node === tree && readWithin !== undefined && parents.includes(readWithin)) &&
        !(node.type === "containerDirective" && parents.includes(node.name ?? ""))
      ) {
        const id = JSON.stringify(child.attributes?.id ?? "");
        throw new Error(
          `typed block ${JSON.stringify(child.name ?? "")} ${id} stands only at the end of ${parents.map(blockName).join(" or ")}, after that block's own content`
        );
      }
      if (BLOCK_CONTAINERS[child.type] === true) visit(child);
    }
  };
  visit(tree);
}

/**
 * Whether an HTML block the parse read, by its text, is one tag alone on its line: an opening or a
 * closing tag of a name that opens no block of its own kind (`htmlBlockNames`, and for an opening
 * tag `htmlRawNames`), so the block is micromark's kind 7, one complete tag and nothing else, that
 * runs to the first blank line and holds that line alone. The service reads such a block as the
 * paragraph of inline HTML the editor draws it as (`remarkHtmlBlockParagraphs`), and refuses
 * every other block of HTML: a tag of a block-level or raw-text name, a comment, a declaration, a
 * processing instruction, CDATA, and a kind-7 block that runs on to a later line.
 */
function oneTagAlone(value: string): boolean {
  const text = value.replace(/^[ \t]+/, "");
  if (/[\n\r]/.test(text)) return false;
  const tag = /^<(\/?)([A-Za-z][A-Za-z0-9-]*)/.exec(text);
  if (tag === null) return false;
  const name = (tag[2] ?? "").toLowerCase();
  return !htmlBlockNames.includes(name) && (tag[1] === "/" || !htmlRawNames.includes(name));
}

/** The part of Milkdown's `ParserState` an unchecked build reads: its stack's elements, each a
 *  node type with the attributes and the children built so far. */
export interface ParserStackLike {
  readonly elements: {
    type: NodeType;
    attrs?: Record<string, unknown>;
    content: ProseMirrorNode[];
  }[];
  push(node: ProseMirrorNode): void;
}

/**
 * Closes the top element of `state`'s stack as Milkdown does (`createAndFill`) and pushes the node
 * into its parent, or, where its children break its content rule, builds it with the children it
 * holds and no check, after an empty paragraph where the rule opens with one and its children do
 * not, as the document service reads such a block. Milkdown would log and drop the node, its text
 * with it. Answers the node built.
 */
export function closeUnchecked(state: ParserStackLike): ProseMirrorNode {
  const element = state.elements.pop();
  if (element === undefined) throw new Error("the parser closed a node it had not opened");
  const node = buildUnchecked(element.type, element.attrs, element.content);
  if (state.elements.length > 0) state.push(node);
  return node;
}

function buildUnchecked(
  type: NodeType,
  attrs: Record<string, unknown> | undefined,
  content: ProseMirrorNode[]
): ProseMirrorNode {
  const built = type.createAndFill(attrs, content);
  if (built !== null) return built;
  const paragraph = type.schema.nodes.paragraph;
  const opensWithParagraph =
    paragraph !== undefined &&
    type.contentMatch.matchType(paragraph) !== null &&
    content[0]?.type !== paragraph;
  return type.create(attrs, opensWithParagraph ? [paragraph.create(), ...content] : content);
}
