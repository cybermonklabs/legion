import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import {
  type BlockWidget,
  type ChangeDecorations,
  resolveChangeDecorations,
} from "./display-decorations";

interface ChangeDecorationsState extends ChangeDecorations {
  decorations: DecorationSet;
}

const changeDecorationsKey = new PluginKey<ChangeDecorationsState>(
  "dispatch-editor-change-decorations"
);
const noChangeDecorations: ChangeDecorationsState = {
  text: [],
  widgets: [],
  decorations: DecorationSet.empty,
};

function widgetElement(view: EditorView, widget: BlockWidget, inline: boolean): HTMLElement {
  // A widget drawn inside a block's text stands among that text, where only an inline element
  // belongs; one drawn before a whole block stands among the blocks.
  const element = view.dom.ownerDocument.createElement(inline ? "span" : "div");
  element.className = widget.className;
  element.textContent = widget.text;
  // The widget is drawn beside the document, not in it: a caret must not walk into it and a
  // redraw must not read it back as content.
  element.setAttribute("contenteditable", "false");
  return element;
}

/** The set the entries draw over `doc`, resolved through `resolveChangeDecorations`. */
function changeDecorations(doc: ProseMirrorNode, value: ChangeDecorations): DecorationSet {
  const resolved = resolveChangeDecorations(doc, value);
  if (
    resolved.blockClasses.length === 0 &&
    resolved.ranges.length === 0 &&
    resolved.widgets.length === 0
  ) {
    return DecorationSet.empty;
  }
  const decorations: Decoration[] = [];
  for (const entry of resolved.blockClasses) {
    decorations.push(Decoration.node(entry.from, entry.to, { class: entry.className }));
  }
  for (const entry of resolved.ranges) {
    decorations.push(Decoration.inline(entry.from, entry.to, { class: entry.className }));
  }
  for (const { widget, position, inline } of resolved.widgets) {
    decorations.push(
      Decoration.widget(position, (view) => widgetElement(view, widget, inline), {
        ignoreSelection: true,
        side: -1,
      })
    );
  }
  return DecorationSet.create(doc, decorations);
}

/**
 * Presentation-only marks a host draws over a read-only document: the runs of text a change
 * touched, and the text it removed - a whole block, or a run of words inside one - drawn where it
 * stood. A host that writes classes into mark or block DOM makes ProseMirror read that DOM back
 * as a document edit, so these classes are decorations computed from editor state.
 *
 * The entries name a block by its index among the document's top-level blocks, a run by character
 * offsets into that block's text and a widget by the offset it stands at, so a host computes them
 * from text alone and never from document positions. The editor this serves is read-only and
 * `setMarkdown` replaces its whole document, so a document change recomputes the set from the
 * entries rather than mapping positions that no longer name the same text.
 */
export const editorChangeDecorationsPlugin = $prose(
  () =>
    new Plugin<ChangeDecorationsState>({
      key: changeDecorationsKey,
      state: {
        init: () => noChangeDecorations,
        apply(transaction, value) {
          const change = transaction.getMeta(changeDecorationsKey) as ChangeDecorations | undefined;
          if (change === undefined) {
            if (!transaction.docChanged) return value;
            if (value.text.length === 0 && value.widgets.length === 0) return value;
            return { ...value, decorations: changeDecorations(transaction.doc, value) };
          }
          return { ...change, decorations: changeDecorations(transaction.doc, change) };
        },
      },
      props: {
        decorations: (state: EditorState) =>
          (changeDecorationsKey.getState(state) ?? noChangeDecorations).decorations,
      },
    })
);

/** Draws `decorations` over and beside the document, in place of whatever was drawn before. An
 *  empty set draws nothing. */
export function setChangeDecorations(view: EditorView, decorations: ChangeDecorations): void {
  // A host writes its change decorations from an effect, which can run after the effect that
  // tore this editor down (INFRA-2409).
  if (view.isDestroyed) return;
  view.dispatch(
    view.state.tr.setMeta(changeDecorationsKey, decorations).setMeta("addToHistory", false)
  );
}
