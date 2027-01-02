import { afterEach, beforeEach, expect, test } from "bun:test";
import { MessageType } from "@hocuspocus/provider";
import { until } from "@legion/test-fixtures/wait";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
} from "lib0/encoding";
import {
  messageYjsSyncStep1,
  messageYjsUpdate,
  writeSyncStep1,
  writeSyncStep2,
  writeUpdate,
} from "y-protocols/sync";
import * as Y from "yjs";

import {
  answerLostWords,
  keepLostWords,
  LOST_WORDS_PREFIX,
  type LostWords,
  lostWordsOf,
  onLostWords,
} from "../src/lost-words-store";
import { FRAGMENT_NAME } from "../src/roots";
import { createDocumentConnection, type DocumentConnection } from "../src/transport";
import { withFakeIndexedDB } from "./fake-indexeddb";
import { MemoryStorage } from "./memory-storage";
import { artifactId, closeStores, rowsOf } from "./pending-fixture";

withFakeIndexedDB();

const AUTHENTICATED = 2;
const LOGIN = "alice";

class FakeSocket extends EventTarget {
  static readonly CLOSED = 3;
  static readonly CLOSING = 2;
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  readyState = 0;
  readonly written: Uint8Array[] = [];
  close(): void {
    this.readyState = 3;
  }
  send(frame: Uint8Array): void {
    this.written.push(frame.slice());
  }
}

const connections: DocumentConnection[] = [];
let sockets: FakeSocket[] = [];
let storage: MemoryStorage;
const replaced = new Map<string, PropertyDescriptor | undefined>();

function replaceGlobal(name: string, value: unknown): void {
  replaced.set(name, Object.getOwnPropertyDescriptor(globalThis, name));
  Object.defineProperty(globalThis, name, { configurable: true, value, writable: true });
}

beforeEach(() => {
  sockets = [];
  storage = new MemoryStorage();
  replaceGlobal("localStorage", storage);
  replaceGlobal(
    "WebSocket",
    class extends FakeSocket {
      constructor() {
        super();
        sockets.push(this);
      }
    }
  );
});

afterEach(() => {
  for (const connection of connections.splice(0)) connection.destroy();
  closeStores();
  for (const [name, descriptor] of replaced) {
    if (descriptor === undefined) delete (globalThis as Record<string, unknown>)[name];
    else Object.defineProperty(globalThis, name, descriptor);
  }
  replaced.clear();
});

function paragraph(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("paragraph");
  block.setAttribute("blockId", id);
  block.insert(0, [new Y.XmlText(text)]);
  return block;
}

const fragmentOf = (doc: Y.Doc) => doc.getXmlFragment(FRAGMENT_NAME);
const textAt = (doc: Y.Doc, index: number) =>
  (fragmentOf(doc).get(index) as Y.XmlElement).get(0) as Y.XmlText;
const removeTheMiddle = (doc: Y.Doc) => fragmentOf(doc).delete(1, 1);
const rewriteTheMiddle = (text: string) => (doc: Y.Doc) => {
  fragmentOf(doc).delete(1, 1);
  fragmentOf(doc).insert(1, [paragraph("middle", text)]);
};

class DocumentServer {
  readonly doc = new Y.Doc();
  readonly artifact = artifactId();
  acknowledges = true;
  takesUpdates = true;
  updates = 0;
  private socket: FakeSocket | undefined;

  constructor() {
    fragmentOf(this.doc).insert(0, [
      paragraph("first", "First one."),
      paragraph("middle", "The red fox walks over the old bridge."),
      paragraph("last", "Last one."),
    ]);
  }

  async accept(): Promise<void> {
    const before = this.socket;
    await until("the page dials", () => sockets.at(-1) !== before);
    const socket = sockets.at(-1) as FakeSocket;
    this.socket = socket;
    socket.readyState = FakeSocket.OPEN;
    socket.dispatchEvent(new Event("open"));
    this.send(MessageType.Sync, (encoder) => writeSyncStep1(encoder, this.doc));
  }

  close(): void {
    const socket = this.socket;
    if (socket === undefined) return;
    socket.readyState = FakeSocket.CLOSED;
    socket.dispatchEvent(new CloseEvent("close", { code: 1006 }));
  }

  send(tag: number, body: (encoder: Encoder) => void): void {
    const encoder = createEncoder();
    writeVarString(encoder, this.artifact);
    writeVarUint(encoder, tag);
    body(encoder);
    const data = toUint8Array(encoder).slice().buffer;
    this.socket?.dispatchEvent(new MessageEvent("message", { data }));
  }

