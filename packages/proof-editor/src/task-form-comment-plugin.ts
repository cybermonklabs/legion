/**
 * The live editor's drawing of the task form's comment (`./task-form-comment.ts`): where a task's
 * first paragraph holds the comment `<!-- -->` alone, the comment's element takes a class that
 * hides it, so the task shows its box, its state and the blocks after it, and no `<!-- -->`.
 *
 * The class is view state, as a reference's hidden text is (`./reference-decorations.ts`): the
 * comment stays an `html` node of the document and of its Yjs fragment, and its element keeps its
 * value, so Enter, Backspace, the selection and the Markdown the editor writes are what they are
 * without it. The plugin writes one transaction only, for text typed with the caret right before
 * the hidden comment: the browser draws no element there, so it would insert the text after the
 * comment; the plugin prevents that insertion and puts the text where the caret stands, before
 * the comment, as the browser puts it before a comment it draws. The set is built again from
 * each new document, because whether a paragraph holds the comment alone can change without the
 * comment's own position moving: words typed before or after it, or a task turned into a plain
 * item. A transaction that changes no document keeps the set it has.
 */

import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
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
          class: TASK_FORM_COMMENT_CLASS,
        })
      );
    }
    return false;
  });
  return DecorationSet.create(doc, hidden);
}

/**
 * A `beforeinput` handler that types text with the caret right before a hidden comment through
 * ProseMirror's own typing path instead of leaving it to the browser, as
 * `./trailing-newline-input.ts` does for its shape. The browser would insert the text after the
 * comment, and ProseMirror would read it back from the page there (`readDOMChange`,
 * prosemirror-view), so every `handleTextInput` prop (the authored mark's, the input rules') would
 * be offered the wrong place and the text would land after the comment. Here each one is offered
 * the text at the caret, as ProseMirror offers text typed before a comment the browser draws, and
 * where none takes it a plain insertText goes in at the caret, which then stands right after the
 * text, before the comment; the browser's edit is prevented. It takes nothing else: an input that
 * is not typed text, an input the browser does not let it cancel (the browser would then insert
 * the text a second time), a selection that is not a caret, a caret before anything but a comment
 * the set hides, or text an input method composes, which the method writes to the page itself.
 */
function typeBeforeHiddenComment(view: EditorView, event: InputEvent): boolean {
  if (event.inputType !== "insertText" || !event.data || !event.cancelable) return false;
  if (view.composing || event.isComposing) return false;
  const { state } = view;
  const { selection } = state;
  if (!selection.empty) return false;
  const caret = selection.from;
  const comment = state.doc.nodeAt(caret);
  if (comment === null) return false;
  const end = caret + comment.nodeSize;
  // The set decorates nothing but the comments it hides, each over exactly its node.
  const hidden = taskFormCommentKey
    .getState(state)
    ?.find(caret, end)
    .some((decoration) => decoration.from === caret && decoration.to === end);
  if (!hidden) return false;
  const text = event.data;
  const insert = () => view.state.tr.insertText(text, caret, caret);
  if (!view.someProp("handleTextInput", (handle) => handle(view, caret, caret, text, insert))) {
    // Scrolls to the typed text as `./trailing-newline-input.ts`'s insert does, for its reason.
    view.dispatch(insert().scrollIntoView());
  }
  event.preventDefault();
  return true;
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
        handleDOMEvents: { beforeinput: typeBeforeHiddenComment },
      },
    })
);
