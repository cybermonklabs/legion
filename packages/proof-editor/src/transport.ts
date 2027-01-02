import { HocuspocusProvider, HocuspocusProviderWebsocket, MessageType } from "@hocuspocus/provider";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import {
  DOCUMENT_BUSY_CLOSE_CODE,
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
  WEB_CAPABILITIES_PARAM,
  WEB_CAPABILITY_DOCUMENT_DELETE,
} from "@legion/contracts/dispatch-api-limits";
import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";
import type { Awareness } from "y-protocols/awareness";
import type { Doc } from "yjs";

import { showUnsavedInput } from "./editing-session";
import { capturingOutlineMove } from "./move-capture";
import { openPendingEdits } from "./pending-edits";
import {
  MOVE_HISTORY_PREFIX,
  MOVE_HISTORY_REQUEST,
  MOVE_MESSAGE_PREFIX,
  MOVE_READY_PREFIX,
  newMoveChallenge,
  withMoveChallenge,
} from "./pending-move-store";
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
import { createProofDoc } from "./proof-doc";
import { createDocumentUndoBinding } from "./undo-history-binding";
import { type MoveUndoHistory, readMoveUndoHistory } from "./undo-move-mappings";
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
export type {
  PendingEdits,
  PendingKey,
  RestoredEdit,
  RowWriter,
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
  reconnect(): void;
  saved(): Promise<SaveOutcome>;
  onUnsavedChanged(listener: () => void): () => void;
  unsavedRows(): UnloadRow[];
}

export interface ConnectionCallbacks {
  schemaVersion: number;
  schemaCreatable: number;
  deleteCount: number | undefined;
  onAdmission(readOnly: boolean): void;
  onBusy(busy: boolean): void;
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
  parameters?: Readonly<Record<string, string>>;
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

const AUTH_TOKEN = 0;

const SILENCE_TIMEOUT_MS = 30_000;
const HIDDEN_SILENCE_TIMEOUT_MS = 180_000;
const LONGEST_ANSWER_TIMEOUT_MS = 300_000;
const HANDSHAKE_MS = 10_000;
const LONGEST_HANDSHAKE_MS = 80_000;
const FIRST_MESSAGE_MS = 5_000;
const AWARENESS_ANSWER_MS = 2_000;
const HISTORY_ANSWER_MS = 10_000;

const pageHidden = () => globalThis.document?.visibilityState === "hidden";

class DocumentWebsocket extends HocuspocusProviderWebsocket {
  private shownAt = 0;

  constructor(
    private readonly awaitsAnswer: () => boolean,
    configuration: ConstructorParameters<typeof HocuspocusProviderWebsocket>[0]
  ) {
    super(configuration);
  }

  shown(): void {
    this.shownAt = Date.now();
  }

  override checkConnection(): void {
    const now = Date.now();
    const judges = pageHidden()
      ? this.awaitsAnswer() || now - this.lastMessageReceived > HIDDEN_SILENCE_TIMEOUT_MS
      : now - this.shownAt > SILENCE_TIMEOUT_MS;
    if (judges) {
      super.checkConnection();
    }
  }

  redial(): void {
    const unanswered = this.connectionAttempt !== null;
    this.setConfiguration({ initialDelay: 0 });
    this.emit("close", { event: { code: 1000, reason: "" } });
    if (unanswered) {
      void this.connect();
    }
  }
}

class DocumentProvider extends HocuspocusProvider {
  constructor(
    private readonly holdsBack: () => boolean,
    configuration: ConstructorParameters<typeof HocuspocusProvider>[0]
  ) {
    super(configuration);
  }

  override documentUpdateHandler(update: Uint8Array, origin: unknown): void {
    if (origin !== this && this.holdsBack()) {
      return;
    }
    super.documentUpdateHandler(update, origin);
  }

