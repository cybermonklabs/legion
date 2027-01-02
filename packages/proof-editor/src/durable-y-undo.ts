import * as Y from "yjs";
import { createProofDoc } from "./proof-doc";

type UndoItem = Y.UndoManager["undoStack"][number];
type DeleteSet = UndoItem["insertions"];

export interface HistoryId {
  client: number;
  clock: number;
}

export interface HistoryRange extends HistoryId {
  length: number;
}

export interface HistoryTranslation {
  source: HistoryRange;
  target: HistoryId | null;
}

export interface PreparedUndo {
  update: Uint8Array;
  redone: readonly HistoryTranslation[];
}

export type TranslateUndoRange = (
  range: HistoryRange,
  purpose: "insertion" | "caret"
) => readonly HistoryTranslation[];

export function changesOver(
  range: HistoryRange,
  changes: readonly HistoryTranslation[]
): HistoryTranslation[] {
  const translated: HistoryTranslation[] = [];
  const end = range.clock + range.length;
  for (const { source, target } of changes) {
    if (source.client !== range.client) continue;
    const clock = Math.max(range.clock, source.clock);
    const length = Math.min(end, source.clock + source.length) - clock;
    if (length <= 0) continue;
    translated.push({
      source: { client: range.client, clock, length },
      target: target && { client: target.client, clock: target.clock + clock - source.clock },
    });
  }
  return translated;
}

export function historyRanges(set: DeleteSet): HistoryRange[] {
  return [...set.clients].flatMap(([client, runs]) =>
    runs.map(({ clock, len }) => ({ client, clock, length: len }))
  );
}

export function undoDeleteSet(ranges: readonly HistoryRange[]): DeleteSet {
  const set = Y.createDeleteSet();
  for (const { client, clock, length } of ranges) {
    const intervals = set.clients.get(client) ?? [];
    intervals.push({ clock, len: length });
    set.clients.set(client, intervals);
  }
  return Y.mergeDeleteSets([set]);
}

export function translateRanges(
  ranges: readonly HistoryRange[],
  translate: ((range: HistoryRange) => readonly HistoryTranslation[]) | undefined
): HistoryRange[] {
  if (translate === undefined) return [...ranges];
  return ranges.flatMap((range) => {
    const changes = [...translate(range)].sort((a, b) => a.source.clock - b.source.clock);
    const translated: HistoryRange[] = [];
    let clock = range.clock;
    const end = range.clock + range.length;
    for (const { source, target } of changes) {
      const stop = source.clock + source.length;
      if (
        source.client !== range.client ||
        source.length < 1 ||
        source.clock < clock ||
        stop > end
      ) {
        throw new Error("Invalid Undo item correspondence");
      }
      if (source.clock > clock) translated.push({ ...range, clock, length: source.clock - clock });
      if (target !== null) translated.push({ ...target, length: source.length });
      clock = stop;
    }
    if (clock < end) translated.push({ ...range, clock, length: end - clock });
    return translated;
  });
}

function structsIn(doc: Y.Doc, range: HistoryRange) {
  const structs = doc.store.clients.get(range.client);
  const end = range.clock + range.length;
  if (structs === undefined || Y.getState(doc.store, range.client) < end) return undefined;
  const start = Y.findIndexSS(structs, range.clock);
  return structs.slice(start, Y.findIndexSS(structs, end - 1) + 1);
}

export function redoneRanges(doc: Y.Doc, ranges: readonly HistoryRange[]): HistoryRange[] {
  const resolved: HistoryRange[] = [];
  for (const range of ranges) {
    const end = range.clock + range.length;
    for (let clock = range.clock; clock < end; ) {
      let length = end - clock;
      let id: HistoryId = { client: range.client, clock };
      for (;;) {
        const structs = doc.store.clients.get(id.client);
        if (structs === undefined || Y.getState(doc.store, id.client) <= id.clock) break;
        const struct = structs[Y.findIndexSS(structs, id.clock)];
        const offset = id.clock - struct.id.clock;
        length = Math.min(length, struct.length - offset);
        if (!(struct instanceof Y.Item) || struct.redone === null) break;
        id = { client: struct.redone.client, clock: struct.redone.clock + offset };
      }
      resolved.push({ ...id, length });
      clock += length;
    }
  }
  return resolved;
}

