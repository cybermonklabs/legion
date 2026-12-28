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

export interface TextRange {
  start: number;
  end: number;
  direction?: "forward" | "backward";
}

export interface TextSnapshot extends TextRange {
  text: string;
}

export interface InputOptions {
  composition?: number;
  time?: number;
}

const schema = new Schema({
  nodes: { doc: { content: "block" }, block: { content: "text*", marks: "" }, text: {} },
});

const plugins = [history()];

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

type Kept = readonly [start: number, end: number];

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
  const room = Math.min(end, nextEnd) - start;
  let back = 0;
  while (back < room && old.charCodeAt(end - 1 - back) === next.charCodeAt(nextEnd - 1 - back)) {
    back++;
  }
  return [start, old.length - end + back];
}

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

interface Held {
  readonly selection: SelectionBookmark;
  readonly forward: boolean;
  readonly savedForward: boolean;
}

export class TextHistory {
  private state: EditorState;
  private endings: Held[] = [];
  private starts: Held[] = [];
  private open = false;

  constructor(text: string, selection: TextRange) {
    this.state = stateOf(text, selection);
  }

  get text(): string {
    return this.state.doc.textContent;
  }

  get canUndo(): boolean {
    return undoDepth(this.state) > 0;
  }

  get canRedo(): boolean {
    return redoDepth(this.state) > 0;
  }

  input(before: TextRange, after: TextSnapshot, options: InputOptions = {}): void {
    const old = this.text;
    const next = after.text;
    if (next === old) {
      this.place(selectionAt(this.state.doc, after));
      return;
    }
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

  close(): void {
    this.state = this.state.apply(closeHistory(this.state.tr));
    this.open = false;
  }

  reset(text: string, selection: TextRange): void {
    this.state = stateOf(text, selection);
    this.endings = [];
    this.starts = [];
    this.open = false;
  }

  undo(): TextSnapshot | null {
    return this.run(undo, this.endings, this.starts);
  }

  redo(): TextSnapshot | null {
    return this.run(redo, this.starts, this.endings);
  }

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

  private place(selection: Selection): void {
    if (selection.eq(this.state.selection)) return;
    this.state = this.state.apply(this.state.tr.setSelection(selection));
  }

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
