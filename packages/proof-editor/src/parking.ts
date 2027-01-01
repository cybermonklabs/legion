import * as Y from "yjs";

function covers(
  ranges: readonly { clock: number; len: number }[],
  clock: number,
  len: number
): boolean {
  let cursor = clock;
  const end = clock + len;
  for (const range of ranges) {
    if (range.clock > cursor) {
      return false;
    }
    cursor = Math.max(cursor, range.clock + range.len);
    if (cursor >= end) {
      return true;
    }
  }
  return false;
}

export function documentContainsSnapshot(doc: Y.Doc, encoded: string): boolean {
  const wanted = Y.decodeSnapshot(Uint8Array.from(atob(encoded), (byte) => byte.charCodeAt(0)));
  const live = Y.snapshot(doc);
  for (const [client, clock] of wanted.sv) {
    if ((live.sv.get(client) ?? 0) < clock) return false;
  }
  for (const [client, ranges] of wanted.ds.clients) {
    const held = live.ds.clients.get(client) ?? [];
    let index = 0;
    for (const range of ranges) {
      while (index < held.length) {
        const entry = held[index];
        if (entry === undefined || entry.clock + entry.len > range.clock) break;
        index += 1;
      }
      const entry = held[index];
      if (
        entry === undefined ||
        entry.clock > range.clock ||
        entry.clock + entry.len < range.clock + range.len
      ) {
        return false;
      }
    }
  }
  return true;
}

function addsPendingDeletes(before: Uint8Array | null, after: Uint8Array | null): boolean {
  if (after === null) {
    return false;
  }
  if (before === null) {
    return true;
  }
  const beforeDeletes = Y.decodeUpdateV2(before).ds.clients;
  const afterDeletes = Y.decodeUpdateV2(after).ds.clients;
  for (const [client, afterRanges] of afterDeletes) {
    const beforeRanges = beforeDeletes.get(client) ?? [];
    for (const range of afterRanges) {
      if (!covers(beforeRanges, range.clock, range.len)) {
        return true;
      }
    }
  }
  return false;
}

export function scratchOf(doc: Y.Doc): Y.Doc {
  const scratch = new Y.Doc();
  Y.applyUpdate(scratch, Y.encodeStateAsUpdate(doc));
  return scratch;
}

export function addsParking(scratch: Y.Doc, update: Uint8Array): boolean {
  const beforeMissing = new Set(scratch.store.pendingStructs?.missing.keys() ?? []);
  const beforeDeletes = scratch.store.pendingDs;

  Y.applyUpdate(scratch, update);

  const afterMissing = scratch.store.pendingStructs?.missing;
  const addsMissingClient = [...(afterMissing?.keys() ?? [])].some(
    (client) => !beforeMissing.has(client)
  );
  return addsMissingClient || addsPendingDeletes(beforeDeletes, scratch.store.pendingDs);
}

export function documentClients(doc: Y.Doc): ReadonlySet<number> {
  return new Set([...doc.store.clients.keys()].filter((client) => client !== doc.clientID));
}

export function ofAnotherHistory(held: ReadonlySet<number>, copy: Uint8Array): boolean {
  if (held.size === 0) return false;
  const clients = [...Y.parseUpdateMeta(copy).to.keys()];
  return clients.length > 0 && clients.every((client) => !held.has(client));
}