  takeFrames(most = Number.POSITIVE_INFINITY): void {
    const last = this.updates + most;
    while (this.updates < last) {
      const frame = this.socket?.written.shift();
      if (frame === undefined) return;
      const decoder = createDecoder(frame);
      readVarString(decoder);
      const tag = readVarUint(decoder);
      if (tag === MessageType.Auth) {
        this.send(MessageType.Auth, (encoder) => {
          writeVarUint(encoder, AUTHENTICATED);
          writeVarString(encoder, "read-write");
        });
      }
      if (tag !== MessageType.Sync) continue;
      const kind = readVarUint(decoder);
      const payload = readVarUint8Array(decoder);
      if (kind === messageYjsSyncStep1) {
        this.send(MessageType.Sync, (encoder) => writeSyncStep2(encoder, this.doc, payload));
        continue;
      }
      if (kind === messageYjsUpdate && !this.takesUpdates) continue;
      Y.applyUpdate(this.doc, payload);
      this.updates += 1;
      if (this.acknowledges) {
        this.send(MessageType.SyncStatus, (encoder) => writeVarUint(encoder, 1));
      }
    }
  }

  publish(
    edit: (doc: Y.Doc) => void,
    {
      beforeThePublish = () => {},
      sends = "the edit, then the record",
    }: { beforeThePublish?: () => void; sends?: "the edit, then the record" | "the record" } = {}
  ): void {
    const copy = new Y.Doc();
    Y.applyUpdate(copy, Y.encodeStateAsUpdate(this.doc));
    const editsOwn = updateOf(copy, () => copy.transact(() => edit(copy)));
    beforeThePublish();
    const record = updateOf(this.doc, () => Y.applyUpdate(this.doc, editsOwn));
    if (sends === "the edit, then the record") {
      this.send(MessageType.Sync, (encoder) => writeUpdate(encoder, editsOwn));
    }
    this.send(MessageType.Sync, (encoder) => writeUpdate(encoder, record));
  }
}

function updateOf(doc: Y.Doc, change: () => void): Uint8Array {
  let made: Uint8Array | undefined;
  const take = (update: Uint8Array) => {
    made = update;
  };
  doc.on("update", take);
  change();
  doc.off("update", take);
  if (made === undefined) throw new Error("the change made no update");
  return made;
}

async function pageOn(server: DocumentServer) {
  let synced = false;
  const connection = createDocumentConnection({
    artifactId: server.artifact,
    callbacks: {
      deleteCount: undefined,
      onAdmission: () => {},
      onBusy: () => {},
      onDeletedSinceOpened: () => {},
      onOutsideSchema: () => {},
      onPending: () => {},
      onStatus: () => {},
      onSynced: () => {
        synced = true;
      },
      onUpdateRefused: () => {},
      schemaCreatable: 1,
      schemaVersion: 1,
      writer: { document: undefined, login: LOGIN },
    },
    reconnectDelayMs: () => 0,
    url: "ws://127.0.0.1:1/ws/doc",
  });
  connections.push(connection);
  const { doc } = connection;
  await server.accept();
  await until("the page has its document", () => {
    server.takeFrames();
    return synced;
  });
  return {
    connection,
    doc,
    type(at: number, words: string, index = 1) {
      for (const [offset, letter] of [...words].entries()) {
        textAt(doc, index).insert(at + offset, letter);
      }
    },
    async comesBack() {
      const before = server.updates;
      await server.accept();
      await until("the page's edits reach the server", () => {
        server.takeFrames();
        return server.updates > before;
      });
    },
    async closes() {
      await connection.saved();
      connection.destroy();
    },
  };
}

async function loadsAgain(server: DocumentServer) {
  const before = server.updates;
  const page = await pageOn(server);
  await until("the kept edits reach the server", () => {
    server.takeFrames();
    return server.updates > before + 1;
  });
  return page;
}

const textsShown = (server: DocumentServer) =>
  lostWordsOf(server.artifact, LOGIN).map(({ text }) => text);

test("a word typed as an edit removes its paragraph is shown, with the place where it stood", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(8, "wooden ");
  server.publish(removeTheMiddle);

  expect(lostWordsOf(server.artifact, LOGIN)).toMatchObject([
    { place: { after: "first", before: "last", own: "middle" }, text: "wooden" },
  ]);
  expect(fragmentOf(page.doc).toString()).not.toContain("wooden");
});

