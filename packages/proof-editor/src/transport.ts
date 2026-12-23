
import { HocuspocusProvider, HocuspocusProviderWebsocket } from "@hocuspocus/provider";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import {
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts/dispatch-api-limits";
import type { Awareness } from "y-protocols/awareness";
import { Doc } from "yjs";

import { showUnsavedInput } from "./editing-session";
import { openPendingEdits } from "./pending-edits";
import type { RowWriter } from "./pending-rows";
import {
  NOTHING_DROPPED,
  type PendingState,
  type PendingSync,
  type RefusalOutcome,
  type SaveOutcome,
  startPendingSync,
  unsavedEntriesOfRows,
} from "./pending-sync";
import type { UnloadRow } from "./unload-fallback";

/** Shows each of `rows`, input a page kept as it went that the store would not take, as unsaved
 *  input of its document, with its text (`showUnsavedInput`): the rows of `login`, the signed-in
 *  login, and the rows that name none, as a store reads its rows. Another login's stay unshown. */
export function showKeptInputNotSaved(rows: readonly UnloadRow[], login: string | undefined): void {
  const byDocument = new Map<string, UnloadRow[]>();
  for (const row of rows) {
    if (row.login !== undefined && row.login !== login) continue;
    byDocument.set(row.artifactId, [...(byDocument.get(row.artifactId) ?? []), row]);
  }
  for (const [artifactId, kept] of byDocument) {
    showUnsavedInput(artifactId, unsavedEntriesOfRows(kept));
  }
}

export { type KeptEntry, keptEntries, watchDocument } from "./kept-text";
export { openPendingEdits } from "./pending-edits";
export {
  type PendingEdits,
  type PendingKey,
  type RestoredEdit,
  type RowWriter,
} from "./pending-rows";
export {
  type PendingState,
  type PendingSync,
  type PendingSyncOptions,
  type RefusalOutcome,
  type SaveOutcome,
  startPendingSync,
  type UnsavedEntry,
} from "./pending-sync";

declare global {
  interface Window {
    /** A browser check sets this to hold the page's document sockets: while it is true, a socket
     *  sends nothing, so an edit typed meanwhile is a saved row the server never received. The
     *  page never sets it. */
    __dispatchHoldSocketSends?: boolean;
  }
}

export type ConnectionStatus = "connecting" | "connected" | "offline";

export interface DocumentConnection {
  readonly awareness: Awareness;
  readonly doc: Doc;
  destroy(): void;
  readmit(): void;
  /**
   * Settles once each edit this connection's page recorded so far, and each it records while this
   * waits, is a saved row, or the store refused it, with what the store answered
   * (`PendingSync.saved`): a host about to tear its editor down waits for it
   * (`ProofEditorConstruction.saveInputBeforeTeardown`), and shows a refused edit as unsaved.
   */
  saved(): Promise<SaveOutcome>;
  /**
   * Calls `listener` whenever what the store holds of this connection's edits changes - a write it
   * took or refused, an acknowledgement that cleared a row - and answers a function that stops it.
   * The document's editing session reads `saved` again at each call, so the input it shows as not
   * saved follows those changes (`@legion/proof-editor/editing-session`).
   */
  onUnsavedChanged(listener: () => void): () => void;
  /**
   * Each edit this connection's page recorded that no store is known to hold yet, as the row its
   * store would hold, in this task (`PendingSync.unconfirmed`): what a page being left keeps in
   * `localStorage`, since it cannot wait for its store (`./unload-fallback.ts`).
   */
  unsavedRows(): UnloadRow[];
}

export interface ConnectionCallbacks {
  schemaVersion: number;
  schemaCreatable: number;
  /**
   * document's to store. `undefined` when that answer carried none, as a server that reads no
   * count answers; the socket then sends none, and a server that reads the count holds it to a
   * count of 0, so it closes it with 4410 (`DOCUMENT_DELETED_CLOSE_CODE`) once the document has
   * been deleted.
   */
  deleteCount: number | undefined;
  onAdmission(readOnly: boolean): void;
  onOutsideSchema(): void;
  onUpdateRefused(outcome: Promise<RefusalOutcome>): void;
  /**
   * Fires when the server refuses an update this page sent, just before the pending sync stops
   * recording local edits (`onUpdateRefused`): the host has its editor take, in this task, the
   * input it holds that it has not read yet - an open input-method composition included - so
   * that input is a row the refusal judges, kept or parked as work the page cannot send, and not
   * an update the page ignores. A host with no editor leaves it out.
   */
  readUnreadInput?(): void;
  onDeletedSinceOpened(): void;
  onStatus(state: ConnectionStatus): void;
  onPending(state: PendingState): void;
  onSynced(): void;
  writer: RowWriter;
}

export interface DocumentConnectionOptions {
  artifactId: string;
  url: string;
  reconnectDelayMs: (attempt: number) => number;
  callbacks: ConnectionCallbacks;
}

export function refusalSeed(payload: string): Map<number, number> | undefined {
  let pairs: unknown;
  try {
    pairs = JSON.parse(payload);
  } catch {
    return undefined;
  }
  if (!Array.isArray(pairs) || pairs.length === 0) {
    return undefined;
  }
  const seed = new Map<number, number>();
  for (const pair of pairs) {
    if (
      !Array.isArray(pair) ||
      pair.length !== 2 ||
      !pair.every((value) => Number.isSafeInteger(value) && value >= 0)
    ) {
      return undefined;
    }
    const [client, clock] = pair as [number, number];
    seed.set(client, Math.min(clock, seed.get(client) ?? clock));
  }
  return seed;
}

function isUpdateRefusedClose(event: { code: number; reason: string }): boolean {
  return (
    event.code === DOCUMENT_TOO_LARGE_CLOSE_CODE &&
    event.reason === DOCUMENT_UPDATE_REFUSED_CLOSE_REASON
  );
}

export function createDocumentConnection({
  artifactId,
  url,
  reconnectDelayMs,
  callbacks,
}: DocumentConnectionOptions): DocumentConnection {
  let sync: PendingSync | undefined;
  const doc = new Doc({ gcFilter: () => sync?.mayCollect() ?? true });
  let destroyed = false;
  let announced = false;
  let provider: HocuspocusProvider;
  let admitted: { readOnly: boolean; socket: WebSocket } | undefined;
  let readmitOnAnswer: WebSocket | undefined;
  const WebSocketPolyfill = class extends globalThis.WebSocket {
    constructor(socketUrl: string, protocols?: string | string[]) {
      super(socketUrl, protocols);
      this.addEventListener("open", () => {
        websocket.setConfiguration({ initialDelay: Math.floor(reconnectDelayMs(0)) });
        sync?.socketOpened();
      });
      this.addEventListener("close", (event) => {
        if (isUpdateRefusedClose(event)) {
          websocket.shouldConnect = false;
        }
      });
    }

    override send(data: Parameters<WebSocket["send"]>[0]): void {
      // A held frame never reaches the socket, so the pending sync counts no frame of it written,
      // and no acknowledgement clears a row for it.
      if (typeof window !== "undefined" && window.__dispatchHoldSocketSends === true) {
        return;
      }
      if (!(data instanceof Uint8Array)) {
        super.send(data);
        return;
      }
      const outgoing = sync === undefined ? data : sync.filterOutgoing(data);
      if (outgoing === undefined) {
        return;
      }
      super.send(outgoing);
      sync?.frameWritten(outgoing);
    }
  };
  // `schema_creatable` ignores that parameter, and one that predates `delete_count` or
  // `web_capabilities` ignores those. The count is left out, not sent as a word, when the read
  // that opened this connection answered none, as only a server of the build before the count
  // answers: a server that checks the count then holds the socket to 0. The capability goes with
  // every socket, with a count or without: a server that reads it takes a socket without it for
  // an earlier page's, which it refuses at a count above 0.
  const websocket = new HocuspocusProviderWebsocket({
    WebSocketPolyfill,
    connect: false,
    parameters: {
      schema_creatable: callbacks.schemaCreatable,
      schema_version: callbacks.schemaVersion,
      ...(callbacks.deleteCount === undefined ? {} : { delete_count: callbacks.deleteCount }),
      [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
    },
    url,
  });
  // whichever comes last. Dispatch's server writes its SyncStep1 before it answers the socket's
  // token and its SyncStep2 after that answer, so the SyncStep2 does. A writable admission
  // restores the rows other tabs stored, judging each against this document; before the
  // reconnect's sync applies, the document lacks what the server took meanwhile, so a row that
  // builds on it would look as if it were typed against a rebuilt history and be dropped. The
  // provider reports each once per socket: `synced` only as `isSynced` changes, which a close
  // resets, and `authenticated` once per Authenticated frame, which the server sends once in
  // answer to the one token each socket sends. So this hands the pending sync one admission per
  // socket, and `synced()` takes a repeated one as a no-op all the same.
  const notifyAdmitted = () => {
    if (!provider.isSynced || !provider.isAuthenticated) {
      return;
    }
    const restoring = sync?.synced().catch((error: unknown) => {
      console.error("Could not restore this document's pending browser edits", error);
    });
    if (announced) {
      return;
    }
    announced = true;
    void restoring?.then(() => {
      if (!destroyed) {
        callbacks.onSynced();
      }
    });
  };
  provider = new HocuspocusProvider({
    document: doc,
    name: artifactId,
    onAuthenticated: () => {
      const readOnly = provider.authorizedScope === "readonly";
      const socket = websocket.webSocket;
      if (socket !== null && socket === readmitOnAnswer) {
        readmitOnAnswer = undefined;
        if (readOnly) {
          socket.close();
          return;
        }
      }
      if (socket !== null) {
        admitted = { readOnly, socket };
      }
      sync?.authenticated(readOnly);
      callbacks.onAdmission(readOnly);
      notifyAdmitted();
    },
    onClose: ({ event }) => {
      if (isUpdateRefusedClose(event)) {
        provider.disconnect();
        // The editor's unread input becomes a row before `refused()` stops the recording.
        callbacks.readUnreadInput?.();
        callbacks.onUpdateRefused(sync?.refused() ?? Promise.resolve(NOTHING_DROPPED));
        return;
      }
      if (event.code === DOCUMENT_SCHEMA_CLOSE_CODE) {
        provider.disconnect();
        if (event.reason === DOCUMENT_REBUILT_CLOSE_REASON) {
          void (sync?.rebuilt() ?? Promise.resolve()).then(() => {
            if (!destroyed) {
              callbacks.onOutsideSchema();
            }
          });
          return;
        }
        callbacks.onOutsideSchema();
      } else if (event.code === DOCUMENT_DELETED_CLOSE_CODE) {
        provider.disconnect();
        callbacks.onDeletedSinceOpened();
      }
    },
    onMessage: ({ event }) => {
      if (event.data instanceof ArrayBuffer) {
        void sync?.frameReceived(new Uint8Array(event.data));
      }
    },
    onStateless: ({ payload }) => {
      if (!payload.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX)) {
        return;
      }
      const seed = refusalSeed(payload.slice(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX.length));
      if (seed === undefined) {
        console.error("The document server's refusal message names no update", payload);
      }
      sync?.refusalSeen(seed);
    },
    onStatus: ({ status }) => callbacks.onStatus(status === "disconnected" ? "offline" : status),
    onSynced: notifyAdmitted,
    preserveConnection: false,
    token: String(callbacks.schemaVersion),
    websocketProvider: websocket,
  });
  const awareness = provider.awareness;
  if (awareness === null) {
    provider.destroy();
    websocket.destroy();
    doc.destroy();
    throw new Error("Dispatch document provider did not create awareness.");
  }
  const unsavedListeners = new Set<() => void>();
  sync = startPendingSync({
    artifactId,
    doc,
    // Each report of what the store holds goes to the host and to this connection's own readers:
    // the document's editing session reads `saved` again at each (`onUnsavedChanged`).
    onChange: (state) => {
      callbacks.onPending(state);
      for (const listener of [...unsavedListeners]) listener();
    },
    remoteOrigin: provider,
    // The provider's own path for a local update, which sends it as an Update frame through this
    // socket's `send`, so the frame is counted like any other. Its origin is not the provider's,
    // so the provider sends these bytes.
    send: (update) => provider.documentUpdateHandler(update, sync),
    deleteCount: callbacks.deleteCount,
    writer: callbacks.writer,
    store: openPendingEdits(artifactId, doc.clientID, callbacks.deleteCount, callbacks.writer),
  });
  void websocket.connect();
  return {
    awareness,
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      sync?.destroy();
      provider.destroy();
      websocket.destroy();
      doc.destroy();
    },
    doc,
    readmit() {
      const socket = websocket.webSocket;
      if (destroyed || socket === null) {
        return;
      }
      if (admitted === undefined || admitted.socket !== socket) {
        readmitOnAnswer = socket;
        return;
      }
      if (admitted.readOnly) {
        socket.close();
      }
    },
    onUnsavedChanged(listener: () => void) {
      unsavedListeners.add(listener);
      return () => unsavedListeners.delete(listener);
    },
    saved() {
      return sync?.saved() ?? Promise.resolve({ unsaved: [] });
    },
    unsavedRows() {
      return (sync?.unconfirmed() ?? []).map(({ at, update }) => ({
        artifactId,
        at,
        clientId: doc.clientID,
        deletes: callbacks.deleteCount,
        document: callbacks.writer.document,
        login: callbacks.writer.login,
        update,
      }));
    },
  };
}
