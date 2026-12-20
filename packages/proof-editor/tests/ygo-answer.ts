/**
 * A model of how ygo cuts a state answer into messages (`crdt.SplitStateAsUpdateV1`,
 * `sync.EncodeSyncStep2Split`), and the V1 update layout its messages and other hand-built
 * updates are written in.
 */

import * as Y from "yjs";

export type Struct = Y.Item | Y.GC | Y.Skip;

/** The bytes ygo cuts a state answer's messages to: its 64 KiB frame (`stateFrameBytes`). */
const ANSWER_MESSAGE_BYTES = 64 * 1024;
/** What ygo's splitter counts for a message's two counts, and for one count inside it. */
const SPLIT_HEADER_BYTES = 10;
const SPLIT_COUNT_BYTES = 5;

type Range = { clock: number; len: number };

/**
 * The state answer `state`, which `server` encoded for `page`, cut as ygo cuts it
 * (`crdt.SplitStateAsUpdateV1`, `sync.EncodeSyncStep2Split`) into Updates of at most `maxBytes`,
 * then the SyncStep2 that ends the series. The structs the server holds go out client by client,
 * highest first, in passes, each struct once the page holds what it names, a text cut where it
 * does not fit; a client's deletes ride with its structs, up to the clock they reach. The
 * SyncStep2 carries the structs the server parks, any no pass could place, and every delete
 * left, which no answer here fills a message with.
 */
export function cutAsYgo(
  server: Y.Doc,
  state: Uint8Array,
  page: Y.Doc,
  maxBytes = ANSWER_MESSAGE_BYTES
): Uint8Array[] {
  const { structs, ds } = Y.decodeUpdate(state);
  const held = new Map<number, Struct[]>();
  const parked = new Map<number, Struct[]>();
  for (const struct of structs) {
    const { client, clock } = struct.id;
    const into = clock < Y.getState(server.store, client) ? held : parked;
    const group = into.get(client);
    if (group !== undefined) group.push(struct);
    else if (!(struct instanceof Y.Skip)) into.set(client, [struct]);
  }
  const left = new Map([...ds.clients].map(([client, ranges]) => [client, [...ranges]]));
  const messages: Uint8Array[] = [];
  let groups = new Map<number, Struct[]>();
  let deletes = new Map<number, Range[]>();
  let bytes = SPLIT_HEADER_BYTES;
  const flush = () => {
    if (groups.size === 0 && deletes.size === 0) return;
    messages.push(encodeUpdate(groups, deletes));
    groups = new Map();
    deletes = new Map();
    bytes = SPLIT_HEADER_BYTES;
  };
  const holds = new Map<number, number>();
  const holding = (client: number) => holds.get(client) ?? Y.getState(page.store, client);
  const ready = (struct: Struct) =>
    !(struct instanceof Y.Item) ||
    [struct.origin, struct.rightOrigin, struct.parent].every(
      (id) =>
        !(id instanceof Y.ID) || id.client === struct.id.client || id.clock < holding(id.client)
    );
  const cost = (struct: Struct) => {
    const encoder = new Y.UpdateEncoderV1();
    struct.write(encoder, 0);
    const { client, clock } = struct.id;
    const header = groups.has(client)
      ? 0
      : SPLIT_COUNT_BYTES + varUintLength(client) + varUintLength(clock);
    return encoder.toUint8Array().length + header;
  };
  const takeDeletes = (client: number) => {
    const ranges = left.get(client) ?? [];
    while (ranges.length > 0 && ranges[0].clock < holding(client)) {
      const { clock, len } = ranges[0];
      const taken = Math.min(clock + len, holding(client)) - clock;
      const header = deletes.has(client) ? 0 : SPLIT_COUNT_BYTES + varUintLength(client);
      const size = header + varUintLength(clock) + varUintLength(taken);
      if (bytes + size > maxBytes && (groups.size > 0 || deletes.size > 0)) break;
      bytes += size;
      deletes.set(client, [...(deletes.get(client) ?? []), { clock, len: taken }]);
      if (taken < len) ranges[0] = { clock: clock + taken, len: len - taken };
      else ranges.shift();
    }
  };
  const place = (struct: Struct) => {
    for (let rest: Struct | undefined = struct; rest !== undefined; ) {
      let piece = rest;
      rest = undefined;
      if (bytes + cost(piece) > maxBytes) {
        flush();
        if (bytes + cost(piece) > maxBytes && piece instanceof Y.Item) {
          [piece, rest] = cutText(piece, (part) => bytes + cost(part) <= maxBytes);
        }
      }
      const { client, clock } = piece.id;
      bytes += cost(piece);
      groups.set(client, [...(groups.get(client) ?? []), piece]);
      holds.set(client, clock + piece.length);
      takeDeletes(client);
    }
  };
  const queues = [...held].sort(([a], [b]) => b - a).map(([, group]) => group);
  for (let placed = true; placed; ) {
    placed = false;
    for (const queue of queues) {
      while (queue.length > 0 && ready(queue[0])) {
        place(queue.shift() as Struct);
        placed = true;
      }
    }
  }
  flush();
  for (const queue of queues) {
    const [first] = queue;
    if (first !== undefined)
      parked.set(first.id.client, [...queue, ...(parked.get(first.id.client) ?? [])]);
  }
  messages.push(encodeUpdate(parked, new Map([...left].filter(([, ranges]) => ranges.length > 0))));
  return messages;
}

