import type {
  MarkType,
  Node as ProseMirrorNode,
  ResolvedPos,
  Slice,
} from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping } from "@milkdown/kit/prose/transform";
import { $prose } from "@milkdown/kit/utils";
import { getCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { isTheDocumentsOwn } from "./progressive-build";
import { DOCUMENT_LOAD_META } from "./table-editing";

interface TypedText {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  text: string;
  to: number;
}

interface ComposingOver {
  by: string;
  doc: ProseMirrorNode;
  from: number;
  id?: unknown;
  to: number;
  text: string;
}

interface Marked {
  by: string;
  from: number;
  to: number;
}

const LINE_BREAK = /[\r\n]/;

function notTypedHere(tr: Transaction): boolean {
  return isTheDocumentsOwn(tr) || tr.getMeta(DOCUMENT_LOAD_META) === true;
}

function holdsMark(slice: Slice, type: MarkType): boolean {
  let found = false;
  slice.content.descendants((node) => {
    if (node.isText && type.isInSet(node.marks)) found = true;
    return !found;
  });
  return found;
}

function typedMapping(transactions: readonly Transaction[]): Mapping | null {
  if (!transactions.some((tr) => tr.docChanged) || transactions.some(notTypedHere)) return null;
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  return mapping;
}

function typedRange(
  input: TypedText,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const mapping = typedMapping(transactions);
  if (mapping === null) return null;
  const from = mapping.map(input.from, -1);
  const to = mapping.map(input.to, 1);
  const $from = newState.doc.resolve(from);
  if (to - from !== input.text.length || !$from.parent.inlineContent || to > $from.end()) {
    return null;
  }
  if (newState.doc.textBetween(from, to) !== input.text) return null;
  return { by: input.by, from, to };
}

function holdsOnlyText($from: ResolvedPos, to: number): boolean {
  let text = true;
  $from.parent.nodesBetween($from.parentOffset, to - $from.start(), (node) => {
    if (!node.isText) text = false;
    return false;
  });
  return text;
}

function selectedInputRange(
  input: TypedText,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const from = typedMapping(transactions)?.map(input.from, -1);
  if (from === undefined) return null;
  const to = from + input.text.length;
  const $from = newState.doc.resolve(from);
  if (
    !$from.parent.inlineContent ||
    to > $from.end() ||
    !newState.selection.empty ||
    newState.selection.head !== to ||
    newState.doc.textBetween(from, to) !== input.text
  )
    return null;
  return holdsOnlyText($from, to) ? { by: input.by, from, to } : null;
}

function composingAfter(
  over: ComposingOver | undefined,
  transactions: readonly Transaction[],
  oldState: EditorState,
  newState: EditorState
): ComposingOver | undefined {
  if (over === undefined || oldState.doc !== over.doc) return undefined;
  if (newState.doc === over.doc) return over;
  let { id } = over;
  const mapping = new Mapping();
  for (const tr of transactions) {
    if (tr.docChanged) {
      const read: unknown = tr.getMeta("composition");
      if (notTypedHere(tr)) return undefined;
      if (read === undefined) {
        if (tr.getMeta("appendedTransaction") === undefined) return undefined;
      } else {
        if (id !== undefined && read !== id) return undefined;
        id = read;
      }
    }
    mapping.appendMapping(tr.mapping);
  }
  const from = mapping.map(over.from, -1);
  const to = mapping.map(over.to, 1);
  return { by: over.by, doc: newState.doc, from, id, text: over.text, to };
}

function composedRange(
  over: ComposingOver,
  transactions: readonly Transaction[],
  newState: EditorState
): Marked | null {
  const [read] = transactions;
  if (!over.text || read?.getMeta("composition") === undefined || read.steps.length !== 1)
    return null;
  const replaced: [number, number][] = [];
  read.steps[0].getMap().forEach((oldStart, oldEnd) => {
    replaced.push([oldStart, oldEnd]);
  });
  if (replaced.length !== 1) return null;
  const [[oldStart, oldEnd]] = replaced;
  if (oldStart < over.from || oldEnd > over.to) return null;
  const mapping = new Mapping();
  for (const tr of transactions) mapping.appendMapping(tr.mapping);
  const start = newState.doc.resolve(mapping.map(over.from, -1));
  const $from = start.parent.inlineContent ? start : Selection.findFrom(start, 1, true)?.$from;
  if ($from === undefined || !$from.parent.inlineContent) return null;
  const from = $from.pos;
  const to = from + over.text.length;
  if (to > $from.end() || newState.doc.textBetween(from, to) !== over.text) return null;
  return holdsOnlyText($from, to) ? { by: over.by, from, to } : null;
}

const authoredTrackerKey = new PluginKey("authored-tracker");

export function marksPaste(state: EditorState, slice: Slice): boolean {
  const authored = state.schema.marks.proofAuthored;
  return (
    authored !== undefined &&
    authoredTrackerKey.get(state) !== undefined &&
    !holdsMark(slice, authored)
  );
}

export function markAsTyped(state: EditorState, tr: Transaction, from: number, to: number): void {
  const authored = state.schema.marks.proofAuthored;
  if (authored === undefined || authoredTrackerKey.get(state) === undefined) return;
  tr.addMark(from, to, authored.create({ by: getCurrentActor() }));
}

export const authoredTrackerPlugin = $prose(() => {
  let typed: TypedText | undefined;
  let selected: TypedText | undefined;
  let composing: ComposingOver | undefined;
  return new Plugin({
    key: authoredTrackerKey,
    appendTransaction(transactions, oldState, newState) {
      const input = typed;
      typed = undefined;
      const inserted = selected;
      selected = undefined;
      const over = composing;
      composing = composingAfter(over, transactions, oldState, newState);
      const authored = newState.schema.marks.proofAuthored;
      if (authored === undefined) return null;
      let marked: Marked | null =
        inserted !== undefined && oldState.doc === inserted.doc
          ? selectedInputRange(inserted, transactions, newState)
          : null;
      if (marked === null && over !== undefined && composing !== undefined)
        marked = composedRange(over, transactions, newState);
      if (marked === null && input !== undefined && oldState.doc === input.doc) {
        marked = typedRange(input, transactions, newState);
      }
      if (marked === null) return null;
      const tr = newState.tr.addMark(marked.from, marked.to, authored.create({ by: marked.by }));
      if (!tr.docChanged) return null;
      if (composing !== undefined) composing = { ...composing, doc: tr.doc };
      return tr;
    },
    props: {
      handleTextInput(view, from, to, text) {
        typed =
          text === "" ? undefined : { by: getCurrentActor(), doc: view.state.doc, from, text, to };
        return false;
      },
      handleDOMEvents: {
        beforeinput(view, event) {
          selected = undefined;
          const { selection, doc } = view.state;
          const { data } = event;
          if (
            !view.composing &&
            !event.isComposing &&
            event.inputType === "insertText" &&
            data &&
            !LINE_BREAK.test(data) &&
            selection instanceof TextSelection &&
            !selection.empty &&
            selection.$from.sameParent(selection.$to) &&
            selection.$from.parent.isTextblock
          )
            selected = {
              by: getCurrentActor(),
              doc,
              from: selection.from,
              text: data,
              to: selection.to,
            };
          return false;
        },
        compositionstart(view) {
          selected = undefined;
          const { selection } = view.state;
          composing =
            view.composing || selection.empty
              ? undefined
              : {
                  by: getCurrentActor(),
                  doc: view.state.doc,
                  from: selection.from,
                  to: selection.to,
                  text: "",
                };
          return false;
        },
        compositionupdate(view, event) {
          if (!view.composing || LINE_BREAK.test(event.data)) composing = undefined;
          else if (composing !== undefined) composing = { ...composing, text: event.data };
          return false;
        },
      },
      handlePaste(view, _event, slice) {
        if (!marksPaste(view.state, slice)) return false;
        const authored = view.state.schema.marks.proofAuthored;
        const { from, to } = view.state.selection;
        const tr = view.state.tr.replaceSelection(slice);
        const start = tr.mapping.map(from, -1);
        const end = tr.mapping.map(to, 1);
        if (end > start) tr.addMark(start, end, authored.create({ by: "unknown:pasted" }));
        view.dispatch(tr);
        return true;
      },
    },
  });
});
