/**
 * The remark plugins of every Markdown parse this package makes, in their one order.
 *
 * The one assembly of the engine (`./lib-headless.ts`), whose parse every display surface, the
 * live editor's paste, a suggestion's accept and its `setMarkdown` (`./lib.ts`), and the pmdoc
 * fixture generator read, registers `MARKDOWN_REMARK_PLUGINS` whole, so a body reads as one
 * document wherever it is parsed. A step that acts differently in one parse than in another is one
 * plugin of the list that takes its mode as an option (`remarkRawHtmlPolicy`,
 * `remarkSoftBreakPolicy`, `remarkTypedBlocksPolicy`), never a plugin one parse registers and
 * another leaves out. `tests/parse-order.test.ts` reads the plugins of each built processor and
 * holds each to this list.
 *
 * Where each plugin stands is load-bearing; the module of each says why:
 * - `remarkKeepAddressesWhole` right after remark-gfm, whose two readers of bare addresses may
 *   start an email or a URL inside a `dispatch://` address (./whole-addresses.ts);
 * - `remarkStrictHtmlFlow` with the other syntax extensions, so a complete HTML tag opens no
 *   block while it interrupts a paragraph (./html-blocks.ts);
 * - the mark plugins before `remarkHtmlBlockParagraphs`, since a record mark covering whole
 *   blocks is a pair of HTML blocks until they have read it (./html-blocks.ts);
 * - the two steps of `./unknown-mark-spans.ts` right around the mark plugins, so a span of a kind
 *   no mark reads stays the raw HTML it is rather than a node no mark builds;
 * - `remarkRawHtmlPolicy` before `remarkHtmlBlockParagraphs`, so an HTML comment that draws as
 *   nothing leaves no empty paragraph where it stood, and before the typed-block step, so raw HTML
 *   inside a typed block reads as raw HTML beside it (./raw-html.ts);
 * - `remarkInlineLinksWithSource` before `remarkHoistNestedLinks`, so a reference-style link inside
 *   a label is already the positioned link that step hoists (./nested-links.ts);
 * - the typed-block step last, after the mark plugins, so a block-level mark span is a mark node
 *   when it checks a block's content against its rule (./typed-block-drawing.ts).
 *
 * No module here reads a DOM: the headless engine loads this one where no `document` exists
 * (`src/tests/headless-no-dom.test.ts`).
 */

import type { Schema } from "@milkdown/prose/model";
import { remarkProofMarks } from "proof-sdk-upstream/src/formats/remark-proof-marks";
import remarkFrontmatter from "remark-frontmatter";
import remarkGfm from "remark-gfm";
import type { Pluggable, PluggableList, Processor } from "unified";
import { type BlockSchema, remarkTypedBlocks } from "./block-schema.js";
import { remarkEscapeDirectiveLikeLines } from "./directive-like-lines.js";
import { remarkDispatchMarks } from "./dispatch-marks.js";
import { remarkSoftBreakAsLine, remarkSoftBreakAsSpace } from "./dispatch-soft-breaks.js";
import { afterElementWeight } from "./element-stop.js";
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from "./html-blocks.js";
import type { RawHtml, SoftBreaks } from "./lib-headless.js";
import { remarkContainerDirectives } from "./lib-remark-directive-plugin.js";
import { remarkHoistNestedLinks } from "./nested-links.js";
import { remarkRawHtmlAsText } from "./raw-html.js";
import { remarkLiveTypedBlocks, remarkReadOnlyDirectives } from "./read-only-directives.js";
import { remarkInlineLinksWithSource } from "./reference-source.js";
import {
  remarkInlineNestingRefusal,
  remarkServerRefusals,
  type ServerChecks,
} from "./server-checks.js";
import {
  firstRefusedTypedDefinition,
  treeBefore,
  typedNestingBoundRefusal,
  unclosedTypedBlock,
} from "./strict-typed-refusals.js";
import { remarkSyntaxFacts } from "./syntax-facts.js";
import {
  type MdastNode,
  markdownSource,
  remarkDisplayBlocks,
  remarkUnfitTypedBlocks,
} from "./typed-block-drawing.js";
import {
  remarkRestoreUnknownMarkSpans,
  remarkSetAsideUnknownMarkSpans,
} from "./unknown-mark-spans.js";
import { remarkKeepAddressesWhole } from "./whole-addresses.js";
import { remarkWrittenValues } from "./written-values.js";

