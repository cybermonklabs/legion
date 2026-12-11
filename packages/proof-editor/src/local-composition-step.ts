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
import { isTheDocumentsOwn } from "./progressive-build";

/** A local composition's history boundaries. Host writes open separate events. At the end, those
 *  events move below the composition's reads, or remain alone after the repair reverts the reads. */
export interface LocalCompositionStep {
  separate(tr: Transaction): void;
  count(transactions: readonly Transaction[], before: EditorState, after: EditorState): void;
  /** Rebuilds from the history saved before the repair. With `withoutReads`, the view already
   *  holds the reverted document, whose host content must remain undoable even where the repair's
   *  broad non-history replacement mapped the host's original Undo steps away. Writes in `discard`
   *  are omitted because the repair replays them after the composed text. */
  end(view: EditorView, withoutReads?: boolean, discard?: ReadonlySet<number>): boolean;
  /** Joins the reads below the last host write, which ended composition, leaving its capture open. */
  keep(view: EditorView): void;
}

/** Whether prosemirror-history keeps an undo step for `tr`: neither it nor the transaction it was
 *  appended to carries `addToHistory: false`, as an appended transaction inherits its root's
 *  history decision. */
export function historyKeeps(tr: Transaction): boolean {
  const appendedTo: Transaction | undefined = tr.getMeta("appendedTransaction");
  return tr.getMeta("addToHistory") !== false && appendedTo?.getMeta("addToHistory") !== false;
}

/** Whether `tr` is a new edit that history keeps (`historyKeeps`). History's own commands are not
 *  new edits, even though their transactions change the document. */
function addsToHistory(tr: Transaction): boolean {
  return tr.docChanged && !isHistoryTransaction(tr) && historyKeeps(tr);
}

