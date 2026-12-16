/**
 * The remark plugins of every Markdown parse this package makes, in their one order.
 *
 * The live editor (`./lib.ts`: the shared `remarkCtx` processor behind its `parserCtx`, and the
 * processor `setMarkdown` builds) and the headless engine (`./lib-headless.ts`, whose parse every
 * display surface and the pmdoc fixture generator read) register `MARKDOWN_REMARK_PLUGINS`
 * whole, so a body reads as one document wherever it is parsed. A step that acts differently in
 * one parse than in another is one plugin of the list that takes its mode as an option
 * (`remarkMath`, `remarkRawHtmlPolicy`, `remarkSoftBreakPolicy`, `remarkTypedBlocksPolicy`),
 * never a plugin one chain registers and the other leaves out. `tests/parse-order.test.ts` reads
 * the plugins of each built processor and holds each to this list.
 *
 * Where each plugin stands is load-bearing; the module of each says why:
 * - `remarkKeepAddressesWhole` right after remark-gfm, whose two readers of bare addresses may
 *   start an email or a URL inside a `dispatch://` address (./whole-addresses.ts);
 * - `remarkTaskCheckOutsideItem` after remark-gfm, whose task box handlers of the compiler it
 *   replaces, since a later extension's handlers stand over an earlier one's
 *   (./task-check-outside-item.ts);
 * - `remarkStrictHtmlFlow` with the other syntax extensions, so a complete HTML tag opens no
 *   block while it interrupts a paragraph (./html-blocks.ts);
 * - the mark plugins before `remarkHtmlBlockParagraphs`, since a record mark covering whole
 *   blocks is a pair of HTML blocks until they have read it (./html-blocks.ts);
 * - `remarkRawHtmlPolicy` before `remarkHtmlBlockParagraphs`, so an HTML comment that draws as
 *   nothing leaves no empty paragraph where it stood, and before the typed-block step, so raw HTML
 *   inside a typed block reads as raw HTML beside it (./raw-html.ts);
 * - `remarkInlineLinks` before `remarkHoistNestedLinks`, so a reference-style link inside a label
 *   is already the link that step hoists (./nested-links.ts);
 * - the typed-block step last, after the mark plugins, so a block-level mark span is a mark node
 *   when it checks a block's content against its rule (./typed-block-drawing.ts).
 *
 * No module here reads a DOM: the headless engine loads this one where no `document` exists
 * (`src/tests/headless-no-dom.test.ts`).
 */

import { schemaCtx } from "@milkdown/core";
import type { Ctx, MilkdownPlugin } from "@milkdown/ctx";
import type { RemarkPluginRaw } from "@milkdown/kit/transformer";
import { $remark } from "@milkdown/kit/utils";
import type { Schema } from "@milkdown/prose/model";
import { remarkProofMarks } from "proof-sdk-upstream/src/formats/remark-proof-marks";
import remarkFrontmatter from "remark-frontmatter";
import remarkGfm from "remark-gfm";
import remarkInlineLinks from "remark-inline-links";
import type { Pluggable, PluggableList } from "unified";
import { type BlockSchema, remarkTypedBlocks } from "./block-schema.js";
import { remarkEscapeDirectiveLikeLines } from "./directive-like-lines.js";
import { remarkDispatchMarks } from "./dispatch-marks.js";
import { remarkSoftBreakAsLine, remarkSoftBreakAsSpace } from "./dispatch-soft-breaks.js";
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from "./html-blocks.js";
import type { RawHtml, SoftBreaks } from "./lib-headless.js";
import { remarkContainerDirectives } from "./lib-remark-directive-plugin.js";
import { remarkMath } from "./math.js";
import { remarkHoistNestedLinks } from "./nested-links.js";
import { remarkRawHtmlAsText } from "./raw-html.js";
import { remarkLiveTypedBlocks, remarkReadOnlyDirectives } from "./read-only-directives.js";
import {
  firstRefusedTypedDefinition,
  treeBefore,
  typedNestingBoundRefusal,
  unclosedTypedBlock,
} from "./strict-typed-refusals.js";
import { remarkTaskCheckOutsideItem } from "./task-check-outside-item.js";
import { type MdastNode, remarkUnfitTypedBlocks } from "./typed-block-drawing.js";
import { remarkKeepAddressesWhole } from "./whole-addresses.js";

/**
 * What raw HTML in the source becomes (`RawHtml` of ./lib-headless.ts says what each reads as).
 * `'text'` installs `remarkRawHtmlAsText`; `'refuse'` installs nothing.
 */
type RawHtmlPolicy = RawHtml;

