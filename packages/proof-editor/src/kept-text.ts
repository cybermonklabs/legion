/**
 * The entries of the rows a page keeps and cannot send, as the view of kept rows shows them: each
 * row holds one Yjs update, and a row whose document is gone, or that parks, carries none of the
 * text around its own, so its typing can only be shown as text whose place in the document is
 * unknown.
 *
 * The rows of one client whose sequence numbers follow each other are one entry, with the time
 * range of its rows; a row's client is the one whose id the row is stored under. An entry says what
 * its rows change together (`./update-summary.ts`), and whether they apply, in turn, to the
 * current document without parking, judged as a writable restore judges a row (`addsParking`), and
 * add something it does not hold: Apply to this document is offered only then.
 */

import type * as Y from "yjs";

import type { KeptRow, PendingKey } from "./pending-edits";
import { addsParking, scratchOf } from "./pending-sync";
import { summarizeUpdates, type UpdateSummary } from "./update-summary";

/** One entry of kept rows: the rows it joins, their time range, what they change, and whether
 *  they apply to the current document without parking. */
export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  summary: UpdateSummary;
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

/** Whether `rows` apply in turn to `current` without parking, tried on a copy of it. */
function appliesTo(current: Y.Doc, rows: readonly KeptRow[]): boolean {
  const scratch = scratchOf(current);
  return rows.every((row) => !addsParking(scratch, row.update));
}

/**
 * The entries of `rows`, one for each run of one client's consecutive rows. `current` is the
 * document as the page holds it at its current count of deletes, where it has one: an entry
 * applies only to it, and what it changes is read against it (`summarizeUpdates`).
 */
export function keptEntries(rows: readonly KeptRow[], current?: Y.Doc): KeptEntry[] {
  return entriesOf(rows).map((entry) => {
    const summary = summarizeUpdates(
      entry.map((row) => row.update),
      current
    );
    return {
      ...timeRange(entry),
      applies: current !== undefined && !summary.alreadyHeld && appliesTo(current, entry),
      keys: entry.map((row) => row.key),
      summary,
    };
  });
}
