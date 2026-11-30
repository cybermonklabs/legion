/**
 * Writes the headless engine's markdown without the empty text nodes of the tree Milkdown's
 * serializer builds, so a link that opens a marked run is written back as the same words.
 *
 * With `link` first among the schema's marks, a link that opens a run under emphasis and strong
 * takes both inside it, and the run goes on after it on its own. Milkdown's serializer leaves an
 * empty text where it moves a run's white space out of its marks, and an empty text just before
 * that rest of the run makes remark-stringify open it with a character reference of no character
 * (`remarkWithoutEmptyTexts`). An empty text writes nothing, so the words written are the same
 * without it.
 *
 * Writer only: it wraps the compiler remark-stringify sets, which a parse never runs, so it cannot
 * change what a document reads as. `serializeProcessor` in `./lib-headless` installs it right
 * after remark-stringify.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Processor } from "unified";

/** `node` without the empty text nodes under it: a copy of each parent, so the tree it was handed
 *  stays as it is. */
function withoutEmptyTexts(node: MarkdownNode): MarkdownNode {
  if (node.children === undefined) return node;
  return {
    ...node,
    children: node.children
      .filter((child) => child.type !== "text" || child.value !== "")
      .map(withoutEmptyTexts),
  };
}

/**
 * unified plugin, used after remark-stringify: the writer it set writes the tree without its empty
 * text nodes. Milkdown's serializer leaves an empty text inside a mark where it moves the run's
 * white space out of it: `***[a](u) [b](v)***` reaches the writer as an emphasis that holds an
 * empty text and a strong, which holds an empty text and the link `b`. When a strong or emphasis
 * run asks for the character before it to be written as a character reference, remark-stringify
 * (`containerPhrasing` in mdast-util-to-markdown) takes the last character the node before it
 * wrote. An empty text writes none, so the reference would be that of no character, `&#xNAN;`,
 * which reads back as those seven characters.
 */
export function remarkWithoutEmptyTexts(this: Processor): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkWithoutEmptyTexts wraps the compiler remark-stringify sets");
  }
  // unified types the tree as a node of any kind; it is the one Milkdown's serializer built.
  this.compiler = (tree, file) => compile(withoutEmptyTexts(tree as MarkdownNode), file);
}
