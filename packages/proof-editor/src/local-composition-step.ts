import {
  closeHistory,
  isHistoryTransaction,
  redoNoScroll,
  undoDepth,
  undoNoScroll,
} from "@milkdown/kit/prose/history";
import type { Node } from "@milkdown/kit/prose/model";
import type { EditorState, Transaction } from "@milkdown/kit/prose/state";
import { Mapping, ReplaceStep, type Step } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { diffSpans } from "./editor/schema/block-ids-plugin";

/** A local composition's history boundaries. Host writes open separate events. At the end, those
 *  events move below the composition's reads, or remain alone after the repair reverts the reads. */
export interface LocalCompositionStep {
  separate(tr: Transaction): void;
  count(transactions: readonly Transaction[], before: EditorState, after: EditorState): void;
  /** Rebuilds from the history saved before the repair. With `withoutReads`, the view already
   *  holds the reverted document, whose host content must remain undoable even where the repair's
   *  broad non-history replacement mapped the host's original Undo steps away. */
  end(view: EditorView, withoutReads?: boolean): boolean;
}

/** Appended transactions inherit their root's history decision. History's own commands are not
 *  new edits, even though their transactions change the document. */
function addsToHistory(tr: Transaction): boolean {
  const appendedTo: Transaction | undefined = tr.getMeta("appendedTransaction");
  return (
    tr.docChanged &&
    !isHistoryTransaction(tr) &&
    tr.getMeta("addToHistory") !== false &&
    appendedTo?.getMeta("addToHistory") !== false
  );
}

/** One step over the least range that differs, or null for equal documents. */
export function diffStep(before: Node, after: Node): ReplaceStep | null {
  const {
    before: [changed],
    after: [made],
  } = diffSpans(before, after);
  return changed && made
    ? new ReplaceStep(changed.from, changed.to, after.slice(made.from, made.to))
    : null;
}

/** Includes writes that other plugins append to a history command or a replay. */
function appendChange(mapping: Mapping, before: Node, after: Node): void {
  const change = before === after ? null : diffStep(before, after);
  if (change !== null) mapping.appendMap(change.getMap());
}

interface UndoneStep {
  readonly step: Step;
  /** The map of the Undo that took this step back. A replay mirrors it. */
  readonly at: number;
}

/** Reorders history on an immutable state, without changing the view or the shared document.
 *  Each host event is replayed first, in order. With `settled`, the reads stay out and the last
 *  host event reaches the repair's actual host-preserving document. Otherwise the reader's events
 *  follow as one event. Mirror maps recover positions inside content restored by earlier replays. */
function putTheHostsBelow(
  initial: EditorState,
  events: readonly boolean[],
  beforeJoined: EditorState | null,
  settled: Node | null
): EditorState {
  const { doc, selection } = initial;
  let state = initial;
  const mapping = new Mapping();
  const undone: { readonly host: boolean; readonly steps: readonly UndoneStep[] }[] = [];
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const depth = undoDepth(state);
    const undos: Transaction[] = [];
    undoNoScroll(state, (undo) => {
      undos.push(undo);
      state = state.apply(undo.setMeta("addToHistory", false));
    });
    const [undo] = undos;
    if (undo === undefined || undoDepth(state) >= depth) break;
    const steps = undo.steps.map((step, at) => ({
      at: mapping.maps.length + at,
      step: step.invert(undo.docs[at]),
    }));
    for (const step of undo.steps) mapping.appendMap(step.getMap());
    appendChange(mapping, undo.doc, state.doc);
    undone.unshift({ host: events[index], steps: steps.reverse() });
  }
  if (beforeJoined !== null) {
    // Restore the earlier typing separately, below the host, so cancelling cannot discard its Undo.
    undoNoScroll(beforeJoined, (undo) => {
      const prefix = closeHistory(state.tr);
      const remap = new Mapping(undo.mapping.maps);
      appendChange(remap, undo.doc, state.doc);
      for (let index = undo.steps.length - 1; index >= 0; index -= 1) {
        const step = undo.steps[index].invert(undo.docs[index]).map(remap.slice(index + 1));
        if (step !== null && !prefix.maybeStep(step).failed) remap.appendMap(step.getMap(), index);
      }
      state = state.apply(prefix);
      for (const map of prefix.mapping.maps) mapping.appendMap(map);
      appendChange(mapping, prefix.doc, state.doc);
    });
  }
  const putBack = (tr: Transaction, steps: readonly UndoneStep[], host: boolean): void => {
    for (const { at, step } of steps) {
      const remap = mapping.slice(at + 1);
      let mapped = step.map(remap);
      if (mapped === null && host && step instanceof ReplaceStep && step.from === step.to) {
        // A host insertion inside a discarded read goes where that read stood, rather than
        // disappearing with the read. The repair preserves that insertion in the settled document.
        const pos = remap.map(step.from, 1);
        mapped = new ReplaceStep(pos, pos, step.slice);
      }
      if (mapped !== null && !tr.maybeStep(mapped).failed) mapping.appendMap(mapped.getMap(), at);
    }
  };
  let hostsLeft = undone.filter(({ host }) => host).length;
  for (const { host, steps } of undone) {
    if (!host) continue;
    const tr = closeHistory(state.tr);
    putBack(tr, steps, true);
    hostsLeft -= 1;
    if (settled !== null && hostsLeft === 0) {
      // The repair can move or recreate the host's content. Its actual result, not the coarse
      // replacement's position map, determines the host event's final steps.
      const change = diffStep(tr.doc, settled);
      if (change !== null) tr.step(change);
    }
    if (!tr.docChanged) continue;
    state = state.apply(tr);
    appendChange(mapping, tr.doc, state.doc);
  }
  if (settled !== null) return state;
  const tr = closeHistory(state.tr);
  if (beforeJoined === null) {
    for (const { host, steps } of undone) {
      if (!host) putBack(tr, steps, false);
    }
  }
  // A joined history step may include earlier typing, which was already restored separately.
  const rest = diffStep(tr.doc, doc);
  if (rest !== null) tr.step(rest);
  tr.setSelection(selection.getBookmark().resolve(tr.doc));
  return state.apply(tr);
}

