import { blockQuote, list } from "micromark-core-commonmark";
import type {
  Chunk,
  Code,
  Construct,
  Effects,
  Extension,
  Point,
  State,
  TokenizeContext,
} from "micromark-util-types";
import { openedOnLine } from "./block-nesting.js";

declare module "micromark-util-types" {
  interface Token {
    /** Where each line of this container starts its content past the container's own prefix,
     *  and the column the run of spaces and tabs there reaches (recordContentStarts). */
    _contentLines?: ContentLines | undefined;
  }

  interface ContainerState {
    /** Where each line of this container starts its content past the container's own prefix,
     *  and the column the run of spaces and tabs there reaches (recordContentStarts). */
    _contentLines?: ContentLines | undefined;
  }
}

export type ContentRun = [start: number, count: number, step: number, column: number];

export function appendContentRun(runs: ContentRun[], start: number, column: number): void {
  const last = runs.at(-1);
  if (last !== undefined && last[3] === column) {
    const step = start - (last[0] + (last[1] - 1) * last[2]);
    if (last[1] === 1 || step === last[2]) {
      last[2] = step;
      last[1]++;
      return;
    }
  }
  runs.push([start, 1, 0, column]);
}

/**
 * The content start and column a container recorded for each line it goes on to, by the line's
 * number, the last record of a line standing for it. Consecutive lines whose starts step by the
 * same width and whose columns are the same are held as one run: every container a line goes on
 * to records it, so the blank lines below a deep list would otherwise hold a start for each line
 * of each container, the depth times the lines.
 */
export class ContentLines {
  /** Each run's first line, its number of lines, its first start, the step from one line's start
   *  to the next's, and the column of every line in it. */
  #firstLines: number[] = [];
  #counts: number[] = [];
  #starts: number[] = [];
  #steps: number[] = [];
  #columns: number[] = [];

  record(line: number, start: number, column: number): void {
    const last = this.#firstLines.length - 1;
    if (last >= 0) {
      const count = this.#counts[last] as number;
      const end = (this.#firstLines[last] as number) + count - 1;
      const endStart = (this.#starts[last] as number) + (this.#steps[last] as number) * (count - 1);
      const sameColumn = column === this.#columns[last];
      if (line === end) {
        if (count === 1) {
          this.#starts[last] = start;
          this.#columns[last] = column;
          return;
        }
        if (start === endStart && sameColumn) return;
        this.#counts[last] = count - 1;
      } else if (line === end + 1 && sameColumn) {
        if (count === 1) {
          this.#steps[last] = start - endStart;
          this.#counts[last] = 2;
          return;
        }
        if (start - endStart === this.#steps[last]) {
          this.#counts[last] = count + 1;
          return;
        }
      } else if (line < end) {
        this.#recordEarlier(line, start, column);
        return;
      }
    }
    this.#push(line, 1, start, 0, column);
  }

  /** Every recorded start, in line order. */
  starts(): number[] {
    const starts: number[] = [];
    this.#each((_line, start) => starts.push(start));
    return starts;
  }

  /** The column of every recorded start, in the same order. */
  columns(): number[] {
    const columns: number[] = [];
    this.#each((_line, _start, column) => columns.push(column));
    return columns;
  }

  runs(move: (start: number) => number): ContentRun[] {
    const runs: ContentRun[] = [];
    this.#each((_line, start, column) => appendContentRun(runs, move(start), column));
    return runs;
  }

  #push(line: number, count: number, start: number, step: number, column: number): void {
    this.#firstLines.push(line);
    this.#counts.push(count);
    this.#starts.push(start);
    this.#steps.push(step);
    this.#columns.push(column);
  }

  #each(visit: (line: number, start: number, column: number) => void): void {
    for (let run = 0; run < this.#firstLines.length; run++) {
      const first = this.#firstLines[run] as number;
      const start = this.#starts[run] as number;
      const step = this.#steps[run] as number;
      const column = this.#columns[run] as number;
      const count = this.#counts[run] as number;
      for (let index = 0; index < count; index++)
        visit(first + index, start + step * index, column);
    }
  }

  /** A record of a line before the last one recorded: every line is recorded again in order. */
  #recordEarlier(line: number, start: number, column: number): void {
    const lines = new Map<number, readonly [number, number]>();
    this.#each((at, held, heldColumn) => lines.set(at, [held, heldColumn]));
    lines.set(line, [start, column]);
    this.#firstLines = [];
    this.#counts = [];
    this.#starts = [];
    this.#steps = [];
    this.#columns = [];
    for (const [at, [held, heldColumn]] of [...lines].sort(([a], [b]) => a - b)) {
      this.record(at, held, heldColumn);
    }
  }
}

/**
 * Where each line of a block quote, a list or a footnote definition starts its content: past the
 * container's own prefix on that line, which the container's start reads on the line it opens on
 * (a quote's `>` and the space after it, a list item's marker and the spaces its content column
 * counts, a footnote definition's label), and its continuation on each later line it goes on to (a
 * quote's `>`, the indentation a list item or a footnote definition takes off, none on a blank
 * line). It records the point each one's `ok` is reached at on the container's state, by the
 * line's number, and shares that record with the token the container opened with, which
 * ./syntax-facts.ts puts on the container's node as `contentStarts`. A line the container does not
 * go on to, a lazy line, records nothing.
 *
 * Each wrapper calls the construct's own tokenizer with the same effects, and its `ok` passes the
 * same code on, so a construct records facts only: no token, no tree and no position changes.
 */
