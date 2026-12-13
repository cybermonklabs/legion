import { codes } from "micromark-util-symbol";
import type { Extension } from "micromark-util-types";
import type { Processor } from "unified";

import { htmlFlowStrict } from "./html-flow.js";
import type { MdastNode } from "./typed-block-drawing.js";

/**
 * How this package reads a block of HTML: the construct that opens one (`strictHtmlFlowSyntax`,
 * `htmlFlowStrict` from `./html-flow` in place of micromark's own) and the transform that draws
 * one (`remarkHtmlBlockParagraphs`), both plugins of the parse list (./remark-plugins.ts). Both are
 * legion's own, so they live here rather than in the copied `./lib-remark-directive-plugin`
 * (#2507).
 */

/**
 * The micromark extension that reads an HTML block as CommonMark does where upstream does not:
 * `htmlFlowStrict` from `./html-flow` under `<`, with micromark's own `htmlFlow` disabled by name,
 * since a construct whose name micromark finds in `disable.null` is skipped.
 *
 * micromark opens a block of one complete tag (an HTML block of kind 7) on a paragraph's
 * continuation line when that line is lazy. CommonMark says a type-7 block cannot interrupt a
 * paragraph, and a lazy continuation line still belongs to that paragraph, so `> a` then `<b>` is
 * one quoted paragraph holding `a ` and the inline HTML. Upstream's block exited the containers
 * behind the lazy line, and milkdown, which has no node for a block of HTML there, dropped the
 * block with its container and the container's text, so a reader saw neither the quote nor the
 * word `a`. The copy's changed line in `tagName` keeps that paragraph. Its other change, one line
 * removed and three added with their comment (`./html-flow` says which), keeps a `/` after the
 * first character of an unquoted attribute value in that value, as CommonMark 0.31.2 reads it, so
 * a tag such as `<img src=img/a.png>` alone on its line opens a kind-7 block; every other kind of
 * HTML block, and every other kind-7 block that opens a paragraph of its own, reads as before.
 */
export const strictHtmlFlowSyntax: Extension = {
  flow: { [codes.lessThan]: htmlFlowStrict },
  disable: { null: ["htmlFlow"] },
};

/**
 * unified plugin: the HTML (flow) construct above, in place of micromark's. The list is made
 * before it is pushed to, rather than in the push's own expression as the copied plugin beside it
 * writes it (`./lib-remark-directive-plugin`), because this module is biome-checked and its lint
 * refuses an assignment inside an expression.
 */
export function remarkStrictHtmlFlow(this: Processor): void {
  const data = this.data();
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push(strictHtmlFlowSyntax);
}

/**
 * The mdast nodes whose children are phrasing content: an `html` child of one is a tag inside a
 * line of text, which the schema's inline `html` node holds. Every other node this parse builds
 * with children holds flow content, so an `html` child of it is a block of HTML.
 */
const phrasingParents: Record<string, true> = { paragraph: true, heading: true, tableCell: true };

/**
 * Each block of HTML in `nodes`, at any depth, replaced in place by a paragraph whose one child
 * is that block as an inline `html` node, keeping its position so a later transform reading the
 * source offsets (./typed-block-drawing) still finds the lines it was cut from.
 *
 * The up-to-three spaces a block of HTML may open with are block syntax, not content: micromark
 * takes them into the block's own token (`resolveToHtmlFlow`), and a paragraph of the same text
 * holds none of them, because a paragraph's leading whitespace is not its text. Keeping them
 * would draw ` </script>` as a tag with a space before it where the Dispatch server, reading the
 * line as the inline HTML it is, draws the tag alone. Only the first line's indentation goes; a
 * later line's belongs to the block's text.
 */
function drawHtmlBlocks(nodes: MdastNode[], displayHTML: boolean): void {
  for (const [index, node] of nodes.entries()) {
    if (node.type === "html") {
      let value = (node.value ?? "").replace(/^[ \t]+/, "");
      if (displayHTML) {
        // A block of HTML's terminal line feeds end its syntax, not its value; trailing spaces,
        // tabs and inner line feeds are the author's.
        let end = value.length;
        while (end > 0 && value.charCodeAt(end - 1) === 10) end--;
        if (end !== value.length) value = value.slice(0, end);
      }
      const tag = { ...node, value };
      nodes[index] = { type: "paragraph", children: [tag], position: node.position };
    } else if (node.children !== undefined && phrasingParents[node.type] !== true) {
      drawHtmlBlocks(node.children, displayHTML);
    }
  }
}

/**
 * unified plugin: a block of HTML drawn as a paragraph of the same text.
 *
 * The Proof schema has no node for a block of HTML and gains none; it has the inline `html` node
 * this package already draws for a tag inside a paragraph. Milkdown, given an mdast `html` node
 * in block position, builds that inline node where only a block may stand, so the parse threw
 * `Cannot create node for doc` and a reader of the comment saw the whole body fail to draw — or,
 * inside a block quote, a list item or a footnote definition, Milkdown dropped the container with
 * the block and every word around it. Every comment and every past-version view in Dispatch is
 * drawn by this engine from the bytes as written, and those bytes are written by any person or
 * agent, so `<div>` on a line of its own has to draw (#2507).
 *
 * A live Markdown import keeps the block's text exactly as micromark read it. A stored-text
 * display keeps the block's terminal line ending out of its inline atom: that ending closes
 * the block's syntax, not its authored value. Both keep one `html` node per block, its container,
 * and the source positions the typed-block drawing reads.
 *
 * Where it is registered is load-bearing at both ends. It runs after the mark plugins, since a
 * record mark covering whole blocks is written as a `<span …>` line and a `</span>` line, two
 * blocks of HTML until `remarkProofMarks` and `remarkDispatchMarks` have paired them into one
 * mark node; a paragraph drawn around either line leaves the mark unread and its two empty
 * paragraphs in the document. And it runs before the typed-block transforms, which check a
 * container directive's content against the node types its rule names: a paragraph fits a block
 * rule where an inline `html` node does not, so a `:::callout` holding a block of HTML stays the
 * typed block it is.
 */
export function remarkHtmlBlockParagraphs(options: { readonly displayHTML?: boolean } = {}) {
  return (tree: MdastNode): void => {
    if (tree.children !== undefined) drawHtmlBlocks(tree.children, options.displayHTML === true);
  };
}
