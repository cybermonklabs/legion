import { paragraphSchema } from "@milkdown/preset-commonmark";
import type { Options as RemarkStringifyOptions } from "remark-stringify";

import { withBlockIdSpec } from "./editor/schema/block-ids";

/** Empty list paragraphs serialize as markers, not the preset's preserved-line HTML. */
export const emptyListParagraphSchema = paragraphSchema.extendSchema((previous) => (ctx) => {
  const spec = withBlockIdSpec(previous(ctx));
  return {
    ...spec,
    toMarkdown: {
      ...spec.toMarkdown,
      runner(state, node) {
        if (node.content.size === 0 && state.top()?.type === "listItem") {
          state.openNode("paragraph");
          state.closeNode();
          return;
        }
        spec.toMarkdown.runner(state, node);
      },
    },
  };
});

/**
 * remark-stringify `join` rule: one blank line between a list item's paragraph and a sublist whose
 * first item is empty. A tight item writes the two on consecutive lines, and the empty item is a
 * bare marker, which CommonMark lets interrupt no paragraph: the marker would read back as more
 * of the paragraph's text, or with `-` as a setext underline that makes the paragraph a heading.
 * The item then reads back spread, as the Go renderer writes it (`itemBlocks` in
 * packages/envoy/internal/dispatch/pmdoc/render.go). `./lib` and `./lib-headless` install it.
 */
export const emptySublistJoin: NonNullable<RemarkStringifyOptions["join"]>[number] = (
  left,
  right,
  parent
) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  const first = right.children.at(0);
  if (first === undefined) return;
  const opening = first.children.at(0);
  // Milkdown's serializer leaves `children` off a paragraph it closed with nothing in it. A task
  // item writes its box only before words, so an empty one is a bare marker too.
  if (opening === undefined || (opening.type === "paragraph" && !opening.children?.length))
    return 1;
};