export function recordContentStarts(construct: Construct): void {
  if (recorded.has(construct)) return;
  recorded.add(construct);
  const start = construct.tokenize;
  construct.tokenize = function recordingStart(
    this: TokenizeContext,
    effects: Effects,
    ok: State,
    nok: State
  ): State {
    return start.call(
      this,
      effects,
      (code: Code) => {
        record(this);
        return ok(code);
      },
      nok
    );
  };
  const continuation = construct.continuation;
  if (continuation === undefined) return;
  const onLine = continuation.tokenize;
  continuation.tokenize = function recordingContinuation(
    this: TokenizeContext,
    effects: Effects,
    ok: State,
    nok: State
  ): State {
    return onLine.call(this, effects, recordingSuccess(this, ok), nok);
  };
}

const recorded = new WeakSet<Construct>();

const continuationSuccesses = new WeakMap<TokenizeContext, WeakMap<State, State>>();

function recordingSuccess(context: TokenizeContext, ok: State): State {
  let successes = continuationSuccesses.get(context);
  if (successes === undefined) {
    successes = new WeakMap();
    continuationSuccesses.set(context, successes);
  }
  let success = successes.get(ok);
  if (success === undefined) {
    success = (code) => {
      record(context);
      return ok(code);
    };
    successes.set(ok, success);
  }
  return success;
}

/**
 * Records the content starts of each footnote definition the micromark extensions read, the
 * construct GFM's extension holds under `[` (`gfmFootnoteDefinition`), which each GFM extension
 * builds anew, so a parse records them once its extensions hold GFM's.
 */
export function recordExtensionContentStarts(
  extensions: readonly (Extension | Extension[])[]
): void {
  for (const extension of extensions.flat()) {
    for (const construct of [extension.document?.[91] ?? []].flat()) {
      if (construct.name === "gfmFootnoteDefinition") recordContentStarts(construct);
    }
  }
}

/**
 * Records where the current line's content starts on the container state micromark set for the
 * construct being read, and shares the record with the container's token where the container
 * opened on this line. micromark runs the first start of a line twice, once inside a `check` whose
 * events and state it throws away, and the token of each run gets the record of its own state.
 */
function record(context: TokenizeContext): void {
  const state = context.containerState;
  if (state === undefined) return;
  state._contentLines ??= new ContentLines();
  const point = context.now();
  state._contentLines.record(point.line, point.offset, columnAt(context, point));
  const opened = openedOnLine(context);
  if (opened !== undefined && opened._contentLines === undefined) {
    opened._contentLines = state._contentLines;
  }
}

/** The last column each tokenizer read (runEndColumn), by the place in its stream it was read at:
 *  every container a blank line goes on to records the same place. */
const lastColumns = new WeakMap<
  TokenizeContext,
  { readonly index: number; readonly bufferIndex: number; readonly column: number }
>();

function columnAt(context: TokenizeContext, point: Point): number {
  const last = lastColumns.get(context);
  if (last?.index === point._index && last.bufferIndex === point._bufferIndex) return last.column;
  const column = runEndColumn(context);
  lastColumns.set(context, { index: point._index, bufferIndex: point._bufferIndex, column });
  return column;
}

/** How many chunks one step of runEndColumn's walk reads. */
const chunkWindow = 16;

/**
 * The column the run of spaces and tabs at the point the parse stands at reaches, counted from 0
 * at the start of the point's line, as the parse counts columns: micromark's preprocess splits
 * the text into codes, a tab into a tab code and the virtual spaces that fill it to its next stop
 * of four, and each code but a line ending is one column. So a tab the parse took only part of,
 * whose rest of virtual spaces the point stands before, counts as the parse counts it, and a
 * reader of the text takes a run's columns from here rather than counting tabs itself.
 */
export function runEndColumn(context: TokenizeContext): number {
  const point = context.now();
  // The point's own string chunk holds _bufferIndex characters before it.
  let column = Math.max(point._bufferIndex, 0);
  for (let end = point._index; end > 0; ) {
    const from = Math.max(0, end - chunkWindow);
    const before = context.sliceStream({ start: at(point, from), end: at(point, end) });
    let index = before.length - 1;
    for (; index >= 0 && !endsLine(before[index]); index -= 1) column += width(before[index]);
    if (index >= 0) break;
    end = from;
  }
  for (let start: Point = point; ; start = at(point, start._index + chunkWindow)) {
    const after = context.sliceStream({ start, end: at(point, start._index + chunkWindow) });
    if (after.length === 0) return column;
    for (const chunk of after) {
      if (typeof chunk === "string") {
        const spaces = /^ */.exec(chunk)?.[0].length ?? 0;
        column += spaces;
        if (spaces < chunk.length) return column;
      } else if (chunk === -2 || chunk === -1) {
        column += 1;
      } else {
        return column;
      }
    }
  }
}

/** A point at the start of the chunk at index, for a slice of the stream. */
function at(point: Point, index: number): Point {
  return { ...point, _bufferIndex: -1, _index: index };
}

/** Whether chunk is a line ending: a carriage return, a line feed or both. */
function endsLine(chunk: Chunk): boolean {
  return typeof chunk === "number" && chunk < -2;
}

/** The columns chunk takes on its line: a string's characters, one for any other code. */
function width(chunk: Chunk): number {
  return typeof chunk === "string" ? chunk.length : 1;
}

/**
 * Records the content starts of micromark's own block quotes and lists as soon as this module
 * loads, as ./block-nesting.ts holds them to the block bound, so every parse in the realm records
 * them. It runs once however often the module is imported.
 */
recordContentStarts(blockQuote);
recordContentStarts(list);
