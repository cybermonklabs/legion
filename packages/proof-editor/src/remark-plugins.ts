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
import { remarkLinkedImages } from "./editor/schema/linked-image.js";
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from "./html-blocks.js";
import type { RawHtml, SoftBreaks } from "./lib-headless.js";
import { remarkContainerDirectives } from "./lib-remark-directive-plugin.js";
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

type RawHtmlPolicy = RawHtml;

type SoftBreakPolicy = SoftBreaks | "inline";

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

type WithoutSchema<T> = T extends unknown ? Omit<T, "getSchema"> : never;

interface ParseRemarkOptions {
  readonly rawHtml: RawHtmlPolicy;
  readonly softBreaks: SoftBreakPolicy;
  readonly typedBlocks: TypedBlocksPolicy;
}

function remarkRawHtmlPolicy(options: { readonly rawHtml: RawHtmlPolicy }) {
  return options.rawHtml === "text" ? remarkRawHtmlAsText() : undefined;
}

type InlineBreakNode = {
  type: string;
  value?: string;
  data?: { isInline?: boolean };
  children?: InlineBreakNode[];
};

const LINE_ENDING = /\r?\n|\r/g;

const HOLDS_LINE_ENDING = /[\n\r]/;

function pushWithInlineBreaks(value: string, into: InlineBreakNode[]): void {
  let start = 0;
  for (const ending of value.matchAll(LINE_ENDING)) {
    let end = ending.index;
    while (end > start && (value[end - 1] === " " || value[end - 1] === "\t")) end--;
    if (end > start) into.push({ type: "text", value: value.slice(start, end) });
    into.push({ type: "break", data: { isInline: true } });
    start = ending.index + ending[0].length;
  }
  if (start < value.length) into.push({ type: "text", value: value.slice(start) });
}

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

function remarkSoftBreakAsInline() {
  return (tree: InlineBreakNode): void => {
    splitAtLineEndings(tree);
  };
}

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

function remarkTypedBlocksPolicy(options: TypedBlocksPolicy) {
  switch (options.mode) {
    case "strict": {
      const refuse = remarkTypedBlocks(options.blockSchema);
      const drawUnfit = remarkUnfitTypedBlocks(options.getSchema());
      return (tree: MdastNode, file: { toString(): string }): void => {
        const unclosed = unclosedTypedBlock(tree, file);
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

type RemarkPlugin = Extract<Pluggable, (...parameters: never[]) => unknown>;

interface RemarkStep {
  readonly plugin: RemarkPlugin;
  readonly option?: unknown;
  readonly fromPolicy?: (options: ParseRemarkOptions) => unknown;
  readonly writesSyntax?: true;
}

const STEPS: readonly RemarkStep[] = [
  { plugin: remarkFrontmatter, option: ["yaml"], writesSyntax: true },
  { plugin: remarkGfm, writesSyntax: true },
  { plugin: remarkKeepAddressesWhole },
  { plugin: remarkTaskCheckOutsideItem },
  { plugin: remarkContainerDirectives, writesSyntax: true },
  { plugin: remarkEscapeDirectiveLikeLines, writesSyntax: true },
  { plugin: remarkStrictHtmlFlow },
  { plugin: remarkProofMarks },
  { plugin: remarkDispatchMarks },
  { plugin: remarkRawHtmlPolicy, fromPolicy: ({ rawHtml }) => ({ rawHtml }) },
  { plugin: remarkHtmlBlockParagraphs },
  { plugin: remarkInlineLinks },
  // After `remarkInlineLinks`, so a reference-style link around an image is already a link, and
  // before `remarkHoistNestedLinks`, which splits a label holding another link, so a link whose
  // label is one whole image becomes that image holding the link, as Go's reader reads it. Its
  // writer puts `&#10;` or `&#13;` for each line ending of a linked image's link title.
  { plugin: remarkLinkedImages, writesSyntax: true },
  { plugin: remarkHoistNestedLinks },
  { plugin: remarkSoftBreakPolicy, fromPolicy: ({ softBreaks }) => ({ softBreaks }) },
  { plugin: remarkTypedBlocksPolicy, fromPolicy: ({ typedBlocks }) => typedBlocks },
];

export const MARKDOWN_REMARK_PLUGINS: readonly RemarkPlugin[] = STEPS.map((step) => step.plugin);

const SERIALIZER_STEPS = STEPS.filter((step) => step.writesSyntax === true);

export const SERIALIZER_REMARK_PLUGINS: readonly RemarkPlugin[] = SERIALIZER_STEPS.map(
  (step) => step.plugin
);

function optionOf(step: RemarkStep, options: ParseRemarkOptions): unknown {
  return step.fromPolicy ? step.fromPolicy(options) : step.option;
}

interface RemarkProcessor {
  use(plugins: PluggableList): unknown;
}

export function applyParseRemarkPlugins<P extends RemarkProcessor>(
  processor: P,
  options: ParseRemarkOptions
): P {
  processor.use(STEPS.map((step): Pluggable => [step.plugin, optionOf(step, options)]));
  return processor;
}

export function applySerializerRemarkPlugins<P extends RemarkProcessor>(processor: P): P {
  processor.use(SERIALIZER_STEPS.map((step): Pluggable => [step.plugin, step.option]));
  return processor;
}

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