/**
 * What raw HTML in the source becomes (`RawHtml` of ./lib-headless.ts says what each reads as).
 * `'text'` installs `remarkRawHtmlAsText`; `'refuse'` installs nothing.
 */
type RawHtmlPolicy = RawHtml;

/**
 * What a single newline inside a paragraph becomes. `'space'` and `'line'` are the display and
 * document readings (`SoftBreaks` of ./lib-headless.ts). `'inline'` is Milkdown's own, for the live
 * editor's paste and a suggestion's accept: the commonmark preset's `remarkLineBreak` made each
 * line ending of a text, with the spaces or tabs before it, a `break` tagged `data.isInline`, which
 * the preset's hardbreak schema reads as `hardbreak{isInline: true}`, draws as a space and writes
 * back as a line ending (`remarkSoftBreakAsInline`). A text/plain paste makes each such break a
 * hard one (`withHardBreaks` in ./clipboard-paste.ts).
 */
type SoftBreakPolicy = SoftBreaks | "inline";

/**
 * How a container directive is read against the block schema.
 * - `'strict'`, the headless engine's default with a block schema: a directive the schema refuses
 *   throws, as do the paragraph-line refusals and the refusals of a typed block left unclosed
 *   directly in the document and of a footnote definition inside a typed block that the document
 *   service gives (./strict-typed-refusals.ts), and a typed block whose content breaks its content
 *   rule is drawn as its literal lines.
 * - `'readOnly'`, the headless engine's read-only parse: a refused directive is drawn as its
 *   lines, and a typed block kept typed loses its `server` attributes
 *   (`remarkReadOnlyDirectives`); without a `blockSchema`, every directive is drawn as its lines.
 * - `'live'`, the live editor's: the read-only drawing decision, keeping every attribute
 *   (`remarkLiveTypedBlocks`).
 * - `'none'`: no typed-block step, for a parse with no block schema.
 * `getSchema` answers the ProseMirror schema the parse builds with, which the content-rule check
 * reads.
 */
type TypedBlocksPolicy =
  | { readonly mode: "none" }
  | {
      readonly mode: "readOnly";
      readonly blockSchema?: BlockSchema;
      readonly getSchema: () => Schema;
    }
  | {
      readonly mode: "strict" | "live";
      readonly blockSchema: BlockSchema;
      readonly getSchema: () => Schema;
    };

/** The policy of one parse: the option of each plugin of the list that takes a mode. */
interface ParseRemarkOptions {
  readonly rawHtml: RawHtmlPolicy;
  readonly softBreaks: SoftBreakPolicy;
  readonly typedBlocks: TypedBlocksPolicy;
  readonly displayHTML?: boolean;
  readonly displayMisplaced?: boolean;
  /** The document service's own checks of a strict read (./server-checks.ts): the blocks it
   *  refuses that the editor reads are refused, and a typed block whose content breaks its rule is
   *  kept as written for the service's content check rather than drawn as its lines. */
  readonly serverChecks?: ServerChecks;
  /** The document service's inline-nesting bound alone, for display reads that take none of
   *  `serverChecks` (./server-checks.ts). */
  readonly inlineBound?: boolean;
}

/** remark plugin: the raw-HTML step of the list (`RawHtmlPolicy`), which refuses an HTML block
 *  and the other blocks the document service refuses under its checks (`remarkServerRefusals`), or
 *  the inline-nesting bound alone where `inlineBound` is set (`remarkInlineNestingRefusal`). */
function remarkRawHtmlPolicy(
  this: Processor,
  options: {
    readonly rawHtml: RawHtmlPolicy;
    readonly serverChecks?: ServerChecks;
    readonly inlineBound?: boolean;
    readonly blockSchema?: BlockSchema;
  }
) {
  const refuseInline =
    options.serverChecks === undefined && options.inlineBound === true
      ? remarkInlineNestingRefusal(this)
      : undefined;
  if (options.rawHtml === "text") {
    const asText = remarkRawHtmlAsText();
    if (refuseInline === undefined) return asText;
    return (tree: MdastNode, file: { toString(): string }): void => {
      refuseInline(tree, file);
      asText(tree);
    };
  }
  return options.serverChecks === undefined
    ? refuseInline
    : remarkServerRefusals(this, options.serverChecks, options.blockSchema);
}

