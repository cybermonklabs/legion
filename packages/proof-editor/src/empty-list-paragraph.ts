import { paragraphSchema } from "@milkdown/preset-commonmark";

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
