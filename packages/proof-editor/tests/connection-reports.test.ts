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

function connectionOf(artifact: string): DocumentConnection {
  const connection = createDocumentConnection({
    artifactId: artifact,
    callbacks: {
      deleteCount: undefined,
      onAdmission: () => {},
      onBusy: () => {},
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
    reconnectDelayMs: () => 60_000,
    url: "ws://127.0.0.1:1/ws/doc",
  });
  open.push(connection);
  return connection;
}

function type(connection: DocumentConnection, text: string): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  connection.doc.getXmlFragment("default").insert(0, [paragraph]);
}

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
