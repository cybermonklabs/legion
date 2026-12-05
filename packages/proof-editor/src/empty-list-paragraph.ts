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
 * remark-stringify `join` rule: one blank line between a list item's paragraph and a list after
 * it, when the paragraph holds text and the list cannot interrupt a paragraph.
 * A tight item writes its blocks on consecutive lines.
 * A paragraph holding text takes the next line as more of its text, unless that line opens a
 * block that can interrupt a paragraph.
 * An empty paragraph takes no lazy line, so a list after it opens on the next line.
 * An empty item may begin with only one blank line, so a blank line after its empty paragraph
 * would end the item and move the list out of it.
 * An ordered list that starts at a number other than 1 interrupts no paragraph.
 * A bare marker interrupts no paragraph either, so a list whose first item is empty cannot.
 * On the line after the paragraph's text, such a list would read back as more of that text, or
 * with `-` as a setext underline that makes the paragraph a heading.
 * The blank line keeps the list a list, and the item then reads back spread.
 * It copies `itemBlocks` in the Go renderer (packages/envoy/internal/dispatch/pmdoc/render.go),
 * with `blockEndsInParagraph` and `opensAfterParagraphAlone` from render_list_spacing.go.
 * `./lib` and `./lib-headless` install it.
 */
export const nonInterruptingSublistJoin: NonNullable<RemarkStringifyOptions["join"]>[number] = (
  left,
  right,
  parent
) => {
  if (parent.type !== "listItem" || left.type !== "paragraph" || right.type !== "list") return;
  // Milkdown's serializer leaves `children` off a paragraph it closed with nothing in it.
  if (!left.children?.length) return;
  if (right.ordered && (right.start ?? 1) !== 1) return 1;
  // As `holdsOnlyAnEmptyParagraph`: the first item holds one paragraph, with nothing in it. A task
  // item writes its box only before words, so an empty one is a bare marker too.
  const first = right.children.at(0);
  const opening = first?.children.at(0);
  if (first?.children.length === 1 && opening?.type === "paragraph" && !opening.children?.length)
    return 1;
};
