import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { createEncoder, toUint8Array, writeUint8Array, writeVarUint8Array } from "lib0/encoding";
import { ySyncPluginKey } from "y-prosemirror";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import {
  memoryPendingEdits,
  type PendingEdits,
  type PendingKey,
  type RestoredEdit,
} from "./pending-edits";
import { FRAGMENT_NAME, MARKS_MAP_NAME } from "./roots";
import { changesOnlyDerived, readField } from "./sync-wire";

export interface PendingState {
  /** Rows this document holds across every tab in this browser. */
  count: number;
  /** This admission cannot send the rows it holds. */
  readOnly: boolean;
  /** When the oldest dropped row was saved before a document rebuild. */
  rebuiltAt: number | undefined;
  /** Whether this browser has an IndexedDB store for these edits. */
  stored: boolean;
  /** When the oldest of those rows, the edit that has waited longest for the server, was
   * recorded, in milliseconds since the epoch. Absent while no row is held or stored. */
  oldestAt?: number;
}

/**
 * What the pending store dropped when the server refused an update. `dropped` counts the person's
 * edits that were not saved; `changed` is true whenever the store's rows changed, including when
 * the refusal only trimmed a recovery row, so the host knows a fresh admission will not meet the
 * same refusal again.
 */
export interface RefusalOutcome {
  changed: boolean;
  dropped: number;
}

/** What `refused` answers when it dropped nothing and the store did not change. */
export const NOTHING_DROPPED: Readonly<RefusalOutcome> = Object.freeze({
  changed: false,
  dropped: 0,
});

export interface PendingSync {
  /** Starts a fresh acknowledgement sequence for a newly opened socket. */
  socketOpened(): void;
  /** Counts a SyncStep2 or Update frame that actually reached the socket. */
  frameWritten(frame: Uint8Array): void;
  /**
   * What the socket is to carry of `frame`, a frame the provider is about to write, or undefined
   * for none. While this page holds an unanswered edit, the editor's repair of the document is
   * kept off the socket: its Update is dropped, and a SyncStep2 is written again without its
   * deletions. A refusal of that edit, or of what it builds on, would otherwise leave the server
   * the repair's deletion of the block that edit broke, a person's content among it. Once every
   * edit that was unanswered when a repair was made has been answered, it goes out with the repairs
   * released at the same time, in one Update (`PendingSyncOptions.send`), whether or not an edit
   * made after it is still unanswered; after a refusal it never does. Every other frame goes as it is.
   */
  filterOutgoing(frame: Uint8Array): Uint8Array | undefined;
  /** Pairs an incoming SyncStatus frame with the next counted sent frame. */
  frameReceived(frame: Uint8Array): Promise<void>;
  /**
   * Takes the current socket's admission as it authenticates: whether it is read-only decides from
   * then on whether a local update is a person's edit to store. Restoring and pruning the stored
   * rows wait for `synced`.
   */
  authenticated(readOnly: boolean): void;
  /**
   * Takes the current socket's admission once that socket has both synced and authenticated. The
   * first, and each later one whose read-only flag differs from the last one taken, decides what
   * the stored rows need: a writable admission restores them, judging each against this document,
   * so a row that builds on what the server took meanwhile applies; a read-only one restores none
   * and drops the rows that change nothing.
   */
  synced(): Promise<void>;
  /**
   * Whether Yjs may collect what the transaction it is cleaning up deleted: the document's
   * `gcFilter`. Not for a transaction this sync keeps unanswered (a person's edit, an update held
   * in memory) or one a restore applies: a refusal of it, or of what it builds on, takes its
   * deletions back in the recovery row, which needs the deleted content. The server's answer 1
   * to it releases that content. Nor for the editor's repair while an edit is unanswered
   * (`filterOutgoing`), which the recovery row leaves out: it is released, and sent, once every
   * edit that was unanswered when it was made has been answered.
   */
  mayCollect(): boolean;
  /**
   * Takes the current socket's refusal message: for each Yjs client it names, the smallest clock
   * of the update the server refused.
   */
  refusalSeen(seed: ReadonlyMap<number, number> | undefined): void;
  /**
   * Handles the server's close of the current socket for a refused update. From the call on, no
   * local update is recorded. With a refusal message on this socket, it drops the rows that hold
   * refused content or depend on it, in memory and in the store, and stores in the same
   * transaction a recovery row: this document without that content, so the next admission keeps
   * what the kept rows build on. It settles once that transaction has committed, with how many of
   * the person's rows it dropped and whether the store changed at all.
   */
  refused(): Promise<RefusalOutcome>;
  /**
   * Handles the server's close of the current socket for history a rebuild replaced: drops the
   * restored row that the last SyncStatus(0) answered, as a row saved before that rebuild.
   */
  rebuilt(): Promise<void>;
  destroy(): void;
}

interface RecordedUpdate {
  ordinal: number;
  seq: number | undefined;
  update: Uint8Array;
  written: Promise<void>;
}

/**
 * A stored row of another client or an earlier page that this document restored, kept in the
 * store until the server takes what was sent of it: the row's own bytes for an ordinary row, the
 * diff its application emitted for a recovery row.
 */
interface RestoredRow {
  at: number;
  key: PendingKey;
  /** The ordinal it was applied at: a SyncStep2 written after it carries it. */
  ordinal: number;
  recovery: boolean;
  sent: Uint8Array;
}

/**
 * The editor's repair kept off the socket, with `through`, the last ordinal given out when it was
 * made: every edit unanswered then holds that ordinal or a lower one, every later edit a higher
 * one. A held update keeps its ordinal when a person's edit records it.
 */
interface KeptRepair {
  through: number;
  update: Uint8Array;
}

type SentFrame = { kind: "update"; update: Uint8Array } | { kind: "step2"; through: number };

export interface PendingSyncOptions {
  /** The document's artifact, under which a browser that cannot open IndexedDB keeps its rows in
   *  memory. */
  artifactId: string;
  doc: Y.Doc;
  onChange(state: PendingState): void;
  /** Updates received from the provider must never be stored as local edits. */
  remoteOrigin: unknown;
  /** Sends `update` to the server in an Update frame of its own. A restored ordinary row is
   *  applied with `remoteOrigin`, so the provider sends nothing for it, and goes out through this
   *  as the bytes it was stored as. The editor's repairs kept off the socket while an edit was
   *  unanswered go out through this too, each once every edit that was unanswered when it was
   *  made has been answered. */
  send(update: Uint8Array): void;
  /** Opening IndexedDB must not delay constructing the provider. */
  store: Promise<PendingEdits | undefined>;
  /** The count of the document's deletes the connection carries, which the rows kept in memory,
   *  where `store` gives none, are held to as `store`'s rows are (`memoryPendingEdits`). */
  deleteCount?: number;
}

