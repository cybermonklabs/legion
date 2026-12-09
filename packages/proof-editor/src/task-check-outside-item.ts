/**
 * A task box keeps its text where it opens no list item's first block, on markdown import.
 *
 * GFM's task box, `[ ]`, `[x]` or `[X]`, is a task's state only at the start of a list item's
 * first block. micromark-extension-gfm-task-list-item tokenizes a box only in text that
 * micromark-util-subtokenize marks as the first content of a list item, and that mark also reaches
 * the paragraph right after a list item that holds nothing: in `-\n[x] words` the paragraph stands
 * after the list, outside it, and its box is still tokenized. mdast-util-gfm-task-list-item then
 * sets `checked` on whatever node holds that paragraph (the root, a quote, an outer item), and
 * no node keeps the box's characters, so the paragraph reads ` words`. Go's reader reads the box
 * as a task only where it opens the paragraph that is its list item's first child
 * (`taskMarkerParser`, `packages/envoy/internal/dispatch/pmdoc/lines.go`), and reads that
 * paragraph as `[x] words`.
 *
 * This extension replaces the compiler's handlers of the box's exits. Where the box opens the
 * paragraph that is its list item's first child, it runs GFM's own handler, which sets the item's
 * `checked`, and GFM's paragraph handler then drops the space or tab after the box as before.
 * Anywhere else it sets `checked` on no node and reads the box's source as the compiler reads
 * any other characters of a paragraph, so the paragraph's text opens with the box, from the box's
 * own start, as it would with no task syntax at all.
 *
 * mdast-util-from-markdown assigns each extension's handlers over those of the extensions before
 * it, so this one is registered after GFM's: in the parse list after remark-gfm
 * (./remark-plugins.ts), and right after `gfmTaskListItemFromMarkdown()` where a parse lists the
 * compiler's extensions itself. It changes no tokenizer: a patch of the micromark packages would
 * change an output that `bun run parity-fuzz` holds to the unpatched packages' own.
 */

import type { CompileContext, Extension, Handle, Token } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import type { Processor } from "unified";

/** GFM's own handlers of the box's exits. */
const GFM_EXITS = gfmTaskListItemFromMarkdown().exit ?? {};

/** Whether the box being read opens its list item's first block: the node the box stands in,
 *  the top of the compiler's stack, is the first child of the list item under it. */
function opensItemsFirstBlock(context: CompileContext): boolean {
  const { stack } = context;
  const parent = stack[stack.length - 2];
  return parent?.type === "listItem" && parent.children[0] === stack[stack.length - 1];
}

/** The exit of the box's value, `x`, `X` or a space: GFM's handler where the box opens its item's
 *  first block, and nothing anywhere else. */
function valueExit(gfm: Handle | undefined): Handle {
  return function exitTaskCheckValue(this: CompileContext, token: Token): undefined {
    if (gfm !== undefined && opensItemsFirstBlock(this)) gfm.call(this, token);
  };
}

/** The exit of the whole box: where it opens no item's first block, its source read as text by
 *  the compiler's own handlers of text, which open a text node at the box's start or add to the
 *  one before it, and which the text after the box then adds to. */
function exitTaskCheck(this: CompileContext, token: Token): undefined {
  if (opensItemsFirstBlock(this)) return;
  this.config.enter.data.call(this, token);
  this.config.exit.data.call(this, token);
}

/** The extension, for a parse that lists mdast-util-from-markdown's extensions itself: it goes
 *  after `gfmTaskListItemFromMarkdown()`. */
export function taskCheckOutsideItemFromMarkdown(): Extension {
  return {
    exit: {
      taskListCheck: exitTaskCheck,
      taskListCheckValueChecked: valueExit(GFM_EXITS.taskListCheckValueChecked),
      taskListCheckValueUnchecked: valueExit(GFM_EXITS.taskListCheckValueUnchecked),
    },
  };
}

/** unified plugin: the extension, for a remark processor, registered after remark-gfm. */
export function remarkTaskCheckOutsideItem(this: Processor): void {
  const data = this.data();
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push(taskCheckOutsideItemFromMarkdown());
}
