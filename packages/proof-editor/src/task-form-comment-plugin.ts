/**
 * The live editor's drawing of the task form's comment (`./task-form-comment.ts`): where a task's
 * first paragraph holds the comment `<!-- -->` alone, the comment's element takes a class that
 * hides it, so the task shows its box, its state and the blocks after it, and no `<!-- -->`.
 *
 * The class is view state, as a reference's hidden text is (`./reference-decorations.ts`): the
 * comment stays an `html` node of the document and of its Yjs fragment, and its element keeps its
 * value. The class's rule in `./lib.css` keeps the element in the line as a box of zero width
 * whose text is clipped away, rather than taking it out of the layout: the browser then keeps a
 * caret place on each side of the comment, as it does beside a comment it draws, so typed and
 * composed text, Enter, Backspace and the selection land where they land at a drawn comment. A
 * box that stays in the layout stays in the accessibility tree too, so the element also takes
 * `aria-hidden="true"`, and assistive technology reads no `<!-- -->` either. The plugin writes no
 * transaction and handles no input. The set is built again from each new document, because
 * whether a paragraph holds the comment alone can change without the comment's own position
 * moving: words typed before or after it, or a task turned into a plain item. A transaction that
 * changes no document keeps the set it has.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { isTaskFormCommentParagraph } from "./task-form-comment";

/** The class that hides the comment; `./lib.css` holds its rule. */
export const TASK_FORM_COMMENT_CLASS = "dispatch-task-form-comment";

/** The plugin's state, the set of hidden comments, for a test that reads it. */
export const taskFormCommentKey = new PluginKey<DecorationSet>("dispatch-task-form-comment");

/** The comment of each paragraph of `doc` that holds the task form's comment alone, hidden. A
 *  paragraph is judged at the place it stands, and the walk enters no text block, since a list
 *  item never stands inside one. */
function hiddenComments(doc: ProseMirrorNode): DecorationSet {
  const hidden: Decoration[] = [];
  doc.descendants((node, position, parent, index) => {
    if (!node.isTextblock) return true;
    if (isTaskFormCommentParagraph(node, parent, index)) {
      // The paragraph's one child, the comment, starts right inside the paragraph.
      hidden.push(
        Decoration.node(position + 1, position + 1 + node.child(0).nodeSize, {
          "aria-hidden": "true",
          class: TASK_FORM_COMMENT_CLASS,
        })
      );
    }
    return false;
  });
  return DecorationSet.create(doc, hidden);
}

export const taskFormCommentPlugin = $prose(
  () =>
    new Plugin<DecorationSet>({
      key: taskFormCommentKey,
      state: {
        init: (_config, state) => hiddenComments(state.doc),
        apply: (transaction, previous) =>
          transaction.docChanged ? hiddenComments(transaction.doc) : previous,
      },
      props: {
        decorations: (state) => taskFormCommentKey.getState(state),
      },
    })
);
