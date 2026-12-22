/**
 * The answer-start marker (`DOCUMENT_ANSWER_START_MESSAGE`) as the page's connection reads it
 * (`readAnswerFrame`, `../src/transport.ts`) and as the Hocuspocus provider applies it, beside the
 * refusal prefix it must differ from; and the open of the connection's socket, which it tells its
 * series of (`createDocumentConnection`).
 */

import { describe, expect, spyOn, test } from "bun:test";
import {
  HocuspocusProvider,
  HocuspocusProviderWebsocket,
  MessageType,
  WebSocketStatus,
} from "@hocuspocus/provider";
import {
  DOCUMENT_ANSWER_START_MESSAGE,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { until } from "@legion/test-fixtures/wait";
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";
import { messageYjsSyncStep1, messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";
import { AnswerSeries } from "../src/answer-series";
import { syncMessageOf } from "../src/sync-wire";
import {
  createDocumentConnection,
  type DocumentConnection,
  readAnswerFrame,
} from "../src/transport";

const NAME = "the document";
const PROVIDER = { name: "the provider" };
const SOCKET = { name: "a socket" };
const WRITER = 3;

/** A Hocuspocus frame of the document, of message type `type`, its body written by `body`. */
function frameOf(type: number, body: (encoder: Encoder) => void): Uint8Array {
  const encoder = createEncoder();
  writeVarString(encoder, NAME);
  writeVarUint(encoder, type);
  body(encoder);
  return toUint8Array(encoder);
}

const marker = (): Uint8Array =>
  frameOf(MessageType.Stateless, (encoder) =>
    writeVarString(encoder, DOCUMENT_ANSWER_START_MESSAGE)
  );

/** A page's document with its series, and a writer whose typing reaches it as sync Update frames. */
function connection() {
  const page = new Y.Doc();
  const writer = new Y.Doc();
  writer.clientID = WRITER;
  const series = new AnswerSeries(page, PROVIDER);
  const ends: boolean[] = [];
  series.onEnd((kept) => ends.push(kept));
  /**
   * Hands the page an Update frame of what the writer types, as the connection does: it counts the
   * frame for the series, the provider reads it, then applies it.
   */
  const types = (text: string): void => {
    const from = Y.encodeStateVector(page);
    writer.getText("t").insert(writer.getText("t").length, text);
    const update = Y.encodeStateAsUpdate(writer, from);
    series.arriving(false, update);
    readAnswerFrame(
      series,
      frameOf(MessageType.Sync, (encoder) => {
        writeVarUint(encoder, messageYjsUpdate);
        writeVarUint8Array(encoder, update);
      }),
      SOCKET
    );
    Y.applyUpdate(page, update, PROVIDER);
  };
  const clock = (): number => Y.getState(page.store, WRITER);
  return { clock, ends, series, types };
}

/** A page's connection to a server on this host, and a close of both. */
interface Served {
  readonly connection: DocumentConnection;
  close(): Promise<void>;
}

/**
 * Opens a page's connection, each of its callbacks a no-op, to a server on this host whose sockets
 * `websocket` serves.
 */
function connectTo(artifactId: string, websocket: Bun.WebSocketHandler<undefined>): Served {
  const server = Bun.serve({
    fetch: (request, at) =>
      at.upgrade(request) ? undefined : new Response("no upgrade", { status: 400 }),
    hostname: "127.0.0.1",
    port: 0,
    websocket,
  });
  let connection: DocumentConnection;
  try {
    connection = createDocumentConnection({
      artifactId,
      callbacks: {
        deleteCount: undefined,
        onAdmission: () => {},
        onDeletedSinceOpened: () => {},
        onOutsideSchema: () => {},
        onPending: () => {},
        onStatus: () => {},
        onSynced: () => {},
        onUpdateRefused: () => {},
        schemaCreatable: 0,
        schemaVersion: 1,
        writer: { document: undefined, login: undefined },
      },
      reconnectDelayMs: () => 0,
      url: `ws://127.0.0.1:${server.port}`,
    });
  } catch (error) {
    void server.stop(true);
    throw error;
  }
  return {
    close: async () => {
      connection.destroy();
      await server.stop(true);
    },
    connection,
  };
}

describe("the answer-start marker", () => {
  test("a marker after the page's SyncStep1, before any series runs, begins one and ends nothing: no end is reported, and an Update before it is no message of a series, where one after it is", () => {
    const { clock, ends, series, types } = connection();
    series.syncStep1Written(SOCKET);
    types("ab");
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    readAnswerFrame(series, marker(), SOCKET);
    expect(ends).toEqual([]);
    const from = clock();
    types("c");
    expect(series.addedFrom(WRITER, clock())).toBe(from);
  });

  test("a second marker inside a series, after the SyncStep1 it answers, begins nothing: the series runs on; on a page that counts every marker (a control), it ends that series and begins the next with nothing", () => {
    const read = (guarded: boolean) => {
      const { clock, ends, series, types } = connection();
      if (!guarded) spyOn(series, "marked").mockImplementation((socket) => series.opened(socket));
      series.syncStep1Written(SOCKET);
      readAnswerFrame(series, marker(), SOCKET);
      types("ab");
      readAnswerFrame(series, marker(), SOCKET);
      return { clock: clock(), ends: [...ends], from: series.addedFrom(WRITER, clock()) };
    };
    expect(read(true)).toEqual({ clock: 2, ends: [], from: 0 });
    expect(read(false)).toEqual({ clock: 2, ends: [false], from: 2 });
  });

  test("a frame of another type, such as a stateless message that is no marker, begins no series and ends none", () => {
    const { clock, ends, series, types } = connection();
    series.syncStep1Written(SOCKET);
    readAnswerFrame(series, marker(), SOCKET);
    types("ab");
    readAnswerFrame(
      series,
      frameOf(MessageType.Stateless, (encoder) => writeVarString(encoder, "something else")),
      SOCKET
    );
    expect(ends).toEqual([]);
    expect(series.addedFrom(WRITER, clock())).toBe(0);
  });

  test("the Hocuspocus provider takes the marker as a stateless message: it hands its payload to the stateless handler and changes nothing else, the document, the sync state and the socket", () => {
    const document = new Y.Doc();
    const websocketProvider = new HocuspocusProviderWebsocket({
      connect: false,
      url: "ws://127.0.0.1:1",
    });
    const payloads: string[] = [];
    const provider = new HocuspocusProvider({
      document,
      name: NAME,
      onStateless: ({ payload }) => payloads.push(payload),
      websocketProvider,
    });
    try {
      const before = Y.encodeStateVector(document);
      provider.onMessage({ data: marker() } as Parameters<HocuspocusProvider["onMessage"]>[0]);
      expect(payloads).toEqual([DOCUMENT_ANSWER_START_MESSAGE]);
      expect(Y.encodeStateVector(document)).toEqual(before);
      expect(provider.isSynced).toBe(false);
      expect(websocketProvider.status).toBe(WebSocketStatus.Disconnected);
    } finally {
      provider.destroy();
      websocketProvider.destroy();
    }
  });

  test("the answer-start message and the refusal prefix differ: the message does not begin with the prefix", () => {
    expect(DOCUMENT_ANSWER_START_MESSAGE).not.toStartWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX);
  });
});

describe("the page's connection", () => {
  test("tells its series of the socket it opens, as that socket opens, before the server reads a frame from it (`AnswerSeries.socketOpened`) and before it writes its SyncStep1 on it (`AnswerSeries.syncStep1Written`)", async () => {
    const told: [string, unknown, unknown][] = [];
    const original = {
      socketOpened: AnswerSeries.prototype.socketOpened,
      syncStep1Written: AnswerSeries.prototype.syncStep1Written,
    };
    const spies = (["socketOpened", "syncStep1Written"] as const).map((name) =>
      spyOn(AnswerSeries.prototype, name).mockImplementation(function (
        this: AnswerSeries,
        socket: unknown
      ) {
        told.push([name, this, socket]);
        original[name].call(this, socket);
      })
    );
    const firstFrame = Promise.withResolvers<void>();
    let served: Served | undefined;
    try {
      served = connectTo("the socket's open", { message: () => firstFrame.resolve() });
      await firstFrame.promise;
      const opened = told.filter(([name]) => name === "socketOpened");
      expect(opened).toHaveLength(1);
      const [[, series, socket]] = opened;
      expect(series).toBe(served.connection.answerSeries);
      expect(socket).toBeInstanceOf(WebSocket);
      expect((socket as WebSocket).readyState).toBe(WebSocket.OPEN);
      await until("the page's SyncStep1", () => told.some(([name]) => name === "syncStep1Written"));
      expect(told.map(([name, each, on]) => [name, each === series, on === socket])).toEqual([
        ["socketOpened", true, true],
        ["syncStep1Written", true, true],
      ]);
    } finally {
      await served?.close();
      for (const spy of spies) spy.mockRestore();
    }
  });

  /**
   * A connection to a server that sends another writer's Update the moment the page's socket
   * opens, and answers the page's SyncStep1 with the marker, where `marked`, and a SyncStep2 that
   * brings the room's text; with the page's join window lifted where `held` is false (a control).
   * Answers, for each transaction that applied a message, the page's two texts and whether the
   * series read it as a frame a window with no marker held.
   */
  const servedWith = async (marked: boolean, held: boolean) => {
    const writer = new Y.Doc();
    writer.clientID = WRITER;
    writer.getText("u").insert(0, "a");
    const room = new Y.Doc();
    room.clientID = WRITER + 1;
    room.getText("t").insert(0, "x");
    const update = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsUpdate);
      writeVarUint8Array(encoder, Y.encodeStateAsUpdate(writer));
    });
    const answer = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsSyncStep2);
      writeVarUint8Array(encoder, Y.encodeStateAsUpdate(room));
    });
    const lift = held ? undefined : spyOn(AnswerSeries.prototype, "takes").mockReturnValue(false);
    const seen: [string, string, boolean][] = [];
    let served: Served | undefined;
    try {
      served = connectTo(NAME, {
        open: (socket) => {
          socket.send(update);
        },
        message: (socket, data) => {
          if (typeof data === "string" || syncMessageOf(data) !== messageYjsSyncStep1) return;
          if (marked) socket.send(marker());
          socket.send(answer);
        },
      });
      const { answerSeries, doc } = served.connection;
      doc.on("afterTransaction", (transaction: Y.Transaction) => {
        if (transaction.local) return;
        const read = answerSeries.suppresses(transaction);
        seen.push([doc.getText("t").toString(), doc.getText("u").toString(), read]);
      });
      await until("both texts", () => seen.length === 2);
    } finally {
      await served?.close();
      lift?.mockRestore();
    }
    return seen;
  };

  test("holds a sync Update its socket brings from its open, before the page's SyncStep1, through the provider's own apply: after a marked answer it applies after the answer, not suppressed; with no marker it applies first at the SyncStep2, both read alone, suppressed; with the window lifted (a control), it applies as it comes, before the answer, and nothing is suppressed", async () => {
    expect(await servedWith(true, true)).toEqual([
      ["x", "", false],
      ["x", "a", false],
    ]);
    expect(await servedWith(false, true)).toEqual([
      ["", "a", true],
      ["x", "a", true],
    ]);
    expect(await servedWith(true, false)).toEqual([
      ["", "a", false],
      ["x", "a", false],
    ]);
  });

  test("a SyncStep2 whose update field does not read still ends its socket's join window: the Update the window held from the socket's open applies at it, read alone as with no marker, while the provider's own apply refuses that SyncStep2 and logs it; the bound, which would end the window too, never does here", async () => {
    const writer = new Y.Doc();
    writer.clientID = WRITER;
    writer.getText("u").insert(0, "a");
    const update = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsUpdate);
      writeVarUint8Array(encoder, Y.encodeStateAsUpdate(writer));
    });
    // The field's length claims 64 bytes, and the frame holds one.
    const cut = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsSyncStep2);
      writeVarUint(encoder, 64);
      writeVarUint(encoder, 0);
    });
    const bound = spyOn(AnswerSeries.prototype, "overdue").mockImplementation(() => {});
    // y-protocols catches the error of an update it cannot read and logs it.
    const refused: unknown[] = [];
    const logged = spyOn(console, "error").mockImplementation((...args: unknown[]) => {
      refused.push(args[0]);
    });
    const seen: [string, boolean][] = [];
    let served: Served | undefined;
    try {
      served = connectTo(NAME, {
        open: (socket) => {
          socket.send(update);
        },
        message: (socket, data) => {
          if (typeof data === "string" || syncMessageOf(data) !== messageYjsSyncStep1) return;
          socket.send(cut);
        },
      });
      const { answerSeries, doc } = served.connection;
      doc.on("afterTransaction", (transaction: Y.Transaction) => {
        if (transaction.local) return;
        seen.push([doc.getText("u").toString(), answerSeries.suppresses(transaction)]);
      });
      await until("the held Update", () => seen.length > 0 && refused.length > 0);
      expect(seen).toEqual([["a", true]]);
      expect(refused).toEqual(["Caught error while handling a Yjs update"]);
    } finally {
      await served?.close();
      logged.mockRestore();
      bound.mockRestore();
    }
  });

  test("a marked answer whose SyncStep2 does not read ends at that SyncStep2, though Yjs runs no transaction for it: the Update the window held from the socket's open applies after it, and each live Update after it reads as no message of an answer, so the page reads every letter the writer typed", async () => {
    const writer = new Y.Doc();
    writer.clientID = WRITER;
    const updates: Uint8Array[] = [];
    writer.on("update", (update: Uint8Array) => {
      updates.push(
        frameOf(MessageType.Sync, (encoder) => {
          writeVarUint(encoder, messageYjsUpdate);
          writeVarUint8Array(encoder, update);
        })
      );
    });
    for (const letter of "abcd") writer.getText("u").insert(writer.getText("u").length, letter);
    const [held, ...later] = updates;
    // The field's length claims 64 bytes, and the frame holds one.
    const cut = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsSyncStep2);
      writeVarUint(encoder, 64);
      writeVarUint(encoder, 0);
    });
    // A last Update of another writer, which builds on nothing the page lacks, so it integrates
    // whatever came before it: once it reads, the page has handled every frame before it.
    const other = new Y.Doc();
    other.clientID = WRITER + 1;
    other.getText("v").insert(0, "e");
    const last = frameOf(MessageType.Sync, (encoder) => {
      writeVarUint(encoder, messageYjsUpdate);
      writeVarUint8Array(encoder, Y.encodeStateAsUpdate(other));
    });
    // y-protocols catches the error of an update it cannot read and logs it.
    const logged = spyOn(console, "error").mockImplementation(() => {});
    const seen: [string, boolean][] = [];
    let served: Served | undefined;
    try {
      served = connectTo(NAME, {
        open: (socket) => {
          socket.send(held);
        },
        message: (socket, data) => {
          if (typeof data === "string" || syncMessageOf(data) !== messageYjsSyncStep1) return;
          socket.send(marker());
          socket.send(cut);
          for (const update of [...later, last]) socket.send(update);
        },
      });
      const { answerSeries, doc } = served.connection;
      doc.on("afterTransaction", (transaction: Y.Transaction) => {
        if (transaction.local) return;
        seen.push([doc.getText("u").toString(), answerSeries.carries(transaction)]);
      });
      await until("the other writer's Update", () => doc.getText("v").toString() === "e");
      expect(seen).toEqual([
        ["a", false],
        ["ab", false],
        ["abc", false],
        ["abcd", false],
        ["abcd", false],
      ]);
      expect(logged.mock.calls.map(([line]) => line)).toEqual([
        "Caught error while handling a Yjs update",
      ]);
    } finally {
      await served?.close();
      logged.mockRestore();
    }
  });
});
