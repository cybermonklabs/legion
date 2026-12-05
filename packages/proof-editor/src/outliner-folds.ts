import type { Node } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { itemAt, type OutlineMove, outlineMoveKey } from "./outliner-structure";

interface FoldRange {
  from: number;
  to: number;
}

interface FoldState {
  folded: ReadonlySet<number>;
  decorations: DecorationSet;
}

type FoldChange = { toggle: number } | { reveal: number } | { restore: ReadonlySet<number> };
export const outlineFoldsKey = new PluginKey<FoldState>("outline-folds");
const guardedSyncViews = new WeakSet<Plugin>();

export function foldRange(doc: Node, pos: number): FoldRange | undefined {
  const node = doc.nodeAt(pos);
  if (!node) return undefined;
  if (node.type.name === "list_item") {
    if (node.childCount < 2) return undefined;
    return { from: pos + 1 + node.child(0).nodeSize, to: pos + node.nodeSize - 1 };
  }
  if (node.type.name !== "heading") return undefined;
  const $pos = doc.resolve(pos);
  let end = pos + node.nodeSize;
  for (let index = $pos.index() + 1; index < $pos.parent.childCount; index++) {
    const sibling = $pos.parent.child(index);
    if (sibling.type.name === "heading" && sibling.attrs.level <= node.attrs.level) break;
    end += sibling.nodeSize;
  }
  return end === pos + node.nodeSize ? undefined : { from: pos + node.nodeSize, to: end };
}

function decorations(doc: Node, folded: ReadonlySet<number>): DecorationSet {
  const result: Decoration[] = [];
  for (const pos of folded) {
    const range = foldRange(doc, pos);
    if (!range) continue;
    doc.nodesBetween(range.from, range.to, (node, at) => {
      // nodesBetween also visits ancestors that overlap the range. Keep those visible.
      if (at < range.from || at + node.nodeSize > range.to) return true;
      result.push(
        Decoration.node(at, at + node.nodeSize, {
          hidden: "until-found",
          "data-outline-hidden": String(pos),
        })
      );
      return false;
    });
  }
  return DecorationSet.create(doc, result);
}

export function toggleFold(view: EditorView, pos: number): boolean {
  if (view.isDestroyed) return false;
  const range = foldRange(view.state.doc, pos);
  if (!range) return false;
  const tr = view.state.tr;
  // A fold never leaves an editable caret inside the text it hides.
  if (
    !outlineFoldsKey.getState(view.state)?.folded.has(pos) &&
    view.state.selection.from >= range.from &&
    view.state.selection.from < range.to
  ) {
    const node = view.state.doc.nodeAt(pos);
    if (node) tr.setSelection(TextSelection.near(tr.doc.resolve(pos + 1)));
  }
  view.dispatch(tr.setMeta(outlineFoldsKey, { toggle: pos }).setMeta("addToHistory", false));
  return true;
}

export function foldAtSelection(state: EditorState): number | undefined {
  const { $from } = state.selection;
  if (foldRange(state.doc, state.selection.from)) return state.selection.from;
  if ($from.parent.type.name === "heading") return $from.before();
  const item = itemAt($from);
  if (item && foldRange(state.doc, item.pos)) return item.pos;
  return undefined;
}

export const outlinerFoldsPlugin = $prose(
  () =>
    new Plugin<FoldState>({
      key: outlineFoldsKey,
      state: {
        init: () => ({ folded: new Set(), decorations: DecorationSet.empty }),
        apply(tr, previous, oldState) {
          const change = tr.getMeta(outlineFoldsKey) as FoldChange | undefined;
          if (!tr.docChanged && !tr.selectionSet && !change) return previous;
          if (previous.folded.size === 0 && !change) return previous;
          const restoring = change && "restore" in change ? change.restore : undefined;
          const folded = new Set<number>(restoring);
          const moves = tr.getMeta(outlineMoveKey) as readonly OutlineMove[] | undefined;
          const missing = new Set<string>();
          for (const pos of previous.folded) {
            if (restoring) break;
            let at = pos;
            let step = 0;
            let relocated = false;
            for (const move of moves ?? []) {
              at = tr.mapping.slice(step, move.step).map(at, 1);
              if (at >= move.from && at < move.to) {
                at = move.at + at - move.from;
                relocated = true;
              } else at = tr.mapping.slice(move.step, move.step + 2).map(at, 1);
              step = move.step + 2;
            }
            const mapped = tr.mapping.slice(step).mapResult(at, 1);
            at = mapped.pos;
            const id = oldState.doc.nodeAt(pos)?.attrs.blockId as string | null | undefined;
            if (id && tr.doc.nodeAt(at)?.attrs.blockId !== id) missing.add(id);
            else if ((relocated || !mapped.deletedAcross) && foldRange(tr.doc, at)) folded.add(at);
            else if (id) missing.add(id);
          }
          // Yjs can replace a whole parent for a remote edit. Stable block IDs, not that replace
          // step's deleted positions, identify the reader's folds across such transactions.
          if (missing.size > 0) {
            tr.doc.descendants((node, pos) => {
              if (missing.has(node.attrs.blockId)) {
                if (foldRange(tr.doc, pos)) folded.add(pos);
                missing.delete(node.attrs.blockId);
              }
              return missing.size > 0;
            });
          }
          if (change && "toggle" in change) {
            if (folded.has(change.toggle)) folded.delete(change.toggle);
            else if (foldRange(tr.doc, change.toggle)) folded.add(change.toggle);
          }
          for (const pos of folded) {
            const range = foldRange(tr.doc, pos);
            if (!range) continue;
            const reveal = change && "reveal" in change ? change.reveal : undefined;
            const caret =
              tr.selection.empty && (tr.selectionSet || tr.docChanged)
                ? tr.selection.from
                : undefined;
            if (
              (reveal !== undefined && reveal >= range.from && reveal < range.to) ||
              (caret !== undefined && caret >= range.from && caret < range.to)
            )
              folded.delete(pos);
          }
          if (
            !tr.docChanged &&
            folded.size === previous.folded.size &&
            [...folded].every((pos) => previous.folded.has(pos))
          )
            return previous;
          return { folded, decorations: decorations(tr.doc, folded) };
        },
      },
      view(view) {
        // Collab appends its sync plugin after this plugin. Wrap its public view hook before
        // ProseMirror creates it, including when collab adopts a progressive build.
        const sync = ySyncPluginKey.get(view.state);
        const createSyncView = sync?.spec.view;
        if (sync && createSyncView && !guardedSyncViews.has(sync)) {
          guardedSyncViews.add(sync);
          sync.spec.view = (editor) => {
            const synced = createSyncView(editor);
            return {
              ...synced,
              update(updated, previous) {
                // Milkdown can leave derived heading IDs pending after a build or remote edit.
                // ySync writes them on any view update, even a fold with no document change.
                if (
                  updated.state.doc === previous.doc &&
                  outlineFoldsKey.getState(updated.state) !== outlineFoldsKey.getState(previous)
                )
                  return;
                synced.update?.(updated, previous);
              },
            };
          };
        }
        return {};
      },
      props: {
        decorations: (state) => outlineFoldsKey.getState(state)?.decorations,
        handleDOMEvents: {
          beforematch(view, event) {
            const target = event.target as HTMLElement | null;
            const hidden = target?.closest?.("[data-outline-hidden]");
            if (!hidden) return false;
            const pos = view.posAtDOM(hidden, 0);
            view.dispatch(
              view.state.tr.setMeta(outlineFoldsKey, { reveal: pos }).setMeta("addToHistory", false)
            );
            return false;
          },
        },
      },
    })
);