/** The origin a recovery row is applied with: an update of this page's to send, never to record. */
const RECOVERY = Symbol("recovery row");

function keyText(key: PendingKey): string {
  return `${key[1]}:${key[2]}`;
}

function equals(left: Uint8Array, right: Uint8Array): boolean {
  return left.length === right.length && left.every((byte, index) => byte === right[index]);
}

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

/** Whether applying an update added a parked delete that the live document did not already hold. */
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

/** A copy of `doc` to test restored rows on, so the live document never takes a row that parks. */
function scratchOf(doc: Y.Doc): Y.Doc {
  const scratch = new Y.Doc();
  Y.applyUpdate(scratch, Y.encodeStateAsUpdate(doc));
  return scratch;
}

/**
 * Applies a restored row to `scratch` and says whether it parked something the scratch did not
 * already park: a missing client, or a delete of items it does not hold, which is what a row typed
 * against a history the server rebuilt since does. yjs 13.6.32 exposes parked structs and deletes
 * only through these `StructStore` internals. `encodeStateAsUpdate` carries the live document's
 * own parked structs and deletes into the scratch, so only what the row adds counts.
 */
function addsParking(scratch: Y.Doc, update: Uint8Array): boolean {
  const beforeMissing = new Set(scratch.store.pendingStructs?.missing.keys() ?? []);
  const beforeDeletes = scratch.store.pendingDs;

  Y.applyUpdate(scratch, update);

  const afterMissing = scratch.store.pendingStructs?.missing;
  const addsMissingClient = [...(afterMissing?.keys() ?? [])].some(
    (client) => !beforeMissing.has(client)
  );
  return addsMissingClient || addsPendingDeletes(beforeDeletes, scratch.store.pendingDs);
}

/**
 * Whether a local transaction is the editor's repair of the document, not an edit. y-prosemirror
 * (1.3.7, `sync-plugin.js`) deletes an element or text it cannot build with the editor's schema
 * (`createNodeFromYElement`, `createTextNodesFromYText`): an element a newer build wrote, for one.
 * It makes that deletion in a transaction of its own whose origin is its sync plugin key. An edit
 * typed in the editor has the same origin, but its transaction always carries the `addToHistory`
 * meta, which the sync plugin's view update sets.
 */
function isEditorRepair(origin: unknown, transaction: Y.Transaction): boolean {
  return origin === ySyncPluginKey && !transaction.meta.has("addToHistory");
}

/** An object's entries ordered by key, so the order Yjs keeps them in does not count. */
function sortedEntries(record: Record<string, unknown>): [string, unknown][] {
  return Object.entries(record).sort(([left], [right]) => left.localeCompare(right));
}

/** One run of an `XmlText` delta: its text or embed, and the formats it carries. */
interface DeltaRun {
  insert: unknown;
  attributes?: Record<string, unknown>;
}

/**
 * The runs a reader sees of a text: adjacent text of the same formats is joined, so how Yjs
 * happens to split the same text into items does not count as a change.
 */
function readableRuns(delta: readonly DeltaRun[]): unknown[] {
  const runs: { text?: string; embed?: unknown; marks: [string, unknown][] }[] = [];
  for (const { insert, attributes } of delta) {
    const marks = sortedEntries(attributes ?? {});
    const last = runs.at(-1);
    if (typeof insert !== "string") {
      runs.push({ embed: readableValue(insert), marks });
    } else if (last?.text !== undefined && JSON.stringify(last.marks) === JSON.stringify(marks)) {
      last.text += insert;
    } else {
      runs.push({ text: insert, marks });
    }
  }
  return runs;
}

/** What a reader sees of one node of the editor's tree: its name, attributes and content. */
function readableNode(node: Y.XmlElement | Y.XmlText | Y.XmlHook): unknown {
  if (node instanceof Y.XmlText) {
    return ["text", sortedEntries(node.getAttributes()), readableRuns(node.toDelta())];
  }
  if (node instanceof Y.XmlElement) {
    return [node.nodeName, sortedEntries(node.getAttributes()), node.toArray().map(readableNode)];
  }
  return [node.hookName, sortedEntries(node.toJSON())];
}

/** What a reader sees of an embed: a node of the tree read as one, another type as JSON. */
function readableValue(value: unknown): unknown {
  if (value instanceof Y.XmlElement || value instanceof Y.XmlText || value instanceof Y.XmlHook) {
    return readableNode(value);
  }
  return value instanceof Y.AbstractType ? value.toJSON() : value;
}

/**
 * Everything a reader of `scratch` sees, as one string to compare: the editor's tree and the
 * margin records, the only two roots a Dispatch document holds. A root nobody has asked for by
 * its class yet - the editor's fragment before the editor exists - is a bare type that shows
 * nothing, so both are asked for by their class here. That defines them on the document it is
 * called on, so it is only ever called on a scratch copy, never on the live document the editor
 * binds. Only public reads are used: children, names, attributes, a text's delta with its
 * formats, and the margin records as JSON. Values are compared as JSON, so an object attribute is
 * compared by what it holds rather than printed as `[object Object]`.
 */
function readable(scratch: Y.Doc): string {
  return JSON.stringify([
    scratch.getXmlFragment(FRAGMENT_NAME).toArray().map(readableNode),
    sortedEntries(scratch.getMap(MARKS_MAP_NAME).toJSON()),
  ]);
}

/**
 * Whether one browser client's stored rows, applied in order to a copy of `doc`, park nothing and
 * leave what the copy shows as it was. Rows the document already holds do; so do rows whose only
 * change the editor of this load derived again. Rows that park never do, so a row typed against a
 * rebuilt history stays named. A copy that holds any root but the tree and the margin records,
 * before or after the rows, holds something the comparison cannot read, so its rows are kept
 * rather than risk dropping a person's unsent edit. Applying a row adds roots and never removes
 * one, so the roots after the rows cover those before.
 */
