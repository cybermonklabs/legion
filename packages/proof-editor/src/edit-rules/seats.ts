import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { BlockPath, Where } from "./messages.js";

export interface Seats {
  readonly at: readonly number[];
  readonly was: readonly (number | undefined)[];
  readonly count: number | undefined;
  readonly inside: ReadonlyMap<number, Seats>;
}

export interface NodeChange<Item = ProseMirrorNode> {
  readonly from: number;
  readonly to: number;
  readonly nodes: readonly Item[];
}

export interface PlacedNodes {
  readonly where: Where;
  readonly nodes: readonly ProseMirrorNode[];
}

export class Gap extends Error {
  readonly block: number | undefined;

  constructor(block: number | undefined) {
    super("the blocks beside a change were not given");
    this.block = block;
  }
}

function seatsOf(holder: ProseMirrorNode): Seats {
  const at = Array.from({ length: holder.childCount }, (_, index) => index);
  return { at, was: at, count: holder.childCount, inside: new Map() };
}

function keptInOrder(indexes: readonly (number | undefined)[]): ReadonlySet<number> {
  const ends: number[] = [];
  const before: (number | undefined)[] = [];
  for (const [position, index] of indexes.entries()) {
    if (index === undefined) continue;
    let low = 0;
    let high = ends.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if ((indexes[ends[middle]] as number) < index) low = middle + 1;
      else high = middle;
    }
    before[position] = ends[low - 1];
    ends[low] = position;
  }
  const kept = new Set<number>();
  for (let position = ends.at(-1); position !== undefined; position = before[position]) {
    kept.add(position);
  }
  return kept;
}

export function changesBetween<Item>(
  before: readonly Item[],
  after: readonly Item[]
): readonly NodeChange<Item>[] {
  let start = 0;
  while (start < before.length && start < after.length && before[start] === after[start]) start++;
  let end = before.length;
  let afterEnd = after.length;
  while (end > start && afterEnd > start && before[end - 1] === after[afterEnd - 1]) {
    end--;
    afterEnd--;
  }
  const indexes = new Map<Item, number>();
  for (let index = start; index < end; index++) indexes.set(before[index], index);
  const middle = after.slice(start, afterEnd);
  const found = middle.map((node) => indexes.get(node));
  const kept = keptInOrder(found);
  const changes: NodeChange<Item>[] = [];
  let from = start;
  let nodes: Item[] = [];
  const close = (to: number) => {
    if (to > from || nodes.length > 0) changes.push({ from, to, nodes });
    nodes = [];
  };
  for (const [position, node] of middle.entries()) {
    if (!kept.has(position)) {
      nodes.push(node);
      continue;
    }
    const index = found[position] as number;
    close(index);
    from = index + 1;
  }
  close(end);
  return changes;
}

function changedInside(before: ProseMirrorNode, after: ProseMirrorNode): boolean {
  return !before.isTextblock && !before.isLeaf && before.sameMarkup(after);
}

function apart({ from, to, nodes }: NodeChange, { at }: Seats): readonly NodeChange[] | undefined {
  if (at[to - 1] - at[from] === to - 1 - from) return [{ from, to, nodes }];
  if (nodes.length !== 0 && nodes.length !== to - from) return undefined;
  return Array.from({ length: to - from }, (_, index) => ({
    from: from + index,
    to: from + index + 1,
    nodes: nodes.slice(index, index + 1),
  }));
}

export function givenThrough(
  holder: ProseMirrorNode,
  { at, count, inside }: Seats,
  from: number,
  to: number
): boolean {
  if (from < 0 && at[0] !== 0) return false;
  if (to > holder.content.size && at[at.length - 1] + 1 !== count) return false;
  let end = 0;
  let before: number | undefined;
  return holder.children.every((child, index) => {
    const start = end;
    end += child.nodeSize;
    if (start >= to || end <= from) return true;
    const follows = before === undefined || at[index] === before + 1;
    before = at[index];
    const held = inside.get(index);
    const own = start + 1;
    return follows && (held === undefined || givenThrough(child, held, from - own, to - own));
  });
}

