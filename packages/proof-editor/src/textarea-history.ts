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
import {
  type Command,
  EditorState,
  type Selection,
  type SelectionBookmark,
  TextSelection,
} from "prosemirror-state";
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
 *  its `direction`, as its `selectionDirection` reads it: "backward" where the end it moves from -
 *  the one Shift with an arrow key moves, and the one an undo brings into view - is `start`,
 *  "forward" where it is `end`, and none where the box reads "none": on macOS "forward" and "none"
 *  differ in which end the next Shift with an arrow key moves. A selection of no text has no
 *  direction. */
export interface TextRange {
  start: number;
  end: number;
  direction?: "forward" | "backward";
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
 *  backward, and anchored at its start otherwise. A selection of `doc` tells a backward selection
 *  from one that is not, but not a forward one from one of no direction: the history keeps that
 *  beside each selection it saves (`Held`). */
function selectionAt(doc: Node, range: TextRange): TextSelection {
  const start = range.start + 1;
  const end = range.end + 1;
  return range.direction === "backward"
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

/** A selection the history holds for one undo step, beside the one prosemirror-history saves for
 *  the same step. A bookmark's anchor and head tell a backward selection from one that is not;
 *  whether one that is not is forward or of no direction is kept here, for both selections. */
interface Held {
  /** The selection the history holds for the step. */
  readonly selection: SelectionBookmark;
  /** `selection`, where it is not backward, is forward rather than of no direction. */
  readonly forward: boolean;
  /** The same for the selection prosemirror-history saves for the step. */
  readonly savedForward: boolean;
}

/** A history as it stood (`TextHistory.mark`), with the text it held then. */
export interface HistoryMark {
  readonly state: EditorState;
  readonly endings: readonly Held[];
  readonly starts: readonly Held[];
  readonly open: boolean;
  readonly text: string;
}

/** One box's undo history, fed each of the box's `input` events. As in a native box, an undo puts
 *  back the selection that stood before the step it takes back, and a redo the one the step ended
 *  at, each in its direction, wherever the box's selection stands when either runs. */
export class TextHistory {
  private state: EditorState;
  /** The selection each undo step ended at, oldest first, one for each step `undoDepth` counts:
   *  where the step's last input left it, or where it moved before the step closed (`select`).
   *  prosemirror-history saves the selection an undo finds as the one its redo puts back, so an
   *  undo first takes this one. Its `savedForward` is that of the selection before the step's
   *  first input, which prosemirror-history saves as the one the step's undo puts back. */
  private endings: Held[] = [];
  /** The selection each step undone started from, oldest first, one for each step `redoDepth`
   *  counts: the one its undo put back. prosemirror-history saves the selection a redo finds as
   *  the one the next undo puts back, so a redo first takes this one. Its `savedForward` is that
   *  of the selection the step ended at, which prosemirror-history saves as the one the step's
   *  redo puts back. */
  private starts: Held[] = [];
  /** The last undo step is open: no close, undo, redo or reset has come since the input that
   *  recorded it. */
  private open = false;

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
   *  the same stretch. The input starts an undo step or joins the last one, which stays open
   *  until a close, an undo, a redo or a reset: an undo of the step puts back the selection
   *  `before` its first input, and a redo the selection `after` its last, each in its direction,
   *  or where the selection moved while the step was open (`select`). An input that leaves the
   *  text as it was records no step and changes none. */
  input(before: TextRange, after: TextSnapshot, options: InputOptions = {}): void {
    const old = this.text;
    const next = after.text;
    if (next === old) {
      this.place(selectionAt(this.state.doc, after));
      return;
    }
    // prosemirror-history saves the selection of the state an undo step starts from, and a
    // transaction with no steps leaves the history as it was.
    this.place(selectionAt(this.state.doc, before));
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
    const depth = undoDepth(this.state);
    this.state = this.state.apply(tr);
    // The same count of steps: the input joined the last step, which now ends where the input
    // left the selection and still starts from the selection before its first input. A step that
    // takes the count past prosemirror-history's depth cuts its oldest steps, and their endings go
    // with them. Any step empties the redo stack.
    const steps = undoDepth(this.state);
    const joined = steps === depth ? this.endings.pop() : undefined;
    this.endings.push({
      selection: this.state.selection.getBookmark(),
      forward: after.direction === "forward",
      savedForward: joined?.savedForward ?? before.direction === "forward",
    });
    this.endings.splice(0, this.endings.length - steps);
    this.starts = [];
    this.open = true;
  }

  /** Ends the current undo step: the next input starts another. */
  close(): void {
    this.state = this.state.apply(closeHistory(this.state.tr));
    this.open = false;
  }

  /** Starts over at `text` and `selection`, with nothing to undo or redo. */
  reset(text: string, selection: TextRange): void {
    this.state = stateOf(text, selection);
    this.endings = [];
    this.starts = [];
    this.open = false;
  }

  /** The history as it stands, its text among it, for `restore` to go back to. */
  mark(): HistoryMark {
    return {
      endings: [...this.endings],
      open: this.open,
      starts: [...this.starts],
      state: this.state,
      text: this.text,
    };
  }

  /** Goes back to the history as it stood at `mark`, undo and redo steps included: the inputs
   *  recorded since leave no step. */
  restore(mark: HistoryMark): void {
    this.state = mark.state;
    this.endings = [...mark.endings];
    this.starts = [...mark.starts];
    this.open = mark.open;
  }

  /** Takes back the last undo step: the text and the selection before the step's first input, in
   *  its direction, or null with nothing to undo. */
  undo(): TextSnapshot | null {
    return this.run(undo, this.endings, this.starts);
  }

  /** Puts back the last step undone: the text and the selection the step ended at, in its
   *  direction, or null with nothing to redo. */
  redo(): TextSnapshot | null {
    return this.run(redo, this.starts, this.endings);
  }

  /** Takes the box's selection `range`, which moved with no `input`. While the last undo step is
   *  open, that is where the step ends, in its direction, and a redo of it puts it back: a drop's
   *  selection settles after the drop's `input`, as the drop's own end. After a close, a move of
   *  the selection changes no step: no undo or redo reads it, since each puts back a selection of
   *  its step's own. */
  select(range: TextRange): void {
    this.place(selectionAt(this.state.doc, range));
    if (!this.open) return;
    const last = this.endings.length - 1;
    this.endings[last] = {
      ...this.endings[last],
      selection: this.state.selection.getBookmark(),
      forward: range.direction === "forward",
    };
  }

  /** Sets the state's selection to `selection` in a transaction with no steps, which leaves the
   *  history as it was. A selection that already stands, with the same anchor and head, takes
   *  none. */
  private place(selection: Selection): void {
    if (selection.eq(this.state.selection)) return;
    this.state = this.state.apply(this.state.tr.setSelection(selection));
  }

  /** Runs prosemirror-history's `command`, its undo or its redo, which moves the last step of one
   *  of its stacks onto the other and saves the selection it finds as the step's selection there.
   *  So the command first takes the selection `from` holds for the step, and the selection it
   *  restores goes on `to`, for the command that moves the step back. A command moves one step
   *  while its stack holds one, and cuts none, since the two stacks together hold no more steps
   *  than an input leaves: each array keeps one selection for each step of its stack. The step's
   *  two selections trade places, and their directions with them: the one the command restores
   *  is forward where the one prosemirror-history saved for the step was (`savedForward`). */
  private run(command: Command, from: Held[], to: Held[]): TextSnapshot | null {
    const found = from.pop();
    if (found === undefined) return null;
    this.open = false;
    this.place(found.selection.resolve(this.state.doc));
    const state = this.state;
    command(state, (tr) => {
      this.state = state.apply(tr);
    });
    const { selection } = this.state;
    to.push({
      selection: selection.getBookmark(),
      forward: found.savedForward,
      savedForward: found.forward,
    });
    const { anchor, head } = selection;
    const restored = {
      text: this.text,
      start: Math.min(anchor, head) - 1,
      end: Math.max(anchor, head) - 1,
    };
    if (head < anchor) return { ...restored, direction: "backward" };
    return anchor < head && found.savedForward ? { ...restored, direction: "forward" } : restored;
  }
}