function changesNothing(doc: Y.Doc, updates: readonly Uint8Array[]): boolean {
  const scratch = scratchOf(doc);
  const before = readable(scratch);
  return (
    updates.every((update) => !addsParking(scratch, update)) &&
    [...scratch.share.keys()].every((name) => name === FRAGMENT_NAME || name === MARKS_MAP_NAME) &&
    readable(scratch) === before
  );
}

/**
 * Lets Yjs collect what `update` deleted, once the server answered it 1: no refusal can take
 * those deletions back now. Only the ranges the document's store holds are handed to Yjs, which
 * would fail on a range past a client's state.
 */
function releaseDeleted(doc: Y.Doc, update: Uint8Array): void {
  if (!doc.gc) {
    return;
  }
  const { ds } = Y.decodeUpdate(update);
  for (const [client, ranges] of ds.clients) {
    const state = Y.getState(doc.store, client);
    const held = ranges
      .filter((range) => range.clock < state)
      .map((range) => ({ clock: range.clock, len: Math.min(range.len, state - range.clock) }));
    if (held.length === 0) {
      ds.clients.delete(client);
    } else {
      ds.clients.set(client, held);
    }
  }
  Y.tryGc(ds, doc.store, () => true);
}

type ClockRange = { clock: number; len: number };

/** What is left of the sorted, merged `ranges` below `end` once `removed` is taken out. */
function rangesLeft(
  ranges: readonly ClockRange[],
  removed: readonly ClockRange[],
  end: number
): ClockRange[] {
  const cuts = [...removed].sort((left, right) => left.clock - right.clock);
  const left: ClockRange[] = [];
  for (const range of ranges) {
    let start = range.clock;
    const stop = Math.min(range.clock + range.len, end);
    for (const cut of cuts) {
      if (start >= stop) {
        break;
      }
      const cutEnd = cut.clock + cut.len;
      if (cutEnd <= start || cut.clock >= stop) {
        continue;
      }
      if (cut.clock > start) {
        left.push({ clock: start, len: cut.clock - start });
      }
      start = cutEnd;
    }
    if (start < stop) {
      left.push({ clock: start, len: stop - start });
    }
  }
  return left;
}

/** Adds each deletion of `clients`, a delete set's ranges by client, to `removed`. */
function addDeletions(
  removed: Map<number, ClockRange[]>,
  clients: ReadonlyMap<number, readonly ClockRange[]>
): void {
  for (const [client, ranges] of clients) {
    removed.set(client, [...(removed.get(client) ?? []), ...ranges]);
  }
}

/** Every deletion the editor's repairs `repairs` made, by client. */
function repairDeletions(repairs: readonly KeptRepair[]): Map<number, ClockRange[]> {
  const removed = new Map<number, ClockRange[]>();
  for (const repair of repairs) {
    addDeletions(removed, Y.decodeUpdate(repair.update).ds.clients);
  }
  return removed;
}

/**
 * `doc`, whose whole state is `state`, cut back to `cut`: a `gc: false` copy read as a snapshot at
 * the document's state vector, each client's clock lowered to its cut, with every deletion of the
 * document but those of `removed` applied again, and none past the cut. A `gc: false` result keeps
 * the content of what those deletions delete, as the document does.
 */
function cutBack(
  doc: Y.Doc,
  state: Uint8Array,
  cut: Map<number, number>,
  removed: ReadonlyMap<number, readonly ClockRange[]>,
  gc: boolean
): Y.Doc {
  const copy = new Y.Doc({ gc: false });
  Y.applyUpdate(copy, state);
  // Y.createDocFromSnapshot splits only Y.Item structs at a client's cut clock, never a Y.GC
  // struct that spans it, which would write refused clocks past the cut into the recovery row.
  for (const [client, cutClock] of cut) {
    if (cutClock === 0) {
      continue;
    }
    const structs = copy.store.clients.get(client);
    if (structs === undefined || structs.length === 0) {
      continue;
    }
    const index = Y.findIndexSS(structs, cutClock - 1);
    const struct = structs[index];
    if (struct instanceof Y.GC && struct.id.clock + struct.length > cutClock) {
      const keep = cutClock - struct.id.clock;
      const tail = new Y.GC(Y.createID(client, cutClock), struct.length - keep);
      struct.length = keep;
      structs.splice(index + 1, 0, tail);
    }
  }
  const recovered = Y.createDocFromSnapshot(
    copy,
    Y.createSnapshot(Y.createDeleteSet(), cut),
    new Y.Doc({ gc })
  );
  copy.destroy();
  // Reapply only deletions outside `removed`, split at both ends of each kept range. No deletion
  // beyond the cut is applied: it would park forever without the excluded content.
  recovered.transact((transaction) => {
    for (const [client, ranges] of Y.createDeleteSetFromStructStore(doc.store).clients) {
      for (const { clock, len } of rangesLeft(
        ranges,
        removed.get(client) ?? [],
        cut.get(client) ?? 0
      )) {
        const end = clock + len;
        Y.getItemCleanStart(transaction, Y.createID(client, clock));
        if (end < Y.getState(recovered.store, client)) {
          Y.getItemCleanStart(transaction, Y.createID(client, end));
        }
        const structs = recovered.store.clients.get(client);
        if (structs === undefined) {
          continue;
        }
        for (let index = Y.findIndexSS(structs, clock); index < structs.length; index += 1) {
          const item = structs[index];
          if (item.id.clock >= end) {
            break;
          }
          if (item instanceof Y.Item) {
            item.delete(transaction);
          }
        }
      }
    }
  });
  return recovered;
}

/**
 * What a refusal leaves of `doc` and of `units`, the updates of the pending rows. `seed` names, for
 * each refused Yjs client, the clock from which that client's structs are excluded: an ID is
 * excluded at or past its client's clock. Until nothing changes, a struct of the document or of a
 * unit whose origin, right origin or parent is excluded is excluded from its clock on, and so is
 * every later struct of its client, which continues that clock; and a unit that holds an excluded
 * struct, or deletes one, is tainted, and every struct it holds is excluded.
 *
 * The recovery row is `doc` cut back to the exclusion (`cutBack`), with every deletion of the
 * document applied again but the tainted units' and those of `repairs`, the editor's repairs this
 * page kept off the socket: the server never took them, and the recovery row must not delete for
 * everyone the block a refused row broke in this page's editor.
 */