/** The part of an mdast node `remarkSoftBreakAsInline` reads and writes. */
type InlineBreakNode = {
  type: string;
  value?: string;
  data?: { isInline?: boolean };
  children?: InlineBreakNode[];
};

/** A line ending alone. `remarkLineBreak` matches the spaces or tabs before it with it
 *  (`/[\t ]*(?:\r?\n|\r)/g`), which reads a run of them that no line ending follows again from
 *  each of its places: through that regex the live parser read 100,000 spaces, a word and a soft
 *  break in 14.4 s of CPU time (tests/parse-order.test.ts). `pushWithInlineBreaks`
 *  steps back over them by hand, in time linear in the text. */
const LINE_ENDING = /\r?\n|\r/g;

/** Whether a text holds a line ending at all. */
const HOLDS_LINE_ENDING = /[\n\r]/;

/** Pushes `value` onto `into` with each line ending, and the spaces or tabs right before it, made
 *  a `break` tagged `data.isInline`, and the runs of text between them, as `remarkLineBreak` does. */
function pushWithInlineBreaks(value: string, into: InlineBreakNode[]): void {
  let start = 0;
  for (const ending of value.matchAll(LINE_ENDING)) {
    // The spaces or tabs before the line ending, back no further than the end of the one before.
    let end = ending.index;
    while (end > start && (value[end - 1] === " " || value[end - 1] === "\t")) end--;
    if (end > start) into.push({ type: "text", value: value.slice(start, end) });
    into.push({ type: "break", data: { isInline: true } });
    start = ending.index + ending[0].length;
  }
  if (start < value.length) into.push({ type: "text", value: value.slice(start) });
}

/** Splits every text below `node` that holds a line ending (`pushWithInlineBreaks`). A parent's
 *  children are copied only once one of them splits, and a text with none stays as it was. */
function splitAtLineEndings(node: InlineBreakNode): void {
  const { children } = node;
  if (children === undefined) return;
  let split: InlineBreakNode[] | undefined;
  for (const [index, child] of children.entries()) {
    if (
      child.type === "text" &&
      typeof child.value === "string" &&
      HOLDS_LINE_ENDING.test(child.value)
    ) {
      split ??= children.slice(0, index);
      pushWithInlineBreaks(child.value, split);
      continue;
    }
    splitAtLineEndings(child);
    split?.push(child);
  }
  if (split !== undefined) node.children = split;
}

/** remark transformer: a soft break as the commonmark preset's `remarkLineBreak` reads it. */
function remarkSoftBreakAsInline() {
  return (tree: InlineBreakNode): void => {
    splitAtLineEndings(tree);
  };
}

/** A place in the parsed text, as mdast-util-from-markdown's compiler places a node. */
interface CompiledPoint {
  readonly line: number;
  readonly column: number;
  readonly offset?: number;
}

/** A node on the compiler's stack, as `exitLineEnding` reads and builds one. */
interface CompiledNode {
  readonly type: string;
  value?: string;
  readonly children?: CompiledNode[];
  position?: { readonly start: CompiledPoint; end?: CompiledPoint };
}

/** The part of mdast-util-from-markdown's compile context `exitLineEnding` reads. */
interface LineEndingContext {
  readonly stack: readonly CompiledNode[];
  readonly config: { readonly canContainEols: readonly string[] };
  readonly data: { atHardBreak?: boolean; setextHeadingSlurpLineEnding?: boolean };
}

interface LineEndingToken {
  readonly start: CompiledPoint;
  readonly end: CompiledPoint;
}

function placeOf(point: CompiledPoint): CompiledPoint {
  return { line: point.line, column: point.column, offset: point.offset };
}

/**
 * The compiler's own handling of a line ending (`onexitlineending` in mdast-util-from-markdown),
 * except that the line ending is added as a line feed, so a text reads as its line-feed form
 * does wherever a line ending stands in it: a paragraph's or a heading's text, a mark, a link's
 * words, a code span, a code block, raw HTML, a picture's words, a title, front matter. micromark
 * reads a CR LF and a lone CR as the line ending a line feed is, but the compiler adds each to the
 * value as written, and the space and line readings of a soft break (./dispatch-soft-breaks.ts)
 * take a text's "\n" alone for one: added as written, a CR LF in a paragraph would read as a
 * carriage return and a space, and a lone CR as a carriage return. A carriage return a character
 * reference writes is no line ending and stays. The value's place still ends where the line
 * ending ends in the text as given, so every place after it counts a CR LF as the two characters
 * it is.
 */