test("a word that reaches the server before the publish is shown, since the edit's own update comes first", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  server.publish(removeTheMiddle, {
    beforeThePublish: () => {
      page.type(8, "wooden ");
      server.takeFrames();
    },
  });

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("a word that the edit had seen is not shown, and no word of an untouched paragraph", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(8, "wooden ");
  server.acknowledges = false;
  server.takeFrames();
  page.type(5, "very ", 2);
  server.publish(removeTheMiddle);

  expect(textsShown(server)).toEqual([]);
});

test("a word is shown whole where the edit had seen its first letters only", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(8, "woo");
  server.takeFrames();
  page.type(11, "den ");
  server.publish(rewriteTheMiddle("Seven grey boats."));

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("words of two paragraphs are two pieces, and two apart in one paragraph are one", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(0, "Today ");
  page.type(14, "wooden ");
  page.type(5, "very ", 2);
  server.publish((doc) => fragmentOf(doc).delete(1, 2));

  expect(textsShown(server)).toEqual(["Today … wooden", "very"]);
});

for (const { inserted, shown, typed } of [
  { inserted: "The red wooden fox.", shown: [], typed: "wooden " },
  { inserted: "A bored fox.", shown: ["red"], typed: "red " },
  { inserted: "New text.", shown: [], typed: "   " },
]) {
  test(`"${typed}" beside an edit that writes "${inserted}" shows ${shown.length === 0 ? "nothing" : shown[0]}`, async () => {
    const server = new DocumentServer();
    const page = await pageOn(server);
    page.type(8, typed);
    server.publish(rewriteTheMiddle(inserted));

    expect(textsShown(server)).toEqual(shown);
  });
}

test("a word that the person removed before the edit came is not shown", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(8, "wooden ");
  textAt(page.doc, 1).delete(8, 7);
  server.publish(removeTheMiddle);

  expect(textsShown(server)).toEqual([]);
});

test("a page that comes back shows the words it typed while it was away, and not those the edit had seen", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  page.type(8, "woo");
  page.type(5, "very ", 2);
  server.takeFrames();
  server.close();
  page.type(11, "den ");
  server.publish((doc) => fragmentOf(doc).delete(1, 2));
  await page.comesBack();

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("the record alone names every letter, so a page that gets no more shows nothing", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  server.publish(removeTheMiddle, {
    beforeThePublish: () => {
      page.type(8, "wooden ");
      server.takeFrames();
    },
    sends: "the record",
  });

  expect(textsShown(server)).toEqual([]);
});

