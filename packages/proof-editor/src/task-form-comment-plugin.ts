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
 *
 * A box of zero width shows no selection of its own. A node selection of the comment
 * (ArrowRight from the caret before it, ArrowLeft from after it) or a text selection over it
 * (Shift+ArrowRight) would show nothing, and the next key would replace the comment unseen. So
 * while a range of the selection covers a hidden comment whole, its element also takes a second
 * class, whose rule in `./lib.css` draws a mark as wide as a caret over the box and still no
 * glyph of its text, in an editable view alone: in a view that takes no edit no key replaces the
 * comment. That class comes from the selection alone: each state the view draws adds it to the
 * set the document keeps, and an empty selection, or one that covers no hidden comment, draws
 * the set as it is.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { isTaskFormCommentParagraph } from "./task-form-comment";

/** The class that hides the comment; `./lib.css` holds its rule. */
export const TASK_FORM_COMMENT_CLASS = "dispatch-task-form-comment";

/** The class of a hidden comment the selection covers; `./lib.css` holds the rule that draws its
 *  mark. */
export const TASK_FORM_COMMENT_SELECTED_CLASS = "dispatch-task-form-comment-selected";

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

/** `hidden`, with each comment a range of the state's selection covers whole marked as selected
 *  as well; `hidden` itself where the selection is empty or covers no comment of it. */
function withSelectedComments(state: EditorState, hidden: DecorationSet): DecorationSet {
  if (state.selection.empty) return hidden;
  const selected: Decoration[] = [];
  for (const { $from, $to } of state.selection.ranges) {
    for (const comment of hidden.find($from.pos, $to.pos)) {
      if (comment.from >= $from.pos && comment.to <= $to.pos) {
        selected.push(
          Decoration.node(comment.from, comment.to, { class: TASK_FORM_COMMENT_SELECTED_CLASS })
        );
      }
    }
  }
  return selected.length === 0 ? hidden : hidden.add(state.doc, selected);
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
        decorations: (state) => {
          const hidden = taskFormCommentKey.getState(state);
          return hidden === undefined ? hidden : withSelectedComments(state, hidden);
        },
      },
    })
);
