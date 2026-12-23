import * as Y from "yjs";

import type { KeptRow, PendingKey } from "./pending-edits";

export interface KeptEntry {
  keys: PendingKey[];
  from: number;
  to: number;
  runs: string[];
}

export interface KeptTextSteps {
  count: number;
}

interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  clock: number;
  character: string | undefined;
  row: number;
}

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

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

function timeRange(rows: readonly KeptRow[]): { from: number; to: number } {
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  for (const row of rows) {
    from = Math.min(from, row.at);
    to = Math.max(to, row.at);
  }
  return { from, to };
}

export function keptEntries(rows: readonly KeptRow[], steps?: KeptTextSteps): KeptEntry[] {
  return entriesOf(rows).map((entry) => ({
    ...timeRange(entry),
    keys: entry.map((row) => row.key),
    runs: runsOf(entry, steps),
  }));
}