function exitLineEnding(this: LineEndingContext, token: LineEndingToken): undefined {
  const context = this.stack[this.stack.length - 1];
  if (this.data.atHardBreak) {
    const hardBreak = context?.children?.at(-1);
    if (hardBreak?.position !== undefined) hardBreak.position.end = placeOf(token.end);
    this.data.atHardBreak = undefined;
    return;
  }
  if (
    context?.children === undefined ||
    this.data.setextHeadingSlurpLineEnding ||
    !this.config.canContainEols.includes(context.type)
  ) {
    return;
  }
  let text = context.children.at(-1);
  if (text?.type !== "text") {
    text = { type: "text", value: "", position: { start: placeOf(token.start) } };
    context.children.push(text);
  }
  text.value = `${text.value ?? ""}\n`;
  if (text.position !== undefined) text.position.end = placeOf(token.end);
}

/** remark plugin: the soft-break step of the list (`SoftBreakPolicy`), whose every reading takes a
 *  soft break's line ending as a line feed (`exitLineEnding`). */
function remarkSoftBreakPolicy(this: Processor, options: { readonly softBreaks: SoftBreakPolicy }) {
  const data = this.data();
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push({
    exit: { lineEnding: exitLineEnding },
  } as NonNullable<typeof data.fromMarkdownExtensions>[number]);
  switch (options.softBreaks) {
    case "space":
      return remarkSoftBreakAsSpace();
    case "line":
      return remarkSoftBreakAsLine();
    case "inline":
      return remarkSoftBreakAsInline();
  }
}

/** remark plugin: the typed-block step of the list (`TypedBlocksPolicy`). */
function remarkTypedBlocksPolicy(
  options: TypedBlocksPolicy & {
    readonly serverChecks?: ServerChecks;
    readonly displayMisplaced?: boolean;
  }
) {
  switch (options.mode) {
    case "strict": {
      const refuse = remarkTypedBlocks(options.blockSchema);
      const drawUnfit =
        options.serverChecks === undefined
          ? remarkUnfitTypedBlocks(options.getSchema())
          : undefined;
      return (tree: MdastNode, file: { toString(): string }): void =>
        afterElementWeight(() => {
          const unclosed = unclosedTypedBlock(tree, file);
          // Go names the first refusal it meets in document order, a node before its children. It
          // meets an unclosed typed block before anything inside it, so only the blocks before it
          // are judged. It meets a refused footnote definition before what the definition holds and
          // what follows it, so the other refusals are judged only over what comes before the first
          // such definition: the typed blocks around it and the blocks before it. Then the
          // definition is refused, or else the unclosed block, whatever either holds. Before that
          // walk, while it parses, Go refuses a typed block's opening past the typed nesting bound
          // wherever it stands, so where either cut drops part of the document, the strict reader
          // first searches the whole tree for an opening its paragraph-line pass refuses for the
          // bound (`typedNestingBoundRefusal`, whose doc gives that search's limit) and refuses that
          // first. Where neither stands, `refuse` judges the whole tree, whose paragraph-line pass
          // refuses such an opening where it meets it.
          const judged =
            unclosed === undefined
              ? tree
              : { ...tree, children: tree.children?.slice(0, unclosed.index) };
          const definition = firstRefusedTypedDefinition(judged, markdownSource(file));
          if (definition !== undefined || unclosed !== undefined) {
            const bound = typedNestingBoundRefusal(tree, file);
            if (bound !== undefined) throw new Error(bound);
          }
          refuse(definition === undefined ? judged : treeBefore(judged, definition.path), file);
          if (definition !== undefined) throw new Error(definition.reason);
          if (unclosed !== undefined) throw new Error(unclosed.reason);
          drawUnfit?.(tree, file);
        });
    }
    case "readOnly":
      return remarkReadOnlyDirectives(
        options.blockSchema,
        options.getSchema(),
        options.displayMisplaced
      );
    case "live":
      return remarkLiveTypedBlocks(
        options.blockSchema,
        options.getSchema,
        options.displayMisplaced
      );
    case "none":
      return undefined;
  }
}

/** A remark plugin as unified registers it. */
type RemarkPlugin = Extract<Pluggable, (...parameters: never[]) => unknown>;

