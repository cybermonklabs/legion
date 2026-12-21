/**
 * The text of the rows a page keeps and cannot send, as the view of kept rows shows it: each row
 * holds one Yjs update, and a row whose document is gone, or that is left pending, carries none of the text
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
 *  and did not delete, empty where they carry no text: a deletion, a formatting change, or content
 *  of another kind, an image among them. */
export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  runs: string[];
}

/** A count of the steps the placing of an entry's items takes (`keptEntries`): one for each item
 *  placed, each item a placing walks past, and each item the placing takes up or reads again. A
 *  test reads it to tell a placing that costs the run's length from one that costs its square,
 *  which no deadline tells apart from a slow machine. */
export interface KeptTextSteps {
  count: number;
}

/** One clock of an item: the unit Yjs's origins point at. */
interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  /** This unit's own clock, which orders the units of one client. */
  clock: number;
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
function runsOf(rows: readonly KeptRow[], steps: KeptTextSteps | undefined): string[] {
  const step =
    steps === undefined
      ? () => {}
      : () => {
          steps.count += 1;
        };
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
          clock: clock + offset,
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

  // Each run is a doubly linked list of its ids, so an insert costs the walk Yjs's rule makes and
  // nothing more: an array of ids would cost a search and a shift of every id after it, which is
  // the length of the run for each of its units.
  interface Node {
    id: string;
    unit: Unit;
    prev: Node | undefined;
    next: Node | undefined;
    run: Run;
  }
  interface Run {
    head: Node | undefined;
    first: { row: number; clock: number };
  }
  const runs: Run[] = [];
  const placed = new Map<string, Node>();
  const inEntry = (id: string | null): id is string => id !== null && units.has(id);
  /** Places the unit `id` in `run`, just after `after`, or at the run's head where `after` is
   *  undefined. */
  const link = (id: string, unit: Unit, after: Node | undefined, run: Run): void => {
    step();
    const next = after === undefined ? run.head : after.next;
    const node: Node = { id, next, prev: after, run, unit };
    if (next !== undefined) next.prev = node;
    if (after === undefined) run.head = node;
    else after.next = node;
    placed.set(id, node);
  };
  const integrate = (id: string, unit: Unit): void => {
    const leftNode = inEntry(unit.left) ? placed.get(unit.left) : undefined;
    if (leftNode !== undefined) {
      // Yjs's own integration, among the items the entry holds (`Item.integrate`): from just
      // after the left origin, past each item that sits before this one by its client or by an
      // origin of its own among the items passed.
      let after = leftNode;
      let at = leftNode.next;
      const passed = new Set<string>();
      const conflicting = new Set<string>();
      while (at !== undefined && at.id !== unit.right) {
        const other = at.unit;
        step();
        passed.add(at.id);
        conflicting.add(at.id);
        if (other.left === unit.left) {
          if (other.client < unit.client) {
            after = at;
            conflicting.clear();
          } else if (other.right === unit.right) {
            break;
          }
        } else if (other.left !== null && passed.has(other.left)) {
          if (!conflicting.has(other.left)) {
            after = at;
            conflicting.clear();
          }
        } else {
          break;
        }
        at = at.next;
      }
      link(id, unit, after, leftNode.run);
      return;
    }
    const rightNode = inEntry(unit.right) ? placed.get(unit.right) : undefined;
    if (rightNode !== undefined) {
      link(id, unit, rightNode.prev, rightNode.run);
      return;
    }
    const run: Run = { first: { clock: unit.clock, row: unit.row }, head: undefined };
    runs.push(run);
    link(id, unit, undefined, run);
  };

  // An item's origins existed before it, so each is placed once the origins it holds are. An item
  // whose origin is in the entry and not yet placed waits on that origin and is taken again when
  // it is placed, rather than the list being searched for one that is ready.
  const order = [...units].sort(
    ([, left], [, right]) =>
      left.row - right.row || left.client - right.client || left.clock - right.clock
  );
  const waitingOn = new Map<string, [string, Unit][]>();
  const deferred = new Set<string>();
  const waitsFor = (unit: Unit): string | undefined => {
    if (inEntry(unit.left) && !placed.has(unit.left)) return unit.left;
    if (inEntry(unit.right) && !placed.has(unit.right)) return unit.right;
    return undefined;
  };
  const take = (entry: [string, Unit]): void => {
    const ready: [string, Unit][] = [entry];
    while (ready.length > 0) {
      const next = ready.pop() as [string, Unit];
      step();
      const waits = waitsFor(next[1]);
      if (waits !== undefined) {
        deferred.add(next[0]);
        const held = waitingOn.get(waits);
        if (held === undefined) waitingOn.set(waits, [next]);
        else held.push(next);
        continue;
      }
      deferred.delete(next[0]);
      integrate(...next);
      ready.push(...(waitingOn.get(next[0]) ?? []));
      waitingOn.delete(next[0]);
    }
  };
  for (const entry of order) {
    step();
    if (placed.has(entry[0])) continue;
    take(entry);
  }
  // An item left waiting is one whose origins are in a cycle, which no order places: it is
  // integrated where it stands, as the search this replaced did when nothing was ready.
  for (const [id, unit] of order) {
    step();
    if (!deferred.has(id) || placed.has(id)) continue;
    deferred.delete(id);
    integrate(id, unit);
  }

  return runs
    .sort((left, right) => left.first.row - right.first.row || left.first.clock - right.first.clock)
    .map((run) => {
      const text: string[] = [];
      for (let node = run.head; node !== undefined; node = node.next) {
        if (deleted.has(node.id)) continue;
        text.push(node.unit.character ?? "");
      }
      return text.join("");
    })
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

/** The entries of `rows`, one for each run of one client's consecutive rows; `steps`, where given,
 *  counts the steps their placing takes (`KeptTextSteps`). */
export function keptEntries(rows: readonly KeptRow[], steps?: KeptTextSteps): KeptEntry[] {
  return entriesOf(rows).map((entry) => ({
    ...timeRange(entry),
    keys: entry.map((row) => row.key),
    runs: runsOf(entry, steps),
  }));
}
