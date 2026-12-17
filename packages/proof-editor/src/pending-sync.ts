import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { ySyncPluginKey } from "y-prosemirror";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import { keptEntries } from "./kept-text";
import type { KeptRow, PendingEdits, PendingKey, RestoredEdit } from "./pending-edits";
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

export interface PendingSync {
  /** Starts a fresh acknowledgement sequence for a newly opened socket. */
  socketOpened(): void;
  /** Counts a SyncStep2 or Update frame that actually reached the socket. */
  frameWritten(frame: Uint8Array): void;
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
   * drops none: only the person's Discard removes a row this page cannot send.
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
  destroy(): void;
}

interface RecordedUpdate {
  ordinal: number;
  seq: number | undefined;
  update: Uint8Array;
  /** When the edit was recorded, in milliseconds since the epoch. */
  at: number;
  /** Settles once the store has answered this row's write: true where it holds the row, false
   *  where it refused it or this browser keeps no store. It never rejects. */
  written: Promise<boolean>;
  /** What `written` settled with, once it has. */
  stored?: boolean;
}

type SentFrame = { kind: "update"; update: Uint8Array } | { kind: "step2"; through: number };

export interface PendingSyncOptions {
  doc: Y.Doc;
  onChange(state: PendingState): void;
  /** Updates received from the provider must never be stored as local edits. */
  remoteOrigin: unknown;
  /** Opening IndexedDB must not delay constructing the provider. */
  store: Promise<PendingEdits | undefined>;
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
    text: entry.runs.length === 0 ? undefined : entry.runs.join("\n"),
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

export function startPendingSync({
  doc,
  onChange,
  remoteOrigin,
  store,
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
  let nextOrdinal = 0;
  let reporting: Promise<void> | undefined;
  let reportAgain = false;
  const persistedSeqByOrdinal = new Map<number, number>();
  // This tab's writes to the store: how many it has asked for, and how many of them the store has
  // not answered yet. The tally counts a row only once its write commits (`PendingEdits.tally`),
  // so a count taken while a write is out, or asked for while one began, holds a document without
  // that row, and is dropped rather than given (`report`).
  let writesAsked = 0;
  let writesOut = 0;
  let recorded: RecordedUpdate[] = [];
  let sent: SentFrame[] = [];

  const ready = store
    .catch((error: unknown) => {
      console.error("Could not open the browser's pending document edits", error);
      return undefined;
    })
    .then((edits) => {
      // A row another tab of this document writes or clears changes the count this tab shows,
      // and the store reads it again for the report that follows.
      edits?.onChangedElsewhere(() => {
        if (!destroyed) void report();
      });
      return edits;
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
        const tally =
          edits === undefined ? { count: 0, kept: 0, oldestAt: undefined } : await edits.tally();
        if (writesAsked !== askedBefore) continue;
        const state: PendingState = {
          count: tally.count,
          kept: tally.kept,
          readOnly,
          stored: edits !== undefined,
          ...(tally.oldestAt === undefined ? {} : { oldestAt: tally.oldestAt }),
        };
        if (
          lastState === undefined ||
          lastState.count !== state.count ||
          lastState.kept !== state.kept ||
          lastState.readOnly !== state.readOnly ||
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
      at: Date.now(),
      ordinal,
      seq: undefined,
      update,
      written: Promise.resolve(false),
    };
    recorded.push(entry);
    writesAsked += 1;
    writesOut += 1;
    entry.written = ready
      .then((edits) => {
        if (edits === undefined) {
          return false;
        }
        const row = edits.record(update);
        entry.seq = row.seq;
        persistedSeqByOrdinal.set(entry.ordinal, row.seq);
        return row.written.then(() => true);
      })
      .then(
        async (stored) => {
          writesOut -= 1;
          entry.stored = stored;
          await report();
          return stored;
        },
        async (error: unknown) => {
          writesOut -= 1;
          entry.stored = false;
          console.error("Could not store a pending document edit", error);
          // The report this row's write was left to give (`report`, above) is owed whether the
          // store took the row or refused it - the browser's quota, say: the count a report in
          // flight dropped for this row is nowhere else, so without this the toolbar keeps the
          // count it was showing, and a `whenSent` waiting on that report runs to its bound.
          await report();
          return false;
        }
      );
    return entry;
  };

  // The stored rows of every client but this tab's. This tab's own rows hold edits this document
  // already has: applying them again records nothing anew, and judged against this document they
  // always look as if they changed nothing, so restoring them would drop what the server may not
  // have acknowledged yet.
  const otherClientsRows = (rows: readonly RestoredEdit[]): RestoredEdit[] =>
    rows.filter((row) => row.key[1] !== doc.clientID);

  // The editor's repair is never kept. A page whose schema lacks an element is admitted read-only,
  // and the server drops what that socket sends. A later writable admission would replay a kept
  // repair, and delete for everyone the element this editor could not show.
  const onUpdate = (
    update: Uint8Array,
    origin: unknown,
    _doc: Y.Doc,
    transaction: Y.Transaction
  ) => {
    if (destroyed || origin === remoteOrigin || isEditorRepair(origin, transaction)) {
      return;
    }
    // An update that changes only what the editor derives is held in memory, uncounted and
    // unstored, until the server acknowledges it or a person's edit stores it.
    if (changesOnlyDerived(transaction)) {
      nextOrdinal += 1;
      derived.push({ ordinal: nextOrdinal, update });
      return;
    }
    // A read-only admission's editor takes no typing, so any other update it makes is still one
    // the editor derives from the document as loaded, which the server refuses and the next load
    // derives again: no edit of a person's to keep. Should the admission turn writable, the
    // reconnect's SyncStep2, which carries all this document holds that the server lacks, sends it.
    if (readOnly) {
      return;
    }
    // A person's edit continues the clock of the updates held before it, so they are stored first
    // and in order, and its row applies on a reload whether or not the server took them.
    for (const held of derived) {
      record(held.update, held.ordinal);
    }
    derived = [];
    nextOrdinal += 1;
    record(update, nextOrdinal);
  };
  doc.on("update", onUpdate);

  const clearUpdate = async (frame: SentFrame & { kind: "update" }): Promise<void> => {
    const edits = await ready;
    // A provider Update frame carries exactly the Yjs event bytes. Separate local Yjs updates
    // have distinct client-id/clock ranges, so only a retry of this same row can match these bytes.
    const held = derived.findIndex((entry) => equals(entry.update, frame.update));
    if (held !== -1) {
      derived.splice(held, 1);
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
    await entry.written;
    // A browser that keeps no store held the edit in this page alone, and has no row to clear.
    if (edits === undefined || entry.seq === undefined) {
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
    derived = derived.filter((entry) => entry.ordinal > through);
    const covered = recorded.filter((entry) => entry.ordinal <= through);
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
    if (edits !== undefined && seq > 0) {
      await edits.clearThrough(seq);
      for (const ordinal of acknowledged) {
        persistedSeqByOrdinal.delete(ordinal);
      }
    }
    await report();
  };

  void report();

  // Restores the stored rows for the current admission, once its socket has synced: a writable
  // one restores the rows other tabs and earlier pages left. A read-only one restores none and
  // drops none: its copy can hold text the server relayed and Postgres never stored.
  const admit = async (): Promise<void> => {
    const admittedReadOnly = readOnly;
    syncedReadOnly = admittedReadOnly;
    const edits = await ready;
    // Another tab, or a build that tells no tab of its writes, may have changed the rows since
    // this store last read them: the admission's count reads them again.
    edits?.refresh();
    if (destroyed || edits === undefined || admittedReadOnly) {
      await report();
      return;
    }
    try {
      const rows = await edits.restoreRows();
      // The admission was read before the rows were: a socket admitted read-only meanwhile takes
      // none of them, since this listener records nothing then, and a dropped row would be gone.
      if (readOnly) {
        syncedReadOnly = undefined;
        await report();
        return;
      }
      const restored = otherClientsRows(rows);
      if (destroyed || restored.length === 0) {
        await report();
        return;
      }
      // Every row is judged and applied in one synchronous pass, so the scratch copy stays the
      // live document's equal: it takes each row the live document takes, and is copied afresh
      // only after a row it refused, whose parked structs would otherwise hide the next stale
      // row from the same lost history. One document encode, plus one per refused row. A browser
      // check can hold the pass between two rows (`window.__dispatchReplayPause`); the document
      // may take updates from its socket meanwhile, so the scratch is copied afresh after it.
      const pause = typeof window === "undefined" ? undefined : window.__dispatchReplayPause;
      let scratch = scratchOf(doc);
      const applied: { key: PendingKey; copies: Promise<boolean>[]; kept: boolean }[] = [];
      const parked: PendingKey[] = [];
      let emitted = 0;
      const count = () => {
        emitted += 1;
      };
      doc.on("update", count);
      try {
        for (const [index, row] of restored.entries()) {
          if (pause !== undefined && index > 0) {
            await pause(applied.length);
            // A teardown or a read-only admission met during the pause takes no further row:
            // this listener records none of it then, so the row would be applied with no copy.
            if (destroyed || readOnly) break;
            scratch = scratchOf(doc);
          }
          if (addsParking(scratch, row.update)) {
            // Typed against a history the document no longer holds: kept and marked, never sent.
            parked.push(row.key);
            scratch = scratchOf(doc);
            continue;
          }
          const before = recorded.length;
          const ordinal = nextOrdinal;
          emitted = 0;
          // Applying through the live document deliberately reuses the normal local-update path:
          // the provider sends this restored diff and this listener records its new client row,
          // after any held updates it continues; a diff that changes only what the editor derives
          // is held as this tab's own is.
          Y.applyUpdate(doc, row.update, { restored: true });
          applied.push({
            copies: recorded.slice(before).map((entry) => entry.written),
            key: row.key,
            // The row changed the document, and this listener kept nothing of the change: the
            // row is its only copy.
            kept: emitted > 0 && nextOrdinal === ordinal,
          });
        }
      } finally {
        doc.off("update", count);
      }
      if (!destroyed && parked.length > 0) {
        await edits.park(parked);
      }
      // An applied row goes only once every row it was recorded again as is stored, in one
      // IndexedDB write; a row whose new copy the store refused stays (`record`).
      const droppable: PendingKey[] = [];
      for (const row of applied) {
        if (!row.kept && (await Promise.all(row.copies)).every(Boolean)) {
          droppable.push(row.key);
        }
      }
      // A destroy here leaves the rows; the next first sync re-applies them, which changes nothing.
      if (!destroyed && droppable.length > 0) {
        await edits.drop(droppable);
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
        await Promise.all(recorded.map((record) => record.written));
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
          recorded.filter((entry) => entry.stored === false)
        ),
      };
    },
    unconfirmed() {
      const first = recorded.findIndex((entry) => entry.stored !== true);
      return first === -1 ? [] : recorded.slice(first).map(({ at, update }) => ({ at, update }));
    },
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      derived = [];
      doc.off("update", onUpdate);
      // The close is queued on `ready` after the write of each row recorded so far, so it runs
      // after their transactions exist and IndexedDB finishes them. A host whose page unmounts
      // records the editor's last input in this task and waits for nothing (Dispatch's
      // `ProofDocument`): closing the store here, or a `record` that awaited anything before its
      // transaction, would lose that input.
      void ready.then((edits) => edits?.close());
    },
  };
}