/**
 * One plugin of the list. A plugin that takes an option is registered with `option` in every
 * processor, or with what `fromPolicy` reads off a parse's policy; `writesSyntax` marks an
 * extension of the Markdown syntax or of how it is written, which the serializer registers too,
 * since it writes the syntax it reads.
 */
interface RemarkStep {
  readonly plugin: RemarkPlugin;
  readonly option?: unknown;
  readonly fromPolicy?: (options: ParseRemarkOptions) => unknown;
  readonly writesSyntax?: true;
}

const STEPS: readonly RemarkStep[] = [
  // The yaml front matter, and no other kind.
  { plugin: remarkFrontmatter, option: ["yaml"], writesSyntax: true },
  { plugin: remarkGfm, writesSyntax: true },
  { plugin: remarkKeepAddressesWhole },
  { plugin: remarkContainerDirectives, writesSyntax: true },
  // Attribute values decode references but no escapes, and text CR must survive line-ending
  // normalization by a caller (./written-values.ts).
  { plugin: remarkWrittenValues, writesSyntax: true },
  // The writer's escape of a paragraph's or a heading's line that a reader would refuse as a
  // directive. It reads nothing (./directive-like-lines.ts).
  { plugin: remarkEscapeDirectiveLikeLines, writesSyntax: true },
  { plugin: remarkStrictHtmlFlow },
  // The facts of the syntax a caller of `parseSyntax` reads that mdast does not keep. It adds
  // handlers of tokens no other step handles, so its place changes nothing (./syntax-facts.ts).
  { plugin: remarkSyntaxFacts },
  { plugin: remarkDisplayBlocks, fromPolicy: ({ displayMisplaced }) => ({ displayMisplaced }) },
  { plugin: remarkSetAsideUnknownMarkSpans },
  { plugin: remarkProofMarks },
  { plugin: remarkDispatchMarks },
  { plugin: remarkRestoreUnknownMarkSpans },
  {
    plugin: remarkRawHtmlPolicy,
    fromPolicy: ({ rawHtml, serverChecks, inlineBound, typedBlocks }) => ({
      rawHtml,
      serverChecks,
      inlineBound,
      blockSchema: typedBlocks.mode === "none" ? undefined : typedBlocks.blockSchema,
    }),
  },
  { plugin: remarkHtmlBlockParagraphs, fromPolicy: ({ displayHTML }) => ({ displayHTML }) },
  { plugin: remarkInlineLinksWithSource },
  { plugin: remarkHoistNestedLinks },
  { plugin: remarkSoftBreakPolicy, fromPolicy: ({ softBreaks }) => ({ softBreaks }) },
  {
    plugin: remarkTypedBlocksPolicy,
    fromPolicy: ({ typedBlocks, serverChecks, displayMisplaced }) => ({
      ...typedBlocks,
      serverChecks,
      displayMisplaced,
    }),
  },
];

/** Every remark plugin of the Markdown parse, in the order each parse registers them. */
export const MARKDOWN_REMARK_PLUGINS: readonly RemarkPlugin[] = STEPS.map((step) => step.plugin);

const SERIALIZER_STEPS = STEPS.filter((step) => step.writesSyntax === true);

/** The list's extensions of the Markdown syntax and of how it is written, in its order: the
 *  serializer's. */
export const SERIALIZER_REMARK_PLUGINS: readonly RemarkPlugin[] = SERIALIZER_STEPS.map(
  (step) => step.plugin
);

/** The part of a unified processor the list is registered through. */
interface RemarkProcessor {
  use(plugins: PluggableList): unknown;
}

/** Registers `MARKDOWN_REMARK_PLUGINS` on `processor`, in order, each with its option under
 *  `options` (undefined for a plugin that takes none), and answers `processor`. */
export function applyParseRemarkPlugins<P extends RemarkProcessor>(
  processor: P,
  options: ParseRemarkOptions
): P {
  processor.use(
    STEPS.map(
      (step): Pluggable => [step.plugin, step.fromPolicy ? step.fromPolicy(options) : step.option]
    )
  );
  return processor;
}

/** Registers `SERIALIZER_REMARK_PLUGINS` on `processor`, in order, and answers `processor`. */
export function applySerializerRemarkPlugins<P extends RemarkProcessor>(processor: P): P {
  processor.use(SERIALIZER_STEPS.map((step): Pluggable => [step.plugin, step.option]));
  return processor;
}
