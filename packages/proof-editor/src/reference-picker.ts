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
  clearLinkAfterDeletion?(href: string): boolean;
  onCaret(caret: ReferencePickerCaret | undefined): void;
  pressKey(key: string): boolean;
  openLink?(link: ReferencePickerLink, method: "hover" | "keyboard"): boolean;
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
    const mark = doc.nodeAt(from)?.marks.find((one) => one.type === link);
    const href: unknown = mark?.attrs.href;
    const words = doc.textBetween(from, to);
    if (mark === undefined || typeof href !== "string" || words !== anchor.textContent) {
      return undefined;
    }
    return { from, href, mark, to, words };
  } catch {
    return undefined;
  }
}

function pickerLink(view: EditorView, anchor: HTMLAnchorElement): ReferencePickerLink | undefined {
  const initial = linkRange(view, anchor);
  if (initial === undefined) return undefined;
  return {
    anchor,
    href: initial.href,
    words: initial.words,
    replace(href, words) {
      const current = linkRange(view, anchor);
      if (
        current === undefined ||
        current.href !== initial.href ||
        current.words !== initial.words
      ) {
        return false;
      }
      if (href === current.href && words === current.words) return true;
      const { from, mark, to } = current;
      const end = from + words.length;
      const change = view.state.tr
        .insertText(words, from, to)
        .removeMark(from, end, mark.type)
        .addMark(from, end, mark.type.create({ ...mark.attrs, href }));
      view.dispatch(change);
      return true;
    },
  };
}

function reportHoveredLink(view: EditorView, event: MouseEvent): boolean {
  const picker = pickerKey.getState(view.state)?.picker;
  if (picker?.openLink === undefined || !(event.target instanceof Element)) return false;
  const anchor = event.target.closest<HTMLAnchorElement>("a");
  if (
    anchor === null ||
    (event.relatedTarget instanceof Node && anchor.contains(event.relatedTarget))
  ) {
    return false;
  }
  const link = pickerLink(view, anchor);
  if (link !== undefined) picker.openLink(link, "hover");
  return false;
}

function openLinkAtSelection(view: EditorView, picker: EditorReferencePicker): boolean {
  const selection = view.state.selection;
  if (!selection.empty || picker.openLink === undefined) return false;
  const { node } = view.domAtPos(selection.head, -1);
  const target = node instanceof Element ? node : node.parentElement;
  const anchor = target?.closest<HTMLAnchorElement>("a");
  if (anchor == null) return false;
  const link = pickerLink(view, anchor);
  return link !== undefined && picker.openLink(link, "keyboard");
}

export const referencePickerPlugin = $prose(
  () =>
    new Plugin<ReferencePickerState>({
      key: pickerKey,
      appendTransaction(transactions, _old, state) {
        if (
          state.storedMarks === null ||
          !transactions.some((transaction) => transaction.docChanged)
        ) {
          return;
        }
        const link = state.storedMarks.find((mark) => mark.type === state.schema.marks.link);
        if (link === undefined || link.isInSet(state.selection.$head.marks())) return;
        const href: unknown = link.attrs.href;
        if (
          typeof href === "string" &&
          pickerKey.getState(state)?.picker?.clearLinkAfterDeletion?.(href)
        ) {
          return state.tr.removeStoredMark(link).setMeta("addToHistory", false);
        }
        return undefined;
      },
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
          const picker = pickerKey.getState(view.state)?.picker;
          if (picker === undefined || picker === null || event.isComposing) return false;
          if (event.altKey && !event.ctrlKey && !event.metaKey && event.key === "ArrowDown") {
            if (openLinkAtSelection(view, picker)) return true;
          }
          return picker.pressKey(event.key);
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
