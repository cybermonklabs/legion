import type { MarkType, Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { getCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { marksPluginKey } from "proof-sdk-upstream/src/editor/plugins/marks";
import { isTheDocumentsOwn } from "../../progressive-build";
import { DOCUMENT_LOAD_META } from "../../table-editing";
import { placeTypedRanges, type TypedRange, typedRange } from "../../typed-ranges";

type PendingRange = { from: number; to: number; by: string };

export const authoredTrackerKey = new PluginKey("authored-tracker");

/** Whether `tr` is a change nobody typed here: another reader's, which the binding applies, or
 *  the progressive build's (`isTheDocumentsOwn`), or a document load. */
function notTypedHere(tr: Transaction): boolean {
  return (
    tr.getMeta("ai-authored") ||
    tr.getMeta("document-load") ||
    tr.getMeta(DOCUMENT_LOAD_META) === true ||
    isTheDocumentsOwn(tr)
  );
}

function getAuthoredMarkType(state: {
  schema: { marks: Record<string, MarkType> };
}): MarkType | null {
  return state.schema.marks.proofAuthored ?? null;
}

function sliceHasAuthoredMarks(slice: Slice, markType: MarkType): boolean {
  let found = false;

  const visit = (node: ProseMirrorNode) => {
    if (found) return;
    if (node.isText && node.marks.some((mark) => mark.type === markType)) {
      found = true;
      return;
    }
    if (node.content && node.content.size > 0) {
      node.content.forEach(visit);
    }
  };

  slice.content.forEach(visit);
  return found;
}

function mergeRanges(ranges: PendingRange[]): PendingRange[] {
  if (ranges.length <= 1) return ranges;

  const sorted = [...ranges].sort((a, b) => a.from - b.from);
  const merged: PendingRange[] = [sorted[0]];

  for (let i = 1; i < sorted.length; i++) {
    const current = sorted[i];
    const last = merged[merged.length - 1];
    if (last.by === current.by && current.from <= last.to + 2) {
      last.to = Math.max(last.to, current.to);
    } else {
      merged.push({ ...current });
    }
  }

  return merged;
}

export const authoredTrackerPlugin = $prose(() => {
  let pendingHumanRanges: TypedRange[] = [];

  return new Plugin({
    key: authoredTrackerKey,

    props: {
      handleTextInput(view, from, _to, text) {
        const markType = getAuthoredMarkType(view.state);
        if (!markType || !text) return false;

        const actor = getCurrentActor();
        pendingHumanRanges.push(typedRange(view.state.doc, from, _to, text, actor));
        return false;
      },

      handlePaste(view, _event, slice) {
        const markType = getAuthoredMarkType(view.state);
        if (!markType) return false;

        if (sliceHasAuthoredMarks(slice, markType)) {
          return false;
        }

        const { from, to } = view.state.selection;
        let tr = view.state.tr.replaceSelection(slice);
        const insertFrom = tr.mapping.map(from, -1);
        const insertTo = tr.mapping.map(to, 1);

        if (insertTo > insertFrom) {
          tr = tr.removeMark(insertFrom, insertTo, markType);
          tr = tr.addMark(insertFrom, insertTo, markType.create({ by: "unknown:pasted" }));
        }

        tr = tr.setMeta(marksPluginKey, { type: "INTERNAL" });
        view.dispatch(tr);
        return true;
      },
    },

    appendTransaction(transactions, _oldState, newState) {
      if (pendingHumanRanges.length === 0) return null;

      const markType = getAuthoredMarkType(newState);
      if (!markType) {
        pendingHumanRanges = [];
        return null;
      }

      const docChanged = transactions.some((tr) => tr.docChanged);
      const skipAuthored = transactions.some(notTypedHere);

      if (!docChanged || skipAuthored) {
        pendingHumanRanges = [];
        return null;
      }

      let tr = newState.tr;
      // A mark's input rule takes the keystroke that closes the mark and deletes delimiters before it, so only
      // the places the transactions put the typed text are the person's (../../typed-ranges.ts)
      const merged = mergeRanges(placeTypedRanges(pendingHumanRanges, transactions, newState.doc));
      const docSize = newState.doc.content.size;

      for (const range of merged) {
        const from = Math.max(0, Math.min(range.from, docSize));
        const to = Math.max(from, Math.min(range.to, docSize));
        if (to <= from) continue;

        tr = tr.removeMark(from, to, markType);
        tr = tr.addMark(from, to, markType.create({ by: range.by }));
      }

      pendingHumanRanges = [];

      if (tr.steps.length === 0) return null;
      return tr.setMeta(marksPluginKey, { type: "INTERNAL" });
    },
  });
});

export default authoredTrackerPlugin;