export function currentHistoryRanges(
  doc: Y.Doc,
  input: readonly HistoryRange[],
  local: readonly (readonly HistoryTranslation[])[]
): HistoryRange[] {
  let ranges = redoneRanges(doc, input);
  for (const changes of local) {
    ranges = translateRanges(ranges, (range) => changesOver(range, changes));
  }
  return redoneRanges(doc, ranges);
}

export function undoTargetState(
  fragment: Y.XmlFragment,
  item: UndoItem,
  translate: TranslateUndoRange | undefined
): "local" | "detached" | "missing" {
  const doc = fragment.doc;
  if (doc === null) return "missing";
  const insertions = translateRanges(
    historyRanges(item.insertions),
    translate && ((range) => translate(range, "caret"))
  );
  const targets = [...redoneRanges(doc, insertions), ...historyRanges(item.deletions)];
  for (const range of targets) {
    if (Y.getState(doc.store, range.client) < range.clock + range.length) return "missing";
  }
  const attached = targets.every((range) =>
    structsIn(doc, range)?.every((struct) => {
      if (!(struct instanceof Y.Item)) return false;
      let parent = struct.parent;
      while (parent instanceof Y.AbstractType && parent !== fragment) {
        let owner = parent._item;
        if (owner === null) return true;
        while (owner.redone !== null) {
          const redone: Y.AbstractStruct | undefined = structsIn(doc, {
            ...owner.redone,
            length: 1,
          })?.[0];
          if (!(redone instanceof Y.Item)) return false;
          owner = redone;
        }
        if (owner.deleted && !Y.isDeleted(item.deletions, owner.id)) return false;
        parent = owner.parent;
      }
      return parent === fragment;
    })
  );
  return attached ? "local" : "detached";
}

export function rebaseCaretPosition(
  doc: Y.Doc,
  place: Y.RelativePosition | null,
  local: readonly (readonly HistoryTranslation[])[],
  translate: TranslateUndoRange | undefined
): Y.RelativePosition | null {
  if (place === null) return null;
  const rebase = (id: HistoryId | null) => {
    if (id === null) return null;
    const ranges = currentHistoryRanges(doc, [{ ...id, length: 1 }], local);
    const moved = translateRanges(ranges, translate && ((range) => translate(range, "caret")));
    const [target] = currentHistoryRanges(doc, moved, local);
    return target === undefined ? null : Y.createID(target.client, target.clock);
  };
  const type = rebase(place.type);
  const item = rebase(place.item);
  if (
    (place.item !== null && item === null) ||
    (item === null && type === null && place.tname === null)
  ) {
    return null;
  }
  return new Y.RelativePosition(type, place.tname, item, place.assoc);
}

function privateUndoDoc(doc: Y.Doc, archive: Uint8Array): Y.Doc | undefined {
  const current = Y.snapshot(doc);
  if (!Y.snapshotContainsUpdate(current, archive)) return undefined;
  const scratch = createProofDoc({ gc: false });
  try {
    Y.applyUpdate(scratch, archive);
    Y.applyUpdate(scratch, Y.encodeStateAsUpdate(doc));
    return scratch;
  } catch (error) {
    scratch.destroy();
    throw error;
  }
}

export function retainedDeletionSet(doc: Y.Doc, set: DeleteSet): DeleteSet {
  const retained: HistoryRange[] = [];
  for (const range of historyRanges(set)) {
    for (const struct of structsIn(doc, range) ?? []) {
      if (
        !(struct instanceof Y.Item) ||
        !struct.deleted ||
        struct.content instanceof Y.ContentDeleted
      ) {
        continue;
      }
      const clock = Math.max(range.clock, struct.id.clock);
      const end = Math.min(range.clock + range.length, struct.id.clock + struct.length);
      retained.push({ client: range.client, clock, length: end - clock });
    }
  }
  return undoDeleteSet(retained);
}

export class UndoDeletionArchive {
  private bytes: Uint8Array | undefined;
  private heldDeletions = Y.createDeleteSet();

  constructor(initial: Uint8Array | undefined) {
    this.bytes = initial;
    if (initial !== undefined) this.heldDeletions = Y.decodeUpdate(initial).ds;
  }

