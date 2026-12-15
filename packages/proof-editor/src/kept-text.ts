/**
 * The text of the rows a page keeps and cannot send, as the view of kept rows shows it: each row
 * holds one Yjs update, and a row whose document is gone, or that parks, carries none of the text
 * around its own, so its typing can only be shown as text whose place in the document is unknown.
 *
 * The rows of one client whose sequence numbers follow each other are one entry, with the time
 * range of its rows; a row's client is the one whose id the row is stored under. An entry's text
 * is the text its rows insert and do not delete. Each item its rows carry, of any client, is
 * placed among the others by its left and right origins, as Yjs places it: after its left origin
 * where that is one of the entry's items, among items with the same left origin by Yjs's rule,
 * else just before its right origin where that is one of them. An item with neither origin among
 * them starts a run of its own: the entry cannot place one run against another, because the rows
 * do not carry the text between them. Runs follow the order of the rows that first carry them,
 * then the order of their first item's clock. So a run reads as the page last showed it, also
 * where a person typed inside their own earlier typing and where a restore saved a row again.
 */

import * as Y from "yjs";

import type { KeptRow, PendingKey } from "./pending-edits";

/** One entry of kept rows: the rows it joins, their time range, and the runs of text they carry
 *  and did not delete, empty where they hold only deletions or formatting changes. */
export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  runs: string[];
}

/** One clock of an item: the unit Yjs's origins point at. */
interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  /** The character this unit inserts, or undefined for what is not text: a format, an element. */
  character: string | undefined;
  /** The index of the first row of the entry that carries it. */
  row: number;
}

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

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

/** The runs of text an entry's rows carry and did not delete. */
function runsOf(rows: readonly KeptRow[]): string[] {
  const units = new Map<string, Unit>();
  const deleted = new Set<string>();
  rows.forEach((row, index) => {
    const { structs, ds } = Y.decodeUpdate(row.update);
    for (const [client, ranges] of ds.clients) {
      for (const { clock, len } of ranges) {
        for (let offset = 0; offset < len; offset += 1) {
          deleted.add(idOf(client, clock + offset));
        }
      }
    }
    for (const struct of structs) {
      // A map entry's value names its key; it is no member of a sequence of text.
      if (!(struct instanceof Y.Item) || struct.parentSub !== null) {
        continue;
      }
      const { client, clock } = struct.id;
      const text = struct.content instanceof Y.ContentString ? struct.content.str : undefined;
      for (let offset = 0; offset < struct.length; offset += 1) {
        const id = idOf(client, clock + offset);
        if (struct.content instanceof Y.ContentDeleted) {
          deleted.add(id);
        }
        if (units.has(id)) {
          continue;
        }
        const origin = struct.origin;
        units.set(id, {
          character: text?.[offset],
          client,
          left:
            offset > 0
              ? idOf(client, clock + offset - 1)
              : origin === null
                ? null
                : idOf(origin.client, origin.clock),
          right:
            struct.rightOrigin === null
              ? null
              : idOf(struct.rightOrigin.client, struct.rightOrigin.clock),
          row: index,
        });
      }
    }
  });

  // Each run is a list of ids; `placed` names the run each placed id is in.
  const runs: { first: { row: number; id: string }; ids: string[] }[] = [];
  const placed = new Map<string, (typeof runs)[number]>();
  const inEntry = (id: string | null): id is string => id !== null && units.has(id);
  const integrate = (id: string, unit: Unit) => {
    const leftRun = inEntry(unit.left) ? placed.get(unit.left) : undefined;
    if (unit.left !== null && leftRun !== undefined) {
      // Yjs's own integration, among the items the entry holds (`Item.integrate`): from just
      // after the left origin, past each item that sits before this one by its client or by an
      // origin of its own among the items passed.
      const ids = leftRun.ids;
      let index = ids.indexOf(unit.left) + 1;
      let at = index;
      const passed = new Set<string>();
      const conflicting = new Set<string>();
      while (at < ids.length && ids[at] !== unit.right) {
        const otherId = ids[at] as string;
        const other = units.get(otherId) as Unit;
        passed.add(otherId);
        conflicting.add(otherId);
        if (other.left === unit.left) {
          if (other.client < unit.client) {
            index = at + 1;
            conflicting.clear();
          } else if (other.right === unit.right) {
            break;
          }
        } else if (other.left !== null && passed.has(other.left)) {
          if (!conflicting.has(other.left)) {
            index = at + 1;
            conflicting.clear();
          }
        } else {
          break;
        }
        at += 1;
      }
      ids.splice(index, 0, id);
      placed.set(id, leftRun);
      return;
    }
    const rightRun = inEntry(unit.right) ? placed.get(unit.right) : undefined;
    if (unit.right !== null && rightRun !== undefined) {
      rightRun.ids.splice(rightRun.ids.indexOf(unit.right), 0, id);
      placed.set(id, rightRun);
      return;
    }
    const run = { first: { id, row: unit.row }, ids: [id] };
    runs.push(run);
    placed.set(id, run);
  };

  // An item's origins existed before it, so each is placed once the origins it holds are; the
  // order rows carry them in, then the clock, breaks ties.
  const waiting = [...units].sort(
    ([leftId, left], [rightId, right]) =>
      left.row - right.row ||
      left.client - right.client ||
      Number(leftId.split(":")[1]) - Number(rightId.split(":")[1])
  );
  while (waiting.length > 0) {
    const ready = waiting.findIndex(
      ([, unit]) =>
        (!inEntry(unit.left) || placed.has(unit.left)) &&
        (!inEntry(unit.right) || placed.has(unit.right))
    );
    const [next] = waiting.splice(ready === -1 ? 0 : ready, 1);
    if (next !== undefined) {
      integrate(...next);
    }
  }

  return runs
    .sort(
      (left, right) =>
        left.first.row - right.first.row ||
        Number(left.first.id.split(":")[1]) - Number(right.first.id.split(":")[1])
    )
    .map((run) =>
      run.ids
        .filter((id) => !deleted.has(id))
        .map((id) => units.get(id)?.character ?? "")
        .join("")
    )
    .filter((text) => text.length > 0);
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

/** The entries of `rows`, one for each run of one client's consecutive rows. */
export function keptEntries(rows: readonly KeptRow[]): KeptEntry[] {
  return entriesOf(rows).map((entry) => ({
    ...timeRange(entry),
    keys: entry.map((row) => row.key),
    runs: runsOf(entry),
  }));
}