/**
 * `item`, a text, cut at the most characters for which `fits` holds, at least one, and never
 * inside a surrogate pair: the first part, and the rest, which names the first as its origin.
 */
function cutText(item: Y.Item, fits: (part: Y.Item) => boolean): [Y.Item, Y.Item | undefined] {
  const { content } = item;
  if (!(content instanceof Y.ContentString)) return [item, undefined];
  const { client, clock } = item.id;
  const part = (from: number, to: number) =>
    new Y.Item(
      Y.createID(client, clock + from),
      null,
      from === 0 ? item.origin : Y.createID(client, clock + from - 1),
      null,
      item.rightOrigin,
      item.parent,
      item.parentSub,
      new Y.ContentString(content.str.slice(from, to))
    );
  let low = 1;
  let high = content.str.length;
  while (low < high) {
    const middle = Math.ceil((low + high) / 2);
    if (fits(part(0, middle))) low = middle;
    else high = middle - 1;
  }
  const code = content.str.charCodeAt(low - 1);
  if (low > 1 && low < content.str.length && code >= 0xd800 && code <= 0xdbff) low -= 1;
  return low === content.str.length
    ? [item, undefined]
    : [part(0, low), part(low, content.str.length)];
}

/** How many bytes a VarUint of `value` takes. */
function varUintLength(value: number): number {
  let length = 1;
  for (let rest = value; rest > 0x7f; rest = Math.floor(rest / 0x80)) length += 1;
  return length;
}

/**
 * A V1 update of `groups`' structs, each client's from its first, then of `deletes`, clients in
 * descending order in both, as Yjs writes an update.
 */
export function encodeUpdate(
  groups: ReadonlyMap<number, readonly Struct[]>,
  deletes: ReadonlyMap<number, readonly { readonly clock: number; readonly len: number }[]>
): Uint8Array {
  const encoder = new Y.UpdateEncoderV1();
  const descending = (map: ReadonlyMap<number, unknown>) => [...map.keys()].sort((a, b) => b - a);
  encoder.writeLen(groups.size);
  for (const client of descending(groups)) {
    const group = groups.get(client) ?? [];
    encoder.writeLen(group.length);
    encoder.writeClient(client);
    encoder.writeLen(group[0].id.clock);
    for (const struct of group) struct.write(encoder, 0);
  }
  encoder.writeLen(deletes.size);
  for (const client of descending(deletes)) {
    const ranges = deletes.get(client) ?? [];
    encoder.resetDsCurVal();
    encoder.writeLen(client);
    encoder.writeLen(ranges.length);
    for (const { clock, len } of ranges) {
      encoder.writeDsClock(clock);
      encoder.writeDsLen(len);
    }
  }
  return encoder.toUint8Array();
}