function planRefusal(
  doc: Y.Doc,
  seed: ReadonlyMap<number, number>,
  repairs: readonly KeptRepair[],
  units: readonly Uint8Array[]
): { recovery: Uint8Array; tainted: boolean[] } {
  const from = new Map(seed);
  const excludes = (client: number, clock: number, length = 1): boolean => {
    const bound = from.get(client);
    return bound !== undefined && clock + length > bound;
  };
  const exclude = (client: number, clock: number): boolean => {
    const bound = from.get(client);
    if (bound !== undefined && bound <= clock) {
      return false;
    }
    from.set(client, clock);
    return true;
  };
  const buildsOnExcluded = (struct: Y.Item | Y.GC | Y.Skip): boolean =>
    struct instanceof Y.Item &&
    [struct.origin, struct.rightOrigin, struct.parent instanceof Y.ID ? struct.parent : null].some(
      (id) => id !== null && excludes(id.client, id.clock)
    );
  const state = Y.encodeStateAsUpdate(doc);
  const decoded = units.map((update) => Y.decodeUpdate(update));
  const structLists = [Y.decodeUpdate(state).structs, ...decoded.map((unit) => unit.structs)];
  const tainted = units.map(() => false);
  let changed = true;
  while (changed) {
    changed = false;
    for (const structs of structLists) {
      for (const struct of structs) {
        if (buildsOnExcluded(struct) && exclude(struct.id.client, struct.id.clock)) {
          changed = true;
        }
      }
    }
    decoded.forEach((unit, index) => {
      if (tainted[index]) {
        return;
      }
      const holdsExcluded = unit.structs.some(
        (struct) =>
          !(struct instanceof Y.Skip) && excludes(struct.id.client, struct.id.clock, struct.length)
      );
      const deletesExcluded = [...unit.ds.clients].some(([client, ranges]) =>
        ranges.some((range) => excludes(client, range.clock, range.len))
      );
      if (!holdsExcluded && !deletesExcluded) {
        return;
      }
      tainted[index] = true;
      changed = true;
      for (const struct of unit.structs) {
        if (!(struct instanceof Y.Skip)) {
          exclude(struct.id.client, struct.id.clock);
        }
      }
    });
  }

  const cut = new Map<number, number>();
  for (const [client, clock] of Y.decodeStateVector(Y.encodeStateVector(doc))) {
    cut.set(client, Math.min(clock, from.get(client) ?? clock));
  }
  const removed = repairDeletions(repairs);
  decoded.forEach((unit, index) => {
    if (tainted[index]) {
      addDeletions(removed, unit.ds.clients);
    }
  });
  const recovered = cutBack(doc, state, cut, removed, true);
  const recovery = Y.encodeStateAsUpdate(recovered);
  recovered.destroy();
  return { recovery, tainted };
}

/**
 * `update`, the payload of a SyncStep2 `doc` wrote, without the deletions of `repairs`: the same
 * structs, from the clock at which `update` starts each client's (the server's state vector,
 * which only the server's SyncStep1 named), read off a copy of `doc` that never took those
 * deletions (`cutBack` at the document's whole state).
 */
function withoutRepairs(
  doc: Y.Doc,
  update: Uint8Array,
  repairs: readonly KeptRepair[]
): Uint8Array {
  const starts = new Map<number, number>();
  for (const struct of Y.decodeUpdate(update).structs) {
    if (!(struct instanceof Y.Skip)) {
      const { client, clock } = struct.id;
      starts.set(client, Math.min(clock, starts.get(client) ?? clock));
    }
  }
  const whole = Y.decodeStateVector(Y.encodeStateVector(doc));
  const base = new Map<number, number>();
  for (const [client, clock] of whole) {
    base.set(client, starts.get(client) ?? clock);
  }
  const clean = cutBack(doc, Y.encodeStateAsUpdate(doc), whole, repairDeletions(repairs), false);
  const rewritten = Y.encodeStateAsUpdate(clean, Y.encodeStateVector(base));
  clean.destroy();
  return rewritten;
}

