import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { createEncoder, toUint8Array, writeUint8Array, writeVarUint8Array } from "lib0/encoding";
import { ySyncPluginKey } from "y-prosemirror";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import { keptEntries } from "./kept-text";
import { addsParking, scratchOf } from "./parking";
import {
  keepInMemory,
  keepRecoveryInMemory,
  memoryPendingEdits,
  parkedInMemory,
  takeRecoveriesInMemory,
} from "./pending-memory";
import {
  type KeptRow,
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RestoredEdit,
  type RowWriter,
  sameBytes,
} from "./pending-rows";
import { changesOnlyDerived, readField } from "./sync-wire";

declare global {
  interface Window {
    /** A browser check sets this before the page loads to hold a replay of saved rows between two
     *  of them: the replay awaits it, with how many rows it has applied, before each row after its
     *  first (`admit`). The page never sets it. */
    __dispatchReplayPause?: (rowsApplied: number) => Promise<void>;
  }
}

export interface PendingState {
  /** Rows this document holds across every tab in this browser that this page can send: rows of
   *  the signed-in login or of none, that do not park, not stamped below the document's count. */
  count: number;
  /** Rows this document holds for the signed-in login, or with none, that this page keeps and
   *  cannot send: rows that park, and rows stamped below the document's count of deletes. */
  kept: number;
  /** This admission cannot send the rows it holds. */
  readOnly: boolean;
  /** Whether this browser has an IndexedDB store for these edits. */
  stored: boolean;
  /** When the oldest of the rows `count` counts, the edit that has waited longest for the server,
   * was recorded, in milliseconds since the epoch. Absent while no row is held or stored. */
  oldestAt?: number;
}

/** One run of edits a page holds and no store holds: when its edits were recorded, and the text
 *  they insert and did not delete, none where they insert no text. */
export interface UnsavedEntry {
  from: number;
  to: number;
  text: string | undefined;
}

/** What the store answered of the edits a `saved` waited for. */
export interface SaveOutcome {
  /** Each edit of this page whose write the store refused, or that this browser keeps no store
   *  for, and that no acknowledgement has cleared, joined into entries of consecutive edits: the
   *  page holds the only copy of each. Empty where the store holds every such edit. */
  unsaved: UnsavedEntry[];
}

/**
 * What a refusal of an update cost the page. `dropped` counts the person's edits the document lost
 * and the server never took; `kept` counts those of them kept as rows that park, in the store or in
 * this tab's memory, and `keptInTab` those of `kept` kept only in this tab's memory, which a reload
 * loses: an edit whose write the store refused, every refused edit where the store could not be
 * read or did not take the park, and every kept edit of a page whose store is in memory, since
 * this browser has no IndexedDB or refused to open it. `changed` is true whenever the refusal took
 * refused content out of what the page would send again, a recovery row it parked or an edit only
 * in memory included, so the host knows a fresh admission will not meet the same refusal again.
 * Where the store's transaction failed or the store could not be read, the refused rows the store
 * still holds are kept in memory as rows that park, and the next writable admission in this tab
 * parks their stored copies and does not send them.
 */
export interface RefusalOutcome {
  changed: boolean;
  dropped: number;
  kept: number;
  keptInTab: number;
}