  sendUpdate(update: Uint8Array): void {
    super.documentUpdateHandler(update, undefined);
  }
}

export function createDocumentConnection({
  artifactId,
  parameters,
  url,
  reconnectDelayMs,
  callbacks,
}: DocumentConnectionOptions): DocumentConnection {
  let sync: PendingSync | undefined;
  const doc = createProofDoc({ gcFilter: () => sync?.mayCollect() ?? true });
  let destroyed = false;
  let announced = false;
  let provider: DocumentProvider;
  let admitted: { readOnly: boolean; socket: WebSocket } | undefined;
  let readmitOnAnswer: WebSocket | undefined;
  let answerTimeoutMs = SILENCE_TIMEOUT_MS;
  let handshakeMs = HANDSHAKE_MS;
  let silent: { opened: boolean; until: number } | undefined;
  let focusTimer: ReturnType<typeof setTimeout> | undefined;
  const challenges = new WeakMap<WebSocket, string>();
  let moveNegotiated = false;
  let readySocket: WebSocket | undefined;
  let undoSocket: WebSocket | undefined;
  const historyRetired = new WeakSet<WebSocket>();
  let historyRedialed = false;
  let historyAsk:
    | {
        socket: WebSocket;
        reply: Promise<MoveUndoHistory | undefined>;
        answer(history: MoveUndoHistory | undefined): void;
      }
    | undefined;
  const answerHistory = (history: MoveUndoHistory | undefined) => {
    const ask = historyAsk;
    historyAsk = undefined;
    ask?.answer(history);
  };
  const undoBinding = createDocumentUndoBinding({
    artifactId,
    doc,
    login: callbacks.writer.login,
    requestHistory: () => requestMoveHistory(),
  });
  const clearFocusTimer = () => {
    clearTimeout(focusTimer);
    focusTimer = undefined;
  };
  const replaceAfter = (socket: WebSocket, ms: number) => {
    clearFocusTimer();
    const unsent = socket.bufferedAmount;
    const replace = () => {
      focusTimer = undefined;
      if (destroyed || !websocket.shouldConnect || websocket.webSocket !== socket) {
        return;
      }
      if (socket.bufferedAmount < unsent) {
        replaceAfter(socket, ms);
        return;
      }
      if (silent?.opened === false) {
        handshakeMs = Math.min(handshakeMs * 2, LONGEST_HANDSHAKE_MS);
      }
      websocket.redial();
    };
    if (ms > 0) {
      focusTimer = setTimeout(replace, ms);
    } else {
      replace();
    }
  };
  const WebSocketPolyfill = class extends globalThis.WebSocket {
    constructor(socketUrl: string, protocols?: string | string[]) {
      const challenge = newMoveChallenge();
      super(withMoveChallenge(socketUrl, challenge), protocols);
      challenges.set(this, challenge);
      answerHistory(undefined);
      clearFocusTimer();
      silent = { opened: false, until: Date.now() + handshakeMs };
      const isCurrent = () => websocket.webSocket === (this as WebSocket);
      this.addEventListener("open", () => {
        if (!isCurrent()) {
          return;
        }
        silent = { opened: true, until: Date.now() + FIRST_MESSAGE_MS };
        if (focusTimer !== undefined) {
          replaceAfter(this, FIRST_MESSAGE_MS);
        }
        websocket.setConfiguration({
          initialDelay: Math.floor(reconnectDelayMs(0)),
          messageReconnectTimeout: answerTimeoutMs,
        });
        sync?.socketOpened();
      });
      this.addEventListener("message", () => {
        if (isCurrent()) {
          silent = undefined;
          clearFocusTimer();
        }
      });
      this.addEventListener("close", (event) => {
        if (historyAsk?.socket === this) {
          answerHistory(undefined);
        }
        if (!isCurrent()) {
          return;
        }
        clearFocusTimer();
        readySocket = undefined;
        sync?.socketClosed();
        if (isUpdateRefusedClose(event)) {
          websocket.shouldConnect = false;
        }
      });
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
  const websocket = new DocumentWebsocket(() => sync?.awaitsAnswer() ?? false, {
    WebSocketPolyfill,
    connect: false,
    messageReconnectTimeout: SILENCE_TIMEOUT_MS,
    parameters: {
      ...parameters,
      schema_creatable: callbacks.schemaCreatable,
      schema_version: callbacks.schemaVersion,
      ...(callbacks.deleteCount === undefined ? {} : { delete_count: callbacks.deleteCount }),
      [WEB_CAPABILITIES_PARAM]: WEB_CAPABILITY_DOCUMENT_DELETE,
    },
    url,
  });
  const requestMoveHistory = (): Promise<MoveUndoHistory | undefined> => {
    const socket = websocket.webSocket;
    if (destroyed || socket === null || socket !== readySocket || historyRetired.has(socket)) {
      return Promise.resolve(undefined);
    }
    if (historyAsk?.socket === socket) {
      return historyAsk.reply;
    }
    const { promise, resolve } = Promise.withResolvers<MoveUndoHistory | undefined>();
    const unanswered = setTimeout(() => {
      if (historyAsk?.socket !== socket) {
        return;
      }
      historyRetired.add(socket);
      answerHistory(undefined);
      if (!historyRedialed) {
        historyRedialed = true;
        replaceAfter(socket, 0);
      }
    }, HISTORY_ANSWER_MS);
    historyAsk = {
      answer: (history) => {
        clearTimeout(unanswered);
        resolve(history);
      },
      reply: promise,
      socket,
    };
    provider.sendStateless(MOVE_HISTORY_REQUEST);
    const auth = createEncoder();
    writeVarString(auth, artifactId);
    writeVarUint(auth, MessageType.Auth);
    writeVarUint(auth, AUTH_TOKEN);
    writeVarString(auth, String(callbacks.schemaVersion));
    websocket.send(toUint8Array(auth));
    return promise;
  };
  const moveStateless = (socket: WebSocket, challenge: string, payload: string): void => {
    if (payload === MOVE_READY_PREFIX + challenge) {
      if (historyAsk?.socket === socket) {
        answerHistory(undefined);
      }
      if (provider.isAuthenticated && provider.authorizedScope !== "readonly") {
        moveNegotiated = true;
        readySocket = socket;
        sync?.moveReady();
      }
      return;
    }
    const prefix = `${MOVE_HISTORY_PREFIX}${challenge}:`;
    if (!payload.startsWith(prefix) || historyAsk?.socket !== socket) {
      return;
    }
    let history: MoveUndoHistory | undefined;
    try {
      history = readMoveUndoHistory(payload.slice(prefix.length));
      historyRedialed = false;
    } catch (error) {
      console.error("The document server sent an unreadable move history", error);
    }
    answerHistory(history);
  };
  const admitUndo = async (): Promise<void> => {
    try {
      const restored = await (sync?.replayed() ?? Promise.resolve(true));
      if (!destroyed) {
        await undoBinding.admitted(restored);
      }
    } catch (error) {
      console.error("Could not restore this document's Undo history", error);
    }
  };
  const notifyAdmitted = () => {
    if (!provider.isSynced || !provider.isAuthenticated) {
      return;
    }
    const restoring = sync?.synced().catch((error: unknown) => {
      console.error("Could not restore this document's pending browser edits", error);
    });
    const socket = websocket.webSocket;
    if (socket === null || socket === undoSocket) {
      return;
    }
    undoSocket = socket;
    const first = !announced;
    announced = true;
    void Promise.resolve(restoring).then(async () => {
      if (destroyed) {
        return;
      }
      await admitUndo();
      if (first && !destroyed) {
        callbacks.onSynced();
      }
    });
  };
  const holdsBack = () =>
    (moveNegotiated && !provider.isAuthenticated) ||
    capturingOutlineMove(doc) ||
    (sync?.holdsBack() ?? false);
  provider = new DocumentProvider(holdsBack, {
    document: doc,
    name: artifactId,
    onAuthenticated: () => {
      handshakeMs = HANDSHAKE_MS;
      const readOnly = provider.authorizedScope === "readonly";
      const socket = websocket.webSocket;
      if (socket !== null && (historyAsk?.socket === socket || historyRetired.has(socket))) {
        if (readOnly) {
          answerHistory(undefined);
        } else if (admitted?.socket === socket && !admitted.readOnly) {
          return;
        }
      }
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
      callbacks.onBusy(false);
      callbacks.onAdmission(readOnly);
      notifyAdmitted();
    },
    onClose: ({ event }) => {
      callbacks.onBusy(event.code === DOCUMENT_BUSY_CLOSE_CODE);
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
      const socket = websocket.webSocket;
      const challenge = socket === null ? undefined : challenges.get(socket);
      if (socket !== null && challenge !== undefined && payload.startsWith(MOVE_MESSAGE_PREFIX)) {
        moveStateless(socket, challenge, payload);
        return;
      }
      if (!payload.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX)) {
        return;
      }
      const seed = refusalSeed(payload.slice(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX.length));
      if (seed === undefined) {
        console.error("The document server's refusal message names no update", payload);
      }
      sync?.refusalSeen(seed);
    },
    onDisconnect: () => {
      const { lastMessageReceived } = websocket;
      const silent = lastMessageReceived > 0 && Date.now() - lastMessageReceived > answerTimeoutMs;
      if (silent && !provider.isSynced) {
        answerTimeoutMs = Math.min(2 * answerTimeoutMs, LONGEST_ANSWER_TIMEOUT_MS);
      }
      provider.synced = false;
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
    undoBinding.destroy();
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
    send: (update) => provider.sendUpdate(update),
    sendStateless: (payload) => provider.sendStateless(payload),
    deleteCount: callbacks.deleteCount,
    writer: callbacks.writer,
    store: openPendingEdits(artifactId, doc.clientID, callbacks.deleteCount, callbacks.writer),
  });
  void websocket.connect();
  const testOnceShown = () => {
    if (!pageHidden()) {
      websocket.shown();
      connection.reconnect();
    }
  };
  globalThis.document?.addEventListener("visibilitychange", testOnceShown);
  const connection: DocumentConnection = {
    awareness,
    destroy() {
      if (destroyed) {
        return;
      }
      destroyed = true;
      globalThis.document?.removeEventListener("visibilitychange", testOnceShown);
      clearFocusTimer();
      answerHistory(undefined);
      undoBinding.destroy();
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
    reconnect() {
      if (destroyed || !websocket.shouldConnect) {
        return;
      }
      const socket = websocket.webSocket;
      if (socket === null) {
        websocket.setConfiguration({ initialDelay: 0 });
        void websocket.connect();
        return;
      }
      if (focusTimer !== undefined) {
        return;
      }
      if (silent !== undefined) {
        replaceAfter(socket, silent.until - Date.now());
        return;
      }
      if (admitted?.socket !== socket || !provider.isSynced || !provider.isAuthenticated) {
        return;
      }
      replaceAfter(socket, AWARENESS_ANSWER_MS);
      const question = createEncoder();
      writeVarString(question, artifactId);
      writeVarUint(question, MessageType.QueryAwareness);
      websocket.send(toUint8Array(question));
    },
    onUnsavedChanged(listener: () => void) {
      unsavedListeners.add(listener);
      return () => unsavedListeners.delete(listener);
    },
    saved() {
      return sync?.saved() ?? Promise.resolve({ unsaved: [] });
    },
    unsavedRows() {
      return (sync?.unconfirmed() ?? []).map((edit) => ({
        ...edit,
        artifactId,
        clientId: doc.clientID,
        deletes: callbacks.deleteCount,
        document: callbacks.writer.document,
        login: callbacks.writer.login,
      }));
    },
  };
  return connection;
}
