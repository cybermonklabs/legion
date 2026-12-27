import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { isTaskFormCommentParagraph } from "./task-form-comment";

export const TASK_FORM_COMMENT_CLASS = "dispatch-task-form-comment";

export const TASK_FORM_COMMENT_SELECTED_CLASS = "dispatch-task-form-comment-selected";

export const taskFormCommentKey = new PluginKey<DecorationSet>("dispatch-task-form-comment");

function hiddenComments(doc: ProseMirrorNode): DecorationSet {
  const hidden: Decoration[] = [];
  doc.descendants((node, position, parent, index) => {
    if (!node.isTextblock) return true;
    if (isTaskFormCommentParagraph(node, parent, index)) {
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
  return hidden.add(state.doc, selected);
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
