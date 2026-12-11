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

/** A selection in a box's text, in the offsets its `selectionStart` and `selectionEnd` read, and
 *  `backward` where the end it moves from - the one Shift with an arrow key moves, and the one an
 *  undo brings into view - is `start`, as its `selectionDirection` reads "backward". A selection of
 *  no text has no direction. */
export interface TextRange {
  start: number;
  end: number;
  backward?: boolean;
}

/** A box's text and its selection. */
export interface TextSnapshot extends TextRange {
  text: string;
}

export interface InputOptions {
  /** The undo group this input belongs to: one id for each input method's composition, and one
   *  for each drop, whose two changes a move inside the box makes, so that every input under one
   *  id joins one undo step, however long it pauses and however far apart in the text its changes
   *  lie. prosemirror-history reads it as its `composition` meta. */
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

/** `range` as a selection of `doc`: anchored at its end and moving from its start where it is
 *  backward. */
function selectionAt(doc: Node, range: TextRange): TextSelection {
  const start = range.start + 1;
  const end = range.end + 1;
  return range.backward === true
    ? TextSelection.create(doc, end, start)
    : TextSelection.create(doc, start, end);
}

function stateOf(text: string, selection: TextRange): EditorState {
  const doc = schema.node("doc", null, schema.node("block", null, text ? schema.text(text) : []));
  return EditorState.create({ doc, plugins, selection: selectionAt(doc, selection) });
}

/** How much of a text an input kept as it was, as two lengths: at the text's start, reaching no
 *  further than either caret, so text typed into a run of one character goes where it was typed,
 *  and at its end, as far as the old text and the new agree. */
type Kept = readonly [start: number, end: number];

/**
 * `Kept` from `old` to `next`, found between the two selections of the input that made `next`
 * where the text outside them is as it was: from the start of the earlier selection to the end
 * of the later one, `before` read in `old` and `after` in `next`. A key changes text only there,
 * so the characters compared one by one are those it changed, and the text outside is compared
 * as two strings by the engine. Undefined where the input changed text outside them, as a write
 * of the host's or a composition's rewrite of its word can.
 */
function keptAround(
  old: string,
  next: string,
  before: TextRange,
  after: TextRange
): Kept | undefined {
  const grown = next.length - old.length;
  const start = Math.min(before.start, after.start);
  const end = Math.max(before.end, after.end - grown);
  const nextEnd = end + grown;
  const fits = start >= 0 && start <= end && end <= old.length && start <= nextEnd;
  if (!fits || old.slice(0, start) !== next.slice(0, start)) return undefined;
  if (old.slice(end) !== next.slice(nextEnd)) return undefined;
  // The stretch can end in characters it put back as they were: text typed over a selection
  // that ends in that same text.
  const room = Math.min(end, nextEnd) - start;
  let back = 0;
  while (back < room && old.charCodeAt(end - 1 - back) === next.charCodeAt(nextEnd - 1 - back)) {
    back++;
  }
  return [start, old.length - end + back];
}

/** `Kept` from `old` to `next` for any input, compared from either end of the two texts. */
function keptCompared(old: string, next: string, before: TextRange, after: TextRange): Kept {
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
  return [prefix, suffix];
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
   *  caret, so text typed into a run of one character goes where it was typed. Where the text
   *  outside the two selections is as it was, as after a key, the stretch is found between them
   *  (`keptAround`), and any other change by comparing the two texts from either end; both find
   *  the same stretch. An undo of the step puts back the selection `before` it, in its
   *  direction; an input that leaves the text as it was records no step. */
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
    const [prefix, suffix] =
      keptAround(old, next, before, after) ?? keptCompared(old, next, before, after);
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

  /** Takes the box's selection `range`, which moved with no `input`: an undo saves the selection
   *  it finds for its redo to put back, and a redo saves it for the undo after it. */
  select(range: TextRange): void {
    const selection = selectionAt(this.state.doc, range);
    // A selection that already stands, in the same direction, takes no transaction.
    if (selection.eq(this.state.selection)) return;
    this.state = this.state.apply(this.state.tr.setSelection(selection));
  }

  private run(command: Command): TextSnapshot | null {
    const state = this.state;
    command(state, (tr) => {
      this.state = state.apply(tr);
    });
    if (this.state === state) return null;
    const { anchor, head } = this.state.selection;
    const restored = {
      text: this.text,
      start: Math.min(anchor, head) - 1,
      end: Math.max(anchor, head) - 1,
    };
    return head < anchor ? { ...restored, backward: true } : restored;
  }
}