/** What `refused` answers when it dropped nothing and the store did not change. */
export const NOTHING_DROPPED: Readonly<RefusalOutcome> = Object.freeze({
  changed: false,
  dropped: 0,
  kept: 0,
  keptInTab: 0,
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
   * then on whether a local update is a person's edit to store. Restoring the stored rows waits
   * for `synced`.
   */
  authenticated(readOnly: boolean): void;
  /**
   * Takes the current socket's admission once that socket has both synced and authenticated. The
   * first writable one, and each later writable one after a read-only one, restores the stored
   * rows, judging each against this document, so a row that builds on what the server took
   * meanwhile applies and a row that parks is kept and marked. A read-only one restores none and
   * drops none: only the person's Discard, or Apply to this document once the store holds the new
   * rows, removes a row this page cannot send.
   */
  synced(): Promise<void>;
  /**
   * Settles once the store has answered the write of each edit this tab recorded so far, and of
   * each it records while this waits, with what it answered: a host about to tear its editor down
   * waits for it, so that what the editor last took is a saved row (`./flush-input.ts`), or is
   * shown as unsaved where the store refused it.
   */
  saved(): Promise<SaveOutcome>;
  /**
   * The edits this tab recorded that no acknowledgement has cleared, from the first whose write
   * the store has not taken, in the order they were made: what a page that cannot wait keeps
   * elsewhere as it goes (`./unload-fallback.ts`). Each edit continues its Yjs client's clock, and
   * the next load records what was kept after the rows the store already holds, so a later edit
   * the store took is restored before the earlier one it builds on, and parks: the kept run
   * carries its own copy, applied in order after the earlier one.
   */
  unconfirmed(): { at: number; update: Uint8Array }[];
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
   * local update is recorded. With a refusal message on this socket, it marks the stored rows that
   * hold refused content or depend on it as rows that park, drops such updates held only in
   * memory, and stores in the same transaction a recovery row: this document without that
   * content, so the next admission keeps what the other rows build on. It keeps such an edit whose
   * write the store refused as a row that parks in this tab's memory, whether or not that
   * transaction commits. It settles once that transaction has settled, with how many of the
   * person's edits the document lost, how many of them are kept, and whether what the page sends
   * changed (`RefusalOutcome`).
   */
  refused(): Promise<RefusalOutcome>;
  /**
   * Handles the server's close of the current socket for history a rebuild replaced: keeps the
   * restored row that the last SyncStatus(0) answered, saved before that rebuild, marked as one
   * that parks, so no page sends it again.
   */
  rebuilt(): Promise<void>;
  destroy(): void;
}

interface RecordedUpdate {
  ordinal: number;
  /** The seq the store gave the row, the key a row of it takes; undefined where the store gave
   *  none. A seq says nothing of whether the row is stored: `stored` does. */
  seq: number | undefined;
  update: Uint8Array;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
  /** Whether the store took the row: undefined while its write is in flight, then true where it
   *  committed, in IndexedDB or in the store this tab keeps in memory, and false where it failed. */
  stored: boolean | undefined;
  /** Whether a reload keeps the row: undefined while its write is in flight, then true where
   *  IndexedDB holds it, and false where the store refused it or keeps it only in this tab's
   *  memory, which a reload loses (`saved`, `unconfirmed`). */
  durable: boolean | undefined;
  /** Settles once `stored` and `durable` are known. It never rejects. */
  written: Promise<void>;
}

/**
 * A stored row of another client or an earlier page that this document restored, kept in the
 * store until the server takes what was sent of it: the row's own bytes for an ordinary row, the
 * diff its application emitted for a recovery row.
 */
interface RestoredRow {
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
  /** The document's artifact, under which this tab keeps rows in memory: every row where a
   *  browser cannot open IndexedDB, and a refused edit whose write the store refused. */
  artifactId: string;
  doc: Y.Doc;
  onChange(state: PendingState): void;
  /** Updates received from the provider must never be stored as local edits. */
  remoteOrigin: unknown;
  /** Sends `update` to the server as an Update frame of its own, through the socket's own send
   *  path, so the frame is counted as written (`frameWritten`) and paired with its SyncStatus. A
   *  restored ordinary row is applied with `remoteOrigin`, so the provider sends nothing for it,
   *  and goes out through this as the bytes it was stored as. The editor's repairs kept off the
   *  socket while an edit was unanswered go out through this too, each once every edit that was
   *  unanswered when it was made has been answered. */
  send(update: Uint8Array): void;
  /** Opening IndexedDB must not delay constructing the provider. */
  store: Promise<PendingEdits | undefined>;
  /** The count of the document's deletes the connection carries, and what each row this page
   *  writes names, which the rows kept in memory, where `store` gives none or refused a refused
   *  edit's write, hold as `store`'s rows do (`memoryPendingEdits`, `keepInMemory`). */
  deleteCount?: number;
  writer?: RowWriter;
}

/** The origin a recovery row is applied with: an update of this page's to send, never to record. */
const RECOVERY = Symbol("recovery row");

/** The origin a recovery update this tab kept in memory is applied with (`admit`): what it adds is
 *  this page's own edit, recorded, stored and sent as a person's edit is. */
const CARRIED = Symbol("recovery kept in memory");

function keyText(key: PendingKey): string {
  return `${key[1]}:${key[2]}`;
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

/** `edits`, recorded by Yjs client `clientId` and held by no store, joined as the view of kept rows
 *  joins rows (`keptEntries`): the edits of consecutive ordinals are one entry. */
function unsavedEntries(
  clientId: number,
  edits: readonly { at: number; ordinal: number; update: Uint8Array }[]
): UnsavedEntry[] {
  const rows = edits.map(
    (edit): KeptRow => ({
      at: edit.at,
      clientId,
      deletes: undefined,
      document: undefined,
      key: ["", clientId, edit.ordinal],
      login: undefined,
      parked: false,
      seq: edit.ordinal,
      update: edit.update,
    })
  );
  return keptEntries(rows).map((entry) => ({
    from: entry.from,
    text: entry.summary.insertsText ? entry.summary.insertedText : undefined,
    to: entry.to,
  }));
}

/** Edits a page kept and no store holds, of any clients, each client's in the order it made them,
 *  as the entries a page shows of its unsaved input. */
export function unsavedEntriesOfRows(
  rows: readonly { at: number; clientId: number; update: Uint8Array }[]
): UnsavedEntry[] {
  const byClient = new Map<number, { at: number; ordinal: number; update: Uint8Array }[]>();
  for (const { at, clientId, update } of rows) {
    const edits = byClient.get(clientId) ?? [];
    edits.push({ at, ordinal: edits.length + 1, update });
    byClient.set(clientId, edits);
  }
  return [...byClient].flatMap(([clientId, edits]) => unsavedEntries(clientId, edits));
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

/** What `Y.decodeUpdate` reads of an update: its structs and its delete set's ranges by client. */
type DecodedUpdate = {
  structs: readonly (Y.Item | Y.GC | Y.Skip)[];
  ds: { clients: ReadonlyMap<number, readonly ClockRange[]> };
};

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
 * everyone the block a refused row broke in this page's editor. `touches` says whether an update
 * holds an excluded struct or deletes one, at the exclusion's end.
 */
function planRefusal(
  doc: Y.Doc,
  seed: ReadonlyMap<number, number>,
  repairs: readonly KeptRepair[],
  units: readonly Uint8Array[]
): { recovery: Uint8Array; tainted: boolean[]; touches: (update: Uint8Array) => boolean } {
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
  const touchesExcluded = ({ structs, ds }: DecodedUpdate): boolean =>
    structs.some(
      (struct) =>
        !(struct instanceof Y.Skip) && excludes(struct.id.client, struct.id.clock, struct.length)
    ) ||
    [...ds.clients].some(([client, ranges]) =>
      ranges.some((range) => excludes(client, range.clock, range.len))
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
      if (tainted[index] || !touchesExcluded(unit)) {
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
  return {
    recovery,
    tainted,
    touches: (update) => touchesExcluded(Y.decodeUpdate(update)),
  };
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
  writer = { document: undefined, login: undefined },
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
  // Whether the stored rows were last restored for a writable admission (false) or left for a
  // read-only one (true); undefined before the first. A later admission with the same flag
  // changes nothing the stored rows need.
  let syncedReadOnly: boolean | undefined;
  let lastState: PendingState | undefined;
  // Which recorded edits no store that lasts holds, at the last report (`saved`), named by their
  // ordinals: a write the store refused, an acknowledgement that cleared such an edit, and one of
  // them leaving this list as another joins it, each change this and no count.
  let lastUnsaved = "";
  let nextOrdinal = 0;
  let reporting: Promise<void> | undefined;
  let reportAgain = false;
  // Whether the rows are kept in IndexedDB rather than in memory, once the store has opened.
  let durable = false;
  // The seq of each recorded edit's row by the edit's ordinal, while its write is in flight or
  // once it committed: a write that failed leaves no row for an acknowledgement to clear.
  const persistedSeqByOrdinal = new Map<number, number>();
  // This tab's writes to the store: how many it has asked for, and how many of them the store has
  // not answered yet. The tally counts a row only once its write commits (`PendingEdits.tally`),
  // so a count taken while a write is out, or asked for while one began, holds a document without
  // that row, and is dropped rather than given (`report`).
  let writesAsked = 0;
  let writesOut = 0;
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
      const kept = edits ?? memoryPendingEdits(artifactId, doc.clientID, deleteCount, writer);
      // A row another tab of this document writes or clears changes the count this tab shows,
      // and the store reads it again for the report that follows.
      kept.onChangedElsewhere(() => {
        if (!destroyed) void report();
      });
      return kept;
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
        // A count taken while a write is out holds a document without its row, and on a document
        // with nothing else pending it would answer none pending. Whoever waits for this
        // browser's edits to reach the server (Dispatch's `features/doc/pending-waiter.ts`) would
        // be answered by it while the row it waits for is still to be counted, so there is no
        // report to give here: the write asks for a fresh one as soon as the store answers it,
        // whether the store takes the row or refuses it (`record`). Nor is the row shown as saved
        // before the store holds it.
        if (writesOut > 0) continue;
        const askedBefore = writesAsked;
        const tally = await edits.tally();
        if (writesAsked !== askedBefore) continue;
        const state: PendingState = {
          count: tally.count,
          kept: tally.kept,
          readOnly,
          stored: durable,
          ...(!durable || tally.oldestAt === undefined ? {} : { oldestAt: tally.oldestAt }),
        };
        // Which edits no store holds, not how many: one leaving this list as another joins it
        // changes no count, and the page reads the list again at each report
        // (`./editing-session.ts`).
        const unsaved = recorded
          .filter((entry) => entry.durable === false)
          .map((entry) => entry.ordinal)
          .join(",");
        if (
          lastState === undefined ||
          lastState.count !== state.count ||
          lastState.kept !== state.kept ||
          lastState.readOnly !== state.readOnly ||
          lastState.stored !== state.stored ||
          lastState.oldestAt !== state.oldestAt ||
          lastUnsaved !== unsaved
        ) {
          lastState = state;
          lastUnsaved = unsaved;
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
      at: Date.now(),
      durable: undefined,
      ordinal,
      seq: undefined,
      stored: undefined,
      update,
      written: Promise.resolve(),
    };
    recorded.push(entry);
    writesAsked += 1;
    writesOut += 1;
    entry.written = ready
      .then((edits) => {
        const row = edits.record(update);
        entry.seq = row.seq;
        persistedSeqByOrdinal.set(entry.ordinal, row.seq);
        return row.written;
      })
      .then(
        async (seq: number) => {
          writesOut -= 1;
          // The store writes the row above a number another tab took, and answers the number the
          // row holds: a clear or a park of this row names that one (`PendingEdits.record`).
          entry.seq = seq;
          persistedSeqByOrdinal.set(entry.ordinal, seq);
          entry.stored = true;
          // A row the store keeps only in this tab's memory is lost on a reload: it is kept
          // nowhere that lasts (`saved`, `unconfirmed`).
          entry.durable = durable;
          await report();
        },
        async (error: unknown) => {
          writesOut -= 1;
          entry.stored = false;
          entry.durable = false;
          persistedSeqByOrdinal.delete(entry.ordinal);
          console.error("Could not store a pending document edit", error);
          // The report this row's write was left to give (`report`, above) is owed whether the
          // store took the row or refused it - the browser's quota, say: the count a report in
          // flight dropped for this row is nowhere else, so without this the toolbar keeps the
          // count it was showing, and a `whenSent` waiting on that report runs to its bound.
          await report();
        }
      );
    return entry;
  };

  // The stored rows of every client but this tab's, less the rows this document restored and
  // still keeps. This tab's own rows, and the rows it restored, hold edits this document already
  // has: applying them again records nothing anew, and judged against this document they always
  // look as if they changed nothing, so restoring them would drop what the server may not have
  // acknowledged yet.
  const foreignRows = (rows: readonly RestoredEdit[]): RestoredEdit[] => {
    const restoredHere = new Set(restoredRows.map((row) => keyText(row.key)));
    return rows.filter((row) => row.key[1] !== doc.clientID && !restoredHere.has(keyText(row.key)));
  };

  // What `onUpdate` does with a transaction. The editor's repair is never stored. A page whose
  // schema lacks an element is admitted read-only, and the server drops what that socket sends.
  // A later writable admission would replay a stored repair, and delete for everyone the element
  // this editor could not show. While this page holds an unanswered edit, a repair is kept in
  // memory and off the socket instead, until every edit that was unanswered when it was made has
  // been answered (`releaseRepairs`): the element it deletes may be one such an edit broke, and a
  // refusal of the edit must leave the server the element, not its deletion. A repair made while
  // a refusal is handled, as the editor of a page that renders only after the refusal does, is
  // kept so that the refusal's recovery row leaves its deletion out, and none is released once a
  // refusal began. With no unanswered edit and no refusal under way, the repair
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
  ): "ignored" | "held" | "recorded" | "repair" => {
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
    return readOnly ? "ignored" : "recorded";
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
      case "held":
        nextOrdinal += 1;
        derived.push({ ordinal: nextOrdinal, update });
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
    const held = derived.findIndex((entry) => sameBytes(entry.update, frame.update));
    if (held !== -1) {
      const [entry] = derived.splice(held, 1);
      if (entry !== undefined) {
        releaseDeleted(doc, entry.update);
      }
      return;
    }
    const restoredIndex = restoredRows.findIndex((row) => sameBytes(row.sent, frame.update));
    if (restoredIndex !== -1) {
      const [row] = restoredRows.splice(restoredIndex, 1);
      if (row !== undefined) {
        await dropRestored(edits, [row]);
      }
      return;
    }
    const index = recorded.findIndex((entry) => sameBytes(entry.update, frame.update));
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
    // A row whose write failed is no row to clear, and a clear of it would fail on a store that
    // refuses every transaction.
    if (entry.stored !== true || entry.seq === undefined) {
      // It leaves the edits no store holds, which the report tells (`lastUnsaved`).
      await report();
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
    // Every edit the SyncStep2 answered goes off the unanswered lists before the store is asked
    // for anything, so a store that refuses the drop or the clear holds back no repair
    // (`frameReceived`). An edit typed while the store works holds a higher ordinal.
    const coveredRows = restoredRows.filter((row) => row.ordinal <= through);
    restoredRows = restoredRows.filter((row) => row.ordinal > through);
    const covered = recorded.filter((entry) => entry.ordinal <= through);
    recorded = recorded.filter((entry) => entry.ordinal > through);
    for (const entry of covered) {
      releaseDeleted(doc, entry.update);
    }
    if (coveredRows.length > 0) {
      await dropRestored(edits, coveredRows);
    }
    await Promise.all(covered.map((entry) => entry.written));

    // The covered rows go in one delete of the client's rows up to the highest of them, but never
    // up to a row an edit the SyncStep2 did not answer holds: the store writes a row above a
    // number another tab took (`PendingEdits.record`), so a covered row can stand above an edit
    // recorded after it. A covered row above such a one goes by its own number. An edit whose
    // write is still out holds the number it took, and a write the store moves goes above it.
    let seq = 0;
    let uncovered = Number.POSITIVE_INFINITY;
    const acknowledged: number[] = [];
    for (const [ordinal, persistedSeq] of persistedSeqByOrdinal) {
      if (ordinal <= through) {
        seq = Math.max(seq, persistedSeq);
        acknowledged.push(ordinal);
      } else {
        uncovered = Math.min(uncovered, persistedSeq);
      }
    }
    if (seq > 0) {
      const range = Math.min(seq, uncovered - 1);
      if (range > 0) {
        await edits.clearThrough(range);
      }
      for (const ordinal of acknowledged) {
        const own = persistedSeqByOrdinal.get(ordinal);
        if (own !== undefined && own > range) {
          await edits.clear(own);
        }
      }
      for (const ordinal of acknowledged) {
        persistedSeqByOrdinal.delete(ordinal);
      }
    }
    await report();
  };

  void report();

  // Restores the stored rows for the current admission, once its socket has synced: a writable
  // one restores the rows other tabs and earlier pages left. A read-only one restores none and
  // drops none: its copy can hold text the server relayed and Postgres never stored. Recovery
  // rows apply first, since the ordinary rows may build on what they hold; then the ordinary
  // rows, each in key order. A restored row stays in the store until the server takes it, so no
  // row is retired because this document already holds its effect through an edit the server has
  // not answered. Register each row before applying it: a mounted editor can repair it during Yjs
  // cleanup, and that repair must wait for the row's answer. A writable admission first applies
  // the recovery updates a refusal kept in this tab's memory, and restores no stored row this tab
  // keeps in memory as one that parks.
  const admit = async (): Promise<void> => {
    const admittedReadOnly = readOnly;
    syncedReadOnly = admittedReadOnly;
    const edits = await ready;
    // Another tab, or a build that tells no tab of its writes, may have changed the rows since
    // this store last read them: the admission's count reads them again.
    edits.refresh();
    if (destroyed || refusing) {
      return;
    }
    if (admittedReadOnly) {
      await report();
      return;
    }
    try {
      // A recovery update a refusal kept in this tab's memory holds edits no store may hold: what
      // it adds to this document is recorded, stored and sent as this page's own edit. It is taken
      // before the stored rows are read, so a store that cannot be read does not strand it, and a
      // store kept in memory does not restore it again.
      if (!readOnly) {
        for (const update of takeRecoveriesInMemory(artifactId, deleteCount, writer.login)) {
          Y.applyUpdate(doc, update, CARRIED);
        }
      }
      const rows = await edits.restoreRows();
      // The admission was read before the rows were: a socket admitted read-only meanwhile takes
      // none of them, since the server drops what such a socket sends.
      if (readOnly) {
        syncedReadOnly = undefined;
        await report();
        return;
      }
      // A row this tab keeps in memory as one that parks holds refused content that a refusal
      // could not park in the store, which may still hold the row: that stored copy is not sent,
      // and is parked whether or not that write commits.
      const inMemory = new Set(parkedInMemory(artifactId).map(keyText));
      const setAside = rows.filter((row) => inMemory.has(keyText(row.key)));
      if (setAside.length > 0) {
        await edits.park(setAside.map((row) => row.key)).catch((error: unknown) => {
          console.error("Could not park a stored copy of a document edit kept in memory", error);
        });
      }
      // A row of v36.7.0's form moves to this build's form before it is applied, so no tab of that
      // build prunes, restores or deletes it while the server has not answered it. A row gone by
      // then, which another writer acknowledged or removed, is not applied.
      const candidates = foreignRows(rows.filter((row) => !inMemory.has(keyText(row.key))));
      const adopted =
        candidates.length === 0 ? [] : await edits.adopt(candidates.map((row) => row.key));
      if (readOnly) {
        syncedReadOnly = undefined;
        await report();
        return;
      }
      // Read again after the move: an admission that ran meanwhile may have restored a row.
      const restored = foreignRows(
        candidates.flatMap((row, index) => {
          const key = adopted[index];
          return key === undefined ? [] : [{ ...row, key }];
        })
      );
      if (destroyed || refusing || restored.length === 0) {
        await report();
        return;
      }
      const pause = typeof window === "undefined" ? undefined : window.__dispatchReplayPause;
      const parked: PendingKey[] = [];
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
        // recorded, and goes to the server as the bytes it was stored as; it leaves the store
        // only on the server's answer 1 to a frame that carried it (`clearUpdate`,
        // `clearThrough`). A browser check can hold the pass between two rows
        // (`window.__dispatchReplayPause`), with how many rows it has applied; the document may
        // take updates from its socket meanwhile, so the scratch is copied afresh after it.
        let scratch = scratchOf(doc);
        let ordinary = 0;
        let applied = 0;
        for (const row of restored) {
          if (row.kind === "recovery") {
            continue;
          }
          if (pause !== undefined && ordinary > 0) {
            await pause(applied);
            // A teardown or a read-only admission met during the pause takes no further row: the
            // server drops what a read-only socket sends.
            if (destroyed || readOnly) break;
            scratch = scratchOf(doc);
          }
          ordinary += 1;
          if (addsParking(scratch, row.update)) {
            // Typed against a history the document no longer holds: kept and marked, never sent.
            parked.push(row.key);
            scratch = scratchOf(doc);
            continue;
          }
          nextOrdinal += 1;
          restoredRows.push({
            key: row.key,
            ordinal: nextOrdinal,
            recovery: false,
            sent: row.update,
          });
          Y.applyUpdate(doc, row.update, remoteOrigin);
          send(row.update);
          applied += 1;
        }
      } finally {
        restoring = false;
      }
      // A destroy here leaves the rows; the next first sync judges them again.
      if (parked.length > 0 && !destroyed) {
        await edits.park(parked);
      }
      await report();
    } catch (error) {
      console.error("Could not restore the browser's pending document edits", error);
      await report();
    }
  };

  // Forgets what a refusal took apart, once it kept it: the recorded edits `dropped` names with
  // their rows' seqs, the held updates and the restored rows it took, and every frame of the
  // socket that closed. No frame still waiting for its answer can be acknowledged, so no clear
  // reaches a row of this client that parked.
  const forgetRefused = async (
    dropped: (entry: RecordedUpdate) => boolean,
    droppedHeld: ReadonlySet<(typeof derived)[number]>,
    gone: ReadonlySet<string>
  ): Promise<void> => {
    for (const entry of recorded) {
      if (dropped(entry)) {
        persistedSeqByOrdinal.delete(entry.ordinal);
      }
    }
    recorded = recorded.filter((entry) => !dropped(entry));
    derived = derived.filter((entry) => !droppedHeld.has(entry));
    restoredRows = restoredRows.filter((row) => !gone.has(keyText(row.key)));
    sent = [];
    lastRefused = undefined;
    seed = undefined;
    await report();
  };

  // A refusal on a store that cannot be read: a connection the browser closed refuses its reads
  // as well as its writes, and the browser may have deleted its rows with the site's data. The
  // rows this page restored and still holds stand for the store's rows, since the page holds their
  // bytes, and every edit this page recorded and every held update join the closure. Each edit
  // that holds refused content or builds on it is kept in this tab's memory as a row that parks,
  // whether or not the store holds it too, and the next writable admission in this tab parks such
  // a stored copy rather than send it (`admit`). Where an edit the server has not answered holds
  // no refused content, the recovery update is kept in memory too, for that admission: the row
  // that holds the edit, if the store ever held one, may have gone with the site's data.
  const refusedUnread = async (named: ReadonlyMap<number, number>): Promise<RefusalOutcome> => {
    const restoredOrdinary = restoredRows.filter((row) => !row.recovery);
    const held = derived;
    const { recovery, tainted, touches } = planRefusal(doc, named, repairs, [
      ...restoredOrdinary.map((row) => row.sent),
      ...recorded.map((entry) => entry.update),
      ...held.map((entry) => entry.update),
    ]);
    const droppedRestored = restoredOrdinary.filter((_, index) => tainted[index]);
    const droppedRecorded = new Set(
      recorded.filter((_, index) => tainted[restoredOrdinary.length + index])
    );
    const droppedHeld = new Set(
      held.filter((_, index) => tainted[restoredOrdinary.length + recorded.length + index])
    );
    const recoveryParks = restoredRows.filter((row) => row.recovery && touches(row.sent));
    // An edit the store gave no seq has no key to keep it under, and goes with the document's copy
    // of it.
    const keptEdits = [
      ...droppedRestored.map((row) => ({ key: row.key, update: row.sent })),
      ...[...droppedRecorded].flatMap((entry) =>
        entry.seq === undefined
          ? []
          : [{ key: newFormKey(artifactId, doc.clientID, entry.seq), update: entry.update }]
      ),
    ];
    const kept = [
      ...keptEdits,
      ...recoveryParks.map((row) => ({
        key: row.key,
        kind: "recovery" as const,
        update: row.sent,
      })),
    ];
    if (kept.length > 0) {
      await keepInMemory(artifactId, kept, deleteCount, writer);
    }
    const gone = new Set([...droppedRestored, ...recoveryParks].map((row) => keyText(row.key)));
    if (
      restoredRows.some((row) => !gone.has(keyText(row.key))) ||
      recorded.some((entry) => !droppedRecorded.has(entry))
    ) {
      keepRecoveryInMemory(artifactId, recovery, deleteCount, writer);
    }
    await forgetRefused((entry) => droppedRecorded.has(entry), droppedHeld, gone);
    const dropped = droppedRestored.length + droppedRecorded.size;
    return {
      changed: dropped > 0 || droppedHeld.size > 0 || recoveryParks.length > 0,
      dropped,
      kept: keptEdits.length,
      keptInTab: keptEdits.length,
    };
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
          return repairing || repairs.some((repair) => sameBytes(repair.update, update))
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
            ? restoredRows.find((row) => sameBytes(row.sent, entry.update))
            : undefined;
        await Promise.all(recorded.map((record) => record.written));
        return;
      }
      // A read-only socket's SyncStep2 is no receipt: the server drops what such a socket sends,
      // and can still answer its SyncStep2 1 once the room holds nothing unstored, while a
      // restored row whose Update it answered 0 is stored nowhere (the Go row "a read-only socket
      // receives the 0 for its Update before the 1 for its SyncStep2" in envoy's
      // docs/receipt_test.go). The socket's admission is read as its answer arrives: the server
      // answers a frame only once it has admitted the socket, while the page can write its
      // SyncStep2 before that admission reaches it.
      if (entry.kind === "step2" && readOnly) {
        return;
      }
      try {
        if (entry.kind === "update") {
          await clearUpdate(entry);
        } else {
          await clearThrough(entry.through);
        }
      } catch (error) {
        console.error("Could not clear an acknowledged pending document edit", error);
      }
      // The acknowledgement took what it answered off the unanswered edits before any clear of
      // the store, so a clear the store refused (a connection the browser closed) holds back no
      // repair.
      releaseRepairs();
    },
    authenticated(nextReadOnly) {
      readOnly = nextReadOnly;
    },
    async synced() {
      if (readOnly !== syncedReadOnly) {
        await admit();
      }
    },
    async saved() {
      let through: number;
      do {
        through = nextOrdinal;
        await Promise.all(recorded.map((entry) => entry.written));
      } while (through !== nextOrdinal);
      return {
        unsaved: unsavedEntries(
          doc.clientID,
          recorded.filter((entry) => entry.durable === false)
        ),
      };
    },
    unconfirmed() {
      const first = recorded.findIndex((entry) => entry.durable !== true);
      return first === -1 ? [] : recorded.slice(first).map(({ at, update }) => ({ at, update }));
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
        const rows = await edits.restoreRows().catch((error: unknown) => {
          console.error("Could not read the browser's stored document edits", error);
          return undefined;
        });
        if (destroyed) {
          return NOTHING_DROPPED;
        }
        if (rows === undefined) {
          return await refusedUnread(named);
        }
        const stored = rows.filter((row) => row.kind !== "recovery");
        // From here to the creation of the store's transaction nothing waits, so the rows and
        // the document read here are what that transaction replaces.
        const storedSeqs = new Set(
          stored.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        // An edit whose write the store refused, or whose row the store no longer holds, is
        // unanswered all the same. It participates in the same closure as the stored rows, so the
        // recovery row cannot bring its refused content back, and the notice counts it too.
        const unstored = recorded.filter(
          (entry) => entry.stored !== true || entry.seq === undefined || !storedSeqs.has(entry.seq)
        );
        const held = derived;
        const { recovery, tainted, touches } = planRefusal(doc, named, repairs, [
          ...stored.map((row) => row.update),
          ...unstored.map((entry) => entry.update),
          ...held.map((entry) => entry.update),
        ]);
        // The person's rows that hold refused content or build on it park: no page sends them
        // again, and the person can read and discard them. Such an edit whose write the store
        // refused parks in this tab's memory instead, and a held update goes with the document's
        // copy of it.
        const parkedRows = stored.filter((_, index) => tainted[index]);
        const droppedUnstored = new Set(
          unstored.filter((_, index) => tainted[stored.length + index])
        );
        const droppedHeld = new Set(
          held.filter((_, index) => tainted[stored.length + unstored.length + index])
        );
        // A recovery row this document applied parks with the refused rows where it holds refused
        // content, the refused update among it. Any other stays as it is, though the new one holds
        // all it holds: like every row, it goes at an acknowledgement or at the person's Discard.
        const storedRecovery = new Map(
          rows.filter((row) => row.kind === "recovery").map((row) => [keyText(row.key), row.update])
        );
        const recoveryParks = restoredRows.filter(
          (row) => row.recovery && touches(storedRecovery.get(keyText(row.key)) ?? row.sent)
        );
        const park = [...parkedRows.map((row) => row.key), ...recoveryParks.map((row) => row.key)];
        // Such an edit whose write failed is kept under the seq its store gave it: the store's
        // counter gives no seq twice, so no row of the store, the new recovery row among them,
        // holds that key. An edit the store gave no seq goes with the document's copy of it.
        const unwritten = [...droppedUnstored].flatMap((entry) =>
          entry.stored === false && entry.seq !== undefined
            ? [{ key: newFormKey(artifactId, doc.clientID, entry.seq), update: entry.update }]
            : []
        );
        let replaced = true;
        try {
          await edits.replace({ add: [{ kind: "recovery", update: recovery }], park });
        } catch (error) {
          replaced = false;
          console.error("Could not keep the browser's refused document edits apart", error);
        }
        // A store that refused an edit's write is likely to refuse this transaction too, and the
        // edit would then be lost: it is kept in memory whether or not the transaction committed.
        if (unwritten.length > 0) {
          await keepInMemory(artifactId, unwritten, deleteCount, writer);
        }
        if (!replaced) {
          // The store parked nothing, so the refused rows it holds are kept in this tab's memory
          // as rows that park too: the next admission in this tab parks their stored copies and
          // does not send them (`admit`). An edit that holds no refused content and whose write
          // failed is in no row, and the recovery row that held it did not commit: the recovery
          // update is kept in memory for that admission, which sends what it adds.
          const keptRows = [
            ...parkedRows.map((row) => ({ key: row.key, update: row.update })),
            ...recoveryParks.map((row) => ({
              key: row.key,
              kind: "recovery" as const,
              update: storedRecovery.get(keyText(row.key)) ?? row.sent,
            })),
          ];
          if (keptRows.length > 0) {
            await keepInMemory(artifactId, keptRows, deleteCount, writer);
          }
          if (
            unstored.some(
              (entry, index) => entry.stored === false && !tainted[stored.length + index]
            )
          ) {
            keepRecoveryInMemory(artifactId, recovery, deleteCount, writer);
          }
        }
        const gone = new Set(park.map(keyText));
        const parkedSeqs = new Set(
          parkedRows.filter((row) => row.key[1] === doc.clientID).map((row) => row.key[2])
        );
        await forgetRefused(
          (entry) =>
            droppedUnstored.has(entry) || (entry.seq !== undefined && parkedSeqs.has(entry.seq)),
          droppedHeld,
          gone
        );
        return {
          changed: gone.size > 0 || droppedUnstored.size > 0 || droppedHeld.size > 0,
          dropped: parkedRows.length + droppedUnstored.size,
          kept: parkedRows.length + unwritten.length,
          keptInTab: unwritten.length + (durable && replaced ? 0 : parkedRows.length),
        };
      } catch (error) {
        console.error("Could not keep the browser's refused document edits apart", error);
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
      try {
        const edits = await ready;
        await edits.park([row.key]);
      } catch (error) {
        console.error("Could not keep a pending document edit saved before a rebuild", error);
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
      // The close is queued on `ready` after the write of each row recorded so far, so it runs
      // after their transactions exist and IndexedDB finishes them. A host whose page unmounts
      // records the editor's last input in this task and waits for nothing (Dispatch's
      // `ProofDocument`): closing the store here, or a `record` that awaited anything before its
      // transaction, would lose that input.
      void ready.then((edits) => edits.close());
    },
  };
}
