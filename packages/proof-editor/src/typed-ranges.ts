import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { Transaction } from "@milkdown/kit/prose/state";

/**
 * Where a person's keystroke put its text, for the authored tracker
 * (`./editor/plugins/authored-tracker.ts`) to mark as theirs (`proofAuthored`).
 *
 * The fork's tracker noted `from` to `from + text.length` in the document the keystroke was typed
 * into, and marked those positions in the document after the keystroke's transactions. A mark's
 * input rule takes the keystroke that closes its mark (a closing `**`, `*` or backtick): it
 * inserts nothing at `from` and deletes delimiters before it, so those positions then held other
 * text, as far down as the second character of the next paragraph (dispatch://INFRA-4345, R21).
 *
 * So a keystroke is noted with the range it replaces and the document it was typed into, and that
 * range is mapped through the transactions applied after it: its start with assoc -1, its end with
 * assoc 1. At a caret the step's map holds an empty range there, where assoc picks the side, so the
 * mapped range takes in the text inserted at the caret; over a selection, StepMap forces the start
 * to -1 and the end to 1 at the replaced range's edges, with the same result. A keystroke a rule
 * took inserted nothing: a deletion ending at the caret, as of the closing delimiter typed before
 * it, carries both ends to its start, and one before the caret moves both alike, so the range
 * stays empty. The text is marked only where the mapped range holds exactly the typed text, so a
 * keystroke whose text went in nowhere, or went in changed, marks nothing.
 */
export interface TypedRange {
  /** The range the keystroke replaced in `doc`: `from` equals `to` where it was typed at a caret. */
  readonly from: number;
  readonly to: number;
  readonly text: string;
  /** The actor the mark names. */
  readonly by: string;
  readonly doc: ProseMirrorNode;
}

export interface PlacedRange {
  from: number;
  to: number;
  by: string;
}

export function typedRange(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  text: string,
  by: string
): TypedRange {
  return { from, to, text, by, doc };
}

/**
 * The ranges of `doc` that hold each keystroke's text, `transactions` being those that took the
 * document the keystrokes were typed into to `doc`. A keystroke noted in a document the first of
 * them does not start from, one a state set without a transaction replaced, cannot be mapped into
 * `doc` and is left out.
 */
export function placeTypedRanges(
  ranges: readonly TypedRange[],
  transactions: readonly Transaction[],
  doc: ProseMirrorNode
): PlacedRange[] {
  const start = transactions[0]?.before;
  const placed: PlacedRange[] = [];
  for (const range of ranges) {
    if (range.doc !== start) continue;
    let { from, to } = range;
    for (const tr of transactions) {
      from = tr.mapping.map(from, -1);
      to = tr.mapping.map(to, 1);
    }
    if (to - from === range.text.length && doc.textBetween(from, to) === range.text) {
      placed.push({ from, to, by: range.by });
    }
  }
  return placed;
}