test("words whose confirmation was lost on the way are shown when the page comes back", async () => {
  const server = new DocumentServer();
  const page = await pageOn(server);
  server.acknowledges = false;
  server.publish(removeTheMiddle, {
    beforeThePublish: () => {
      page.type(8, "wooden ");
      server.takeFrames();
      server.close();
    },
  });
  server.acknowledges = true;
  await page.comesBack();

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("a page loaded again shows the words it kept from before, whole and with their place", async () => {
  const server = new DocumentServer();
  const first = await pageOn(server);
  first.type(8, "woo");
  server.takeFrames();
  await first.connection.saved();
  server.close();
  first.type(11, "den ");
  await first.closes();
  server.publish(removeTheMiddle);
  await loadsAgain(server);

  expect(lostWordsOf(server.artifact, LOGIN)).toMatchObject([
    { place: { after: "first", before: "last", own: "middle" }, text: "wooden" },
  ]);
});

test("a page loaded again shows words that a later edit removes before it has seen them", async () => {
  const server = new DocumentServer();
  const first = await pageOn(server);
  server.close();
  first.type(8, "wooden ");
  await first.closes();
  server.takesUpdates = false;
  const page = await pageOn(server);
  await until("the page puts its kept words in", () =>
    fragmentOf(page.doc).toString().includes("wooden")
  );
  expect(textsShown(server)).toEqual([]);
  server.publish(removeTheMiddle);

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("a page loaded again once the server had half a word shows the word one time", async () => {
  const server = new DocumentServer();
  const first = await pageOn(server);
  first.type(8, "wooden ");
  server.publish(removeTheMiddle);
  server.takeFrames(3);
  await first.closes();
  await until("the confirmed letters leave the browser", async () => {
    return (await rowsOf(server.artifact)).length === 4;
  });
  await loadsAgain(server);

  expect(textsShown(server)).toEqual(["wooden"]);
});

test("a second loss in a list is shown beside the first, which the page had shown before", async () => {
  const server = new DocumentServer();
  const list = new Y.XmlElement("bullet_list");
  list.setAttribute("blockId", "list");
  list.insert(0, [paragraph("bread", "Bread."), paragraph("salt", "Salt.")]);
  fragmentOf(server.doc).insert(1, [list]);
  const listOf = (doc: Y.Doc) => fragmentOf(doc).get(1) as Y.XmlElement;
  const first = await pageOn(server);
  for (const [index, typed] of ["rye ", "sea "].entries()) {
    ((listOf(first.doc).get(index) as Y.XmlElement).get(0) as Y.XmlText).insert(0, typed);
  }
  server.publish((doc) => listOf(doc).delete(0, 1));
  expect(textsShown(server)).toEqual(["rye"]);
  server.close();
  await first.closes();
  server.publish((doc) => listOf(doc).delete(0, 1));
  await loadsAgain(server);

  expect(textsShown(server)).toEqual(["rye", "sea"]);
});

test("a page loaded again shows no word that the person had removed again", async () => {
  const server = new DocumentServer();
  const first = await pageOn(server);
  server.close();
  first.type(8, "wooden ");
  textAt(first.doc, 1).delete(8, 7);
  await first.closes();
  server.publish(removeTheMiddle);
  await loadsAgain(server);

  expect(textsShown(server)).toEqual([]);
});

const otherTabWrites = (key: string | null) => {
  globalThis.dispatchEvent(Object.assign(new Event("storage"), { key }));
};

const piece = (key: string, place: LostWords["place"] = {}): LostWords => ({
  key,
  letters: [],
  place,
  text: `text of ${key}`,
});

test("removed words stay until the person answers them, for that person only", () => {
  const document = artifactId();
  keepLostWords(document, LOGIN, [piece("1:1"), piece("1:5")]);
  otherTabWrites(null);
  const kept = lostWordsOf(document, LOGIN);
  expect(kept.map(({ key }) => key)).toEqual(["1:1", "1:5"]);
  expect(lostWordsOf(document, LOGIN), "one list while nothing changes").toBe(kept);
  expect(lostWordsOf(document, "bob")).toEqual([]);

  answerLostWords(document, "1:1");
  otherTabWrites(null);
  expect(lostWordsOf(document, LOGIN).map(({ key }) => key)).toEqual(["1:5"]);
  expect([...storage.values()].join(""), "the text of an answered piece").not.toContain("1:1 ");
});

test("words answered before the server had them stay answered as the page loads again", async () => {
  const server = new DocumentServer();
  const first = await pageOn(server);
  server.acknowledges = false;
  first.type(8, "wooden ");
  server.publish(removeTheMiddle);
  const [words] = lostWordsOf(server.artifact, LOGIN);
  answerLostWords(server.artifact, words?.key ?? "");
  await first.closes();
  server.acknowledges = true;
  const second = await loadsAgain(server);
  expect(textsShown(server)).toEqual([]);
  expect(storage.length, "the mark without the words").toBe(1);

  await until(
    "the kept edits leave the browser",
    async () => (await rowsOf(server.artifact)).length === 0
  );
  await second.closes();
  await pageOn(server);
  await until("the mark goes once the page opens with no kept edit", () => storage.length === 0);
});

test("a page hears what another tab writes", () => {
  const document = artifactId();
  expect(lostWordsOf(document, LOGIN)).toEqual([]);
  let heard = 0;
  const stop = onLostWords(() => {
    heard += 1;
  });
  const key = `${LOST_WORDS_PREFIX}${document}:1:1`;
  storage.setItem(key, JSON.stringify({ ...piece("1:1"), login: LOGIN, order: 1 }));
  otherTabWrites(key);
  stop();

  expect(heard).toBe(1);
  expect(lostWordsOf(document, LOGIN)).toMatchObject([piece("1:1")]);
});

test("removed words that the browser's storage refuses stay in the tab", () => {
  const document = artifactId();
  storage.refuses = true;
  keepLostWords(document, LOGIN, [piece("1:1")]);

  expect(lostWordsOf(document, LOGIN)).toMatchObject([piece("1:1")]);
  answerLostWords(document, "1:1");
  expect(lostWordsOf(document, LOGIN)).toEqual([]);
});

test("a later piece of the same place goes after the piece that was put back", () => {
  const document = artifactId();
  const place = { after: "first", before: "last", own: "gone" };
  keepLostWords(document, LOGIN, [piece("1:1", place), piece("1:5", place), piece("1:9", place)]);

  answerLostWords(document, "1:5", { after: "first", block: "put-back" });

  expect(lostWordsOf(document, LOGIN).map((words) => words.place.after)).toEqual([
    "first",
    "put-back",
  ]);
});
