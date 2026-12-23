import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

const firstTextTimingKey = new PluginKey<DecorationSet>("dispatch-first-text-timing");

function firstTextDecorations(doc: EditorState["doc"], identifier: string): DecorationSet {
  let first: Decoration | undefined;
  doc.descendants((node, pos) => {
    if (first !== undefined) return false;
    if (!node.isTextblock) return true;
    if (node.textContent.trim() !== "") {
      first = Decoration.node(pos, pos + node.nodeSize, { elementtiming: identifier });
    }
    return false;
  });
  return first === undefined ? DecorationSet.empty : DecorationSet.create(doc, [first]);
}

export function firstTextTimingPlugin(
  identifier: string | undefined,
  onFirstText?: (hasWords: boolean) => void
) {
  return $prose(
    () =>
      new Plugin<DecorationSet>({
        key: firstTextTimingKey,
        props: { decorations: (state) => firstTextTimingKey.getState(state) },
        state: {
          init: (_, state) =>
            identifier === undefined
              ? DecorationSet.empty
              : firstTextDecorations(state.doc, identifier),
          apply: (transaction, decorations, _, state) =>
            identifier === undefined || !transaction.docChanged
              ? decorations
              : firstTextDecorations(state.doc, identifier),
        },
        view: (view) => {
          let told: boolean | undefined;
          const tell = () => {
            if (identifier === undefined || onFirstText === undefined) return;
            const hasWords = (firstTextTimingKey.getState(view.state)?.find().length ?? 0) > 0;
            if (hasWords === told) return;
            told = hasWords;
            onFirstText(hasWords);
          };
          tell();
          return { update: tell };
        },
      })
  );
}