export function startPendingSync({
  artifactId,
  doc,
  onChange,
  remoteOrigin,
  send,
  store,
  deleteCount,
}: PendingSyncOptions): PendingSync {
  let destroyed = false;
  // Whether the current socket's admission is read-only, from its authentication on.
  let readOnly = false;
  // This tab's local updates that changed only what the editor derives, each with the ordinal it
  // was made at, kept in memory until the server acknowledges one. Counted or stored, one would
  // name an edit nobody made - a read-only admission refuses a heading-id stamp, and the stamp of a
  // reconnect's editor can come before its admission is known. Each is still a struct of this
  // tab's client, though, and every later update of the client continues its clock: a stored row
  // typed after one parks on a reload unless the server or the store holds it. So a person's edit
  // records the held updates first, in order.
  let derived: { ordinal: number; update: Uint8Array }[] = [];
  // Whether the stored rows were last restored for a writable admission (false) or pruned for a
  // read-only one (true); undefined before the first. A later admission with the same flag
  // changes nothing the stored rows need.
  let syncedReadOnly: boolean | undefined;
  let rebuiltAt: number | undefined;
  let lastState: PendingState | undefined;
  let nextOrdinal = 0;
  let reporting: Promise<void> | undefined;
  let reportAgain = false;
  // Whether the rows are kept in IndexedDB rather than in memory, once the store has opened.
  let durable = false;
  const persistedSeqByOrdinal = new Map<number, number>();
  // The newest row this tab has asked the store to hold, by the `seq` the store assigned it: a
  // report whose count was asked for while this grew holds a document without that row, and is
  // dropped rather than given (`report`).
  let recordedThrough = 0;
  let recorded: RecordedUpdate[] = [];
  let restoredRows: RestoredRow[] = [];
  let sent: SentFrame[] = [];
  // The current socket's refusal message, and the restored row its last SyncStatus(0) answered.
  let seed: ReadonlyMap<number, number> | undefined;
  let lastRefused: RestoredRow | undefined;
  // Set once the server has refused an update and closed the socket: this document records no
  // local update after it, since each would follow the refused one, and the host reads the
  // document again.
  let refusing = false;
  // Whether the transaction Yjs is cleaning up is one this sync keeps, and whether a restore is
  // applying rows (`mayCollect`).
  let keeping = false;
  let restoring = false;
  // The editor's repairs made while this page held an unanswered edit, kept in memory, never
  // stored and never counted, and kept off the socket (`filterOutgoing`) until every edit that was
  // unanswered when each was made has been answered, when it is sent (`releaseRepairs`).
  // `repairing` is set while Yjs emits a repair's own update: the provider's listener, registered
  // before this sync's, writes that update's frame before `onUpdate` keeps it.
  let repairs: KeptRepair[] = [];
  let repairing = false;

  const ready: Promise<PendingEdits> = store
    .catch((error: unknown) => {
      console.error("Could not open the browser's pending document edits", error);
      return undefined;
    })
    .then((edits) => {
      durable = edits !== undefined;
      return edits ?? memoryPendingEdits(artifactId, doc.clientID, deleteCount);
    });
  const report = (): Promise<void> => {
    if (reporting !== undefined) {
      reportAgain = true;
      return reporting;
    }
    reporting = (async () => {
      do {
        reportAgain = false;
        const edits = await ready;
        if (destroyed) {
          return;
        }
        // Read before the count is asked for, so what the count answers for is what the store
        // had been asked to hold when its transaction was created.
        const countedThrough = recordedThrough;
        const count = await edits.count();
        // A row this tab wrote while the count was in flight is a row the count did not hold:
        // IndexedDB runs transactions whose scopes overlap in the order they were created, so
        // this count reads a document that has yet to hold that row, and on a document with
        // nothing else pending it reads none pending. Whoever waits for this browser's edits to
        // reach the server (Dispatch's `features/doc/pending-waiter.ts`) would be answered by it
        // while the row it waits for is still being written, so there is no report to give here:
        // the row's own write asks for a fresh one as soon as it settles, whether the store takes
        // the row or refuses it (`record`).
        if (countedThrough !== recordedThrough) continue;
        const state: PendingState = {
          count,
          readOnly,
          rebuiltAt,
          stored: durable,
        };
        if (durable && count > 0) {
          const oldestAt = await edits.oldestAt();
          // A row written while this read was in flight is one the count above did not hold,
          // so this report yields to the one that row's write asks for, as above.
          if (countedThrough !== recordedThrough) continue;
          if (oldestAt !== undefined) {
            state.oldestAt = oldestAt;
          }
        }
        if (
          lastState === undefined ||
          lastState.count !== state.count ||
          lastState.readOnly !== state.readOnly ||
          lastState.rebuiltAt !== state.rebuiltAt ||
          lastState.stored !== state.stored ||
          lastState.oldestAt !== state.oldestAt
        ) {
          lastState = state;
          onChange(state);
        }
      } while (reportAgain);
    })()
      .catch((error: unknown) => {
        console.error("Could not count the browser's pending document edits", error);
      })
      .finally(() => {
        reporting = undefined;
      });
    return reporting;
  };

  const record = (update: Uint8Array, ordinal: number): RecordedUpdate => {
    const entry: RecordedUpdate = {
      ordinal,
      seq: undefined,
      update,
      written: Promise.resolve(),
    };
    recorded.push(entry);
    entry.written = ready
      .then((edits) => {
        const row = edits.record(update);
        entry.seq = row.seq;
        recordedThrough = row.seq;
        persistedSeqByOrdinal.set(entry.ordinal, row.seq);
        return row.written;
      })
      .then(
        () => report(),
        (error: unknown) => {
          console.error("Could not store a pending document edit", error);
          // The report this row's write was left to give (`report`, above) is owed whether the
          // store took the row or refused it - the browser's quota, say: the count a report in
          // flight dropped for this row is nowhere else, so without this the toolbar keeps the
          // count it was showing, and a `whenSent` waiting on that report runs to its bound.
          return report();
        }
      );
    return entry;
  };

  // The stored rows of every client but this tab's, less the rows this document restored and
  // still keeps. This tab's own rows, and the rows it restored, hold edits this document already
  // has: applying them again records nothing anew, and judged against this document they always
  // look as if they changed nothing, so restoring or pruning them would drop what the server may
  // not have acknowledged yet.
  const foreignRows = (rows: readonly RestoredEdit[]): RestoredEdit[] => {
    const restoredHere = new Set(restoredRows.map((row) => keyText(row.key)));
    return rows.filter((row) => row.key[1] !== doc.clientID && !restoredHere.has(keyText(row.key)));
  };

  // Judges the stored rows of a read-only admission again, one pass at a time: a pass queued while
  // none has started yet covers every request made before it starts.
  let pruning: Promise<void> = Promise.resolve();
  let pruneQueued = false;
  const dropRedundantRows = (): Promise<void> => {
    if (pruneQueued) {
      return pruning;
    }
    pruneQueued = true;
    pruning = pruning.then(async () => {
      pruneQueued = false;
      try {
        const edits = await ready;
        if (destroyed || refusing) {
          return;
        }
        const rows = await edits.restoreRows();
        if (destroyed || refusing) {
          return;
        }
        // A client's rows are judged and dropped together: each continues the clock of the row
        // before it, so a later row cannot apply without the earlier ones. A writable load whose
        // socket was down stores its editor's heading-id stamp first and what its reader typed
        // after; a read-only load that derives the same stamp leaves that first row alone
        // changing nothing, yet dropping it would lose the typing.
        const byClient = new Map<number, RestoredEdit[]>();
        for (const row of foreignRows(rows)) {
          const client = byClient.get(row.key[1]);
          if (client === undefined) {
            byClient.set(row.key[1], [row]);
          } else {
            client.push(row);
          }
        }
        const redundant: PendingKey[] = [];
        for (const clientRows of byClient.values()) {
          const updates = clientRows.map((row) => row.update);
          if (changesNothing(doc, updates)) {
            redundant.push(...clientRows.map((row) => row.key));
          }
        }
        if (redundant.length > 0) {
          await edits.drop(redundant);
        }
      } catch (error) {
        console.error("Could not drop the browser's redundant pending document edits", error);
      }
      await report();
    });
    return pruning;
  };

  // What `onUpdate` does with a transaction. The editor's repair is never stored. A page whose
  // schema lacks an element is admitted read-only, and the server drops what that socket sends.
  // A later writable admission would replay a stored repair, and delete for everyone the element
  // this editor could not show. While this page holds an unanswered edit, or handles a refusal, a
  // repair is kept in memory and off the socket instead, until every edit that was unanswered when
  // it was made has been answered (`releaseRepairs`): the element it deletes may be one such an
  // edit broke, and a refusal of the edit must leave the server the element, not its deletion. A
  // repair made while a refusal is handled, as the editor of a page that renders only after the
  // refusal does, is kept so that the refusal's recovery row leaves its deletion out, and none is
  // released once a refusal began. With no unanswered edit and no refusal under way, the repair
  // goes out as any update does: it is how the page deletes a block the server sent that the
  // schema does not take. An update that changes only what the editor derives is held in memory,
  // uncounted and unstored, until the server acknowledges it or a person's edit stores it. A
  // read-only admission's editor takes no typing, so any other update it makes is still one the
  // editor derives from the document as loaded, which the server refuses and the next load
  // derives again: no edit of a person's to keep. Should the admission turn writable, the
  // reconnect's SyncStep2, which carries all this document holds that the server lacks, sends it.
  const holdsUnanswered = (): boolean =>
    recorded.length > 0 || restoredRows.length > 0 || derived.length > 0;
  const handlingOf = (
    origin: unknown,
    transaction: Y.Transaction
  ): "ignored" | "held" | "judged" | "recorded" | "repair" => {
    if (destroyed || origin === remoteOrigin || origin === RECOVERY) {
      return "ignored";
    }
    if (isEditorRepair(origin, transaction)) {
      return refusing || holdsUnanswered() ? "repair" : "ignored";
    }
    if (refusing) {
      return "ignored";
    }
    if (changesOnlyDerived(transaction)) {
      return "held";
    }
    return readOnly ? "judged" : "recorded";
  };

  // The ordinal of the oldest edit still unanswered, or Infinity with none left.
  const oldestUnanswered = (): number => {
    let oldest = Number.POSITIVE_INFINITY;
    for (const entries of [recorded, restoredRows, derived]) {
      for (const entry of entries) {
        oldest = Math.min(oldest, entry.ordinal);
      }
    }
    return oldest;
  };

  // A kept repair goes out once every edit that was unanswered when it was made has been
  // answered: no refusal of those edits can take back what it deleted now. An edit made after the
  // repair was made on a document that no longer held the deleted block, so it cannot have broken
  // that block and does not hold the repair back: a refusal of it leaves the released repair's
  // deletion in the recovery row. Yjs may collect what the repair deleted, and the repair goes to
  // the server, as a repair made with no edit unanswered does at once. Kept back while a person
  // goes on typing, it would leave the server a block every editor deletes because its schema
  // cannot build it, such as a requirement that two concurrent deletions of its two paragraphs
  // leave empty: a document outside the schema, which the server's read refuses and each later
  // admission is closed for. The repairs released together go in one update, so the server
  // answers them once. After a refusal none goes: the recovery row left the kept repairs'
  // deletions out, so the block the refused edit broke stays on the server as it was. A rebuild's
  // close drops, unsent, the repairs made while the row it refused was unanswered (`rebuilt`).
  const releaseRepairs = (): void => {
    if (refusing || repairs.length === 0) {
      return;
    }
    const oldest = oldestUnanswered();
    const released = repairs.filter((repair) => repair.through < oldest);
    if (released.length === 0) {
      return;
    }
    // Taken off the kept list before the send: `filterOutgoing` drops an Update frame equal to a
    // kept repair.
    repairs = repairs.filter((repair) => repair.through >= oldest);
    for (const repair of released) {
      releaseDeleted(doc, repair.update);
    }
    send(Y.mergeUpdates(released.map((repair) => repair.update)));
  };

  const onUpdate = (
    update: Uint8Array,
    origin: unknown,
    _doc: Y.Doc,
    transaction: Y.Transaction
  ) => {
    switch (handlingOf(origin, transaction)) {
      case "ignored":
        return;
      case "repair":
        repairs.push({ through: nextOrdinal, update });
        return;
      // What a read-only admission's editor derives can make a row an earlier read-only load
      // stored change nothing, so such an admission judges the stored rows again.
      case "held":
        nextOrdinal += 1;
        derived.push({ ordinal: nextOrdinal, update });
        if (readOnly) {
          void dropRedundantRows();
        }
        return;
      case "judged":
        void dropRedundantRows();
        return;
      case "recorded":
        // A person's edit continues the clock of the updates held before it, so they are stored
        // first and in order, and its row applies on a reload whether or not the server took
        // them.
        for (const held of derived) {
          record(held.update, held.ordinal);
        }
        derived = [];
        nextOrdinal += 1;
        record(update, nextOrdinal);
    }
  };
  doc.on("update", onUpdate);
  // Yjs collects what a transaction deleted after its `afterTransaction` and before its `update`,
  // asking the document's `gcFilter` (`mayCollect`).
  const onAfterTransaction = (transaction: Y.Transaction) => {
    const handling = handlingOf(transaction.origin, transaction);
    keeping = handling === "held" || handling === "recorded" || handling === "repair";
    repairing = handling === "repair";
  };
  const onAfterCleanup = () => {
    keeping = false;
  };
  const onAfterAll = () => {
    repairing = false;
  };
  doc.on("afterTransaction", onAfterTransaction);
  doc.on("afterTransactionCleanup", onAfterCleanup);
  doc.on("afterAllTransactions", onAfterAll);

  const dropRestored = async (edits: PendingEdits, rows: readonly RestoredRow[]): Promise<void> => {
    for (const row of rows) {
      releaseDeleted(doc, row.sent);
    }
    await edits.drop(rows.map((row) => row.key));
    await report();
  };

  const clearUpdate = async (frame: SentFrame & { kind: "update" }): Promise<void> => {
    const edits = await ready;
    // A provider Update frame carries exactly the Yjs event bytes. Separate local Yjs updates
    // have distinct client-id/clock ranges, so only a retry of this same row can match these bytes.
    const held = derived.findIndex((entry) => equals(entry.update, frame.update));
    if (held !== -1) {
      const [entry] = derived.splice(held, 1);
      if (entry !== undefined) {
        releaseDeleted(doc, entry.update);
      }
      return;
    }
    const restoredIndex = restoredRows.findIndex((row) => equals(row.sent, frame.update));
    if (restoredIndex !== -1) {
      const [row] = restoredRows.splice(restoredIndex, 1);
      if (row !== undefined) {
        await dropRestored(edits, [row]);
      }
      return;
    }
    const index = recorded.findIndex((entry) => equals(entry.update, frame.update));
    if (index === -1) {
      console.error("The document server acknowledged an update this browser did not store.");
      return;
    }
    const [entry] = recorded.splice(index, 1);
    if (entry === undefined) {
      return;
    }
    releaseDeleted(doc, entry.update);
    await entry.written;
    if (entry.seq === undefined) {
      return;
    }
    await edits.clear(entry.seq);
    persistedSeqByOrdinal.delete(entry.ordinal);
    await report();
  };

  const clearThrough = async (through: number): Promise<void> => {
    const edits = await ready;
    if (through === 0) {
      return;
    }
    for (const entry of derived) {
      if (entry.ordinal <= through) {
        releaseDeleted(doc, entry.update);
      }
    }
    derived = derived.filter((entry) => entry.ordinal > through);
    const coveredRows = restoredRows.filter((row) => row.ordinal <= through);
    restoredRows = restoredRows.filter((row) => row.ordinal > through);
    if (coveredRows.length > 0) {
      await dropRestored(edits, coveredRows);
    }
    const covered = recorded.filter((entry) => entry.ordinal <= through);
    for (const entry of covered) {
      releaseDeleted(doc, entry.update);
    }
    await Promise.all(covered.map((entry) => entry.written));
    // Filter the list as it is now, not as it was before the await: an edit typed while those
    // writes were pending was appended since, and stays tracked for its own acknowledgement.
    const coveredSet = new Set(covered);
    recorded = recorded.filter((entry) => !coveredSet.has(entry));

    let seq = 0;
    const acknowledged: number[] = [];
    for (const [ordinal, persistedSeq] of persistedSeqByOrdinal) {
      if (ordinal <= through) {
        seq = Math.max(seq, persistedSeq);
        acknowledged.push(ordinal);
      }
    }
    if (seq > 0) {
      await edits.clearThrough(seq);
      for (const ordinal of acknowledged) {
        persistedSeqByOrdinal.delete(ordinal);
      }
    }
    await report();
  };

  void report();

  // Restores or prunes the stored rows for the current admission, once its socket has synced: a
  // writable one restores the rows other tabs and earlier pages left. Recovery rows apply first,
  // since the ordinary rows may build on what they hold; then the ordinary rows, each in key
  // order. A restored row stays in the store until the server takes it, so no row is retired
  // because this document already holds its effect through an edit the server has not answered.
  // Register each row before applying it: a mounted editor can repair it during Yjs cleanup,
  // and that repair must wait for the row's answer.
  const admit = async (): Promise<void> => {
    const admittedReadOnly = readOnly;
    syncedReadOnly = admittedReadOnly;
    const edits = await ready;
    if (destroyed || refusing) {
      return;
    }
    if (admittedReadOnly) {
      // A read-only admission applies no row: each stays for a writable one to send, except a
      // row that changes nothing, which an earlier read-only load may have stored.
      await dropRedundantRows();
      return;
    }
    try {
      const restored = foreignRows(await edits.restoreRows());
      if (destroyed || refusing || restored.length === 0) {
        await report();
        return;
      }
      const handled: PendingKey[] = [];
      restoring = true;
      try {
        // A recovery row is applied as this page's own update, so the provider sends the diff
        // it makes. If there is no diff, send its original bytes: this document may hold its
        // effect through another unanswered row, which is no server answer to this one.
        for (const row of restored) {
          if (row.kind !== "recovery") {
            continue;
          }
          nextOrdinal += 1;
          const restoredRow: RestoredRow = {
            at: row.at,
            key: row.key,
            ordinal: nextOrdinal,
            recovery: true,
            sent: row.update,
          };
          restoredRows.push(restoredRow);
          let diff: Uint8Array | undefined;
          const capture = (update: Uint8Array, origin: unknown) => {
            if (origin === RECOVERY) {
              diff = update;
            }
          };
          doc.on("update", capture);
          try {
            Y.applyUpdate(doc, row.update, RECOVERY);
          } finally {
            doc.off("update", capture);
          }
          restoredRow.sent = diff ?? row.update;
          if (diff === undefined) {
            send(row.update);
          }
        }
        // Every ordinary row is judged and applied in one synchronous pass, so the scratch copy
        // stays the live document's equal: it takes each row the live document takes, and is
        // copied afresh only after a row it refused, whose parked structs would otherwise hide the
        // next stale row from the same lost history. One document encode, plus one per refused
        // row. A row that applies is applied as the server's, so no diff of it is sent or
        // recorded, and goes to the server as the bytes it was stored as.
        let scratch = scratchOf(doc);
        for (const row of restored) {
          if (row.kind === "recovery") {
            continue;
          }
          if (addsParking(scratch, row.update)) {
            rebuiltAt = Math.min(rebuiltAt ?? row.at, row.at);
            handled.push(row.key);
            scratch = scratchOf(doc);
            continue;
          }
          nextOrdinal += 1;
          restoredRows.push({
            at: row.at,
            key: row.key,
            ordinal: nextOrdinal,
            recovery: false,
            sent: row.update,
          });
          Y.applyUpdate(doc, row.update, remoteOrigin);
          send(row.update);
        }
      } finally {
        restoring = false;
      }
      // A destroy here leaves the rows; the next first sync judges them again.
      if (handled.length > 0 && !destroyed) {
        await edits.drop(handled);
      }
      await report();
    } catch (error) {
      console.error("Could not restore the browser's pending document edits", error);
      await report();
    }
  };

  return {
    socketOpened() {
      if (!destroyed) {
        sent = [];
        seed = undefined;
        lastRefused = undefined;
      }
    },
    frameWritten(frame) {
      if (destroyed) {
        return;
      }
      try {
        const decoder = createDecoder(frame);
        readField(decoder); // the document name
        if (readVarUint(decoder) !== MessageType.Sync) {
          return;
        }
        switch (readVarUint(decoder)) {
          case messageYjsSyncStep2:
            // A SyncStep2 is acknowledged as covering every row recorded so far, so only its
            // bounds are checked; its content is never copied.
            readField(decoder);
            sent.push({ kind: "step2", through: nextOrdinal });
            break;
          case messageYjsUpdate:
            sent.push({ kind: "update", update: readField(decoder) });
            break;
        }
      } catch (error) {
        console.error("Could not parse an outgoing document sync frame", error);
      }
    },
    filterOutgoing(frame) {
      if (!repairing && repairs.length === 0) {
        return frame;
      }
      try {
        const decoder = createDecoder(frame);
        readField(decoder); // the document name
        if (readVarUint(decoder) !== MessageType.Sync) {
          return frame;
        }
        const kind = readVarUint(decoder);
        const payloadAt = decoder.pos;
        const update = readField(decoder);
        if (kind === messageYjsUpdate) {
          // The provider writes a repair's Update while Yjs emits it, and its bytes again only
          // from its queue for a socket that was not open yet.
          return repairing || repairs.some((repair) => equals(repair.update, update))
            ? undefined
            : frame;
        }
        if (kind !== messageYjsSyncStep2 || repairs.length === 0) {
          return frame;
        }
        const encoder = createEncoder();
        writeUint8Array(encoder, frame.subarray(0, payloadAt));
        writeVarUint8Array(encoder, withoutRepairs(doc, update, repairs));
        writeUint8Array(encoder, frame.subarray(decoder.pos));
        return toUint8Array(encoder);
      } catch (error) {
        console.error("Could not parse an outgoing document sync frame", error);
        return frame;
      }
    },
    async frameReceived(frame) {
      if (destroyed) {
        return;
      }
      let applied: boolean;
      try {
        const decoder = createDecoder(frame);
        readField(decoder); // the document name
        if (readVarUint(decoder) !== MessageType.SyncStatus) {
          return;
        }
        // The server writes the flag as a VarUint: 1 applied, 0 not applied.
        applied = readVarUint(decoder) === 1;
      } catch (error) {
        console.error("Could not parse a document SyncStatus frame", error);
        return;
      }
      const entry = sent.shift();
      if (entry === undefined) {
        console.error("The document server acknowledged a frame this browser did not send.");
        return;
      }
      if (!applied) {
        lastRefused =
          entry.kind === "update"
            ? restoredRows.find((row) => equals(row.sent, entry.update))
            : undefined;
        await Promise.all(recorded.map((record) => record.written));
        return;
      }
      try {
        if (entry.kind === "update") {
          await clearUpdate(entry);
        } else {
          await clearThrough(entry.through);
        }
        releaseRepairs();
      } catch (error) {
        console.error("Could not clear an acknowledged pending document edit", error);
      }
    },
    authenticated(nextReadOnly) {
      readOnly = nextReadOnly;
    },
    async synced() {
      if (readOnly !== syncedReadOnly) {
        await admit();
      }
    },
    mayCollect() {
      return !keeping && !restoring;
    },
    refusalSeen(next) {
      if (!destroyed) {
        seed = next === undefined ? undefined : new Map(next);
      }
    },
    async refused() {
      refusing = true;
      const named = seed;
      if (destroyed || named === undefined) {
        return NOTHING_DROPPED;
      }
      try {
        const edits = await ready;
        await Promise.all(recorded.map((entry) => entry.written));
        const stored = (await edits.restoreRows()).filter((row) => row.kind !== "recovery");
        if (destroyed) {
          return NOTHING_DROPPED;
        }
        // From here to the creation of the store's transaction nothing waits, so the rows and
        // the document read here are what that transaction replaces.
        const storedSeqs = new Set(
          stored.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        // A failed local write still left an unanswered edit in memory. It participates in the
        // same closure as the stored rows, so the recovery row cannot bring its refused content
        // back, and the notice counts it too.
        const unstored = recorded.filter(
          (entry) => entry.seq === undefined || !storedSeqs.has(entry.seq)
        );
        const held = derived;
        const { recovery, tainted } = planRefusal(doc, named, repairs, [
          ...stored.map((row) => row.update),
          ...unstored.map((entry) => entry.update),
          ...held.map((entry) => entry.update),
        ]);
        const droppedRows = stored.filter((_, index) => tainted[index]);
        const droppedUnstored = new Set(
          unstored.filter((_, index) => tainted[stored.length + index])
        );
        const droppedHeld = new Set(
          held.filter((_, index) => tainted[stored.length + unstored.length + index])
        );
        // The recovery rows this document applied are in the new one, cut back as the rest.
        const drop = [
          ...droppedRows.map((row) => row.key),
          ...restoredRows.filter((row) => row.recovery).map((row) => row.key),
        ];
        await edits.replace(drop, [{ kind: "recovery", update: recovery }]);
        const droppedKeys = new Set(drop.map(keyText));
        const droppedSeqs = new Set(
          droppedRows.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        recorded = recorded.filter(
          (entry) =>
            !droppedUnstored.has(entry) && (entry.seq === undefined || !droppedSeqs.has(entry.seq))
        );
        for (const [ordinal, seq] of persistedSeqByOrdinal) {
          if (droppedSeqs.has(seq)) {
            persistedSeqByOrdinal.delete(ordinal);
          }
        }
        derived = derived.filter((entry) => !droppedHeld.has(entry));
        restoredRows = restoredRows.filter((row) => !droppedKeys.has(keyText(row.key)));
        // This socket has closed; no frame still waiting for its answer can be acknowledged.
        sent = [];
        lastRefused = undefined;
        seed = undefined;
        await report();
        return {
          changed: drop.length > 0 || droppedUnstored.size > 0 || droppedHeld.size > 0,
          dropped: droppedRows.length + droppedUnstored.size,
        };
      } catch (error) {
        console.error("Could not drop the browser's refused document edits", error);
        return NOTHING_DROPPED;
      }
    },
    async rebuilt() {
      const row = lastRefused;
      lastRefused = undefined;
      if (row === undefined) {
        return;
      }
      restoredRows = restoredRows.filter((restored) => restored !== row);
      // The server did not take the row, so a kept repair made while it was unanswered waited on
      // an edit the server refused: it is dropped unsent, as a refusal drops one, and what it
      // deleted is never collected.
      repairs = repairs.filter((repair) => repair.through < row.ordinal);
      rebuiltAt = Math.min(rebuiltAt ?? row.at, row.at);
      try {
        const edits = await ready;
        await edits.drop([row.key]);
      } catch (error) {
        console.error("Could not drop a pending document edit saved before a rebuild", error);
      }
      await report();
    },
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      derived = [];
      repairs = [];
      repairing = false;
      doc.off("update", onUpdate);
      doc.off("afterTransaction", onAfterTransaction);
      doc.off("afterTransactionCleanup", onAfterCleanup);
      doc.off("afterAllTransactions", onAfterAll);
      void ready.then((edits) => edits.close());
    },
  };
}