/**
 * What a single newline inside a paragraph becomes. `'space'` and `'line'` are the headless
 * engine's two readings (`SoftBreaks` of ./lib-headless.ts). `'inline'` is Milkdown's own, for the
 * live editor's shared parser: the commonmark preset's `remarkLineBreak` makes each line ending of
 * a text, with the spaces or tabs before it, a `break` tagged `data.isInline`, which the preset's
 * hardbreak schema reads as `hardbreak{isInline: true}`, draws as a space and writes back as a line
 * ending (`remarkSoftBreakAsInline`). A text/plain paste makes each such break a hard one
 * (`withHardBreaks` in ./clipboard-paste.ts).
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
 *   (`remarkLiveTypedBlocks`); `written` marks the parse of a write (a paste, a suggestion's
 *   accept), which draws as its lines a typed block holding a value no write may set.
 * - `'none'`: no typed-block step, for a parse with no block schema.
 * `getSchema` answers the ProseMirror schema the parse builds with, which the content-rule check
 * reads; `milkdownRemarkPlugins` takes the policy without it and always sets the editor's schema.
 */
type TypedBlocksPolicy =
  | { readonly mode: "none" }
  | {
      readonly mode: "readOnly";
      readonly blockSchema?: BlockSchema;
      readonly getSchema: () => Schema;
    }
  | {
      readonly mode: "strict";
      readonly blockSchema: BlockSchema;
      readonly getSchema: () => Schema;
    }
  | {
      readonly mode: "live";
      readonly blockSchema: BlockSchema;
      readonly getSchema: () => Schema;
      readonly written?: boolean;
    };

/** Each member of the union `T` without its `getSchema`. */
type WithoutSchema<T> = T extends unknown ? Omit<T, "getSchema"> : never;

/**
 * The policy of one write: the option of each syntax extension of the list that takes one.
 * `math` says whether the dollar grammar reads new math, which it does only where the block
 * schema lets the editor create it (`mathCreatable` of ./creatable.ts); the writer writes a stored
 * formula either way, and where the grammar reads, it escapes a dollar of text, so the text reads
 * back as text (`remarkMath`).
 */
interface WriteRemarkOptions {
  readonly math: boolean;
}

/** The policy of one parse: the option of each plugin of the list that takes a mode. */
interface ParseRemarkOptions extends WriteRemarkOptions {
  readonly rawHtml: RawHtmlPolicy;
  readonly softBreaks: SoftBreakPolicy;
  readonly typedBlocks: TypedBlocksPolicy;
}

