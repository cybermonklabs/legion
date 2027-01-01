import { afterEach, beforeEach, expect, setSystemTime, spyOn, test } from "bun:test";
import { MessageType } from "@hocuspocus/provider";
import { until } from "@legion/test-fixtures/wait";
import { IDBObjectStore } from "fake-indexeddb";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
} from "lib0/encoding";
import { writeSyncStep2, writeUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import { FRAGMENT_NAME } from "../src/roots";
import { createDocumentConnection, type DocumentConnection } from "../src/transport";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { artifactId, closeStores } from "./pending-fixture";

withFakeIndexedDB();

const open: DocumentConnection[] = [];
let sockets: WebSocket[] = [];
let socketMade = Promise.withResolvers<void>();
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
        socketMade.resolve();
        socketMade = Promise.withResolvers<void>();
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

function connectionOf(
  artifact: string,
  reconnectDelay = 60_000,
  onSynced: () => void = () => {}
): DocumentConnection {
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
      onSynced,
      onUpdateRefused: () => {},
      schemaCreatable: 1,
      schemaVersion: 1,
      writer: { document: undefined, login: "alice" },
    },
    reconnectDelayMs: () => reconnectDelay,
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

const AUTHENTICATED = 2;

function serverFrame(
  artifact: string,
  tag: number,
  body: (encoder: Encoder) => void
): MessageEvent {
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

for (const goodbye of [true, false]) {
  test(`a page that waits for its document gives each next connection twice the time, and 30 seconds once it has it, where a dead one ends ${goodbye ? "with" : "without"} a close event`, async () => {
    const checks: (() => void)[] = [];
    const timer = spyOn(globalThis, "setInterval").mockImplementation(((check: () => void) => {
      checks.push(check);
      return 0;
    }) as unknown as typeof setInterval);
    const start = Date.now();
    let now = start;
    const pass = (ms: number) => {
      now += ms;
      setSystemTime(new Date(now));
      for (const check of checks) check();
    };
    const artifact = artifactId();
    const connection = connectionOf(artifact, 0);
    await connection.saved();
    const opened = async (index: number) => {
      while (sockets.length <= index) await socketMade.promise;
      const socket = sockets[index] as unknown as SilentSocket;
      socket.readyState = SilentSocket.OPEN;
      setSystemTime(new Date(now));
      socket.dispatchEvent(new Event("open"));
      socket.dispatchEvent(admission(artifact));
      return socket;
    };
    const end = (socket: SilentSocket) =>
      socket.dispatchEvent(new CloseEvent("close", { code: 1006 }));
    const die = (socket: SilentSocket) => {
      if (goodbye) {
        end(socket);
        return;
      }
      pass(3000);
      pass(3000);
    };
    try {
      const first = await opened(0);
      first.dispatchEvent(wholeAnswer(artifact));
      pass(31_000);
      die(first);

      let index = 1;
      for (const seconds of [30, "dropped", 60, 120, 240, 300, 300] as const) {
        const socket = await opened(index);
        index += 1;
        if (seconds === "dropped") {
          pass(1000);
          end(socket);
          continue;
        }
        pass(seconds * 1000);
        expect(socket.readyState, `connection ${index} at ${seconds} s`).toBe(SilentSocket.OPEN);
        pass(1000);
        expect(socket.readyState, `connection ${index} past ${seconds} s`).toBe(
          SilentSocket.CLOSED
        );
        die(socket);
      }

      const answered = await opened(8);
      pass(299_000);
      answered.dispatchEvent(wholeAnswer(artifact));
      pass(30_000);
      expect(answered.readyState, "30 s after the answer").toBe(SilentSocket.OPEN);
      pass(1000);
      expect(answered.readyState, "past 30 s after the answer").toBe(SilentSocket.CLOSED);
      die(answered);

      const next = await opened(9);
      pass(31_000);
      expect(next.readyState, "the connection after an answered one, past 30 s").toBe(
        SilentSocket.CLOSED
      );
    } finally {
      timer.mockRestore();
      setSystemTime();
    }
  });
}

async function admittedPage(onSynced: () => void) {
  const artifact = artifactId();
  const index = sockets.length;
  const { doc } = connectionOf(artifact, 60_000, onSynced);
  while (sockets.length <= index) await socketMade.promise;
  const socket = sockets[index] as unknown as SilentSocket;
  socket.readyState = SilentSocket.OPEN;
  socket.dispatchEvent(new Event("open"));
  socket.dispatchEvent(admission(artifact));
  return {
    end: () => socket.dispatchEvent(wholeAnswer(artifact)),
    piece: (update: Uint8Array) =>
      socket.dispatchEvent(
        serverFrame(artifact, MessageType.Sync, (encoder) => writeUpdate(encoder, update))
      ),
    shown: () => doc.getXmlFragment(FRAGMENT_NAME).toString(),
  };
}

test("a page hears of its document once the answer has ended, not while a list item still waits for its paragraph", async () => {
  const server = new Y.Doc();
  const item = new Y.XmlElement("list_item");
  server.getXmlFragment(FRAGMENT_NAME).insert(0, [item]);
  const itemAlone = Y.encodeStateAsUpdate(server);
  const held = Y.encodeStateVector(server);
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("Words")]);
  item.insert(0, [paragraph]);
  const itsParagraph = Y.encodeStateAsUpdate(server, held);

  const heard: string[] = [];
  const page = await admittedPage(() => {
    heard.push(page.shown());
  });
  page.piece(itemAlone);
  expect(page.shown()).toBe("<list_item></list_item>");

  let laterPageHeard = false;
  const laterPage = await admittedPage(() => {
    laterPageHeard = true;
  });
  laterPage.end();
  await until("a page that opened later hears of its document", () => laterPageHeard);
  expect(heard, "while the list item has no paragraph").toEqual([]);

  page.piece(itsParagraph);
  page.end();
  await until("the page hears of its document", () => heard.length > 0);
  expect(heard).toEqual(["<list_item><paragraph>Words</paragraph></list_item>"]);
});
