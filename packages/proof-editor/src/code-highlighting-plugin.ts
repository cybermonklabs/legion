import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { type CodeToken, codeLanguage, codeTokenStyle, highlightCode } from "./code-highlighting";

const key = new PluginKey<DecorationSet>("code-highlighting");
// ProseMirror nodes are immutable. Unchanged blocks keep their tokens across edits and moves.
const tokens = new WeakMap<ProseMirrorNode, CodeToken[]>();
const loading = new WeakMap<ProseMirrorNode, Promise<void>>();

function decorations(doc: ProseMirrorNode, mapped: DecorationSet): DecorationSet {
  const spans: Decoration[] = [];
  doc.descendants((node, position) => {
    if (node.type.name !== "code_block") return;
    const cached = tokens.get(node);
    if (cached === undefined) {
      if (codeLanguage(node.attrs.language) !== undefined) {
        const from = position + 1;
        const to = from + node.content.size;
        for (const span of mapped.find(from, to)) {
          if (span.from >= from && span.to <= to) spans.push(span);
        }
      }
      return false;
    }
    for (const token of cached) {
      spans.push(
        Decoration.inline(
          position + 1 + token.from,
          position + 1 + token.to,
          {
            class: "proof-code-token",
            style: codeTokenStyle(token),
          },
          { inclusiveStart: true, inclusiveEnd: true }
        )
      );
    }
    return false;
  });
  return DecorationSet.create(doc, spans);
}

function highlightDocument(view: EditorView): void {
  const doc = view.state.doc;
  const waiting: Promise<void>[] = [];
  doc.descendants((node) => {
    if (node.type.name !== "code_block") return;
    const language = codeLanguage(node.attrs.language);
    if (language === undefined || tokens.has(node)) return false;
    let request = loading.get(node);
    if (request === undefined) {
      request = highlightCode(node.textContent, language).then((answer) => {
        tokens.set(node, answer);
      });
      loading.set(node, request);
    }
    waiting.push(request);
    return false;
  });
  if (waiting.length === 0) return;
  void Promise.all(waiting)
    .then(() => {
      if (!view.isDestroyed && view.state.doc === doc) {
        view.dispatch(view.state.tr.setMeta(key, true).setMeta("addToHistory", false));
      }
    })
    .catch((error: unknown) => console.error("Highlighting editor code", error));
}

/** Colour is view state, never a mark, a document attribute or a Yjs update. */
export const codeHighlightingPlugin = $prose(
  () =>
    new Plugin<DecorationSet>({
      key,
      state: {
        init: () => DecorationSet.empty,
        apply(transaction, previous) {
          return transaction.docChanged || transaction.getMeta(key)
            ? decorations(transaction.doc, previous.map(transaction.mapping, transaction.doc))
            : previous;
        },
      },
      props: { decorations: (state) => key.getState(state) },
      view(view) {
        highlightDocument(view);
        return {
          update(view, previous) {
            if (view.state.doc !== previous.doc) highlightDocument(view);
          },
        };
      },
    })
);