/** remark plugin: the raw-HTML step of the list (`RawHtmlPolicy`). */
function remarkRawHtmlPolicy(options: { readonly rawHtml: RawHtmlPolicy }) {
  return options.rawHtml === "text" ? remarkRawHtmlAsText() : undefined;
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

/** remark plugin: the soft-break step of the list (`SoftBreakPolicy`). */
function remarkSoftBreakPolicy(options: { readonly softBreaks: SoftBreakPolicy }) {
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
function remarkTypedBlocksPolicy(options: TypedBlocksPolicy) {
  switch (options.mode) {
    case "strict": {
      const refuse = remarkTypedBlocks(options.blockSchema);
      const drawUnfit = remarkUnfitTypedBlocks(options.getSchema());
      return (tree: MdastNode, file: { toString(): string }): void => {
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
        const definition = firstRefusedTypedDefinition(judged);
        if (definition !== undefined || unclosed !== undefined) {
          const bound = typedNestingBoundRefusal(tree, file);
          if (bound !== undefined) throw new Error(bound);
        }
        refuse(definition === undefined ? judged : treeBefore(judged, definition.path), file);
        if (definition !== undefined) throw new Error(definition.reason);
        if (unclosed !== undefined) throw new Error(unclosed.reason);
        drawUnfit(tree, file);
      };
    }
    case "readOnly":
      return remarkReadOnlyDirectives(options.blockSchema, options.getSchema());
    case "live":
      return remarkLiveTypedBlocks(options.blockSchema, options.getSchema, options.written);
    case "none":
      return undefined;
  }
}

/** A remark plugin as unified registers it. */
type RemarkPlugin = Extract<Pluggable, (...parameters: never[]) => unknown>;

/**
 * One plugin of the list. A plugin that takes an option is registered with `option` in every
 * processor, or with what `fromPolicy` reads off a parse's policy.
 */
interface ParseStep {
  readonly plugin: RemarkPlugin;
  readonly option?: unknown;
  readonly fromPolicy?: (options: ParseRemarkOptions) => unknown;
  readonly writesSyntax?: undefined;
}

/**
 * One plugin of the list that extends the Markdown syntax or how it is written, which the
 * headless serializer registers too, since it writes the syntax it reads: its `fromPolicy` reads
 * only what a write's policy holds too. The live editor parses and writes through one processor,
 * which registers the whole list.
 */
interface SyntaxStep {
  readonly plugin: RemarkPlugin;
  readonly option?: unknown;
  readonly fromPolicy?: (options: WriteRemarkOptions) => unknown;
  readonly writesSyntax: true;
}

type RemarkStep = ParseStep | SyntaxStep;

const STEPS: readonly RemarkStep[] = [
  // The yaml front matter, and no other kind.
  { plugin: remarkFrontmatter, option: ["yaml"], writesSyntax: true },
  { plugin: remarkGfm, writesSyntax: true },
  { plugin: remarkMath, fromPolicy: ({ math }) => ({ enabled: math }), writesSyntax: true },
  { plugin: remarkKeepAddressesWhole },
  { plugin: remarkTaskCheckOutsideItem },
  { plugin: remarkContainerDirectives, writesSyntax: true },
  // The writer's escape of a paragraph's or a heading's line that a reader would refuse as a
  // directive. It reads nothing (./directive-like-lines.ts).
  { plugin: remarkEscapeDirectiveLikeLines, writesSyntax: true },
  { plugin: remarkStrictHtmlFlow },
  { plugin: remarkProofMarks },
  { plugin: remarkDispatchMarks },
  { plugin: remarkRawHtmlPolicy, fromPolicy: ({ rawHtml }) => ({ rawHtml }) },
  { plugin: remarkHtmlBlockParagraphs },
  { plugin: remarkInlineLinks },
  { plugin: remarkHoistNestedLinks },
  { plugin: remarkSoftBreakPolicy, fromPolicy: ({ softBreaks }) => ({ softBreaks }) },
  { plugin: remarkTypedBlocksPolicy, fromPolicy: ({ typedBlocks }) => typedBlocks },
];

/** Every remark plugin of the Markdown parse, in the order each parse registers them. */
export const MARKDOWN_REMARK_PLUGINS: readonly RemarkPlugin[] = STEPS.map((step) => step.plugin);

const SERIALIZER_STEPS = STEPS.filter((step): step is SyntaxStep => step.writesSyntax === true);

/** The list's extensions of the Markdown syntax and of how it is written, in its order: the
 *  headless serializer's. */
export const SERIALIZER_REMARK_PLUGINS: readonly RemarkPlugin[] = SERIALIZER_STEPS.map(
  (step) => step.plugin
);

/** What `step` is registered with in a parse under `options`: undefined for a plugin that takes
 *  no option. */
function optionOf(step: RemarkStep, options: ParseRemarkOptions): unknown {
  return step.fromPolicy ? step.fromPolicy(options) : step.option;
}

/** The part of a unified processor the list is registered through. */
interface RemarkProcessor {
  use(plugins: PluggableList): unknown;
}

/** Registers `MARKDOWN_REMARK_PLUGINS` on `processor`, in order, each with its option under
 *  `options`, and answers `processor`. */
export function applyParseRemarkPlugins<P extends RemarkProcessor>(
  processor: P,
  options: ParseRemarkOptions
): P {
  processor.use(STEPS.map((step): Pluggable => [step.plugin, optionOf(step, options)]));
  return processor;
}

/** Registers `SERIALIZER_REMARK_PLUGINS` on `processor`, in order, each with its option under
 *  `options`, and answers `processor`. */
export function applySerializerRemarkPlugins<P extends RemarkProcessor>(
  processor: P,
  options: WriteRemarkOptions
): P {
  processor.use(
    SERIALIZER_STEPS.map(
      (step): Pluggable => [step.plugin, step.fromPolicy ? step.fromPolicy(options) : step.option]
    )
  );
  return processor;
}

/**
 * The list as Milkdown plugins, in order, for an editor's `remarkCtx`: Milkdown's schema plugin
 * registers each `$remark`'s plugin on that processor, with its options, in the order the plugins
 * were used, so the processor holds the list's own functions. The typed-block policy it takes
 * gives no `getSchema`: the step always reads the editor's schema, which Milkdown builds after the
 * remark processor, at its first parse.
 */
export function milkdownRemarkPlugins(
  options: Omit<ParseRemarkOptions, "typedBlocks"> & {
    readonly typedBlocks: WithoutSchema<TypedBlocksPolicy>;
  }
): MilkdownPlugin[] {
  let editor: Ctx | undefined;
  const editorSchema = (): Schema => {
    if (editor === undefined) throw new Error("milkdownRemarkPlugins: no editor has loaded them");
    return editor.get(schemaCtx);
  };
  const typedBlocks: TypedBlocksPolicy =
    options.typedBlocks.mode === "none"
      ? options.typedBlocks
      : { ...options.typedBlocks, getSchema: editorSchema };
  const policy: ParseRemarkOptions = { ...options, typedBlocks };
  return STEPS.flatMap((step) =>
    $remark(
      step.plugin.name,
      (ctx) => {
        editor = ctx;
        return step.plugin as RemarkPluginRaw<unknown>;
      },
      optionOf(step, policy)
    )
  );
}