/** Publishes only the rebuilt history, keeping the live document and selection. The commands
 *  supply their own opaque plugin metadata: scratch Undo and Redo supply the final history state
 *  without relying on private history keys, branch classes, or item shapes. */
function publishHistory(view: EditorView, rebuilt: EditorState): void {
  const tr = view.state.tr;
  undoNoScroll(rebuilt, (undo) => {
    redoNoScroll(rebuilt.apply(undo), (redo) => {
      for (const plugin of view.state.plugins) {
        const meta: unknown = redo.getMeta(plugin);
        if (meta !== undefined) tr.setMeta(plugin, meta);
      }
    });
  });
  view.dispatch(tr);
}

/** Tracks history while a composition is open or its end waits for the last DOM read. The
 *  predicate is evaluated inside each dispatch, including a host call's nested DOM reads. */
export function holdLocalCompositionStep(
  beforeComposition: EditorState,
  isTheHosts: () => boolean
): LocalCompositionStep {
  const events: boolean[] = [];
  let latest = beforeComposition;
  let joined = false;
  let hostLast = false;
  let finished = false;
  // An explicit Undo or Redo invalidates the recorded ordering.
  let kept = true;
  return {
    separate(tr) {
      if (tr.getMeta("appendedTransaction") !== undefined || !addsToHistory(tr)) return;
      if (isTheHosts() || hostLast) closeHistory(tr);
    },
    count(transactions, before, after) {
      latest = after;
      if (transactions.some(isHistoryTransaction)) {
        kept = false;
        return;
      }
      const host = isTheHosts();
      // Update ownership only for applied writes; another plugin can refuse a filtered write.
      if (transactions.some(addsToHistory)) hostLast = host;
      const from = undoDepth(before);
      const to = undoDepth(after);
      if (to === from) {
        const root = transactions.find((tr) => tr.getMeta("appendedTransaction") === undefined);
        if (root === undefined || !addsToHistory(root)) return;
        if (host) kept = false;
        else if (events.length === 0) joined = true;
        return;
      }
      // History's depth limit can discard older events as it adds a new one.
      for (let opened = to > from ? to - from : 1; opened > 0; opened -= 1) events.push(host);
    },
    end(view, withoutReads = false) {
      if (finished) return false;
      finished = true;
      if (!kept) return false;
      const first = events.indexOf(false);
      if (!joined && first === -1 && !withoutReads) return false;
      let moved = withoutReads ? events : events.slice(first);
      if (joined) moved = [false, ...events];
      if (!moved.includes(true)) return false;
      const rebuilt = putTheHostsBelow(
        latest,
        moved,
        joined ? beforeComposition : null,
        withoutReads ? view.state.doc : null
      );
      publishHistory(view, rebuilt);
      return true;
    },
  };
}
