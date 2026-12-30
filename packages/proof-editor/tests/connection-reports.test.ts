import { afterEach, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { MessageType } from "@hocuspocus/provider";
import { IDBObjectStore } from "fake-indexeddb";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
} from "lib0/encoding";
import { writeSyncStep2 } from "y-protocols/sync";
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

const MINUTE = 60_000;
const AUTHENTICATED = 2;

function serverFrame(artifact: string, tag: number, body: (encoder: Encoder) => void): MessageEvent {
  const encoder = createEncoder();
  writeVarString(encoder, artifact);
  writeVarUint(encoder, tag);
  body(encoder);
  return new MessageEvent("message", { data: toUint8Array(encoder).slice().buffer });
}

const admission = (artifact: string) =>
  serverFrame(artifact, MessageType.Auth, (encoder) => {
    writeVarUint(encoder, AUTHENTICATED);
    writeVarString(encoder, "read-write");
  });

const wholeAnswer = (artifact: string) =>
  serverFrame(artifact, MessageType.Sync, (encoder) => writeSyncStep2(encoder, new Y.Doc()));

for (const { name, answered, closedAfter, keptFor } of [
  { answered: false, closedAfter: 6 * MINUTE, keptFor: 4 * MINUTE, name: "still waits for the document" },
  { answered: true, closedAfter: 31_000, keptFor: 29_000, name: "holds the document" },
]) {
  test(`a silent connection that ${name} is closed after its own time`, async () => {
    const start = Date.now();
    const checks: (() => void)[] = [];
    const timer = spyOn(globalThis, "setInterval").mockImplementation(((check: () => void) => {
      checks.push(check);
      return 0;
    }) as unknown as typeof setInterval);
    try {
      setSystemTime(new Date(start));
      const artifact = artifactId();
      const connection = connectionOf(artifact);
      await connection.saved();
      const socket = sockets[0] as unknown as SilentSocket & { binaryType: string };
      socket.readyState = SilentSocket.OPEN;
      socket.dispatchEvent(new Event("open"));
      socket.dispatchEvent(admission(artifact));
      if (answered) socket.dispatchEvent(wholeAnswer(artifact));
      const closed = () => socket.readyState === SilentSocket.CLOSED;

      setSystemTime(new Date(start + keptFor));
      for (const check of checks) check();
      expect(closed(), `closed after ${keptFor} ms`).toBe(false);

      setSystemTime(new Date(start + closedAfter));
      for (const check of checks) check();
      expect(closed(), `closed after ${closedAfter} ms`).toBe(true);
    } finally {
      timer.mockRestore();
      setSystemTime();
    }
  });
}
