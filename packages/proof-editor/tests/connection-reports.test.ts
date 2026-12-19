/**
 * What a document's connection tells its editing session: each change of what the store holds of
 * its edits (`DocumentConnection.onUnsavedChanged`), which the session reads `saved` again at, so
 * the input a page shows as not saved follows those changes. The rows drive a real
 * `createDocumentConnection` over a socket that never opens: no frame is needed, since a write the
 * store refuses and an acknowledgement both change what the store holds.
 */
import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { IDBObjectStore } from "fake-indexeddb";
import * as Y from "yjs";

import { createDocumentConnection, type DocumentConnection } from "../src/transport";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { artifactId, closeStores } from "./pending-fixture";

withFakeIndexedDB();

const open: DocumentConnection[] = [];
let sockets: WebSocket[] = [];
let realWebSocket: typeof WebSocket | undefined;

/** A socket that opens nothing and sends nothing: the rows need the connection, not a server. */
class SilentSocket extends EventTarget {
  static readonly CLOSED = 3;
  static readonly CLOSING = 2;
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  readyState = 0;
  close(): void {
    this.readyState = 3;
  }
  send(): void {}
}

beforeEach(() => {
  realWebSocket = globalThis.WebSocket;
  sockets = [];
  Object.defineProperty(globalThis, "WebSocket", {
    configurable: true,
    value: class extends SilentSocket {
      constructor() {
        super();
        sockets.push(this as unknown as WebSocket);
      }
    },
  });
});

afterEach(() => {
  for (const connection of open.splice(0)) connection.destroy();
  if (realWebSocket !== undefined) {
    Object.defineProperty(globalThis, "WebSocket", { configurable: true, value: realWebSocket });
  }
  closeStores();
});

/** A connection of a document of its own, with the callbacks a host gives it. */
function connectionOf(artifact: string): DocumentConnection {
  const connection = createDocumentConnection({
    artifactId: artifact,
    callbacks: {
      deleteCount: undefined,
      onAdmission: () => {},
      onDeletedSinceOpened: () => {},
      onOutsideSchema: () => {},
      onPending: () => {},
      onStatus: () => {},
      onSynced: () => {},
      onUpdateRefused: () => {},
      schemaCreatable: 1,
      schemaVersion: 1,
      writer: { document: undefined, login: "alice" },
    },
    // The socket never opens: the rows read what the store answers, which no server takes part in.
    reconnectDelayMs: () => 60_000,
    url: "ws://127.0.0.1:1/ws/doc",
  });
  open.push(connection);
  return connection;
}

/** Types `text` into `connection`'s document, as its editor does. */
function type(connection: DocumentConnection, text: string): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  connection.doc.getXmlFragment("default").insert(0, [paragraph]);
}

// The connection tells each listener of every change of what the store holds: a write the store
// takes, and a write it refuses. A listener that unsubscribes is told no more.
test("a connection tells its listeners of each change of what the store holds", async () => {
  const connection = connectionOf(artifactId());
  let told = 0;
  const stop = connection.onUnsavedChanged(() => {
    told += 1;
  });

  type(connection, "stored");
  await connection.saved();
  const afterStored = told;
  expect(afterStored, "the write the store took was reported").toBeGreaterThan(0);

  stop();
  type(connection, "after the listener stopped");
  await connection.saved();

  expect(told, "a listener that stopped is told no more").toBe(afterStored);
});

// A write the store refuses adds no row, so no count of the document changes; the connection
// reports it all the same, since what no store holds is what the page shows as not saved.
test("a connection reports a write its store refused, which changes no count", async () => {
  const connection = connectionOf(artifactId());
  await connection.saved();
  let told = 0;
  connection.onUnsavedChanged(() => {
    told += 1;
  });
  const refusing = spyOn(IDBObjectStore.prototype, "add").mockImplementation(() => {
    throw new DOMException("The quota is spent.", "QuotaExceededError");
  });
  try {
    type(connection, "refused by the store");
    expect((await connection.saved()).unsaved).toHaveLength(1);
  } finally {
    refusing.mockRestore();
  }

  expect(told, "the refusal was reported").toBeGreaterThan(0);
});