function inEachSeat(
  { children }: ProseMirrorNode,
  { at, count = 0 }: Seats,
  notGiven: readonly number[]
): readonly (ProseMirrorNode | number)[] {
  let given = 0;
  return Array.from({ length: count }, (_, seat) =>
    at[given] === seat ? children[given++] : notGiven[seat - given]
  );
}

export function replacedBlocks(
  [start, startSeats]: readonly [ProseMirrorNode, Seats],
  [doc, seats]: readonly [ProseMirrorNode, Seats]
): readonly PlacedNodes[] {
  const given = new Set(startSeats.at);
  const notGiven = Array.from({ length: startSeats.count ?? 0 }, (_, seat) => seat).filter(
    (seat) => !given.has(seat)
  );
  const before = inEachSeat(start, startSeats, notGiven);
  const after = inEachSeat(doc, seats, notGiven);
  return changesBetween(before, after).map(({ from, to, nodes }) => ({
    where: { is: "blocks", from, to },
    nodes: nodes.filter((node) => typeof node !== "number"),
  }));
}

function plus(index: number | undefined, distance: number): number | undefined {
  return index === undefined ? undefined : index + distance;
}

interface Within {
  readonly path: readonly number[];
  readonly block: number | undefined;
}

interface Comparison {
  readonly seats?: Seats;
  readonly within?: Within;
}

function seatOfInsertion(at: number, seats: Seats, within: Within | undefined): number {
  const after = at === 0 ? 0 : seats.at[at - 1] + 1;
  const before = at === seats.at.length ? seats.count : seats.at[at];
  if (before === after) return after;
  if (within !== undefined) throw new Gap(within.block);
  throw new Gap(at === 0 ? plus(seats.was[at], -1) : plus(seats.was[at - 1], 1));
}

export function movedSeats(
  before: ProseMirrorNode,
  after: ProseMirrorNode,
  { seats = seatsOf(before), within }: Comparison = {}
): { readonly puts: readonly PlacedNodes[]; readonly seats: Seats } {
  const path = within?.path ?? [];
  const puts: PlacedNodes[] = [];
  const at: number[] = [];
  const was: (number | undefined)[] = [];
  const inside = new Map<number, Seats>();
  let moved = 0;
  let next = 0;
  const keepTo = (end: number) => {
    for (; next < end; next++) {
      const own = seats.inside.get(next);
      if (own !== undefined) inside.set(at.length, own);
      at.push(seats.at[next] + moved);
      was.push(seats.was[next]);
    }
  };
  const where = (from: number, to: number): Where =>
    path.length === 0
      ? { is: "blocks", from, to }
      : { is: "children", of: path as unknown as BlockPath, from, to };
  for (const change of changesBetween(before.children, after.children)) {
    keepTo(change.from);
    if (change.from === change.to) {
      const from = seatOfInsertion(change.from, seats, within);
      for (const index of change.nodes.keys()) {
        at.push(from + moved + index);
        was.push(undefined);
      }
      puts.push({ where: where(from, from), nodes: change.nodes });
      moved += change.nodes.length;
      continue;
    }
    const parts = apart(change, seats);
    if (parts === undefined) {
      throw new Gap(within === undefined ? plus(seats.was[change.from], 1) : within.block);
    }
    for (const { from, to, nodes } of parts) {
      const seat = seats.at[from];
      const inPlace = to - from === 1 && nodes.length === 1;
      if (inPlace && changedInside(before.child(from), nodes[0])) {
        const held = seats.inside.get(from);
        const block = within === undefined ? seats.was[from] : within.block;
        const own = movedSeats(before.child(from), nodes[0], {
          seats: held,
          within: { path: [...path, seat], block },
        });
        puts.push(...own.puts);
        if (held !== undefined) inside.set(at.length, own.seats);
        at.push(seat + moved);
        was.push(seats.was[from]);
      } else {
        puts.push({ where: where(seat, seat + to - from), nodes });
        for (const index of nodes.keys()) {
          at.push(seat + moved + index);
          was.push(nodes.length === to - from ? seats.was[from + index] : undefined);
        }
        moved += nodes.length - (to - from);
      }
    }
    next = change.to;
  }
  keepTo(seats.at.length);
  const count = seats.count === undefined ? undefined : seats.count + moved;
  return { puts, seats: { at, was, count, inside } };
}