  capture(doc: Y.Doc, items: readonly UndoItem[]): Uint8Array | undefined {
    const deletions = Y.mergeDeleteSets(items.map((item) => item.deletions));
    if (deletions.clients.size === 0) {
      this.bytes = undefined;
      this.heldDeletions = Y.createDeleteSet();
    } else if (
      historyRanges(deletions).some(({ client, clock, length }) => {
        const runs = this.heldDeletions.clients.get(client);
        return !runs?.some(
          ({ clock: start, len }) => clock >= start && clock + length <= start + len
        );
      })
    ) {
      const scratch = this.bytes === undefined ? undefined : privateUndoDoc(doc, this.bytes);
      try {
        this.bytes = Y.encodeStateAsUpdate(scratch ?? doc);
        this.heldDeletions = Y.decodeUpdate(this.bytes).ds;
      } finally {
        scratch?.destroy();
      }
    }
    return this.bytes;
  }

  prepare(
    doc: Y.Doc,
    fragment: Y.XmlFragment,
    action: "undo" | "redo",
    item: UndoItem,
    deleteFilter: Y.UndoManager["deleteFilter"]
  ): PreparedUndo | undefined {
    const deletions = historyRanges(item.deletions);
    if (
      this.bytes === undefined ||
      Y.equalDeleteSets(item.deletions, retainedDeletionSet(doc, item.deletions))
    ) {
      return undefined;
    }
    const scratch = privateUndoDoc(doc, this.bytes);
    if (scratch === undefined) return undefined;
    try {
      scratch.clientID = doc.clientID;
      const root = Y.findRootTypeKey(fragment);
      const restored = scratch.getXmlFragment(root);
      const manager = new Y.UndoManager(restored, {
        deleteFilter,
      });
      const stack = action === "undo" ? manager.undoStack : manager.redoStack;
      stack.push({
        ...item,
        deletions: retainedDeletionSet(scratch, item.deletions),
        meta: new Map(),
      });
      let update: Uint8Array | undefined;
      scratch.on("update", (bytes: Uint8Array, origin: unknown) => {
        if (origin === manager) update = bytes;
      });
      if (manager[action]() === null || update === undefined) return undefined;
      const current = createProofDoc({ gc: false });
      try {
        const projected = current.getXmlFragment(root);
        Y.applyUpdate(current, Y.encodeStateAsUpdate(doc));
        Y.applyUpdate(current, update);
        if (
          !Y.snapshotContainsUpdate(Y.snapshot(current), update) ||
          projected.toJSON() !== restored.toJSON()
        ) {
          return undefined;
        }
      } finally {
        current.destroy();
      }
      const redone: HistoryTranslation[] = [];
      for (const range of deletions) {
        for (const struct of structsIn(scratch, range) ?? []) {
          if (!(struct instanceof Y.Item) || struct.redone === null) continue;
          const clock = Math.max(range.clock, struct.id.clock);
          const length =
            Math.min(range.clock + range.length, struct.id.clock + struct.length) - clock;
          const target = {
            client: struct.redone.client,
            clock: struct.redone.clock + clock - struct.id.clock,
          };
          redone.push({ source: { client: range.client, clock, length }, target });
        }
      }
      return { update, redone };
    } finally {
      scratch.destroy();
    }
  }
}

export function followPreparedUndo(
  tr: Y.Transaction,
  changes: readonly HistoryTranslation[]
): void {
  for (const { source, target } of changes) {
    const structs = tr.doc.store.clients.get(source.client);
    if (
      target === null ||
      structs === undefined ||
      Y.getState(tr.doc.store, source.client) < source.clock + source.length
    )
      continue;
    const end = source.clock + source.length;
    for (let clock = source.clock; clock < end; ) {
      const id = Y.createID(source.client, clock);
      const struct = structs[Y.findIndexSS(structs, clock)];
      if (!(struct instanceof Y.Item)) {
        clock = struct.id.clock + struct.length;
        continue;
      }
      const item = Y.getItemCleanStart(tr, id);
      if (clock + item.length > end) Y.getItemCleanStart(tr, Y.createID(source.client, end));
      item.redone = Y.createID(target.client, target.clock + clock - source.clock);
      clock += item.length;
    }
  }
}
