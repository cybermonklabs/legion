import type {
  HistoryId,
  HistoryRange,
  HistoryTranslation,
  TranslateUndoRange,
} from "./durable-y-undo";

export interface MoveUndoHistory {
  generation: string;
  deletes: number;
  translate: TranslateUndoRange;
}

function object(value: unknown): Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error("Invalid document move history");
  }
  return value as Record<string, unknown>;
}

function natural(value: unknown): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new Error("Invalid document move clock");
  }
  return value;
}

function idOf(value: unknown): HistoryId {
  const { client, clock } = object(value);
  return { client: natural(client), clock: natural(clock) };
}

function runOf(value: unknown): HistoryRange {
  const { start, length: size } = object(value);
  const id = idOf(start);
  const length = natural(size);
  if (length === 0 || !Number.isSafeInteger(id.clock + length)) {
    throw new Error("Invalid document move run");
  }
  return { ...id, length };
}

function readArray(value: unknown): readonly unknown[] {
  if (value === null) return [];
  if (!Array.isArray(value)) throw new Error("Invalid document move list");
  return value;
}

function characterLink(value: unknown): HistoryTranslation {
  const { source, destination } = object(value);
  const from = runOf(source);
  const { length, ...target } = runOf(destination);
  if (length !== from.length) throw new Error("The document move changed a character run's length");
  return { source: from, target };
}

function ownerLink(value: unknown): HistoryTranslation {
  const { source, destination } = object(value);
  return { source: { ...idOf(source), length: 1 }, target: idOf(destination) };
}

function indexOf(links: readonly HistoryTranslation[]) {
  const byClient = new Map<number, HistoryTranslation[]>();
  for (const link of links) {
    const client = link.source.client;
    const current = byClient.get(client);
    if (current === undefined) byClient.set(client, [link]);
    else current.push(link);
  }
  for (const ranges of byClient.values()) {
    ranges.sort((a, b) => a.source.clock - b.source.clock);
    let end = 0;
    for (const { source } of ranges) {
      if (source.clock < end)
        throw new Error("The document move history has overlapping source IDs");
      end = source.clock + source.length;
    }
  }
  return { byClient, size: links.length };
}

function lowerBound(links: readonly HistoryTranslation[], clock: number): number {
  let low = 0;
  let high = links.length;
  while (low < high) {
    const middle = Math.floor((low + high) / 2);
    const { source } = links[middle];
    if (source.clock + source.length <= clock) low = middle + 1;
    else high = middle;
  }
  return low;
}

interface TrackedRange {
  source: HistoryRange;
  target: HistoryId;
  hops: number;
}

function follow(range: HistoryRange, links: ReturnType<typeof indexOf>): HistoryTranslation[] {
  const result: HistoryTranslation[] = [];
  const pending: TrackedRange[] = [{ source: range, target: range, hops: 0 }];
  for (let current = pending.pop(); current !== undefined; current = pending.pop()) {
    const { source, target, hops } = current;
    if (hops > links.size) throw new Error("The document move history contains a cycle");
    const at = links.byClient.get(target.client) ?? [];
    const end = target.clock + source.length;
    let clock = target.clock;
    const subrange = (from: number, to: number): HistoryRange => ({
      client: source.client,
      clock: source.clock + from - target.clock,
      length: to - from,
    });
    for (let index = lowerBound(at, clock); index < at.length; index++) {
      const link = at[index];
      if (link.source.clock >= end) break;
      const begin = Math.max(clock, link.source.clock);
      const stop = Math.min(end, link.source.clock + link.source.length);
      if (hops > 0 && clock < begin) {
        result.push({ source: subrange(clock, begin), target: { client: target.client, clock } });
      }
      if (link.target === null) {
        result.push({ source: subrange(begin, stop), target: null });
      } else {
        pending.push({
          source: subrange(begin, stop),
          target: {
            client: link.target.client,
            clock: link.target.clock + begin - link.source.clock,
          },
          hops: hops + 1,
        });
      }
      clock = stop;
    }
    if (hops > 0 && clock < end) {
      result.push({ source: subrange(clock, end), target: { client: target.client, clock } });
    }
  }
  return result.sort((a, b) => a.source.clock - b.source.clock);
}

export function readMoveUndoHistory(payload: string): MoveUndoHistory | undefined {
  const envelope = object(JSON.parse(payload));
  if (envelope.unavailable === true) return undefined;
  const { generation, deletes } = envelope;
  if (typeof generation !== "string" || !/^(0|[1-9]\d*)$/.test(generation)) {
    throw new Error("Invalid document move generation");
  }
  const characters = readArray(envelope.characters).map(characterLink);
  const insertions = indexOf(characters);
  const carets = indexOf([
    ...characters,
    ...readArray(envelope.elements).map(ownerLink),
    ...readArray(envelope.slots).map(ownerLink),
    ...readArray(envelope.closed).map((id) => ({
      source: { ...idOf(id), length: 1 },
      target: null,
    })),
  ]);
  return {
    generation,
    deletes: natural(deletes),
    translate: (range, purpose) => follow(range, purpose === "caret" ? carets : insertions),
  };
}
