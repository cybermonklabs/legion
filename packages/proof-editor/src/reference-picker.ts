import {
  type EditorState,
  Plugin,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

const LEAF_CHAR = "\ufffc";

export interface ReferencePickerCaret {
  readonly text: string;
  readonly left: number;
  readonly top: number;
  readonly bottom: number;
}

export interface EditorReferencePicker {
  onCaret(caret: ReferencePickerCaret | undefined): void;
  pressKey(key: string): boolean;
  onLinkHover?(link: ReferencePickerLink): void;
}

interface ReferencePickerLink {
  readonly anchor: HTMLAnchorElement;
  readonly href: string;
  readonly words: string;
  replace(href: string, words: string): boolean;
}

export interface ReferenceInsertion {
  readonly text: string;
  readonly start: number;
  readonly end: number;
  readonly trigger: string;
  readonly href?: string;
}

interface ReferencePickerState {
  readonly picker: EditorReferencePicker | null;
  readonly focused: boolean;
}

type PickerChange =
  | { readonly kind: "picker"; readonly picker: EditorReferencePicker | null }
  | { readonly kind: "focus"; readonly focused: boolean };

const pickerKey = new PluginKey<ReferencePickerState>("dispatch-reference-picker");

interface CaretText {
  readonly start: number;
  readonly text: string;
}

function caretText(state: EditorState): CaretText | undefined {
  const { empty, $head } = state.selection;
  if (!empty) return undefined;
  const parent = $head.parent;
  if (!parent.isTextblock || parent.type.spec.code === true) return undefined;
  const end = $head.parentOffset;
  let text = parent.textBetween(0, end, undefined, LEAF_CHAR);
  parent.forEach((child, offset) => {
    if (offset >= end || !child.isText) return;
    if (!child.marks.some((mark) => mark.type.name === "link")) return;
    const to = Math.min(offset + child.nodeSize, end);
    text = text.slice(0, offset) + LEAF_CHAR.repeat(to - offset) + text.slice(to);
  });
  return { start: $head.start(), text };
}

function insertionTransaction(
  state: EditorState,
  insertion: ReferenceInsertion
): Transaction | undefined {
  const caret = caretText(state);
  if (caret === undefined) return undefined;
  const { end, href, start, text, trigger } = insertion;
  if (!Number.isInteger(start) || !Number.isInteger(end)) return undefined;
  if (start < 0 || start > end || end > caret.text.length) return undefined;
  if (!caret.text.slice(start, end).startsWith(trigger)) return undefined;
  const from = caret.start + start;
  const to = caret.start + end;
  const marks = state.doc.resolve(from).marks();
  const link = href === undefined ? undefined : state.schema.marks.link?.create({ href });
  if (href !== undefined && link === undefined) return undefined;
  const transaction = state.tr.insertText(text, from, to);
  const after = from + text.length;
  if (link !== undefined) transaction.addMark(from, after, link);
  transaction.setSelection(TextSelection.create(transaction.doc, after));
  return link === undefined ? transaction : transaction.setStoredMarks(marks);
}

export function insertReference(
  state: EditorState,
  dispatch: (transaction: Transaction) => void,
  insertion: ReferenceInsertion
): boolean {
  const transaction = insertionTransaction(state, insertion);
  if (transaction === undefined) return false;
  dispatch(transaction);
  return true;
}

function dispatchPickerChange(view: EditorView, change: PickerChange): void {
  if (view.isDestroyed) return;
  view.dispatch(view.state.tr.setMeta(pickerKey, change).setMeta("addToHistory", false));
}

function sameCaret(
  left: ReferencePickerCaret | undefined,
  right: ReferencePickerCaret | undefined
): boolean {
  if (left === undefined || right === undefined) return left === right;
  return (
    left.text === right.text &&
    left.left === right.left &&
    left.top === right.top &&
    left.bottom === right.bottom
  );
}

function readCaret(view: EditorView): ReferencePickerCaret | undefined {
  const caret = caretText(view.state);
  if (caret === undefined) return undefined;
  const { bottom, left, top } = view.coordsAtPos(view.state.selection.head);
  return { bottom, left, text: caret.text, top };
}

function linkRange(view: EditorView, anchor: HTMLAnchorElement) {
  if (view.isDestroyed || !view.editable || !view.dom.contains(anchor)) return undefined;
  try {
    const from = view.posAtDOM(anchor, 0);
    const to = view.posAtDOM(anchor, anchor.childNodes.length);
    const { doc, schema } = view.state;
    const link = schema.marks.link;
    if (link === undefined || from >= to) return undefined;
    const href: unknown = doc.nodeAt(from)?.marks.find((mark) => mark.type === link)?.attrs.href;
    const words = doc.textBetween(from, to);
    if (typeof href !== "string" || words !== anchor.textContent) return undefined;
    return { from, href, link, to, words };
  } catch {
    return undefined;
  }
}

function reportHoveredLink(view: EditorView, event: MouseEvent): boolean {
  const picker = pickerKey.getState(view.state)?.picker;
  if (picker?.onLinkHover === undefined || !(event.target instanceof Element)) return false;
  const anchor = event.target.closest<HTMLAnchorElement>("a");
  if (anchor === null || (event.relatedTarget instanceof Node && anchor.contains(event.relatedTarget))) {
    return false;
  }
  const initial = linkRange(view, anchor);
  if (initial === undefined) return false;
  picker.onLinkHover({
    anchor,
    href: initial.href,
    words: initial.words,
    replace(href, words) {
      const current = linkRange(view, anchor);
      if (current === undefined || current.href !== initial.href || current.words !== initial.words) {
        return false;
      }
      const { from, link, to } = current;
      const end = from + words.length;
      const change = view.state.tr.insertText(words, from, to)
        .removeMark(from, end, link)
        .addMark(from, end, link.create({ href }));
      view.dispatch(change);
      return true;
    },
  });
  return false;
}

export const referencePickerPlugin = $prose(
  () =>
    new Plugin<ReferencePickerState>({
      key: pickerKey,
      state: {
        init: () => ({ focused: false, picker: null }),
        apply(transaction, value) {
          const change = transaction.getMeta(pickerKey) as PickerChange | undefined;
          if (change === undefined) return value;
          if (change.kind === "focus") {
            return change.focused === value.focused ? value : { ...value, focused: change.focused };
          }
          return change.picker === value.picker ? value : { ...value, picker: change.picker };
        },
      },
      view() {
        let reported: ReferencePickerCaret | undefined;
        let told: EditorReferencePicker | null = null;
        return {
          update(updated) {
            const state = pickerKey.getState(updated.state);
            const picker = state?.picker ?? null;
            const focused = state?.focused === true;
            const caret = picker === null || !focused ? undefined : readCaret(updated);
            if (picker === told && sameCaret(caret, reported)) return;
            told = picker;
            reported = caret;
            picker?.onCaret(caret);
          },
        };
      },
      props: {
        handleKeyDown(view, event) {
          return pickerKey.getState(view.state)?.picker?.pressKey(event.key) === true;
        },
        handleDOMEvents: {
          mouseover: reportHoveredLink,
          focus(view) {
            dispatchPickerChange(view, { focused: true, kind: "focus" });
            return false;
          },
          blur(view) {
            dispatchPickerChange(view, { focused: false, kind: "focus" });
            return false;
          },
        },
      },
    })
);

export function setReferencePicker(view: EditorView, picker: EditorReferencePicker | null): void {
  const current = pickerKey.getState(view.state);
  if (current === undefined || current.picker === picker) return;
  dispatchPickerChange(view, { kind: "picker", picker });
}
