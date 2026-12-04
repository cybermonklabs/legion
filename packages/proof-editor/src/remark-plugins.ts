/**
 * The remark plugins of every Markdown parse this package makes, in their one order.
 *
 * The live editor (`./lib.ts`: the shared `remarkCtx` processor behind its `parserCtx`, and the
 * processor `setMarkdown` builds) and the headless engine (`./lib-headless.ts`, whose parse every
 * display surface and the pmdoc fixture generator read) register `MARKDOWN_REMARK_PLUGINS`
 * whole, so a body reads as one document wherever it is parsed. A step that acts differently in
 * one parse than in another is one plugin of the list that takes its mode as an option
 * (`remarkRawHtmlPolicy`, `remarkSoftBreakPolicy`, `remarkTypedBlocksPolicy`), never a plugin one
 * chain registers and the other leaves out. `tests/parse-order.test.ts` reads the plugins of each
 * built processor and holds each to this list.
 *
 * Where each plugin stands is load-bearing; the module of each says why:
 * - `remarkKeepAddressesWhole` right after remark-gfm, whose two readers of bare addresses may
 *   start an email or a URL inside a `dispatch://` address (./whole-addresses.ts);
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
import { remarkProofMarks } from "proof-sdk-upstream/src/formats/remark-proof-marks.js";
import remarkFrontmatter from "remark-frontmatter";
import remarkGfm from "remark-gfm";
import remarkInlineLinks from "remark-inline-links";
import type { Pluggable, PluggableList } from "unified";
import { type BlockSchema, remarkTypedBlocks } from "./block-schema.js";
import { remarkDispatchMarks } from "./dispatch-marks.js";
import { remarkSoftBreakAsLine, remarkSoftBreakAsSpace } from "./dispatch-soft-breaks.js";
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from "./html-blocks.js";
import { remarkContainerDirectives } from "./lib-remark-directive-plugin.js";
import { remarkHoistNestedLinks } from "./nested-links.js";
import { remarkRawHtmlAsText } from "./raw-html.js";
import { remarkLiveTypedBlocks, remarkReadOnlyDirectives } from "./read-only-directives.js";
import { type MdastNode, remarkUnfitTypedBlocks } from "./typed-block-drawing.js";
import { remarkKeepAddressesWhole } from "./whole-addresses.js";

/**
 * What raw HTML in the source becomes (`RawHtml` of ./lib-headless.ts says what each reads as).
 * `'text'` installs `remarkRawHtmlAsText`; `'refuse'` installs nothing.
 */
export type RawHtmlPolicy = "refuse" | "text";

/**
 * What a single newline inside a paragraph becomes. `'space'` and `'line'` are the headless
 * engine's two readings (`SoftBreaks` of ./lib-headless.ts). `'none'` leaves it as the line ending
 * remark keeps inside its text node: the live editor's shared parser, whose text/plain paste turns
 * each such line ending into a hard break (`withHardBreaks` in ./clipboard-paste.ts).
 */
export type SoftBreakPolicy = "space" | "line" | "none";

/**
 * How a container directive is read against the block schema.
 * - `'strict'`, the headless engine's default with a block schema: a directive the schema refuses
 *   throws, as do the paragraph-line refusals, and a typed block whose content breaks its content
 *   rule is drawn as its literal lines (`remarkTypedBlocks`, then `remarkUnfitTypedBlocks`).
 * - `'readOnly'`, the headless engine's read-only parse: a refused directive is drawn as its
 *   lines, and a typed block kept typed loses its `server` attributes
 *   (`remarkReadOnlyDirectives`); without a `blockSchema`, every directive is drawn as its lines.
 * - `'live'`, the live editor's: the read-only drawing decision, keeping every attribute
 *   (`remarkLiveTypedBlocks`).
 * - `'none'`: no typed-block step, for a parse with no block schema.
 * `getSchema` answers the ProseMirror schema the parse builds with, which the content-rule check
 * reads; `milkdownRemarkPlugins` reads it from the editor when the policy gives none.
 */
export interface TypedBlocksPolicy {
  readonly mode: "strict" | "readOnly" | "live" | "none";
  readonly blockSchema?: BlockSchema;
  readonly getSchema?: () => Schema;
}

