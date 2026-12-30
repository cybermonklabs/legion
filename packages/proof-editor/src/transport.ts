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
    __dispatchHoldSocketSends?: boolean;
  }
}

export type ConnectionStatus = "connecting" | "connected" | "offline";

export interface DocumentConnection {
  readonly awareness: Awareness;
  readonly doc: Doc;
  destroy(): void;
  readmit(): void;
  saved(): Promise<SaveOutcome>;
  onUnsavedChanged(listener: () => void): () => void;
  unsavedRows(): UnloadRow[];
}

export interface ConnectionCallbacks {
  schemaVersion: number;
  schemaCreatable: number;
  deleteCount: number | undefined;
  onAdmission(readOnly: boolean): void;
  onOutsideSchema(): void;
  onUpdateRefused(outcome: Promise<RefusalOutcome>): void;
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

const SILENCE_TIMEOUT_MS = 30_000;
// What a page missed comes in one message, for which the server allows 280 seconds
// (packages/envoy/internal/dispatch/docs/write_queue.go).
const LONGEST_ANSWER_TIMEOUT_MS = 300_000;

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
  let answerTimeoutMs = SILENCE_TIMEOUT_MS;
  const WebSocketPolyfill = class extends globalThis.WebSocket {
    #gaveUp = false;

    constructor(socketUrl: string, protocols?: string | string[]) {
      super(socketUrl, protocols);
      this.addEventListener("open", () => {
        websocket.setConfiguration({
          initialDelay: Math.floor(reconnectDelayMs(0)),
          messageReconnectTimeout: answerTimeoutMs,
        });
        sync?.socketOpened();
      });
      this.addEventListener("close", (event) => {
        if (isUpdateRefusedClose(event)) {
          websocket.shouldConnect = false;
        }
      });
    }

    override close(code?: number, reason?: string): void {
      const { lastMessageReceived, webSocket } = websocket;
      const silent = lastMessageReceived > 0 && Date.now() - lastMessageReceived > answerTimeoutMs;
      if (silent && webSocket === this && !provider.isSynced && !this.#gaveUp) {
        this.#gaveUp = true;
        answerTimeoutMs = Math.min(2 * answerTimeoutMs, LONGEST_ANSWER_TIMEOUT_MS);
      }
      super.close(code, reason);
    }

    override send(data: Parameters<WebSocket["send"]>[0]): void {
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
  const websocket = new HocuspocusProviderWebsocket({
    WebSocketPolyfill,
    connect: false,
    messageReconnectTimeout: SILENCE_TIMEOUT_MS,
    parameters: {
      schema_creatable: callbacks.schemaCreatable,
      schema_version: callbacks.schemaVersion,
      ...(callbacks.deleteCount === undefined ? {} : { delete_count: callbacks.deleteCount }),
      [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
    },
    url,
  });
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
    onSynced: ({ state }) => {
      if (state) {
        answerTimeoutMs = SILENCE_TIMEOUT_MS;
        websocket.setConfiguration({ messageReconnectTimeout: SILENCE_TIMEOUT_MS });
      }
      notifyAdmitted();
    },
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
    onChange: (state) => {
      callbacks.onPending(state);
      for (const listener of [...unsavedListeners]) listener();
    },
    remoteOrigin: provider,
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
