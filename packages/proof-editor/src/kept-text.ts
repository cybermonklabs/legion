/**
 * The entries of the rows a page keeps and cannot send, as the view of kept rows shows them: each
 * row holds one Yjs update, and a row whose document is gone, or that parks, carries none of the
 * text around its own, so its typing can only be shown as text whose place in the document is
 * unknown.
 *
 * The rows of one client whose sequence numbers follow each other are one entry, with the time
 * range of its rows; a row's client is the one whose id the row is stored under. An entry says what
 * its rows change together, and whether they apply, in turn, to the current document without
 * parking, judged as a writable restore judges a row (`addsParking`). An entry that applies is read
 * from the document itself, the current document against the document after its rows
 * (`./document-diff.ts`); Apply to this document is offered for it unless the document already
 * holds every edit. Any other entry, and one past the diff's size limit, is read from its saved
 * edits alone (`./update-summary.ts`), and its reading is never exact: the page cannot see what
 * its deletes removed, nor whether the document holds its text already. The view reads its entries
 * again as the current document changes (`watchDocument`).
 */

import type * as Y from "yjs";

import { diffDocuments, type RenderedDocument, renderDocument } from "./document-diff";
import { addsParking, scratchOf } from "./parking";
import type { KeptRow, PendingKey } from "./pending-edits";
import { summarizeUpdates, type UpdateSummary } from "./update-summary";

/** What an entry changes, as the view of kept rows says it. */
export interface EntrySummary extends UpdateSummary {
  /** Read from the document itself: false for a reading of the saved edits alone, which the view
   *  hedges. */
  exact: boolean;
  /** The current document already holds every edit of the entry. */
  alreadyHeld: boolean;
}

/** One entry of kept rows: the rows it joins, their time range, what they change, and whether
 *  they apply to the current document without parking and add to it. */
export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  summary: EntrySummary;
  applies: boolean;
}

/** The rows of one client whose sequence numbers follow each other, in the order given. */
function entriesOf(rows: readonly KeptRow[]): KeptRow[][] {
  const entries: KeptRow[][] = [];
  for (const row of [...rows].sort(
    (left, right) =>
      left.key[0].localeCompare(right.key[0]) ||
      left.clientId - right.clientId ||
      left.seq - right.seq
  )) {
    const current = entries.at(-1);
    const last = current?.at(-1);
    if (
      current !== undefined &&
      last !== undefined &&
      last.key[0] === row.key[0] &&
      last.clientId === row.clientId &&
      last.seq + 1 === row.seq
    ) {
      current.push(row);
    } else {
      entries.push([row]);
    }
  }
  return entries;
}

/** The earliest and the latest time of `rows`, read in one pass: spreading every row's time into
 *  one call's arguments throws past the runtime's argument limit. */
function timeRange(rows: readonly KeptRow[]): { from: number; to: number } {
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  for (const row of rows) {
    from = Math.min(from, row.at);
    to = Math.max(to, row.at);
  }
  return { from, to };
}

/** A copy of `current` with `rows` applied in turn, or undefined where one of them parks. */
function afterRows(current: Y.Doc, rows: readonly KeptRow[]): Y.Doc | undefined {
  const scratch = scratchOf(current);
  return rows.every((row) => !addsParking(scratch, row.update)) ? scratch : undefined;
}

/** How long the view of kept rows lets the current document settle after a change before it reads
 *  its entries again: a burst of edits, as remote edits arrive frame by frame, gives one reading. */
export const DOCUMENT_SETTLE_MS = 200;

/**
 * Calls `onChange` once the current document `doc` has settled after a change, at most once every
 * `DOCUMENT_SETTLE_MS`: the first change of a burst starts the wait, and the changes during it
 * join it. Returns the stop, which calls nothing more.
 */
export function watchDocument(doc: Y.Doc, onChange: () => void): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const changed = (): void => {
    if (timer !== undefined) return;
    timer = setTimeout(() => {
      timer = undefined;
      onChange();
    }, DOCUMENT_SETTLE_MS);
  };
  doc.on("update", changed);
  return () => {
    doc.off("update", changed);
    clearTimeout(timer);
    timer = undefined;
  };
}

/**
 * The entries of `rows`, one for each run of one client's consecutive rows. `current` is the
 * document as the page holds it at its current count of deletes, where it has one: an entry
 * applies only to it, and is read against it, rendered once for every entry of the call.
 */
export function keptEntries(rows: readonly KeptRow[], current?: Y.Doc): KeptEntry[] {
  let rendered: RenderedDocument | undefined;
  return entriesOf(rows).map((entry) => {
    const after = current === undefined ? undefined : afterRows(current, entry);
    if (current !== undefined && after !== undefined) rendered ??= renderDocument(current);
    const change =
      rendered === undefined || after === undefined
        ? undefined
        : diffDocuments(rendered, renderDocument(after));
    const summary: EntrySummary =
      change === undefined
        ? {
            ...summarizeUpdates(entry.map((row) => row.update)),
            alreadyHeld: false,
            exact: false,
          }
        : {
            alreadyHeld: change.unchanged,
            changesFormatting: change.changesFormatting,
            deletesText: change.deletesText,
            exact: true,
            insertedText: change.insertedText,
            insertsText: change.insertsText,
          };
    return {
      ...timeRange(entry),
      applies: after !== undefined && !summary.alreadyHeld,
      keys: entry.map((row) => row.key),
      summary,
    };
  });
}