/** No write of the host's: what a history rebuild discards where it discards none. */
export const NO_WRITES: ReadonlySet<number> = new Set();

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
  events: readonly (number | null)[],
  beforeJoined: EditorState | null,
  settled: Node | null,
  discard: ReadonlySet<number>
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
    const write = events[index];
    undone.unshift({ host: write !== null && !discard.has(write), steps: steps.reverse() });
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
      if (mapped === null && host && step instanceof ReplaceStep) {
        // A host replacement inside a discarded read keeps what it put in where that read stood.
        // Its replaced characters belonged to the read and have already gone with it.
        const from = remap.map(step.from, 1);
        const to = Math.max(from, remap.map(step.to, -1));
        mapped = new ReplaceStep(from, to, step.slice);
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

/** Publishes only the rebuilt history, keeping the live document and selection. A history command
 *  run on the scratch state supplies the transaction's plugin metadata, so no private history
 *  key, branch class or item shape is read. An Undo and then a Redo there publish the rebuilt
 *  events with the group closed, as a Redo leaves it. A rebuilt state with no event to undo, such
 *  as one whose every event the repair discarded, and an `open` one, publish the rebuilt state's
 *  own value in the command's place (the plugin's public `getState`): `open` keeps the newest
 *  event's group open, so that a key typed right after it joins it. */
function publishHistory(view: EditorView, rebuilt: EditorState, open = false): void {
  const tr = view.state.tr;
  const publish = (command: Transaction, own: boolean): void => {
    for (const plugin of view.state.plugins) {
      const meta: unknown = command.getMeta(plugin);
      if (meta === undefined) continue;
      const history = own && typeof meta === "object" && meta !== null && "historyState" in meta;
      tr.setMeta(plugin, history ? { ...meta, historyState: plugin.getState(rebuilt) } : meta);
    }
  };
  const published = open
    ? undoNoScroll(rebuilt, (undo) => publish(undo, true))
    : undoNoScroll(rebuilt, (undo) => {
        redoNoScroll(rebuilt.apply(undo), (redo) => publish(redo, false));
      });
  if (!published) redoNoScroll(rebuilt, (redo) => publish(redo, true));
  view.dispatch(tr);
}

/** Tracks history while a composition is open or its end waits for the last DOM read. The
 *  predicate is evaluated inside each dispatch, including a host call's nested DOM reads. */
export function holdLocalCompositionStep(
  view: EditorView,
  hostWrite: () => number | null
): LocalCompositionStep {
  const beforeComposition = view.state;
  const events: (number | null)[] = [];
  let latest = beforeComposition;
  let remapped = false;
  let joined = false;
  let hostLast = false;
  let finished = false;
  // An explicit Undo or Redo invalidates the recorded ordering.
  let kept = true;
  return {
    separate(tr) {
      // An appended transaction is filtered before ProseMirror stamps appendedTransaction on it.
      // The live view still holds the root's starting document throughout that dispatch.
      if (finished || tr.before !== view.state.doc || !addsToHistory(tr)) return;
      if (hostWrite() !== null || hostLast) closeHistory(tr);
    },
    count(transactions, before, after) {
      if (finished) return;
      const held = latest;
      if (!remapped && transactions.some(isTheDocumentsOwn)) {
        // A collaborator's whole-document replacement maps the held events away. On a scratch
        // state, retain their history through only the changed range. Hooks have already run on
        // the live transactions; replay them once without running filters or appends again.
        latest = before.reconfigure({
          plugins: before.plugins.filter(
            (plugin) =>
              plugin.spec.filterTransaction === undefined &&
              plugin.spec.appendTransaction === undefined
          ),
        });
        remapped = true;
      }
      if (remapped) {
        for (const tr of transactions) {
          if (!isTheDocumentsOwn(tr)) {
            latest = latest.apply(tr);
            continue;
          }
          const change = diffStep(latest.doc, tr.doc);
          const remote = latest.tr;
          if (change !== null) remote.step(change);
          latest = latest.apply(
            remote
              .setSelection(tr.selection.getBookmark().resolve(remote.doc))
              .setStoredMarks(tr.storedMarks)
              .setMeta("addToHistory", false)
          );
        }
      } else latest = after;
      if (transactions.some(isHistoryTransaction)) {
        kept = false;
        return;
      }
      const host = hostWrite();
      // Update ownership only for applied writes; another plugin can refuse a filtered write.
      if (transactions.some(addsToHistory)) hostLast = host !== null;
      // Once remapped, events are counted on the scratch history, which the rebuild undoes: the
      // live one groups apart an edit adjacent to the last one, since the collaborator's
      // whole-document replacement left it no last edited range, where the scratch one joins it.
      const from = undoDepth(remapped ? held : before);
      const to = undoDepth(remapped ? latest : after);
      if (to === from) {
        const root = transactions.find((tr) => tr.getMeta("appendedTransaction") === undefined);
        if (root === undefined || !addsToHistory(root)) return;
        if (host !== null) kept = false;
        else if (events.length === 0) joined = true;
        return;
      }
      // History's depth limit can discard older events as it adds a new one.
      for (let opened = to > from ? to - from : 1; opened > 0; opened -= 1) events.push(host);
    },
    end(view, withoutReads = false, discard = NO_WRITES) {
      if (finished) return false;
      finished = true;
      if (!kept) return false;
      const first = events.indexOf(null);
      if (!joined && first === -1 && !withoutReads) return false;
      const moved = joined ? [null, ...events] : withoutReads ? events : events.slice(first);
      if (!moved.some((write) => write !== null)) return false;
      const rebuilt = putTheHostsBelow(
        latest,
        moved,
        joined ? beforeComposition : null,
        withoutReads ? view.state.doc : null,
        discard
      );
      publishHistory(view, rebuilt);
      return true;
    },
    keep(view) {
      if (finished) return;
      finished = true;
      if (!kept || events.at(-1) == null) return;
      // Take the newest event, the host's write that ended the composition, off a scratch state,
      // join the reads below it as one event, the host's events made meanwhile below them, and put
      // the write back on top. A first read may have joined earlier typing, such as the trigger
      // typed before a composed query; the rebuild keeps that typing an event of its own. Only
      // the resulting history reaches the live view, with the write's group open.
      undoNoScroll(latest, (undo) => {
        const reads = latest.apply(undo);
        const beforePick = events.slice(0, -1);
        if (joined) beforePick.unshift(null);
        const rebuilt = putTheHostsBelow(
          reads,
          beforePick,
          joined ? beforeComposition : null,
          null,
          NO_WRITES
        );
        const pick = closeHistory(rebuilt.tr);
        for (let index = undo.steps.length - 1; index >= 0; index -= 1)
          pick.step(undo.steps[index].invert(undo.docs[index]));
        publishHistory(view, rebuilt.apply(pick), true);
      });
    },
  };
}
