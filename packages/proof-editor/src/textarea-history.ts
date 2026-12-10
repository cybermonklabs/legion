/**
 * The undo history of a native text box (a `textarea`), kept by the page rather than the browser,
 * so that one Undo takes back a typed run the same way in Chromium, Firefox and WebKit whatever
 * the page writes into the box; and the key rule by which the document editor's Undo and Redo
 * read a key, which a box reads too.
 *
 * The history is prosemirror-history over a prosemirror-state state that mirrors the box's text.
 * It has no editor view: the box stays a native `textarea`, which draws and edits its own text,
 * and the state only records what each of its `input` events did. So this entry loads neither
 * prosemirror-view nor Milkdown nor Yjs, and a consumer kept off the editor stack may import it.
 */

import { closeHistory, history, redo, redoDepth, undo, undoDepth } from "prosemirror-history";
import { type Node, Schema } from "prosemirror-model";
import { type Command, EditorState, TextSelection } from "prosemirror-state";
import { hasMod } from "./outliner-keys";

export type UndoAction = "undo" | "redo";

/** What a key asks for: Undo for Mod-z, and Redo for Mod-y and for Mod-Shift-z, whose key reads
 *  `Z`, or `z` with Caps Lock on. Mod is the platform's command key (`hasMod`). Alt, Mod-Shift-y
 *  and a key during a composition ask for neither. Any other one-character key but a space, such
 *  as `я` or `н` on a Cyrillic layout, is read by its key code, `z` for 90 and `y` for 89, as
 *  prosemirror-keymap reads it, so that no keymap's Undo or Redo takes it first. */
export function undoKeyOf(event: KeyboardEvent): UndoAction | null {
  if (event.isComposing || event.altKey || !hasMod(event)) return null;
  let key = event.key.toLowerCase();
  if (key !== "z" && key !== "y" && event.key.length === 1 && event.key !== " ") {
    if (event.keyCode === 90) key = "z";
    else if (event.keyCode === 89) key = "y";
  }
  if ((key !== "z" && key !== "y") || (key === "y" && event.shiftKey)) return null;
  return event.shiftKey || key === "y" ? "redo" : "undo";
}

/** A selection in a box's text, in the offsets its `selectionStart` and `selectionEnd` read. */
export interface TextRange {
  start: number;
  end: number;
}

/** A box's text and its selection. */
export interface TextSnapshot extends TextRange {
  text: string;
}

export interface InputOptions {
  /** The input method's composition this input belongs to: one id for each composition, so that
   *  every input of one composition joins one undo step, however long it pauses. */
  composition?: number;
  /** When the input happened, in epoch milliseconds (default now). */
  time?: number;
}

/** One text block of plain text: a text offset `o` is the position `o + 1`. */
const schema = new Schema({
  nodes: { doc: { content: "block" }, block: { content: "text*", marks: "" }, text: {} },
});

/** prosemirror-history at its default `newGroupDelay`, 500 ms: inputs further apart than that
 *  start a new undo step. */
const plugins = [history()];

function selectionAt(doc: Node, range: TextRange): TextSelection {
  return TextSelection.create(doc, range.start + 1, range.end + 1);
}

function stateOf(text: string, selection: TextRange): EditorState {
  const doc = schema.node("doc", null, schema.node("block", null, text ? schema.text(text) : []));
  return EditorState.create({ doc, plugins, selection: selectionAt(doc, selection) });
}

/** One box's undo history, fed each of the box's `input` events. */
export class TextHistory {
  private state: EditorState;

  constructor(text: string, selection: TextRange) {
    this.state = stateOf(text, selection);
  }

  /** The text the history holds: the box's, once it has taken the box's last input. */
  get text(): string {
    return this.state.doc.textContent;
  }

  get canUndo(): boolean {
    return undoDepth(this.state) > 0;
  }

  get canRedo(): boolean {
    return redoDepth(this.state) > 0;
  }

  /** Records one `input` event: the box's selection `before` it, and its text and selection
   *  `after` it. The step replaces the shortest stretch whose start is no later than either
   *  caret, so text typed into a run of one character goes where it was typed. An undo of the
   *  step puts back the selection `before` it; an input that leaves the text as it was records no
   *  step. */
  input(before: TextRange, after: TextSnapshot, options: InputOptions = {}): void {
    const old = this.text;
    const next = after.text;
    if (next === old) {
      this.select(after);
      return;
    }
    // prosemirror-history saves the selection of the state an undo step starts from, and a
    // transaction with no steps leaves the history as it was.
    this.select(before);
    const limit = Math.min(before.start, after.start);
    let prefix = 0;
    while (prefix < limit && old.charCodeAt(prefix) === next.charCodeAt(prefix)) prefix++;
    const room = Math.min(old.length, next.length) - prefix;
    let suffix = 0;
    while (
      suffix < room &&
      old.charCodeAt(old.length - 1 - suffix) === next.charCodeAt(next.length - 1 - suffix)
    )
      suffix++;
    const from = prefix + 1;
    const to = old.length - suffix + 1;
    const inserted = next.slice(prefix, next.length - suffix);
    const tr = this.state.tr;
    if (inserted) tr.replaceWith(from, to, schema.text(inserted));
    else tr.delete(from, to);
    tr.setSelection(selectionAt(tr.doc, after));
    if (options.composition !== undefined) tr.setMeta("composition", options.composition);
    if (options.time !== undefined) tr.setTime(options.time);
    this.state = this.state.apply(tr);
  }

  /** Ends the current undo step: the next input starts another. */
  close(): void {
    this.state = this.state.apply(closeHistory(this.state.tr));
  }

  /** Starts over at `text` and `selection`, with nothing to undo or redo. */
  reset(text: string, selection: TextRange): void {
    this.state = stateOf(text, selection);
  }

  /** Takes back the last undo step: the text and the selection before it, or null with nothing to
   *  undo. */
  undo(): TextSnapshot | null {
    return this.run(undo);
  }

  /** Puts back the last step undone: the text and the selection the undo found, or null with
   *  nothing to redo. */
  redo(): TextSnapshot | null {
    return this.run(redo);
  }

  private select(range: TextRange): void {
    this.state = this.state.apply(this.state.tr.setSelection(selectionAt(this.state.doc, range)));
  }

  private run(command: Command): TextSnapshot | null {
    const state = this.state;
    command(state, (tr) => {
      this.state = state.apply(tr);
    });
    if (this.state === state) return null;
    const { from, to } = this.state.selection;
    return { text: this.text, start: from - 1, end: to - 1 };
  }
}
