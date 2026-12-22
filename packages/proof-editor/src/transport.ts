/**
 * `@legion/proof-editor/transport`: a Dispatch document's live connection - its Yjs document, the
 * Hocuspocus provider and socket that sync it with the server, and the store of the edits the
 * server has not taken yet (`./pending-edits.ts`, `./pending-sync.ts`).
 *
 * It is an entry apart from the editor (`.`), so a host loads it as a chunk of its own, with the
 * first document that connects: Hocuspocus and Yjs, without Milkdown. A host draws the editor over
 * the connection's `doc` and `awareness`.
 */

import {
  HocuspocusProvider,
  HocuspocusProviderWebsocket,
  MessageType,
  WebSocketStatus,
} from "@hocuspocus/provider";
import type { BlockSchema } from "@legion/contracts";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import {
  type CreationHoldShown,
  DOCUMENT_CREATION_MESSAGE_PREFIX,
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { createDecoder, readVarString, readVarUint } from "lib0/decoding";
import type { Awareness } from "y-protocols/awareness";
import { Doc } from "yjs";

import {
  type CreationHold,
  createCreationHold,
  creationHoldOf,
  creationWordOf,
} from "./creation-hold";
import { openPendingEdits, type RowWriter } from "./pending-edits";
import {
  NOTHING_DROPPED,
  type PendingState,
  type PendingSync,
  type RefusalOutcome,
  startPendingSync,
} from "./pending-sync";

export {
  type CreationHold,
  type CreationState,
  HELD_BY_THE_ROLL,
} from "./creation-hold";

export { type KeptEntry, keptEntries } from "./kept-text";
export {
  openPendingEdits,
  type PendingEdits,
  type PendingKey,
  type RestoredEdit,
  type RowWriter,
} from "./pending-edits";
export {
  type PendingState,
  type PendingSync,
  type PendingSyncOptions,
  type RefusalOutcome,
  startPendingSync,
} from "./pending-sync";

/** What the connection reports of its socket: the provider's status, with its `disconnected`
 *  read as `offline`. */
export type ConnectionStatus = "connecting" | "connected" | "offline";

export interface DocumentConnection {
  readonly awareness: Awareness;
  /** What the page learned of creation from this connection's admissions and refusals
   *  (`./creation-hold.ts`), kept while its socket is closed: the editor drawn over the connection
   *  reads it. */
  readonly creation: CreationHold;
  readonly doc: Doc;
  destroy(): void;
  /**
   * Has the server decide a read-only admission again: the server decides a socket's admission
   * once, as it connects, so this closes a socket admitted read-only, the provider reconnects as
   * it does after any close the server makes, and the new socket's admission reaches
   * `onAdmission` and the pending sync. A socket admitted writable keeps its admission. A socket
   * the server has not answered yet may be one the provider opened after the server's own close,
   * which the server admits as it decides now, so its answer decides: a read-only one closes it,
   * unreported. Closing that socket regardless would cost a second reconnect, and its draw. A
   * connection the server closed for a refused update stays stopped: its host reads the document
   * into a new connection.
   */
  readmit(): void;
  /**
   * Opens a socket again for a connection a `DOCUMENT_SCHEMA_CLOSE_CODE` close other than the
   * rebuild stopped (`onOutsideSchemaClose`), on the same document and pending sync, so the new
   * socket's admission restores and sends what the person typed while it was closed. It does
   * nothing for a connection no such close stopped.
   */
  reconnect(): void;
}

export interface ConnectionCallbacks {
  /** The manifest of the editor this connection serves, whose `version` is V. */
  blockSchema: BlockSchema;
  /** R, the highest `since` among the elements that editor may create (`schemaCreatable`). */
  schemaCreatable: number;
  /**
   * How many times the document had been deleted when the admission's read of its text answered
   * (`ArtifactText.delete_count`), sent with every socket this connection opens, so the server
   * refuses a socket whose count is below the document's: the document was deleted after this
   * page read it, and what the page holds of it, or kept of it in IndexedDB, is not the
   * document's to store. `undefined` when that answer carried none, a server of the build
   * before; the socket then sends none and the server admits it as before.
   */
  deleteCount: number | undefined;
  onAdmission(readOnly: boolean): void;
  /**
   * Fires when the server refuses the socket because the page sent history a rebuild of the
   * document replaced (`DOCUMENT_REBUILT_CLOSE_REASON`), once the pending sync has kept the row it
   * refused; and for any other `DOCUMENT_SCHEMA_CLOSE_CODE` close where the host gives no
   * `onOutsideSchemaClose`. The connection has stopped reconnecting; a fresh read decides what
   * comes next.
   */
  onOutsideSchema(): void;
  /**
   * Fires when the server closes the socket with `DOCUMENT_SCHEMA_CLOSE_CODE` for any reason but
   * the rebuild: the process that answered reads the stored document as outside its schema, which
   * may be another build's, or a schema switch closed the socket. The connection has stopped
   * reconnecting and keeps its document and its pending sync, which stores what the person types
   * as rows, as it does offline; `reconnect` opens a socket again once a read admits the page.
   */
  onOutsideSchemaClose?(): void;
  /**
   * Fires when the server refuses an update this page sent and closes the socket for it. The
   * connection has stopped reconnecting and records no local edit from now on, so the host stops
   * its editor taking edits at once. `outcome` settles once the pending store no longer holds the
   * refused edits and those that depend on it, with how many of the person's edits were not saved
   * and whether the store changed at all; the host then reads the document again.
   */
  onUpdateRefused(outcome: Promise<RefusalOutcome>): void;
  /**
   * Fires when the server closes the socket with `DOCUMENT_DELETED_CLOSE_CODE`: the document was
   * deleted after this connection's read of it, or the socket joined a room that did not hold the
   * document that read answered. The connection has stopped reconnecting, since the provider would
   * send the same count, and the same copy of the document, again; the host drops the connection
   * and its copy and reads the document again, which opens a new connection with the count of that
   * read. That connection keeps the rows the browser kept at a lower count and sends none of them
   * (`restoreRows`).
   */
  onDeletedSinceOpened(): void;
  onStatus(state: ConnectionStatus): void;
  /** Reports browser-held edits as IndexedDB changes or this admission's restore completes. */
  onPending(state: PendingState): void;
  /** Fires once, when the server's first sync completes after admission. */
  onSynced(): void;
  /** What each row this connection's page writes records: the signed-in login, whose rows alone,
   *  with the rows of no login, the connection restores and counts, and the document. */
  writer: RowWriter;
}

export interface DocumentConnectionOptions {
  /** The document's artifact: the room the provider joins, and the key its stored edits live under. */
  artifactId: string;
  /** The document's socket address. */
  url: string;
  /** The wait in milliseconds before reconnect attempt `attempt`; the connection asks for attempt
   *  0, the first after a connection was lost, each time a socket opens. */
  reconnectDelayMs: (attempt: number) => number;
  callbacks: ConnectionCallbacks;
}

/** What the server's refusal message names: each refused Yjs client at its smallest refused clock,
 *  and, for a refusal because creation is held, what holds it. */
export interface RefusalSeed {
  items: Map<number, number>;
  held: CreationHoldShown | undefined;
}

/**
 * The seed of the server's refusal message, the payload after
 * `DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX`: a JSON array of `[client, clock]` pairs, or, for a
 * refusal because creation is held, an object holding those pairs as `items` and the hold's tagged
 * form as `held`. A payload that is neither, or names no pair, is no seed.
 * `tests/refusal-trace.test.ts` reads the payloads the server wrote with it.
 */
export function refusalSeed(payload: string): RefusalSeed | undefined {
  let parsed: unknown;
  try {
    parsed = JSON.parse(payload);
  } catch {
    return undefined;
  }
  let pairs = parsed;
  let held: CreationHoldShown | undefined;
  if (!Array.isArray(parsed)) {
    if (typeof parsed !== "object" || parsed === null) {
      return undefined;
    }
    const object = parsed as Record<string, unknown>;
    held = creationHoldOf(object.held);
    if (held === undefined) {
      return undefined;
    }
    pairs = object.items;
  }
  if (!Array.isArray(pairs) || pairs.length === 0) {
    return undefined;
  }
  const items = new Map<number, number>();
  for (const pair of pairs) {
    if (
      !Array.isArray(pair) ||
      pair.length !== 2 ||
      !pair.every((value) => Number.isSafeInteger(value) && value >= 0)
    ) {
      return undefined;
    }
    const [client, clock] = pair as [number, number];
    items.set(client, Math.min(clock, items.get(client) ?? clock));
  }
  return { held, items };
}

/** Whether the server closed the socket for an update this page sent. */
function isUpdateRefusedClose(event: { code: number; reason: string }): boolean {
  return (
    event.code === DOCUMENT_TOO_LARGE_CLOSE_CODE &&
    event.reason === DOCUMENT_UPDATE_REFUSED_CLOSE_REASON
  );
}

/** The creation word `frame` carries, a frame the server sent, where it is a Stateless message
 *  with the creation prefix; undefined for every other frame. */
function creationWordIn(frame: Uint8Array): CreationHoldShown | undefined {
  try {
    const decoder = createDecoder(frame);
    readVarString(decoder); // the document name
    if (readVarUint(decoder) !== MessageType.Stateless) {
      return undefined;
    }
    const payload = readVarString(decoder);
    return payload.startsWith(DOCUMENT_CREATION_MESSAGE_PREFIX)
      ? creationWordOf(payload.slice(DOCUMENT_CREATION_MESSAGE_PREFIX.length))
      : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Opens a document's live connection: a fresh Yjs document, a Hocuspocus provider over a socket of
 * its own, and the pending sync that stores what the server has not taken yet. It connects
 * synchronously, so a host has one place to react to the connection.
 */
export function createDocumentConnection({
  artifactId,
  url,
  reconnectDelayMs,
  callbacks,
}: DocumentConnectionOptions): DocumentConnection {
  // `connect: false` below means this class cannot instantiate a socket until `sync` is assigned
  // after the provider exists; the explicit `websocket.connect()` is deliberately last.
  let sync: PendingSync | undefined;
  // Yjs keeps the content an edit of this page deleted until the server answers that edit, so a
  // refusal can take the deletion back (`PendingSync.mayCollect`).
  const doc = new Doc({ gcFilter: () => sync?.mayCollect() ?? true });
  let destroyed = false;
  // Whether any admission has been handed to the pending sync: the first one's restore ends in
  // the host's `onSynced`.
  let announced = false;
  let provider: HocuspocusProvider;
  // The socket the server last answered (its Authenticated frame), and whether it admitted that
  // socket read-only.
  let admitted: { readOnly: boolean; socket: WebSocket } | undefined;
  // The socket a readmit found unanswered: a read-only answer closes it (`readmit`). It may name
  // a socket that closed before it answered; no later socket can equal that one, so each later
  // socket is judged by its own admission, as if no readmit had found it.
  let readmitOnAnswer: WebSocket | undefined;
  const creation = createCreationHold();
  // Whether the next frame the socket receives is the one right after its Authenticated, which
  // holds this release's creation word, and whether that socket's admission held one: undefined
  // until that frame arrives.
  let wordDue = false;
  let wordOnSocket: boolean | undefined;
  // Whether a `DOCUMENT_SCHEMA_CLOSE_CODE` close other than the rebuild stopped the connection.
  let stoppedOutsideSchema = false;
  const WebSocketPolyfill = class extends globalThis.WebSocket {
    constructor(socketUrl: string, protocols?: string | string[]) {
      super(socketUrl, protocols);
      this.addEventListener("open", () => {
        // The provider waits `initialDelay` before the first try of every `connect()`, and
        // calls `connect()` again whenever a socket the server had answered closes: the
        // server's close (a restart or roll closes every tab's socket at the same moment) and
        // the provider's own silent-socket check alike. So the page's first connect waits
        // nothing, and once a socket has opened, the reconnect after it waits a fresh draw of
        // the spread. The provider refuses a fractional delay. Tries that fail inside one
        // `connect()` keep the provider's own jittered backoff.
        websocket.setConfiguration({ initialDelay: Math.floor(reconnectDelayMs(0)) });
        wordDue = false;
        wordOnSocket = undefined;
        sync?.socketOpened();
      });
      this.addEventListener("close", (event) => {
        wordDue = false;
        if (isUpdateRefusedClose(event)) {
          // The websocket's own close listener runs before the provider's onClose and may open
          // its retry synchronously. Stop it before it can send this document a second time.
          websocket.shouldConnect = false;
        }
      });
    }

    override send(data: Parameters<WebSocket["send"]>[0]): void {
      if (!(data instanceof Uint8Array)) {
        super.send(data);
        return;
      }
      // The pending sync keeps the editor's repair off the socket while an edit is unanswered
      // (`PendingSync.filterOutgoing`); a frame it drops is never written, and never answered.
      const outgoing = sync === undefined ? data : sync.filterOutgoing(data);
      if (outgoing === undefined) {
        return;
      }
      super.send(outgoing);
      sync?.frameWritten(outgoing);
    }
  };
  // The server decides admission from these when it accepts the socket. A server that predates
  // `schema_creatable` ignores that parameter, and one that predates `delete_count` ignores
  // that one. The count is left out, not sent as a word, when the read that opened this
  // connection answered none: the server then admits the socket as it did before the parameter.
  const websocket = new HocuspocusProviderWebsocket({
    WebSocketPolyfill,
    connect: false,
    parameters: {
      schema_creatable: callbacks.schemaCreatable,
      schema_version: callbacks.blockSchema.version,
      ...(callbacks.deleteCount === undefined ? {} : { delete_count: callbacks.deleteCount }),
    },
    url,
  });
  // Every admission's restore waits for its own socket's authentication and SyncStep2 alike,
  // whichever comes last, which is the SyncStep2: Dispatch's server answers the socket's token as
  // it reads it, and the provider sends its token before its SyncStep1. A writable admission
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
      // The scope the server's Authenticated frame names.
      const readOnly = provider.authorizedScope === "readonly";
      const socket = websocket.webSocket;
      if (socket !== null && socket === readmitOnAnswer) {
        readmitOnAnswer = undefined;
        if (readOnly) {
          // A read-only answer on a socket the readmit found unanswered: the provider
          // reconnects, and the next socket's admission is the one the host is told of.
          socket.close();
          return;
        }
      }
      if (socket !== null) {
        admitted = { readOnly, socket };
      }
      wordDue = true;
      // Whether the admission is read-only decides from here on whether the editor takes typing
      // and whether the pending sync stores a local update as a person's edit.
      sync?.authenticated(readOnly);
      callbacks.onAdmission(readOnly);
      notifyAdmitted();
    },
    onClose: ({ event }) => {
      // Hocuspocus answers every other close by reconnecting.
      if (isUpdateRefusedClose(event)) {
        // The server refused an update this page sent, and a reconnect would send it again: the
        // provider stops here, and the host reads the document again once the pending sync has
        // dropped the refused edits. The host stops its editor before that drop waits on the
        // store.
        provider.disconnect();
        callbacks.onUpdateRefused(sync?.refused() ?? Promise.resolve(NOTHING_DROPPED));
        return;
      }
      // These two are the server's decisions, so the provider stops here: the stored document is
      // outside the schema of the process that answered (`DOCUMENT_SCHEMA_CLOSE_CODE`), or it was
      // deleted after this connection's read of it (`DOCUMENT_DELETED_CLOSE_CODE`), whose count a
      // reconnect would send again. A page that sent history a rebuild replaced keeps the restored
      // row the server refused for it, saved before that rebuild, as one that parks, and the host
      // reads the document again. Any other schema close keeps the document and its pending sync
      // for `reconnect`, where the host takes it (`onOutsideSchemaClose`).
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
        stoppedOutsideSchema = true;
        // The provider reports `disconnected` only for a socket it saw answer; one the server
        // closed before its first message would stay `connecting` while the connection waits on
        // `reconnect`.
        callbacks.onStatus("offline");
        if (callbacks.onOutsideSchemaClose === undefined) {
          callbacks.onOutsideSchema();
        } else {
          callbacks.onOutsideSchemaClose();
        }
      } else if (event.code === DOCUMENT_DELETED_CLOSE_CODE) {
        provider.disconnect();
        callbacks.onDeletedSinceOpened();
      }
    },
    onMessage: ({ event }) => {
      if (!(event.data instanceof ArrayBuffer)) {
        return;
      }
      const frame = new Uint8Array(event.data);
      // The provider reports a frame before it applies it, so the frame after Authenticated is
      // read here, and any later word, which only another peer's broadcast can be, is not.
      if (wordDue) {
        wordDue = false;
        const word = creationWordIn(frame);
        wordOnSocket = word !== undefined;
        creation.learn(word);
      }
      void sync?.frameReceived(frame);
    },
    // The server sends its refusal message before its SyncStatus(0) and its close. A hold
    // refusal names what holds creation, which the page holds to from then on; on a socket whose
    // admission held no word, the previous release's, a refusal that names no hold may still be
    // one (`RefusalSeen.noWord`).
    onStateless: ({ payload }) => {
      if (!payload.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX)) {
        return;
      }
      const seed = refusalSeed(payload.slice(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX.length));
      if (seed === undefined) {
        console.error("The document server's refusal message names no update", payload);
      } else if (seed.held !== undefined) {
        creation.learn(seed.held);
      }
      sync?.refusalSeen(
        seed === undefined ? undefined : { ...seed, noWord: wordOnSocket === false }
      );
    },
    onStatus: ({ status }) => callbacks.onStatus(status === "disconnected" ? "offline" : status),
    // The provider sets `isSynced` before it reports a change: `true` once the socket's
    // SyncStep2 has been applied, `false` as the socket closes, before `onClose` above runs.
    onSynced: notifyAdmitted,
    // Each document owns its socket. A transport's destroy closes this provider and then the
    // websocket itself, so its connection checker and reconnect attempt cannot outlive it.
    preserveConnection: false,
    // The server decides admission again from the token when the provider authenticates, and
    // that answer replaces the first. A server that predates `schema_creatable` compares the
    // whole token with its own schema version, so the token stays the version alone: any other
    // token would make every socket of that server read-only.
    token: String(callbacks.blockSchema.version),
    websocketProvider: websocket,
  });
  const awareness = provider.awareness;
  if (awareness === null) {
    provider.destroy();
    websocket.destroy();
    doc.destroy();
    throw new Error("Dispatch document provider did not create awareness.");
  }
  sync = startPendingSync({
    artifactId,
    blockSchema: callbacks.blockSchema,
    doc,
    onChange: callbacks.onPending,
    remoteOrigin: provider,
    // Its origin is not the provider's, so the provider sends these bytes.
    send: (update) => provider.documentUpdateHandler(update, sync),
    // The store holds every row it restores to the count of deletes the read that opened this
    // connection answered: a row stamped below it is kept and never sent (`restoreRows`). Each
    // row this page writes names the signed-in login and the document (`writer`). A browser
    // that cannot open IndexedDB gives no store: the sync then keeps this tab's rows in memory,
    // held to the same count and written for the same login and document.
    deleteCount: callbacks.deleteCount,
    writer: callbacks.writer,
    store: openPendingEdits(artifactId, doc.clientID, callbacks.deleteCount, callbacks.writer),
  });
  void websocket.connect();
  return {
    awareness,
    creation,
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
    reconnect() {
      if (destroyed || !stoppedOutsideSchema) {
        return;
      }
      stoppedOutsideSchema = false;
      // The provider's attach opens a socket only from `Disconnected`. A socket the server closed
      // before its first message, as a process of another build refuses one, leaves the websocket
      // `Connecting` with its retry stopped, so the websocket is connected here itself.
      const refusedBeforeAnswering = websocket.status === WebSocketStatus.Connecting;
      void provider.connect();
      if (refusedBeforeAnswering) {
        void websocket.connect();
      }
    },
    readmit() {
      const socket = websocket.webSocket;
      // With no socket, the provider's next one connects after this call. A connection the
      // server closed for a refused update has none and opens none: the provider's websocket
      // drops its socket before `onClose` above runs, and that close stopped its reconnect.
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
  };
}
