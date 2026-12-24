import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import { StepMap } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";

/** What a reader did to a text before its editor arrived, at positions of the text the editor opened on. */
export type EarlyInput =
  | { readonly kind: "select"; readonly anchor: number; readonly head: number }
  | { readonly kind: "block"; readonly at: number }
  | { readonly kind: "task"; readonly at: number }
  | { readonly kind: "text"; readonly text: string }
  | { readonly kind: "paste"; readonly text: string; readonly html: string }
  | { readonly kind: "key"; readonly key: string; readonly shiftKey: boolean };

const SURROGATE_PAIR = /^[\ud800-\udbff][\udc00-\udfff]$/;

function changeBetween(before: ProseMirrorNode, after: ProseMirrorNode): StepMap {
  const start = before.content.findDiffStart(after.content);
  if (start === null) return StepMap.empty;
  let { a: endA, b: endB } = before.content.findDiffEnd(after.content) ?? {
    a: before.content.size,
    b: after.content.size,
  };
  if (endA < start) {
    endB += start - endA;
    endA = start;
  } else if (endB < start) {
    endA += start - endB;
    endB = start;
  }
  return new StepMap([start, endA - start, endB - start]);
}

function mapped(input: EarlyInput, change: StepMap): EarlyInput {
  switch (input.kind) {
    case "select":
      return { ...input, anchor: change.map(input.anchor, 1), head: change.map(input.head, 1) };
    case "block":
    case "task":
      return { ...input, at: change.map(input.at, 1) };
    default:
      return input;
  }
}

function within(view: EditorView, position: number): number {
  return Math.max(0, Math.min(position, view.state.doc.content.size));
}

function deleteCharacter(view: EditorView, forward: boolean): void {
  const { $from, empty } = view.state.selection;
  const at = $from.parentOffset;
  const size = $from.parent.content.size;
  if (!empty || (forward ? at >= size : at <= 0)) return;
  const near = forward
    ? $from.parent.textBetween(at, Math.min(size, at + 2))
    : $from.parent.textBetween(Math.max(0, at - 2), at);
  const width = SURROGATE_PAIR.test(near) ? 2 : 1;
  const { pos } = $from;
  view.dispatch(view.state.tr.delete(forward ? pos : pos - width, forward ? pos + width : pos));
}

function type(view: EditorView, text: string): void {
  for (const character of text) {
    const { from, to } = view.state.selection;
    const typed = () => view.state.tr.insertText(character, from, to);
    const taken = view.someProp("handleTextInput", (input) =>
      input(view, from, to, character, typed)
    );
    if (taken !== true) view.dispatch(typed());
  }
}

function paste(view: EditorView, text: string, html: string): void {
  if (typeof DataTransfer === "undefined" || typeof ClipboardEvent === "undefined") {
    view.pasteText(text);
    return;
  }
  const clipboardData = new DataTransfer();
  clipboardData.setData("text/plain", text);
  if (html !== "") clipboardData.setData("text/html", html);
  view.dom.dispatchEvent(
    new ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
  );
}

function press(view: EditorView, key: string, shiftKey: boolean): void {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, shiftKey });
  if (view.someProp("handleKeyDown", (keys) => keys(view, event)) === true) return;
  if (key === "Backspace" || key === "Delete") deleteCharacter(view, key === "Delete");
}

function toggleTask(view: EditorView, at: number): void {
  const $at = view.state.doc.resolve(within(view, at));
  for (let depth = $at.depth; depth > 0; depth -= 1) {
    const node = $at.node(depth);
    if (typeof node.attrs.checked === "boolean") {
      const attrs = { ...node.attrs, checked: !node.attrs.checked };
      view.dispatch(view.state.tr.setNodeMarkup($at.before(depth), undefined, attrs));
      return;
    }
  }
}

function apply(view: EditorView, input: EarlyInput): void {
  const { doc } = view.state;
  switch (input.kind) {
    case "select": {
      const selection = TextSelection.between(
        doc.resolve(within(view, input.anchor)),
        doc.resolve(within(view, input.head))
      );
      view.dispatch(view.state.tr.setSelection(selection));
      return;
    }
    case "block": {
      const $at = doc.resolve(within(view, input.at));
      const selection = $at.parent.isTextblock
        ? TextSelection.create(doc, $at.start(), $at.end())
        : TextSelection.near($at);
      view.dispatch(view.state.tr.setSelection(selection));
      return;
    }
    case "task":
      toggleTask(view, input.at);
      return;
    case "text":
      type(view, input.text);
      return;
    case "paste":
      paste(view, input.text, input.html);
      return;
    case "key":
      press(view, input.key, input.shiftKey);
  }
}

/** Plays early input through the editor's own input paths, each position mapped through the edits before it. */
export function replayEarlyInput(view: EditorView, inputs: readonly EarlyInput[]): void {
  const pending = [...inputs];
  for (let index = 0; index < pending.length; index += 1) {
    const input = pending[index];
    if (input === undefined) continue;
    const before = view.state.doc;
    apply(view, input);
    const change = changeBetween(before, view.state.doc);
    for (let later = index + 1; later < pending.length; later += 1) {
      const next = pending[later];
      if (next !== undefined) pending[later] = mapped(next, change);
    }
  }
}
