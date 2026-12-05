import type { Node } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { blockIdOf } from "./editor/schema/block-ids";
import { itemAt, type OutlineNode, sectionEnd } from "./outliner-structure";

interface FoldRange {
  from: number;
  to: number;
}

interface FoldState {
  folded: ReadonlySet<number>;
  /** The blocks each folded heading hides, by ID: those its section held when it was folded that
   *  still stand in its section. A block that enters the section later is never one of them. */
  held: ReadonlyMap<number, ReadonlySet<string>>;
  decorations: DecorationSet;
}

/** A restore names each fold by position, with the block IDs a heading's fold holds. */
type FoldChange =
  | { toggle: number }
  | { reveal: number }
  | { restore: ReadonlyMap<number, ReadonlySet<string> | undefined> };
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
  const from = pos + node.nodeSize;
  const to = sectionEnd(doc, pos);
  return to === from ? undefined : { from, to };
}

/** The siblings in the section of the heading at `pos`, with their positions. */
function sectionBlocks(doc: Node, pos: number): OutlineNode[] {
  const $pos = doc.resolve(pos);
  const end = sectionEnd(doc, pos);
  const blocks: OutlineNode[] = [];
  let at = pos + ($pos.nodeAfter?.nodeSize ?? 0);
  for (let index = $pos.index() + 1; at < end; index++) {
    const node = $pos.parent.child(index);
    blocks.push({ node, pos: at });
    at += node.nodeSize;
  }
  return blocks;
}

/** The blocks the fold at `pos` hides in `doc`: a list item's blocks after its first paragraph,
 *  and the siblings in a heading's section that `held` names. */
function hiddenBlocks(
  doc: Node,
  pos: number,
  held: ReadonlySet<string> | undefined
): OutlineNode[] {
  const node = doc.nodeAt(pos);
  if (node?.type.name === "heading") {
    if (!held) return [];
    return sectionBlocks(doc, pos).filter((block) => {
      const id = blockIdOf(block.node);
      return id !== null && held.has(id);
    });
  }
  const blocks: OutlineNode[] = [];
  if (node?.type.name === "list_item") {
    node.forEach((child, offset) => {
      if (offset > 0) blocks.push({ node: child, pos: pos + 1 + offset });
    });
  }
  return blocks;
}

function decorations(
  doc: Node,
  hidden: readonly [number, readonly OutlineNode[]][]
): DecorationSet {
  const result: Decoration[] = [];
  for (const [fold, blocks] of hidden) {
    for (const { node, pos } of blocks) {
      result.push(
        Decoration.node(pos, pos + node.nodeSize, {
          hidden: "until-found",
          "data-outline-hidden": String(fold),
        })
      );
    }
  }
  return DecorationSet.create(doc, result);
}

/** Which of the reader's folds in `state` hides the block that starts at a position: the
 *  position of the folded heading or list item, or undefined where no fold hides that block. */
export function foldHiding(state: EditorState): (pos: number) => number | undefined {
  const folds = outlineFoldsKey.getState(state);
  return (pos) => {
    for (const fold of folds?.folded ?? []) {
      for (const block of hiddenBlocks(state.doc, fold, folds?.held.get(fold))) {
        if (pos >= block.pos && pos < block.pos + block.node.nodeSize) return fold;
      }
    }
    return undefined;
  };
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
        init: () => ({ folded: new Set(), held: new Map(), decorations: DecorationSet.empty }),
        apply(tr, previous, oldState) {
          const change = tr.getMeta(outlineFoldsKey) as FoldChange | undefined;
          if (!tr.docChanged && !tr.selectionSet && !change) return previous;
          if (previous.folded.size === 0 && !change) return previous;
          const restoring = change && "restore" in change ? change.restore : undefined;
          // Each fold by position, with the block IDs a heading's fold holds.
          const folds = new Map<number, ReadonlySet<string> | undefined>(restoring);
          const missing = new Map<string, ReadonlySet<string> | undefined>();
          for (const pos of previous.folded) {
            if (restoring) break;
            const holds = previous.held.get(pos);
            const mapped = tr.mapping.mapResult(pos, 1);
            const at = mapped.pos;
            const id = oldState.doc.nodeAt(pos)?.attrs.blockId as string | null | undefined;
            if (id && tr.doc.nodeAt(at)?.attrs.blockId !== id) missing.set(id, holds);
            else if (!mapped.deletedAcross) folds.set(at, holds);
            else if (id) missing.set(id, holds);
          }
          // Yjs can replace a whole parent for a remote edit. Stable block IDs, not that replace
          // step's deleted positions, identify the reader's folds across such transactions.
          if (missing.size > 0) {
            tr.doc.descendants((node, pos) => {
              const id = node.attrs.blockId;
              if (missing.has(id)) {
                folds.set(pos, missing.get(id));
                missing.delete(id);
              }
              return missing.size > 0;
            });
          }
          if (change && "toggle" in change) {
            if (folds.has(change.toggle)) folds.delete(change.toggle);
            else if (tr.doc.nodeAt(change.toggle)?.type.name === "heading") {
              // A heading's fold holds the blocks its section holds now, by ID.
              const holds = new Set<string>();
              for (const { node } of sectionBlocks(tr.doc, change.toggle)) {
                const id = blockIdOf(node);
                if (id) holds.add(id);
              }
              folds.set(change.toggle, holds);
            } else folds.set(change.toggle, undefined);
          }
          const reveal = change && "reveal" in change ? change.reveal : undefined;
          // Every fold change applies the caret rule, a restore that moves no caret included.
          const caret =
            tr.selection.empty && (tr.selectionSet || tr.docChanged || change)
              ? tr.selection.from
              : undefined;
          const folded = new Set<number>();
          const held = new Map<number, ReadonlySet<string>>();
          const hidden: [number, OutlineNode[]][] = [];
          for (const [pos, holds] of folds) {
            const blocks = hiddenBlocks(tr.doc, pos, holds);
            // A fold that hides no block any more is gone, as is one that would hide the caret
            // or a find match.
            if (
              blocks.length === 0 ||
              blocks.some(
                ({ node, pos: at }) =>
                  (reveal !== undefined && reveal >= at && reveal < at + node.nodeSize) ||
                  (caret !== undefined && caret >= at && caret < at + node.nodeSize)
              )
            )
              continue;
            folded.add(pos);
            hidden.push([pos, blocks]);
            if (holds) {
              // A held block that leaves the section is held no more: when it comes back, it
              // has entered the section later.
              const still = new Set(blocks.flatMap(({ node }) => blockIdOf(node) ?? []));
              held.set(pos, still.size === holds.size ? holds : still);
            }
          }
          if (
            !tr.docChanged &&
            folded.size === previous.folded.size &&
            [...folded].every(
              (pos) => previous.folded.has(pos) && previous.held.get(pos) === held.get(pos)
            )
          )
            return previous;
          return { folded, held, decorations: decorations(tr.doc, hidden) };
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
