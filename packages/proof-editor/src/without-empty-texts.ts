/**
 * Writes the Markdown writers' trees without their empty text nodes, and without the strong,
 * emphasis and strikethrough marks over no words, of the tree Milkdown's serializer builds, so a
 * link that opens a marked run is written back as the same words, and a mark over nothing is
 * written as nothing. It also writes a mark whose delimiter run cannot open or close beside U+000B
 * or U+0085 as no mark, and the other marks of such a paragraph so that none of their runs stands
 * where a reader cannot open or close it beside either character (./undelimitable-marks.ts).
 *
 * With `link` first among the schema's marks, a link that opens a run under emphasis and strong
 * takes both inside it, and the run goes on after it on its own. An empty text just before that
 * rest of the run would make remark-stringify open it with a character reference of no character
 * (`remarkWithoutEmptyTexts`). An empty text writes nothing, so the words written are the same
 * without it.
 *
 * A mark over no words would be written as its runs alone, with nothing between them, which read
 * as literal delimiters, so the mark goes with its empty texts and is written as nothing. Where it
 * opened a line, the text after it then opens the line, so mdast-util-to-markdown's own rule
 * writes a space or a tab that starts it as a reference, which a reader would otherwise trim.
 * Milkdown's serializer left both behind where it moved the spaces at a mark's edges out of it;
 * the patched serializer keeps them inside the mark (docs/upstream.md, `@milkdown/transformer`).
 *
 * It judges each paragraph, heading and table cell for that once its empty texts and its marks over
 * no words are gone (`withoutUndelimitableMarks`): neither holds a character a run stands beside.
 *
 * Writer only: it wraps the compiler remark-stringify sets, which a parse never runs, so it cannot
 * change what a document reads as. `serializeProcessor` in `./lib-headless`, the one writer, which
 * the live editor writes through too (`./lib`), installs it right after remark-stringify.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Processor } from "unified";
import { DELIMITER_MARKS, withoutUndelimitableMarks } from "./undelimitable-marks.js";

/** `node` without its empty texts, and without the strong, emphasis and strikethrough marks that
 *  hold no node once theirs are gone; a paragraph, heading or table cell then with its marks
 *  written so that no run stands where a reader cannot open or close it beside U+000B or U+0085
 *  (`withoutUndelimitableMarks`). */
function withoutEmptyTexts(node: MarkdownNode): MarkdownNode {
  if (node.children === undefined) return node;
  return withoutUndelimitableMarks({
    ...node,
    children: node.children
      .filter((child) => child.type !== "text" || child.value !== "")
      .map(withoutEmptyTexts)
      .filter((child) => !DELIMITER_MARKS.includes(child.type) || child.children?.length !== 0),
  });
}

/**
 * unified plugin, used after remark-stringify: the writer it set writes the tree without its empty
 * text nodes, without the marks over no words, and without the marks whose run cannot open or
 * close beside U+000B or U+0085. An empty text inside a mark, as in `***[a](u) [b](v)***` read as
 * an emphasis that holds an empty text and a strong, which holds an empty text and the link `b`,
 * would break the reference a run asks for: when a strong or emphasis run asks for the character
 * before it to be written as a character
 * reference, remark-stringify (`containerPhrasing` in mdast-util-to-markdown) takes the last
 * character the node before it wrote. An empty text writes none, so the reference would be that of
 * no character, `&#xNAN;`, which reads back as those seven characters.
 */
export function remarkWithoutEmptyTexts(this: Processor): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkWithoutEmptyTexts wraps the compiler remark-stringify sets");
  }
  // unified types the tree as a node of any kind; it is the one Milkdown's serializer built.
  this.compiler = (tree, file) => compile(withoutEmptyTexts(tree as MarkdownNode), file);
}
