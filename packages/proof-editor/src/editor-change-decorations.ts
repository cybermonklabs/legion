import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import {
  type ChangeDecorations,
  resolveChangeDecorations,
  widgetElement,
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

function changeDecorations(doc: ProseMirrorNode, value: ChangeDecorations): DecorationSet {
  const resolved = resolveChangeDecorations(doc, value);
  const decorations: Decoration[] = [];
  for (const entry of resolved.blockClasses) {
    decorations.push(Decoration.node(entry.from, entry.to, { class: entry.className }));
  }
  for (const entry of resolved.ranges) {
    decorations.push(Decoration.inline(entry.from, entry.to, { class: entry.className }));
  }
  for (const { widget, position, inline } of resolved.widgets) {
    decorations.push(
      Decoration.widget(
        position,
        (view) => {
          const element = widgetElement(view.dom.ownerDocument, widget, inline);
          element.setAttribute("contenteditable", "false");
          return element;
        },
        { ignoreSelection: true, side: -1 }
      )
    );
  }
  return DecorationSet.create(doc, decorations);
}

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

export function setChangeDecorations(view: EditorView, decorations: ChangeDecorations): void {
  if (view.isDestroyed) return;
  view.dispatch(
    view.state.tr.setMeta(changeDecorationsKey, decorations).setMeta("addToHistory", false)
  );
}
