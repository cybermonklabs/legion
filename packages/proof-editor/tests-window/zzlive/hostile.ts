import { type Node as PmNode, Slice } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, type Transaction } from "@milkdown/kit/prose/state";
import { ReplaceStep } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import type { MoveStep } from "./carry";

export class Hostile extends Error {}
/** `armed` while the test acts or takes news in, so that a microtask of the editor's own plugins does not meet it. */
export interface Hands { armed: boolean; refused: number; threw: number; drew: number }
/**
 * What a plugin of the editor can do to a page. It refuses a change, throws on it, or throws when it draws, each with the chance `p`.
 * And it carries a mark for each block, line and line's start through the position map of each step, as the plugins for folds, holds and highlights do.
 */
export function hostile(dice: () => number, p: number, hands: Hands): Plugin<DecorationSet> {
  const hit = (what: "refused" | "threw" | "drew", tr?: Transaction) => hands.armed && !(tr && (!tr.docChanged || tr.getMeta("appendedTransaction"))) && p > 0 && dice() < p && ++hands[what] > 0;
  const marks = (doc: PmNode) => {
    const all: Decoration[] = [];
    doc.descendants((node, pos) => { if (node.isBlock) all.push(Decoration.node(pos, pos + node.nodeSize, { class: "block" })); if (node.isTextblock) { all.push(Decoration.widget(pos + 1, () => window.document.createElement("i"))); if (node.content.size) all.push(Decoration.inline(pos + 1, pos + 1 + node.content.size, { class: "line" })); } return !node.isTextblock; });
    return DecorationSet.create(doc, all);
  };
  const plugin: Plugin<DecorationSet> = new Plugin<DecorationSet>({
    filterTransaction: (tr) => !hit("refused", tr),
    state: { init: (_config, state) => marks(state.doc), apply: (tr, set) => { if (hit("threw", tr)) throw new Hostile("on a change"); return tr.docChanged ? set.map(tr.mapping, tr.doc) : set; } },
    props: { decorations: (state) => plugin.getState(state) },
    view: () => ({ update: (view, before) => { if (!before.doc.eq(view.state.doc) && hit("drew")) throw new Hostile("when it draws"); } }),
  });
  return plugin;
}
/** A move as the editor makes it: the block goes out and comes in again. */
export function moved(state: EditorState, step: MoveStep): Transaction {
  const { from, to, target } = step, block = state.doc.slice(from, to), want = step.apply(state.doc).doc!, tr = state.tr, out = new ReplaceStep(from, to, Slice.empty);
  try { tr.step(out); const at = target >= to ? target - (to - from) : target; tr.step(new ReplaceStep(at, at, block)); } catch { return state.tr.step(step); }
  return tr.doc.eq(want) ? tr : state.tr.step(step);
}
