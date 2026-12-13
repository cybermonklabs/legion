/**
 * The empty link the writer puts between two characters: a link with no text, no destination
 * and no title, written `[]()`. Every reader drops it from the document, and the text on either
 * side of it is read as text of its own. A run of `*`, `_` or `~` that forms only beside
 * punctuation stands after its `)` or before its `[` (./inline-attention.ts), and no literal web
 * address or email starts across it (./plain-addresses.ts). Both rules write this node through the
 * writer's own link handler, the address pass as a node of the tree it writes and a mark's
 * handler as the text it writes beside its run. Neither puts it in a document.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Info, State } from "mdast-util-to-markdown";

/** A new empty link. */
export function emptyLink(): MarkdownNode {
  return { type: "link", url: "", title: null, children: [] } as MarkdownNode;
}

/** An empty link as the writer writes it beside `info`'s characters. */
export function writtenEmptyLink(state: State, info: Info): string {
  return state.handle(emptyLink() as never, undefined, state, info);
}