/** The policy of one parse: the option of each plugin of the list that takes a mode. */
export interface ParseRemarkOptions {
  readonly rawHtml: RawHtmlPolicy;
  readonly softBreaks: SoftBreakPolicy;
  readonly typedBlocks: TypedBlocksPolicy;
}

/** remark plugin: the raw-HTML step of the list (`RawHtmlPolicy`). */
export function remarkRawHtmlPolicy(options: { readonly rawHtml: RawHtmlPolicy }) {
  return options.rawHtml === "text" ? remarkRawHtmlAsText() : undefined;
}

/** remark plugin: the soft-break step of the list (`SoftBreakPolicy`). */
export function remarkSoftBreakPolicy(options: { readonly softBreaks: SoftBreakPolicy }) {
  switch (options.softBreaks) {
    case "space":
      return remarkSoftBreakAsSpace();
    case "line":
      return remarkSoftBreakAsLine();
    case "none":
      return undefined;
  }
}

/** The block schema a typed-block mode reads directives against, which `'strict'` and `'live'`
 *  cannot do without. */
function blockSchemaOf(options: TypedBlocksPolicy): BlockSchema {
  if (options.blockSchema === undefined) {
    throw new Error(`remarkTypedBlocksPolicy: mode "${options.mode}" needs a blockSchema`);
  }
  return options.blockSchema;
}

/** The ProseMirror schema getter every typed-block mode but `'none'` checks content with. */
function schemaGetterOf(options: TypedBlocksPolicy): () => Schema {
  if (options.getSchema === undefined) {
    throw new Error(`remarkTypedBlocksPolicy: mode "${options.mode}" needs a getSchema`);
  }
  return options.getSchema;
}

/** remark plugin: the typed-block step of the list (`TypedBlocksPolicy`). */
export function remarkTypedBlocksPolicy(options: TypedBlocksPolicy) {
  switch (options.mode) {
    case "strict": {
      const refuse = remarkTypedBlocks(blockSchemaOf(options));
      const drawUnfit = remarkUnfitTypedBlocks(schemaGetterOf(options)());
      return (tree: MdastNode, file: { toString(): string }): void => {
        refuse(tree, file);
        drawUnfit(tree, file);
      };
    }
    case "readOnly":
      return remarkReadOnlyDirectives(options.blockSchema, schemaGetterOf(options)());
    case "live":
      return remarkLiveTypedBlocks(blockSchemaOf(options), schemaGetterOf(options));
    case "none":
      return undefined;
  }
}

/** A remark plugin as unified registers it. */
type RemarkPlugin = Extract<Pluggable, (...parameters: never[]) => unknown>;

/**
 * One plugin of the list. A plugin that takes an option is registered with `option` in every
 * processor, or with what `fromPolicy` reads off a parse's policy; `writesSyntax` marks an
 * extension of the Markdown syntax, which the headless serializer registers too, since it writes
 * the syntax it reads.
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

const SERIALIZER_STEPS = STEPS.filter((step) => step.writesSyntax === true);

/** The list's extensions of the Markdown syntax, in its order: the headless serializer's. */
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

/** Registers `SERIALIZER_REMARK_PLUGINS` on `processor`, in order, and answers `processor`. */
export function applySerializerRemarkPlugins<P extends RemarkProcessor>(processor: P): P {
  processor.use(SERIALIZER_STEPS.map((step): Pluggable => [step.plugin, step.option]));
  return processor;
}

/**
 * The list as Milkdown plugins, in order, for an editor's `remarkCtx`: Milkdown's schema plugin
 * registers each `$remark`'s plugin on that processor, with its options, in the order the plugins
 * were used, so the processor holds the list's own functions. A typed-block policy that gives no
 * `getSchema` reads the editor's schema, which Milkdown builds after the remark processor; the
 * step reads it at its first parse.
 */
export function milkdownRemarkPlugins(options: ParseRemarkOptions): MilkdownPlugin[] {
  let editor: Ctx | undefined;
  const editorSchema = (): Schema => {
    if (editor === undefined) throw new Error("milkdownRemarkPlugins: no editor has loaded them");
    return editor.get(schemaCtx);
  };
  const policy: ParseRemarkOptions = {
    ...options,
    typedBlocks: { getSchema: editorSchema, ...options.typedBlocks },
  };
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
