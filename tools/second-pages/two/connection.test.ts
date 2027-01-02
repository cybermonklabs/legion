import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { DOCUMENT_SCHEMA_CLOSE_CODE } from "@legion/contracts/dispatch-api-constants";
import {
  DOCUMENT_DELETED_CLOSE_CODE,
  DOCUMENT_REBUILT_CLOSE_REASON,
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_TOO_LARGE_CLOSE_REASON,
  DOCUMENT_TOO_TANGLED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { newFormKey } from "@legion/proof-editor/pending-rows";
import { listKeptRows, readKeptRows } from "@legion/proof-editor/pending-store";
import {
  appendParagraph,
  artifactId,
  authenticatedFrame,
  awarenessFrame,
  browserDoc,
  carries,
  changeOf,
  closeStores,
  failEveryTransaction,
  frame,
  paragraphText,
  rowsOf,
  savedChanges,
  savedEdit,
  serverWith,
  serverWithHeading,
  sortedKeys,
  stampHeadingId,
  statelessFrame,
  storedRow,
  storeFor,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
  typeInto,
  typeParagraph,
  Y,
} from "@legion/proof-editor/testing";
import type {
  DocumentConnection,
  PendingKey,
  PendingState,
  RefusalOutcome,
} from "@legion/proof-editor/transport";
import * as transport from "@legion/proof-editor/transport";
import { settled } from "@legion/test-fixtures/wait";
import { render, waitFor } from "@testing-library/react";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import { createElement } from "react";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { jump, onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { fixture } from "../../__tests__/pmdoc-fixtures";
import { webRequestHeaders } from "../../api/request-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConnectionDot } from "./ConnectionDot";
import {
  type ConnectionState,
  colorForLogin,
  connectionLabel,
  loadDocumentTransport,
  pendingNotice,
  refusalNotice,
  type ShownPending,
  wsUrl,
} from "./connection";
import { createEditor } from "./editor";
import { compiledBlockSchema } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeStores);

test("wsUrl builds an encoded same-origin document websocket URL", () => {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  expect(wsUrl("artifact / one")).toBe(
    `${protocol}//${window.location.host}/ws/doc/artifact%20%2F%20one`
  );
});

test("colorForLogin assigns each login a stable, valid CSS presence color", () => {
  for (const login of ["alice", "bob"]) {
    const color = colorForLogin(login);
    expect(color).toBe(colorForLogin(login));
    expect(CSS.supports("color", color)).toBe(true);
  }
});

test("pending document labels describe retained, read-only and unretained edits, and leave kept rows to their own link", () => {
  const retained = {
    count: 2,
    kept: 0,
    readOnly: false,
    stored: true,
  };
  expect(connectionLabel("offline", pendingNotice("offline", retained))).toBe(
    "offline · 2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connected", { ...retained, readOnly: true })).toBe(
    "2 edits saved in this browser can't be sent: this document is read-only."
  );
  expect(pendingNotice("connected", { ...retained, readOnly: true, stored: false })).toBe(
    "2 edits kept only in this tab can't be sent: this document is read-only."
  );
  expect(pendingNotice("connecting", { ...retained, stored: false })).toBe(
    "Edits typed now will not survive a reload."
  );
  expect(pendingNotice("connected", { ...retained, count: 0, kept: 3 })).toBeUndefined();
  expect(pendingNotice("connected", retained)).toBeUndefined();
  expect(connectionLabel("connected", pendingNotice("connected", retained))).toBe("connected");
  expect(pendingNotice("offline", { ...retained, count: 1 })).toBe(
    "1 edit saved in this browser, not confirmed by Dispatch yet."
  );
});

class OpenSocket extends EventTarget {
  static opened: OpenSocket[] = [];
  binaryType = "blob";
  bufferedAmount = 0;
  readonly readyState: number = 1;
  readonly sent: Uint8Array[] = [];

  constructor(readonly url: string) {
    super();
    OpenSocket.opened.push(this);
    this.answerHandshake();
  }

  protected answerHandshake(): void {
    queueMicrotask(() => this.dispatchEvent(new Event("open")));
  }

  close(): void {}

  send(data: Uint8Array): void {
    this.sent.push(new Uint8Array(data));
  }

  receive(data: Uint8Array): void {
    this.dispatchEvent(new MessageEvent("message", { data: data.slice().buffer }));
  }

  drop(): void {
    this.closeWith(1006);
  }

  closeWith(code: number, reason = ""): void {
    this.dispatchEvent(new CloseEvent("close", { code, reason }));
  }
}

class ClosingSocket extends OpenSocket {
  closes = 0;

  override close(): void {
    this.closes += 1;
    queueMicrotask(() => this.dispatchEvent(new CloseEvent("close", { code: 1000 })));
  }
}

class HandshakeSocket extends OpenSocket {
  override readyState = 0;

  protected override answerHandshake(): void {}

  accept(): void {
    this.readyState = 1;
    this.dispatchEvent(new Event("open"));
  }

  refuse(): void {
    this.dispatchEvent(new Event("error"));
    this.drop();
  }
}

interface ProviderHarness {
  connection: DocumentConnection;
  admissions: boolean[];
  busy: boolean[];
  pending: PendingState[];
  refused: Promise<RefusalOutcome>[];
  outsideSchema(): number;
  whenOutsideSchema(action: () => void): void;
  statuses: ConnectionState[];
  synced(): boolean;
  deletedSinceOpened(): number;
  socket(index: number): Promise<OpenSocket>;
  draw(share: number): void;
}

async function withProvider(
  artifact: string,
  body: (harness: ProviderHarness) => Promise<void>,
  share = 0,
  socketClass: typeof OpenSocket = OpenSocket,
  deleteCount: number | undefined = undefined,
  readUnreadInput: (() => void) | undefined = undefined
): Promise<void> {
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = socketClass as unknown as typeof WebSocket;
  OpenSocket.opened = [];
  const random = spyOn(Math, "random").mockReturnValue(share);
  let connection: DocumentConnection | undefined;
  try {
    const connect = await loadDocumentTransport();
    let synced = false;
    let outsideSchema = 0;
    let outsideSchemaAction: (() => void) | undefined;
    let deleted = 0;
    const admissions: boolean[] = [];
    const busy: boolean[] = [];
    const pending: PendingState[] = [];
    const refused: Promise<RefusalOutcome>[] = [];
    const statuses: ConnectionState[] = [];
    connection = connect(artifact, {
      deleteCount,
      onAdmission: (readOnly) => admissions.push(readOnly),
      onBusy: (refused) => busy.push(refused),
      onDeletedSinceOpened() {
        deleted += 1;
      },
      onOutsideSchema: () => {
        outsideSchema += 1;
        outsideSchemaAction?.();
      },
      onPending: (state) => pending.push(state),
      onStatus: (status) => statuses.push(status),
      onSynced: () => {
        synced = true;
      },
      onUpdateRefused: (dropped) => refused.push(dropped),
      readUnreadInput,
      schemaCreatable: 1,
      schemaVersion: 1,
      writer: { document: undefined, login: "alice" },
    });
    await body({
      admissions,
      busy,
      connection,
      deletedSinceOpened: () => deleted,
      draw: (next) => random.mockReturnValue(next),
      outsideSchema: () => outsideSchema,
      pending,
      refused,
      async socket(index) {
        await waitFor(() => expect(OpenSocket.opened[index]?.sent.length).toBeGreaterThan(0));
        return OpenSocket.opened[index] as OpenSocket;
      },
      synced: () => synced,
      statuses,
      whenOutsideSchema: (action) => {
        outsideSchemaAction = action;
      },
    });
  } finally {
    connection?.destroy();
    random.mockRestore();
    globalThis.WebSocket = realSocket;
  }
}

function syncPayloads(socket: OpenSocket, name: string, step: number): Uint8Array[] {
  const prefix = frame(name, [0, step]);
  return socket.sent
    .filter((written) => prefix.every((byte, index) => written[index] === byte))
    .map((written) => {
      const decoder = createDecoder(written);
      readVarString(decoder);
      readVarUint(decoder);
      readVarUint(decoder);
      return readVarUint8Array(decoder);
    });
}

function serveInYgoOrder(
  socket: OpenSocket,
  server: Y.Doc,
  scope: "readonly" | "read-write",
  name: string,
  beforeAuthentication: () => void = () => {}
): void {
  socket.receive(syncStep1Frame(Y.encodeStateVector(server), name));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  socket.receive(awarenessFrame(name));
  beforeAuthentication();
  socket.receive(authenticatedFrame(scope, name));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  const answer = syncPayloads(socket, name, 1).at(-1);
  if (answer === undefined) {
    throw new Error("the provider answers the server's SyncStep1 with a SyncStep2");
  }
  if (scope === "readonly") {
    const missing = Y.diffUpdate(answer, Y.encodeStateVector(server));
    socket.receive(syncStatusFrame(Y.decodeUpdate(missing).structs.length === 0, name));
    return;
  }
  Y.applyUpdate(server, answer);
  socket.receive(syncStatusFrame(true, name));
}

function answerUpdates(socket: OpenSocket, server: Y.Doc, name: string): void {
  for (const update of syncPayloads(socket, name, 2)) {
    Y.applyUpdate(server, update);
    socket.receive(syncStatusFrame(true, name));
  }
}

function typeAfterHeading(doc: Y.Doc, text: string): void {
  const paragraph = doc.getXmlFragment("prosemirror").get(1);
  const typed = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(typed instanceof Y.XmlText)) {
    throw new Error("the block after the heading is a paragraph of text");
  }
  typed.insert(typed.length, text);
}

test("a real provider's edit typed on an open socket is cleared by its own acknowledgement", async () => {
  const artifact = artifactId();
  await withProvider(artifact, async ({ connection, socket: opened, synced }) => {
    const socket = await opened(0);
    socket.receive(authenticatedFrame("read-write", artifact));
    socket.receive(syncStep1Frame(Uint8Array.of(0), artifact));
    socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(new Y.Doc()), artifact));
    await waitFor(() => expect(synced()).toBe(true));
    socket.receive(syncStatusFrame(true, artifact));

    typeInto(connection.doc, "first");
    typeInto(connection.doc, " second");
    socket.receive(syncStatusFrame(true, artifact));

    const clientId = connection.doc.clientID;
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, clientId, 2)])
    );
  });
});

test("a page refused as busy says so until the server admits it, or it closes for another cause, and connects by itself", async () => {
  const artifact = artifactId();
  await withProvider(artifact, async ({ busy, socket: opened, synced }) => {
    let socket = await opened(0);
    await onFakeClock(async () => {
      for (const [index, code] of [4503, 1006, 4503].entries()) {
        expect(busy.at(-1) ?? false).toBe(index === 1);
        socket.closeWith(code, code === 4503 ? "DOC_BUSY" : "");
        expect(busy.at(-1)).toBe(code === 4503);
        for (let waited = 0; waited < 30_000; waited += 500) {
          if (OpenSocket.opened.length > index + 1) break;
          await tick(500);
        }
        expect(OpenSocket.opened).toHaveLength(index + 2);
        socket = OpenSocket.opened[index + 1] as OpenSocket;
      }
    });
    expect(busy.at(-1)).toBe(true);
    serveInYgoOrder(await opened(3), new Y.Doc(), "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(busy.at(-1)).toBe(false);
  });
});

const ONE_EDIT_NOT_CONFIRMED = "1 edit saved in this browser, not confirmed by Dispatch yet.";

test("unknown outcome: an edit typed while the socket is down is named at once", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(
      artifact,
      async ({ connection, pending, socket: opened, statuses, synced }) => {
        const socket = await opened(0);
        serveInYgoOrder(socket, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));

        await onFakeClock(async () => {
          socket.drop();
          expect(statuses).toContain("offline");
          typeInto(connection.doc, "typed while offline");
          await onRealTurns(() => pending.at(-1)?.count === 1, "the offline edit is kept");
          expect(OpenSocket.opened).toHaveLength(1);

          const dot = render(
            createElement(ConnectionDot, {
              artifactId: artifact,
              connection: "offline",
              pending: pending.at(-1),
            })
          );
          try {
            expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();
            dot.rerender(
              createElement(ConnectionDot, {
                artifactId: artifact,
                connection: "connecting",
                pending: pending.at(-1),
              })
            );
            expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();
          } finally {
            dot.unmount();
          }
        });
      },
      0.999
    );
  } finally {
    server.destroy();
  }
});

test("unknown outcome: a connected edit is named at the deadline and cleared by its acknowledgement", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(artifact, async (harness) => {
      const { connection, pending, statuses, synced } = harness;
      const socket = await harness.socket(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");

      await onFakeClock(async () => {
        const indicator = () =>
          createElement(ConnectionDot, {
            artifactId: artifact,
            connection: "connected",
            pending: pending.at(-1),
          });
        const dot = render(indicator());
        try {
          typeInto(connection.doc, "sent without acknowledgement");
          expect(syncPayloads(socket, artifact, 2)).toHaveLength(1);
          await onRealTurns(() => pending.at(-1)?.count === 1, "the sent edit is kept");
          dot.rerender(indicator());
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);

          await jump(SEND_DEADLINE_MS - 2);
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);
          await jump(0);
          expect(dot.getByText(ONE_EDIT_NOT_CONFIRMED)).toBeVisible();

          answerUpdates(socket, server, artifact);
          await onRealTurns(() => pending.at(-1)?.count === 0, "the acknowledged edit clears");
          dot.rerender(indicator());
          expect(dot.getByRole("status")).toHaveTextContent(/^connected$/u);
        } finally {
          dot.unmount();
        }
      });
    });
  } finally {
    server.destroy();
  }
});

test("a reconnect's writable admission restores another tab's row only once that reconnect's sync has applied", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const firstState = Y.encodeStateAsUpdate(server);
  const person = new Y.Doc();
  person.clientID = 200;
  Y.applyUpdate(person, firstState);
  typeInto(person, " added");
  Y.applyUpdate(server, Y.encodeStateAsUpdate(person));
  const [typed] = await savedChanges(artifact, server, (browser) => typeInto(browser, " typed"));

  const reconnectRestores: boolean[] = [];
  const running: Promise<void>[] = [];
  let syncDelivered = false;
  const realStart = transport.startPendingSync;
  const started = spyOn(transport, "startPendingSync").mockImplementation((options) => {
    const sync = realStart(options);
    return {
      ...sync,
      synced() {
        if (OpenSocket.opened.length > 1) {
          reconnectRestores.push(syncDelivered);
        }
        const restoring = sync.synced();
        running.push(restoring);
        return restoring;
      },
    };
  });
  try {
    await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      first.receive(authenticatedFrame("readonly", artifact));
      first.receive(syncStep2Frame(firstState, artifact));
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: true }));

      first.drop();
      const second = await socket(1);
      second.receive(authenticatedFrame("read-write", artifact));
      await Promise.all(running);
      syncDelivered = true;
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));

      const doc = connection.doc;
      await waitFor(() => expect(paragraphText(doc).toString()).toBe("shared added typed"));
      await Promise.all(running);
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([typed?.key]));
      expect(pending.every((state) => state.kept === 0)).toBe(true);
      expect(reconnectRestores).toEqual([true]);
    });
  } finally {
    started.mockRestore();
  }
});

test("a reopened issue's read-only load stores nothing, and its writable reconnect restores another tab's row and stores what is typed after", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "readonly", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    const doc = connection.doc;

    stampHeadingId(doc);
    first.receive(syncStatusFrame(false, artifact));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: true }));
    expect(await rowsOf(artifact)).toEqual([]);

    const person = new Y.Doc();
    person.clientID = 200;
    Y.applyUpdate(person, Y.encodeStateAsUpdate(server));
    typeParagraph(person);
    Y.applyUpdate(server, Y.encodeStateAsUpdate(person));
    const [more] = await savedChanges(artifact, server, (browser) =>
      typeAfterHeading(browser, " More.")
    );

    first.drop();
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact);
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');

    await waitFor(() =>
      expect(doc.getXmlFragment("prosemirror").toString()).toContain("Typed. More.")
    );
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([more?.key]));

    typeAfterHeading(doc, " Mine.");
    await waitFor(async () =>
      expect(sortedKeys(await rowsOf(artifact))).toEqual(
        sortedKeys([more?.key, newFormKey(artifact, doc.clientID, 1)])
      )
    );
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 2, readOnly: false }));

    answerUpdates(second, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
    expect(server.getXmlFragment("prosemirror").toString()).toContain("Typed. More. Mine.");
    expect(pending.every((state) => state.kept === 0)).toBe(true);
  });
});

test("a readmitted connection reports the admission of the socket it reconnects", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async ({ admissions, connection, socket, synced }) => {
      serveInYgoOrder(await socket(0), server, "readonly", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(admissions).toEqual([true]);

      connection.readmit();

      serveInYgoOrder(await socket(1), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

test("a readmit leaves the socket the server's close made the provider open while it waits for its answer", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();
      expect(second.closes).toBe(0);

      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(second.closes).toBe(0);
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

test("a readmit leaves a socket the server has admitted writable", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));

      connection.readmit();

      expect(second.closes).toBe(0);
      expect(OpenSocket.opened).toHaveLength(2);
    },
    0,
    ClosingSocket
  );
});

test("a readmit closes the socket it found unanswered once that socket's answer is read-only", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection, socket } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();

      serveInYgoOrder(second, server, "readonly", artifact);
      expect(second.closes).toBe(1);

      serveInYgoOrder(await socket(2), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, false]));
      expect(OpenSocket.opened).toHaveLength(3);
    },
    0,
    ClosingSocket
  );
});

test("a readmit judges the socket after one it found unanswered dropped by that socket's own admission", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(
    artifact,
    async (harness) => {
      const { admissions, connection, socket } = harness;
      const second = await loadReadOnlyThenDrop(harness, server, artifact);
      connection.readmit();
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.drop();

      const third = await closingSocket(harness, 2);
      serveInYgoOrder(third, server, "readonly", artifact);
      await waitFor(() => expect(admissions).toEqual([true, true]));
      expect(third.closes).toBe(0);

      connection.readmit();
      expect(third.closes).toBe(1);
      serveInYgoOrder(await socket(3), server, "read-write", artifact);
      await waitFor(() => expect(admissions).toEqual([true, true, false]));
      expect(OpenSocket.opened).toHaveLength(4);
    },
    0,
    ClosingSocket
  );
});

test("a readmission that turns writable restores the rows the read-only admission kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const [saved] = await savedChanges(artifact, server, (browser) => typeInto(browser, " saved"));
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      serveInYgoOrder(await socket(0), server, "readonly", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: true }));
      expect(paragraphText(connection.doc).toString()).toBe("shared");

      connection.readmit();

      const second = await socket(1);
      serveInYgoOrder(second, server, "read-write", artifact);
      await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared saved"));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 1, readOnly: false }));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([saved?.key]));

      answerUpdates(second, server, artifact);
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      expect(synced()).toBe(true);
    },
    0,
    ClosingSocket
  );
});

test.each([
  ["a row written at the count the read answered is restored and sent", 3, 3, true],
  ["a row written at a lower count than the read answered is not sent, and is kept", 3, 4, false],
  ["a row an earlier build wrote is restored where the read answered 0", undefined, 0, true],
  [
    "a row an earlier build wrote is not sent, and is kept, where the read answered 1",
    undefined,
    1,
    false,
  ],
  ["a row is restored when the read answered no count", 3, undefined, true],
] as const)("%s", async (_name, written, answered, restored) => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedEdit(artifact, server, " saved", written);
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      if (restored) {
        await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared saved"));
        answerUpdates(first, server, artifact);
        await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      } else {
        expect(paragraphText(connection.doc).toString()).toBe("shared");
        expect(syncPayloads(first, artifact, 2)).toEqual([]);
        expect(await rowsOf(artifact)).toHaveLength(1);
        await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, kept: 1 }));
      }
    },
    0,
    OpenSocket,
    answered
  );
});

test.each([
  [
    "a row another tab records at a lower count after the connection opened is not replayed, and is kept",
    2,
    false,
    1,
  ],
  [
    "a row another tab records at the connection's own count after the connection opened is replayed",
    3,
    true,
    0,
  ],
  [
    "a row another tab records at a higher count after the connection opened is neither replayed nor deleted",
    4,
    false,
    1,
  ],
] as const)("%s", async (_name, recordedAt, restored, remaining) => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(
    artifact,
    async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      await waitFor(() => expect(pending.length).toBeGreaterThan(0));
      await savedEdit(artifact, server, " late", recordedAt);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      if (restored) {
        await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared late"));
        answerUpdates(first, server, artifact);
      } else {
        expect(paragraphText(connection.doc).toString()).toBe("shared");
        expect(syncPayloads(first, artifact, 2)).toEqual([]);
      }
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(remaining));
    },
    0,
    OpenSocket,
    3
  );
});

test("a reopen and a second close name no unsent edit to a person who typed nothing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    const expectNoNotice = async (readOnly: boolean) => {
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly }));
      expect(await rowsOf(artifact)).toEqual([]);
      for (const state of pending) {
        expect(state.count).toBe(0);
        for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
          expect(pendingNotice(shown, state)).toBeUndefined();
        }
      }
    };

    const first = await socket(0);
    serveInYgoOrder(first, server, "readonly", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    stampHeadingId(connection.doc);
    first.receive(syncStatusFrame(false, artifact));
    await expectNoNotice(true);

    first.drop();
    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact);
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
    await expectNoNotice(false);

    second.drop();
    const third = await socket(2);
    serveInYgoOrder(third, server, "readonly", artifact);
    await expectNoNotice(true);
  });
});

async function closingSocket({ socket }: ProviderHarness, index: number): Promise<ClosingSocket> {
  const opened = await socket(index);
  if (!(opened instanceof ClosingSocket)) {
    throw new Error("the harness's sockets are ClosingSockets: withProvider was handed that class");
  }
  return opened;
}

async function loadReadOnlyThenDrop(
  harness: ProviderHarness,
  server: Y.Doc,
  artifact: string
): Promise<ClosingSocket> {
  const first = await harness.socket(0);
  serveInYgoOrder(first, server, "readonly", artifact);
  await waitFor(() => expect(harness.synced()).toBe(true));
  first.drop();
  return closingSocket(harness, 1);
}

async function loadWritableThenDrop(
  { connection, pending, socket, synced }: ProviderHarness,
  server: Y.Doc,
  artifact: string
): Promise<void> {
  const first = await socket(0);
  serveInYgoOrder(first, server, "read-write", artifact);
  await waitFor(() => expect(synced()).toBe(true));
  stampHeadingId(connection.doc);
  answerUpdates(first, server, artifact);
  await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
  expect(await rowsOf(artifact)).toEqual([]);

  first.drop();
  const heading = server.getXmlFragment("prosemirror").get(0);
  if (!(heading instanceof Y.XmlElement)) {
    throw new Error("the server's first block is a heading");
  }
  heading.setAttribute("id", "");
}

test("a writable page's reconnect to an issue closed meanwhile names no edit for a stamp its editor made before the admission", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async (harness) => {
    const { connection, pending, socket } = harness;
    await loadWritableThenDrop(harness, server, artifact);
    const reconnecting = pending.length;

    const second = await socket(1);
    serveInYgoOrder(second, server, "readonly", artifact, () => stampHeadingId(connection.doc));
    second.receive(syncStatusFrame(false, artifact));

    await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly: true }));
    expect(await rowsOf(artifact)).toEqual([]);
    for (const state of pending.slice(reconnecting)) {
      expect(state.count).toBe(0);
      for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
        expect(pendingNotice(shown, state)).toBeUndefined();
      }
    }
  });
});

test("a writable reconnect never stores a stamp made before its admission, and the stamp's acknowledgement drops it", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async (harness) => {
    const { connection, pending, socket } = harness;
    await loadWritableThenDrop(harness, server, artifact);
    const doc = connection.doc;

    const second = await socket(1);
    serveInYgoOrder(second, server, "read-write", artifact, () => stampHeadingId(doc));
    await waitFor(() => expect(pending.at(-1)).toMatchObject({ readOnly: false }));
    expect(await rowsOf(artifact)).toEqual([]);

    answerUpdates(second, server, artifact);
    expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
    expect(await rowsOf(artifact)).toEqual([]);
    expect(pending.every((state) => state.count === 0)).toBe(true);
  });
});

test("a writable page stores the stamp it made offline ahead of what its person types, so a reload restores the typing", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  await withProvider(artifact, async ({ connection, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    first.drop();
    const doc = connection.doc;
    stampHeadingId(doc);
    typeParagraph(doc);
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual(
        [1, 2].map((seq) => newFormKey(artifact, doc.clientID, seq))
      )
    );
  });

  await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
    serveInYgoOrder(await socket(0), server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(connection.doc.getXmlFragment("prosemirror").toString()).toContain("Typed.");
    expect(pending.every((state) => state.kept === 0)).toBe(true);
  });
});

test("a writable page's stamp the server acknowledges is never counted or stored, and logs no error", async () => {
  const artifact = artifactId();
  const server = serverWithHeading(100);
  const logged = spyOn(console, "error");
  try {
    await withProvider(artifact, async ({ connection, pending, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      const doc = connection.doc;
      stampHeadingId(doc);
      answerUpdates(first, server, artifact);
      expect(server.getXmlFragment("prosemirror").toString()).toContain('id="plan"');
      expect(await rowsOf(artifact)).toEqual([]);

      typeParagraph(doc);
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)])
      );
      const typing = syncPayloads(first, artifact, 2).at(-1);
      if (typing === undefined) {
        throw new Error("the provider sends the typing in an Update frame");
      }
      Y.applyUpdate(server, typing);
      first.receive(syncStatusFrame(true, artifact));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, readOnly: false }));
      expect(pending.every((state) => state.count <= 1)).toBe(true);
    });
    expect(logged).not.toHaveBeenCalled();
  } finally {
    logged.mockRestore();
  }
});

test("unknown outcome: a connected document says when IndexedDB refuses to keep edits", async () => {
  const realStorage = globalThis.indexedDB;
  const artifact = artifactId();
  const server = new Y.Doc();
  const logged = quietConsoleError();
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  try {
    await withProvider(artifact, async ({ pending, socket: opened, statuses, synced }) => {
      const socket = await opened(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");
      await waitFor(() =>
        expect(pending).toEqual([{ count: 0, kept: 0, readOnly: false, stored: false }])
      );
      const dot = render(
        createElement(ConnectionDot, {
          artifactId: artifact,
          connection: "connected",
          pending: pending.at(-1),
        })
      );
      try {
        expect(dot.getByText("Edits typed now will not survive a reload.")).toBeVisible();
      } finally {
        dot.unmount();
      }
    });
  } finally {
    server.destroy();
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: realStorage });
    logged.mockRestore();
  }
});

async function settle(): Promise<void> {
  for (let i = 0; i < 10; i += 1) await Promise.resolve();
}

test("a document's first connect opens at once, and each reconnect after a server close waits a fresh draw of the 2 s spread", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ draw }) => {
        expect(OpenSocket.opened).toHaveLength(1);

        jest.useFakeTimers();
        draw(0.5);
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        first.drop();
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        jest.advanceTimersByTime(999);
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        draw(0.25);
        jest.advanceTimersByTime(1);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);

        const second = OpenSocket.opened[1] as OpenSocket;
        second.receive(authenticatedFrame("read-write", artifact));
        second.drop();
        await settle();
        jest.advanceTimersByTime(499);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);
        jest.advanceTimersByTime(1);
        await settle();
        expect(OpenSocket.opened).toHaveLength(3);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

test.each([
  [0, "0"],
  [3, "3"],
  [undefined, null],
] as const)(
  "the socket's URL carries the count of deletes %p as delete_count %p, the page's capability, its browser and its tab",
  async (count, sent) => {
    await withProvider(
      artifactId(),
      async () => {
        await waitFor(() => expect(OpenSocket.opened).toHaveLength(1));
        const query = new URL((OpenSocket.opened[0] as OpenSocket).url).searchParams;
        expect(query.get("delete_count")).toBe(sent);
        expect(query.get("web_capabilities")).toBe("document-delete,document-too-large");
        expect(query.get("schema_version")).toBe("1");
        const request = webRequestHeaders("background");
        expect(query.get("web_browser")).toBe(request["Dispatch-Web-Browser"] ?? "");
        expect(query.get("web_tab")).toBe(request["Dispatch-Web-Tab"] ?? "");
      },
      0,
      OpenSocket,
      count
    );
  }
);

test("a close with the deleted code stops the provider's reconnect and tells the host once", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ deletedSinceOpened }) => {
        jest.useFakeTimers();
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        first.closeWith(DOCUMENT_DELETED_CLOSE_CODE);
        await settle();
        expect(deletedSinceOpened()).toBe(1);
        jest.advanceTimersByTime(60_000);
        await settle();
        expect(OpenSocket.opened).toHaveLength(1);
        expect(deletedSinceOpened()).toBe(1);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

test("a close with another code reconnects and tells the host nothing", async () => {
  const artifact = artifactId();
  try {
    await withProvider(
      artifact,
      async ({ deletedSinceOpened }) => {
        jest.useFakeTimers();
        await settle();
        const first = OpenSocket.opened[0] as OpenSocket;
        first.receive(authenticatedFrame("read-write", artifact));
        first.closeWith(DOCUMENT_DELETED_CLOSE_CODE + 1);
        await settle();
        jest.advanceTimersByTime(60_000);
        await settle();
        expect(OpenSocket.opened).toHaveLength(2);
        expect(deletedSinceOpened()).toBe(0);
      },
      0.999
    );
  } finally {
    jest.useRealTimers();
  }
});

function handshake(index: number): HandshakeSocket {
  const socket = OpenSocket.opened[index];
  if (!(socket instanceof HandshakeSocket)) {
    throw new Error(
      "the harness's sockets are HandshakeSockets: withProvider was handed that class"
    );
  }
  return socket;
}

async function expectOneDial(connection: DocumentConnection, dialled: number): Promise<void> {
  expect(OpenSocket.opened, "the page waits to redial").toHaveLength(dialled);
  connection.reconnect();
  expect(OpenSocket.opened, "it dials with no time passed").toHaveLength(dialled + 1);
  connection.reconnect();
  await jump(9_000);
  connection.reconnect();
  expect(OpenSocket.opened, "it dials no more while that handshake has time left").toHaveLength(
    dialled + 1
  );
}

async function expectKeptEditSent(
  { connection, socket }: ProviderHarness,
  index: number,
  server: Y.Doc,
  artifact: string
): Promise<void> {
  expect(await rowsOf(artifact)).toHaveLength(1);
  handshake(index).accept();
  const next = await socket(index);
  serveInYgoOrder(next, server, "read-write", artifact);
  await waitFor(() => expect(syncPayloads(next, artifact, 2)).toHaveLength(1));
  answerUpdates(next, server, artifact);
  await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
  expect(paragraphText(connection.doc).toString()).toBe("shared kept");
  expect(paragraphText(server).toString()).toBe("shared kept");
}

test.each([
  ["its socket dropped", false],
  ["its redial was refused", true],
] as const)(
  "a page that waits to redial after %s dials at once when it is asked to reconnect, and sends the edit typed meanwhile",
  async (_name, redialRefused) => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    await withProvider(
      artifact,
      async (harness) => {
        const { connection, pending, socket, synced } = harness;
        handshake(0).accept();
        const first = await socket(0);
        serveInYgoOrder(first, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));

        await onFakeClock(async () => {
          first.drop();
          typeInto(connection.doc, " kept");
          await onRealTurns(() => pending.at(-1)?.count === 1, "the offline edit is kept");
          if (redialRefused) {
            await jump(1000);
            handshake(1).refuse();
            await settle();
          }
          await expectOneDial(connection, redialRefused ? 2 : 1);
        });

        await expectKeptEditSent(harness, redialRefused ? 2 : 1, server, artifact);
      },
      0.5,
      HandshakeSocket
    );
  }
);

test("a page whose first handshake was refused dials at once when it is asked to reconnect, still retries when that dial is refused too, and sends the edit an earlier page saved", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await savedChanges(artifact, server, (browser) => typeInto(browser, " kept"));
  await withProvider(
    artifact,
    async (harness) => {
      await onFakeClock(async () => {
        handshake(0).refuse();
        await settle();
        await expectOneDial(harness.connection, 1);

        handshake(1).refuse();
        await settle();
        await jump(1000);
        expect(OpenSocket.opened).toHaveLength(3);
      });

      await expectKeptEditSent(harness, 2, server, artifact);
    },
    0.5,
    HandshakeSocket
  );
});

test("focus recovery replaces an admitted socket without a close event, receives fresh text and sends its waiting edit once", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withProvider(
      artifact,
      async ({ connection, pending, socket, synced }) => {
        handshake(0).accept();
        const silent = await socket(0);
        serveInYgoOrder(silent, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));
        const doc = connection.doc;
        const awareness = connection.awareness;
        const client = doc.clientID;

        typeInto(doc, " kept");
        await waitFor(async () =>
          expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
        );
        appendParagraph(server, "Fresh text");
        const sentBeforeProbe = silent.sent.length;

        await onFakeClock(async () => {
          connection.reconnect();
          connection.reconnect();
          expect(OpenSocket.opened, "the probe keeps the socket until its bound").toHaveLength(1);
          expect(silent.sent.slice(sentBeforeProbe)).toEqual([frame(artifact, [3])]);
          jest.advanceTimersByTime(1999);
          await settle();
          expect(OpenSocket.opened, "the probe has not expired").toHaveLength(1);
          jest.advanceTimersByTime(1);
          await settle();
          expect(OpenSocket.opened, "the silent socket is retired at the bound").toHaveLength(2);
          connection.reconnect();
          expect(OpenSocket.opened, "the new handshake has its own ten seconds").toHaveLength(2);
        });

        silent.receive(syncStatusFrame(true, artifact));
        silent.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
        await connection.saved();
        expect(await rowsOf(artifact), "the retired socket cannot acknowledge the edit").toEqual([
          newFormKey(artifact, client, 1),
        ]);
        expect(connection.doc).toBe(doc);
        expect(connection.awareness).toBe(awareness);
        expect(connection.doc.clientID).toBe(client);

        handshake(1).accept();
        const replacement = await socket(1);
        await onFakeClock(async () => {
          connection.reconnect();
          connection.reconnect();
          await jump(2000);
          expect(OpenSocket.opened, "an open socket has five seconds to speak").toHaveLength(2);
        });
        serveInYgoOrder(replacement, server, "read-write", artifact);
        await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
        expect(doc.getXmlFragment("prosemirror").toString()).toBe(
          "<paragraph>shared kept</paragraph><paragraph>Fresh text</paragraph>"
        );
        expect(server.getXmlFragment("prosemirror").toString()).toBe(
          "<paragraph>shared kept</paragraph><paragraph>Fresh text</paragraph>"
        );
        expect(
          payloadsOf(replacement, artifact).filter((update) => carries(update, client))
        ).toHaveLength(1);
        expect(silent.sent).toHaveLength(sentBeforeProbe + 1);
        await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, kept: 0 }));

        await onFakeClock(async () => {
          replacement.drop();
          await jump(1000);
          expect(OpenSocket.opened, "its late close stops no redial").toHaveLength(3);
        });
      },
      0.5,
      HandshakeSocket
    );
  } finally {
    server.destroy();
  }
});

test("focus recovery reads a rebuilt history, keeps the silent page's waiting edit and parks its old-history copy", async () => {
  const artifact = artifactId();
  const old = serverWith("shared", 100);
  const rebuilt = serverWith("shared", 200);
  const copy = browserDoc(8201, old);
  typeInto(copy, " old copy");
  let typedKey: PendingKey | undefined;
  try {
    await withProvider(
      artifact,
      async ({ connection, outsideSchema, socket, synced, whenOutsideSchema }) => {
        whenOutsideSchema(() => connection.destroy());
        handshake(0).accept();
        const silent = await socket(0);
        serveInYgoOrder(silent, old, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));
        typeInto(connection.doc, " waiting");
        const key = newFormKey(artifact, connection.doc.clientID, 1);
        typedKey = key;
        await waitFor(async () => expect(await rowsOf(artifact)).toEqual([key]));

        await onFakeClock(async () => {
          connection.reconnect();
          connection.reconnect();
          expect(OpenSocket.opened).toHaveLength(1);
          await jump(2000);
          expect(OpenSocket.opened, "a reachable network gets a replacement dial").toHaveLength(2);
        });
        handshake(1).accept();
        const replacement = await socket(1);
        connection.reconnect();
        expect(OpenSocket.opened).toHaveLength(2);
        replacement.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_REBUILT_CLOSE_REASON);
        await waitFor(() => expect(outsideSchema()).toBe(1));
        expect(await rowsOf(artifact)).toEqual([key]);
      },
      0.5,
      HandshakeSocket
    );
    await (await storeFor(artifact, 8201)).replace({
      add: [{ kind: "recovery", update: Y.encodeStateAsUpdate(copy) }],
      park: [],
    });
    await withProvider(artifact, async ({ connection, outsideSchema, pending, socket, synced }) => {
      const fresh = await socket(0);
      serveInYgoOrder(fresh, rebuilt, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(pending.at(-1)).toMatchObject({ count: 0, kept: 2 }));
      const { rows } = await listKeptRows(artifact, "alice");
      expect(rows.map((row) => [row.key, row.parked])).toEqual(
        expect.arrayContaining([
          [typedKey, true],
          [newFormKey(artifact, 8201, 1), true],
        ])
      );
      expect(rows).toHaveLength(2);
      expect(paragraphText(connection.doc).toString()).toBe("shared");
      expect(paragraphText(rebuilt).toString()).toBe("shared");
      expect(payloadsOf(fresh, artifact).some((update) => carries(update, 100))).toBe(false);
      expect(syncPayloads(fresh, artifact, 2)).toEqual([]);
      expect(outsideSchema()).toBe(0);
    });
  } finally {
    old.destroy();
    rebuilt.destroy();
    copy.destroy();
  }
});

async function advance(ms: number): Promise<void> {
  jest.advanceTimersByTime(ms);
  await settle();
}

async function withFreshDial(
  artifact: string,
  body: (harness: ProviderHarness) => Promise<void>
): Promise<void> {
  await withProvider(
    artifact,
    (harness) =>
      onFakeClock(async () => {
        handshake(0).refuse();
        await settle();
        harness.connection.reconnect();
        expect(OpenSocket.opened, "the fake clock times this handshake whole").toHaveLength(2);
        await body(harness);
      }),
    0.5,
    HandshakeSocket
  );
}

async function dialsUnderFocus(connection: DocumentConnection, seconds: number): Promise<number[]> {
  const dials: number[] = [];
  for (let at = 5; at <= seconds; at += 5) {
    const dialled = OpenSocket.opened.length;
    connection.reconnect();
    await advance(5_000);
    if (OpenSocket.opened.length > dialled) dials.push(at);
  }
  return dials;
}

test("focus recovery replaces a handshake ten seconds after its dial, and no handshake without a focus", async () => {
  await withFreshDial(artifactId(), async ({ connection }) => {
    await advance(4_000);
    connection.reconnect();
    await advance(5_999);
    connection.reconnect();
    expect(OpenSocket.opened, "a handshake under ten seconds old is kept").toHaveLength(2);
    await advance(1);
    expect(OpenSocket.opened, "a later focus put the replacement off").toHaveLength(3);

    await advance(60_000);
    expect(OpenSocket.opened, "nobody focused the page").toHaveLength(3);
    connection.reconnect();
    expect(OpenSocket.opened, "a handshake past its time goes at once").toHaveLength(4);
  });
});

test("each handshake a focus replaces gives the next one twice its time, up to eighty seconds, until an admission", async () => {
  const artifact = artifactId();
  await withFreshDial(artifact, async ({ admissions, connection }) => {
    expect(await dialsUnderFocus(connection, 230)).toEqual([10, 30, 70, 150, 230]);

    handshake(6).accept();
    await settle();
    handshake(6).receive(authenticatedFrame("read-write", artifact));
    expect(admissions).toEqual([false]);
    handshake(6).drop();
    connection.reconnect();
    expect(OpenSocket.opened).toHaveLength(8);
    connection.reconnect();
    await advance(9_999);
    expect(OpenSocket.opened).toHaveLength(8);
    await advance(1);
    expect(OpenSocket.opened, "the admission put ten seconds back").toHaveLength(9);
  });
});

test("focus recovery lets a document that takes a minute to load connect, and sends the edit typed meanwhile once", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withProvider(
      artifact,
      async (harness) => {
        const { connection, pending, socket, synced } = harness;
        handshake(0).accept();
        const first = await socket(0);
        serveInYgoOrder(first, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));
        const { awareness, doc } = connection;
        const client = doc.clientID;

        await onFakeClock(async () => {
          first.drop();
          typeInto(doc, " kept");
          await onRealTurns(() => pending.at(-1)?.count === 1, "the offline edit is kept");
          connection.reconnect();
          expect(await dialsUnderFocus(connection, 130)).toEqual([10, 30, 70]);
          expect(OpenSocket.opened, "the last handshake is a minute old").toHaveLength(5);
        });

        await expectKeptEditSent(harness, 4, server, artifact);
        expect(connection.doc).toBe(doc);
        expect(connection.awareness).toBe(awareness);
        expect(doc.clientID).toBe(client);
      },
      0.5,
      HandshakeSocket
    );
  } finally {
    server.destroy();
  }
});

test("focus recovery replaces a socket that opened and sent nothing for five seconds, and leaves the next handshake its ten", async () => {
  await withFreshDial(artifactId(), async ({ connection }) => {
    await advance(8_000);
    connection.reconnect();
    handshake(1).accept();
    await advance(4_999);
    expect(OpenSocket.opened, "the handshake's time ends as it opens").toHaveLength(2);
    await advance(1);
    expect(OpenSocket.opened, "the focus before it opened still counts").toHaveLength(3);

    handshake(2).accept();
    await advance(3_000);
    connection.reconnect();
    await advance(1_999);
    expect(OpenSocket.opened).toHaveLength(3);
    await advance(1);
    expect(OpenSocket.opened, "the time counts from the open, not the focus").toHaveLength(4);

    handshake(3).accept();
    await advance(60_000);
    expect(OpenSocket.opened, "nobody focused the page").toHaveLength(4);
    connection.reconnect();
    expect(OpenSocket.opened, "a socket past its time goes at once").toHaveLength(5);

    connection.reconnect();
    await advance(9_999);
    expect(OpenSocket.opened).toHaveLength(5);
    await advance(1);
    expect(OpenSocket.opened, "an answered handshake adds no time").toHaveLength(6);
  });
});

test("focus recovery keeps an open socket once it sends any message, before its admission too", async () => {
  const artifact = artifactId();
  await withFreshDial(artifact, async ({ admissions, connection }) => {
    handshake(1).accept();
    connection.reconnect();
    await advance(4_999);
    handshake(1).receive(syncStep1Frame(Uint8Array.of(0), artifact));
    await advance(10_000);
    connection.reconnect();
    await advance(10_000);
    expect(admissions).toEqual([]);
    expect(OpenSocket.opened).toHaveLength(2);
  });
});

async function withSilenceWatched(
  artifact: string,
  body: (harness: ProviderHarness) => Promise<void>
): Promise<void> {
  await onFakeClock(() => withProvider(artifact, body, 0.5, HandshakeSocket));
}

async function admit(
  index: number,
  artifact: string,
  scope: "readonly" | "read-write" = "read-write"
): Promise<HandshakeSocket> {
  const socket = handshake(index);
  socket.accept();
  await settle();
  socket.receive(syncStep1Frame(Uint8Array.of(0), artifact));
  socket.receive(authenticatedFrame(scope, artifact));
  return socket;
}

test("focus recovery leaves an admitted socket alone while its document is on its way", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withSilenceWatched(artifact, async ({ connection }) => {
      const socket = await admit(0, artifact);
      for (let focus = 0; focus < 5; focus += 1) {
        connection.reconnect();
        await tick(5_000);
      }
      expect(socket.sent, "it is asked no question").not.toContainEqual(frame(artifact, [3]));
      expect(OpenSocket.opened).toHaveLength(1);

      socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      expect(paragraphText(connection.doc).toString()).toBe("shared");
    });
  } finally {
    server.destroy();
  }
});

test("a socket that focus recovery replaced gives the next one no longer wait for the document", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withSilenceWatched(artifact, async ({ connection }) => {
      const answered = await admit(0, artifact);
      answered.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      await tick(33_500);
      connection.reconnect();
      await tick(2_000);
      expect(OpenSocket.opened, "it left the question unanswered").toHaveLength(2);

      handshake(1).accept();
      connection.reconnect();
      await tick(5_000);
      expect(OpenSocket.opened, "it sent no first message").toHaveLength(3);

      await admit(2, artifact);
      await tick(30_000);
      expect(OpenSocket.opened).toHaveLength(3);
      await tick(12_000);
      expect(OpenSocket.opened, "30 silent seconds end it, not 60").toHaveLength(4);
    });
  } finally {
    server.destroy();
  }
});

test("a focus that dials at once keeps the longer wait for the document, and the next redial's spread", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withSilenceWatched(artifact, async ({ connection }) => {
      const silent = await admit(0, artifact);
      await tick(31_000);
      silent.drop();
      connection.reconnect();
      expect(OpenSocket.opened, "it dials with no time passed").toHaveLength(2);

      const slow = await admit(1, artifact);
      for (let focus = 0; focus < 12; focus += 1) {
        connection.reconnect();
        await tick(5_000);
      }
      expect(OpenSocket.opened, "the second connection has 60 seconds").toHaveLength(2);
      slow.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      expect(paragraphText(connection.doc).toString()).toBe("shared");

      slow.drop();
      await advance(999);
      expect(OpenSocket.opened).toHaveLength(2);
      await advance(1);
      expect(OpenSocket.opened).toHaveLength(3);
    });
  } finally {
    server.destroy();
  }
});

test("focus recovery leaves a silent socket alone while an edit still leaves it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withSilenceWatched(artifact, async ({ connection }) => {
      const socket = await admit(0, artifact);
      socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      socket.bufferedAmount = 3_000;
      connection.reconnect();
      for (const unsent of [2_000, 1_000]) {
        socket.bufferedAmount = unsent;
        await tick(2_000);
        expect(OpenSocket.opened, "bytes left it").toHaveLength(1);
      }
      await tick(2_000);
      expect(OpenSocket.opened, "no byte left it for two seconds").toHaveLength(2);
    });
  } finally {
    server.destroy();
  }
});

function hidePage(): void {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

function showPage(): void {
  Reflect.deleteProperty(document, "visibilityState");
  document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
}

interface HiddenPage extends ProviderHarness {
  artifact: string;
  closes(): number;
  server: Y.Doc;
  first: HandshakeSocket;
}

async function withHiddenPage(body: (page: HiddenPage) => Promise<void>): Promise<void> {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withSilenceWatched(artifact, async (harness) => {
      const first = await admit(0, artifact);
      first.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      first.receive(syncStatusFrame(true, artifact));
      const closed = spyOn(first, "close");
      hidePage();
      await body({ ...harness, artifact, closes: () => closed.mock.calls.length, first, server });
    });
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    server.destroy();
  }
}

test("a hidden page gives up its connection after three silent minutes, not after 30 seconds", async () => {
  await withHiddenPage(async ({ closes }) => {
    await tick(177_000);
    expect(closes()).toBe(0);
    await tick(9_000);
    expect(closes()).toBeGreaterThan(0);
  });
});

test("a hidden page gives up its silent connection after 30 seconds while an edit has no answer, and not once the answer came", async () => {
  await withHiddenPage(async ({ artifact, closes, connection, first, pending, server }) => {
    typeInto(connection.doc, " answered");
    await onRealTurns(() => pending.at(-1)?.count === 1, "the first edit is kept");
    answerUpdates(first, server, artifact);
    await onRealTurns(() => pending.at(-1)?.count === 0, "the answer clears it");
    await tick(60_000);
    expect(closes()).toBe(0);

    first.receive(awarenessFrame(artifact));
    typeInto(connection.doc, " unanswered");
    await onRealTurns(() => pending.at(-1)?.count === 1, "the second edit is kept");
    await tick(27_000);
    expect(closes()).toBe(0);
    await tick(9_000);
    expect(closes()).toBeGreaterThan(0);
  });
});

test("a hidden page keeps its connection and its deletion after the answer that it is not saved, and saves its next edit", async () => {
  await withHiddenPage(async ({ artifact, closes, connection, first, pending, server }) => {
    paragraphText(connection.doc).delete(1, 3);
    await onRealTurns(() => pending.at(-1)?.count === 1, "the deletion is kept");
    first.receive(syncStatusFrame(false, artifact));
    await tick(60_000);
    expect(closes()).toBe(0);

    typeInto(connection.doc, " saved");
    await onRealTurns(() => pending.at(-1)?.count === 2, "the next edit is kept");
    Y.applyUpdate(server, syncPayloads(first, artifact, 2).at(-1) as Uint8Array);
    first.receive(syncStatusFrame(true, artifact));
    await onRealTurns(() => pending.at(-1)?.count === 1, "its answer clears it alone");
    expect(paragraphText(server).toString()).toBe("shared saved");

    first.drop();
    connection.reconnect();
    const second = await admit(1, artifact);
    second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
    Y.applyUpdate(server, syncPayloads(second, artifact, 1).at(-1) as Uint8Array);
    expect(paragraphText(server).toString()).toBe("sed saved");
  });
});

test("a hidden page with no edit keeps a connection that has not answered the page's opening yet", async () => {
  await withHiddenPage(async ({ artifact, connection, first, server }) => {
    first.drop();
    connection.reconnect();
    const second = await admit(1, artifact);
    second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
    const closed = spyOn(second, "close");
    await tick(120_000);
    expect(closed).not.toHaveBeenCalled();
  });
});

test("a hidden page on a read-only connection, which answers no edit, keeps it with an edit that waits", async () => {
  await withHiddenPage(async ({ artifact, connection, first, pending, server }) => {
    typeInto(connection.doc, " unanswered");
    await onRealTurns(() => pending.at(-1)?.count === 1, "the edit is kept");
    first.drop();
    connection.reconnect();
    const readOnly = await admit(1, artifact, "readonly");
    readOnly.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
    const closed = spyOn(readOnly, "close");
    await tick(120_000);
    expect(closed).not.toHaveBeenCalled();
  });
});

test("a hidden page that comes to the front asks its silent connection at once, and keeps it when it answers", async () => {
  await withHiddenPage(async ({ artifact, closes, first }) => {
    await tick(101_500);
    expect(first.sent).not.toContainEqual(frame(artifact, [3]));
    showPage();
    expect(first.sent).toContainEqual(frame(artifact, [3]));
    await tick(1_500);
    first.receive(awarenessFrame(artifact));
    await tick(25_000);
    expect(closes(), "no timer that was due while the page was hidden closes it").toBe(0);
    expect(OpenSocket.opened).toHaveLength(1);
  });
});

test("a hidden page that comes to the front replaces a connection that leaves its question unanswered", async () => {
  await withHiddenPage(async () => {
    await tick(101_500);
    showPage();
    await tick(1_500);
    expect(OpenSocket.opened).toHaveLength(1);
    await tick(500);
    expect(OpenSocket.opened).toHaveLength(2);
  });
});

test("a replaced handshake that opens, answers and closes late moves nothing of the handshake after it", async () => {
  const artifact = artifactId();
  await withFreshDial(artifact, async ({ admissions, connection, refused }) => {
    connection.reconnect();
    await advance(10_000);
    expect(OpenSocket.opened).toHaveLength(3);
    connection.reconnect();

    const replaced = handshake(1);
    replaced.accept();
    replaced.receive(authenticatedFrame("read-write", artifact));
    replaced.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
    await advance(19_999);
    expect(admissions).toEqual([]);
    expect(refused).toEqual([]);
    expect(OpenSocket.opened).toHaveLength(3);
    await advance(1);
    expect(OpenSocket.opened, "the pending focus still replaces it").toHaveLength(4);
  });
});

test.each([
  ["an unanswered handshake", false],
  ["an open socket with no message", true],
] as const)(
  "focus recovery destroyed while it waits on %s dials nothing, and that socket's late events are ignored",
  async (_name, opened) => {
    await withFreshDial(artifactId(), async ({ connection }) => {
      if (opened) handshake(1).accept();
      connection.reconnect();
      connection.destroy();
      handshake(1).accept();
      handshake(1).drop();
      connection.reconnect();
      await jump(60_000);
      expect(OpenSocket.opened).toHaveLength(2);
    });
  }
);

test.each(["read-write", "readonly"] as const)(
  "focus recovery keeps a %s socket that answers its awareness question, and its next redial waits its draw of the spread",
  async (scope) => {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    try {
      await withProvider(
        artifact,
        async (harness) => {
          const first = await closingSocket(harness, 0);
          serveInYgoOrder(first, server, scope, artifact);
          await waitFor(() => expect(harness.synced()).toBe(true));

          await onFakeClock(async () => {
            for (let focus = 0; focus < 4; focus += 1) {
              const sentBeforeProbe = first.sent.length;
              harness.connection.reconnect();
              harness.connection.reconnect();
              expect(first.sent.slice(sentBeforeProbe)).toEqual([frame(artifact, [3])]);
              first.receive(frame(artifact, [1, 1, 0]));
              await jump(3000);
              expect(first.closes, "an empty awareness answer keeps the healthy socket").toBe(0);
              expect(OpenSocket.opened).toHaveLength(1);
            }

            first.drop();
            jest.advanceTimersByTime(999);
            await settle();
            expect(OpenSocket.opened).toHaveLength(1);
            jest.advanceTimersByTime(1);
            await settle();
            expect(OpenSocket.opened).toHaveLength(2);
          });
        },
        0.5,
        ClosingSocket
      );
    } finally {
      server.destroy();
    }
  }
);

test("focus recovery destroyed during its awareness probe dials nothing", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  try {
    await withProvider(artifact, async ({ connection, socket, synced }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      const sentBeforeProbe = first.sent.length;

      await onFakeClock(async () => {
        connection.reconnect();
        expect(first.sent.slice(sentBeforeProbe)).toEqual([frame(artifact, [3])]);
        connection.destroy();
        connection.reconnect();
        await jump(60_000);
        expect(OpenSocket.opened).toHaveLength(1);
      });
    });
  } finally {
    server.destroy();
  }
});

test.each([
  ["the deleted code", DOCUMENT_DELETED_CLOSE_CODE, ""],
  ["the schema code", DOCUMENT_SCHEMA_CLOSE_CODE, ""],
  ["the rebuilt reason", DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_REBUILT_CLOSE_REASON],
  ["a refused update", DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON],
] as const)(
  "a page whose connection ended with %s dials nothing when it is asked to reconnect",
  async (_name, code, reason) => {
    const artifact = artifactId();
    await withProvider(
      artifact,
      async ({ connection, socket }) => {
        const first = await socket(0);
        first.receive(authenticatedFrame("read-write", artifact));

        await onFakeClock(async () => {
          first.closeWith(code, reason);
          await settle();
          connection.reconnect();
          await jump(60_000);
          expect(OpenSocket.opened).toHaveLength(1);
        });
      },
      0.5
    );
  }
);

test("a connection destroyed while it waits to redial dials nothing when it is asked to reconnect", async () => {
  const artifact = artifactId();
  await withProvider(
    artifact,
    async ({ connection, socket }) => {
      const first = await socket(0);
      first.receive(authenticatedFrame("read-write", artifact));

      await onFakeClock(async () => {
        first.drop();
        connection.destroy();
        connection.reconnect();
        await jump(60_000);
        expect(OpenSocket.opened).toHaveLength(1);
      });
    },
    0.5
  );
});

test("the notice of an update refusal says the last edit was not saved and is kept in this browser, and how many later edits built on it", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(pendingNotice("connected", { ...state, refused: 1 })).toBe(
    `${first} It is kept in this browser.`
  );
  expect(pendingNotice("offline", { ...state, refused: 1 })).toBe(
    `${first} It is kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 3 })).toBe(
    `${first} 2 later edits that build on it were not saved either. All are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 0 })).toBeUndefined();
});

test("the size refusal notice names dependent edits and where each is kept", () => {
  const first =
    "Your last edit was not saved: with it, this document would be over its limit of 1 MB.";
  const reason = DOCUMENT_TOO_LARGE_CLOSE_REASON;
  const advice = "To add more, shorten the text or split the document.";
  expect(refusalNotice({ dropped: 1, kept: 1, keptInTab: 0, reason })).toBe(
    `${first} It is kept in this browser. ${advice}`
  );
  expect(refusalNotice({ dropped: 3, kept: 2, keptInTab: 1, reason })).toBe(
    `${first} 2 later edits that build on it were not saved either. 1 of them is kept in this browser and 1 in this tab. ${advice}`
  );
  expect(refusalNotice({ dropped: 1, kept: 1, keptInTab: 1, reason })).toBe(
    `${first} It is kept in this tab. ${advice}`
  );
  expect(refusalNotice({ dropped: 1, kept: 0, keptInTab: 0, reason })).toBe(
    `${first} It could not be kept in this browser. ${advice}`
  );
  expect(refusalNotice({ dropped: 0, kept: 0, keptInTab: 0, reason })).toBeUndefined();
});

test("the notice of an update refusal says how many of its edits are kept where the store keeps only some or none", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(pendingNotice("connected", { ...state, refused: 3, refusedKept: 2 })).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2, refusedKept: 1 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. 1 of them is kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 1, refusedKept: 0 })).toBe(
    `${first} It could not be kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 2, refusedKept: 0 })).toBe(
    `${first} 1 later edit that builds on it was not saved either. Neither could be kept in this browser.`
  );
  expect(pendingNotice("connected", { ...state, refused: 3, refusedKept: 0 })).toBe(
    `${first} 2 later edits that build on it were not saved either. None could be kept in this browser.`
  );
});

test("the notice of an update refusal says which of its edits are kept in this tab and which in this browser", () => {
  const state = { count: 0, kept: 0, readOnly: false, stored: true };
  const first = "Your last edit was not saved: it holds content this document does not take.";
  expect(
    pendingNotice("connected", { ...state, refused: 1, refusedKept: 1, refusedKeptInTab: 1 })
  ).toBe(`${first} It is kept in this tab.`);
  expect(
    pendingNotice("connected", { ...state, refused: 2, refusedKept: 2, refusedKeptInTab: 2 })
  ).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 3, refusedKept: 2, refusedKeptInTab: 2 })
  ).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 3, refusedKept: 3, refusedKeptInTab: 1 })
  ).toBe(
    `${first} 2 later edits that build on it were not saved either. 2 of them are kept in this browser and 1 in this tab.`
  );
  expect(
    pendingNotice("connected", { ...state, refused: 2, refusedKept: 2, refusedKeptInTab: 0 })
  ).toBe(
    `${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
  );
});

test("the notice of edits still at risk comes before the notice of an update refusal", () => {
  const state = { count: 2, kept: 1, readOnly: false, stored: true, refused: 1 };
  const refusal =
    "Your last edit was not saved: it holds content this document does not take. It is kept in this browser.";
  expect(pendingNotice("offline", state)).toBe(
    "2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connecting", state)).toBe(
    "2 edits saved in this browser, not confirmed by Dispatch yet."
  );
  expect(pendingNotice("connected", state)).toBe(refusal);
  expect(pendingNotice("connected", { ...state, count: 0, readOnly: true })).toBe(refusal);
});

test("each notice that can outlast an update refusal is followed by the refusal's notice, and how many later edits built on it", () => {
  const base = { count: 0, kept: 0, readOnly: false, stored: true };
  const readOnly = "2 edits saved in this browser can't be sent: this document is read-only.";
  const unkept = "Edits typed now will not survive a reload.";
  const standing: [ShownPending, string][] = [
    [{ ...base, count: 2, readOnly: true }, readOnly],
    [
      { ...base, count: 2, readOnly: true, stored: false },
      readOnly.replace("saved in this browser", "kept only in this tab"),
    ],
    [{ ...base, stored: false }, unkept],
    [{ ...base, count: 2, stored: false }, unkept],
  ];
  const first = "Your last edit was not saved: it holds content this document does not take.";
  for (const [state, notice] of standing) {
    for (const shown of ["connecting", "connected", "offline"] satisfies ConnectionState[]) {
      expect(pendingNotice(shown, state)).toBe(notice);
      expect(pendingNotice(shown, { ...state, refused: 0 })).toBe(notice);
      expect(pendingNotice(shown, { ...state, refused: 1 })).toBe(
        `${notice} ${first} It is kept in this browser.`
      );
      expect(pendingNotice(shown, { ...state, refused: 2 })).toBe(
        `${notice} ${first} 1 later edit that builds on it was not saved either. Both are kept in this browser.`
      );
      expect(pendingNotice(shown, { ...state, refused: 4 })).toBe(
        `${notice} ${first} 3 later edits that build on it were not saved either. All are kept in this browser.`
      );
    }
  }
});

function refuseUpdate(socket: OpenSocket, name: string, seed: [client: number, clock: number][]) {
  socket.receive(
    statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify(seed)}`, name)
  );
  socket.receive(syncStatusFrame(false, name));
  socket.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
}

function payloadsOf(socket: OpenSocket, name: string): Uint8Array[] {
  return [...syncPayloads(socket, name, 1), ...syncPayloads(socket, name, 2)];
}

async function sendableKeys(artifact: string): Promise<PendingKey[]> {
  return (await (await storeFor(artifact, -1)).restoreRows()).map((row) => row.key);
}

async function storeRefusalRows(artifact: string, server: Y.Doc) {
  const first = browserDoc(1001, server);
  const a = changeOf(first, (doc) => typeInto(doc, " a"));
  const refusedAt = Y.getState(first.store, 1001);
  const r = changeOf(first, (doc) => appendParagraph(doc, "refused"));
  const c = changeOf(first, (doc) => typeInto(doc, " c"));
  const b = changeOf(browserDoc(1002, first), (doc) => {
    const block = doc.getXmlFragment("prosemirror").get(1);
    const text = block instanceof Y.XmlElement ? block.get(0) : undefined;
    if (!(text instanceof Y.XmlText)) {
      throw new Error("the refused block is a paragraph of text");
    }
    text.insert(text.length, " b");
  });
  const d = changeOf(browserDoc(1003, server), (doc) => typeInto(doc, " d"));
  const keys = {
    a: await storedRow(artifact, 1001, a),
    r: await storedRow(artifact, 1001, r),
    c: await storedRow(artifact, 1001, c),
    b: await storedRow(artifact, 1002, b),
    d: await storedRow(artifact, 1003, d),
  };
  return { keys, refusedAt, updates: { a, b, c, d, r } };
}

test("a size refusal keeps the refused edit, preserves its reason and stops automatic resend", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(artifact, async ({ connection, refused, socket: opened }) => {
    const socket = await opened(0);
    const capabilities = new URL(socket.url).searchParams.get("web_capabilities")?.split(",");
    expect(capabilities).toContain("document-delete");
    expect(capabilities).toContain("document-too-large");
    serveInYgoOrder(socket, server, "read-write", artifact);
    await waitFor(() => expect(paragraphText(connection.doc).toString()).toBe("shared"));
    const refusedAt = Y.getState(connection.doc.store, connection.doc.clientID);
    const refusedUpdate = changeOf(connection.doc, (doc) => typeInto(doc, " oversized paste"));
    await waitFor(() => expect(syncPayloads(socket, artifact, 2).length).toBeGreaterThan(0));
    socket.receive(
      statelessFrame(
        `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}${JSON.stringify([[connection.doc.clientID, refusedAt]])}`,
        artifact
      )
    );
    socket.receive(syncStatusFrame(false, artifact));
    socket.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_TOO_LARGE_CLOSE_REASON);

    expect(refused).toHaveLength(1);
    expect(await refused[0]).toMatchObject({
      changed: true,
      dropped: 1,
      kept: 1,
      keptInTab: 0,
      reason: "DOC_TOO_LARGE",
    });
    const refusedKey = newFormKey(artifact, connection.doc.clientID, 1);
    const kept = (await readKeptRows(artifact, "alice")).filter((row) => row.parked);
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({
      key: refusedKey,
      parked: true,
      update: refusedUpdate,
    });
    const replay = await storeFor(artifact, -1, undefined, {
      document: undefined,
      login: "alice",
    });
    expect((await replay.restoreRows()).map((row) => row.key)).not.toContainEqual(refusedKey);
    await onFakeClock(async () => {
      await tick(60_000);
      expect(OpenSocket.opened).toHaveLength(1);
    });
  });
});

test("a refused update stops the connection, which parks the refused row, its page's later rows and the rows built on it, keeps every other row, and the next connection sends none of them", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { keys, refusedAt, updates } = await storeRefusalRows(artifact, server);
  let notice: string | undefined;
  await withProvider(artifact, async ({ pending, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() =>
      expect(syncPayloads(first, artifact, 2)).toEqual([
        updates.a,
        updates.r,
        updates.c,
        updates.b,
        updates.d,
      ])
    );
    Y.applyUpdate(server, updates.a);
    first.receive(syncStatusFrame(true, artifact));
    refuseUpdate(first, artifact, [[1001, refusedAt]]);

    expect(refused).toHaveLength(1);
    const answered = await refused[0];
    expect(answered).toEqual({
      changed: true,
      dropped: 3,
      kept: 3,
      keptInTab: 0,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
    });
    const dropped = answered?.dropped;
    const rows = await rowsOf(artifact);
    const sendable = await sendableKeys(artifact);
    expect(rows).not.toContainEqual(keys.a);
    expect(sendable).toContainEqual(keys.d);
    for (const key of [keys.r, keys.c, keys.b]) {
      expect(rows).toContainEqual(key);
      expect(sendable).not.toContainEqual(key);
    }
    await settle();
    expect(OpenSocket.opened).toHaveLength(1);
    const state = pending.at(-1);
    notice =
      state === undefined ? undefined : pendingNotice("connected", { ...state, refused: dropped });
  });
  expect(notice).toBe(
    "Your last edit was not saved: it holds content this document does not take. 2 later edits that build on it were not saved either. All are kept in this browser."
  );

  await withProvider(artifact, async ({ refused, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    await waitFor(() => expect(syncPayloads(next, artifact, 2)).toContainEqual(updates.d));
    expect(
      payloadsOf(next, artifact).some(
        (update) => carries(update, 1001, refusedAt) || carries(update, 1002)
      )
    ).toBe(false);
    expect(refused).toEqual([]);
  });
});

test("a refused update has the host read the editor's unread input first, so that input is a row the refusal judges", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  let reads = 0;
  let typeUnread: (() => void) | undefined;
  await withProvider(
    artifact,
    async ({ connection, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      typeUnread = () => typeInto(connection.doc, " unread");
      await settle();
      expect(
        (await rowsOf(artifact)).filter(([, client]) => client === connection.doc.clientID),
        "the page holds no row of its own before the refusal"
      ).toEqual([]);
      first.receive(syncStatusFrame(false, artifact));
      first.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
      expect(refused).toHaveLength(1);
      await refused[0];
      expect(reads, "the host read the editor's unread input once").toBe(1);
      const clientId = connection.doc.clientID;
      await waitFor(async () =>
        expect(
          (await rowsOf(artifact)).some(([, client]) => client === clientId),
          "a stored row of this page holds the input read at the refusal"
        ).toBe(true)
      );
    },
    0,
    OpenSocket,
    undefined,
    () => {
      reads += 1;
      typeUnread?.();
    }
  );
});

test("a refused reconnect SyncStep2 that holds every row parks what the refusal message names, as a refused Update does", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const { keys, refusedAt } = await storeRefusalRows(artifact, server);
  await withProvider(artifact, async ({ refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(5));
    first.drop();
    const second = await socket(1);
    second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
    second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
    second.receive(awarenessFrame(artifact));
    second.receive(authenticatedFrame("read-write", artifact));
    const step2 = syncPayloads(second, artifact, 1).at(-1);
    expect(step2 !== undefined && carries(step2, 1001, refusedAt)).toBe(true);

    refuseUpdate(second, artifact, [[1001, refusedAt]]);

    expect(await refused[0]).toEqual({
      changed: true,
      dropped: 3,
      kept: 3,
      keptInTab: 0,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
    });
    const rows = await rowsOf(artifact);
    const sendable = await sendableKeys(artifact);
    expect(sendable).toContainEqual(keys.a);
    expect(sendable).toContainEqual(keys.d);
    for (const key of [keys.r, keys.c, keys.b]) {
      expect(rows).toContainEqual(key);
      expect(sendable).not.toContainEqual(key);
    }
  });
});

test("a close with another code, a 4413 with another reason and a refusal close whose message names nothing park no row", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const logged = quietConsoleError();
  try {
    await withProvider(artifact, async ({ connection, refused, socket }) => {
      serveInYgoOrder(await socket(0), server, "read-write", artifact);
      const doc = connection.doc;
      typeInto(doc, " kept");
      const kept: PendingKey[] = [newFormKey(artifact, doc.clientID, 1)];
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual(kept));

      (await socket(0)).closeWith(4400, "another code");
      (await socket(1)).closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_TOO_TANGLED_CLOSE_REASON);
      const third = await socket(2);
      expect(refused).toEqual([]);
      third.receive(
        statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[${doc.clientID},0]]`, artifact)
      );
      third.receive(statelessFrame(`${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[1,"x"]]`, artifact));
      third.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);

      expect(refused).toHaveLength(1);
      expect(await refused[0]).toEqual({
        changed: false,
        dropped: 0,
        kept: 0,
        keptInTab: 0,
        reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      });
      expect(await rowsOf(artifact)).toEqual(kept);
      await settle();
      expect(OpenSocket.opened).toHaveLength(3);
    });
    expect(logged).toHaveBeenCalledWith(
      "The document server's refusal message names no update",
      `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}[[1,"x"]]`
    );
  } finally {
    logged.mockRestore();
  }
});

test("a page that restores another tab's refused row sends it once, parks it at the refusal, and its next connection sends nothing of it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refusedRow = changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"));
  const refusedKey = await storedRow(artifact, 9001, refusedRow);
  await withProvider(artifact, async ({ refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toEqual([refusedRow]));
    refuseUpdate(first, artifact, [[9001, 0]]);
    expect(await refused[0]).toEqual({
      changed: true,
      dropped: 1,
      kept: 1,
      keptInTab: 0,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
    });
  });
  await withProvider(artifact, async ({ outsideSchema, refused, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    answerUpdates(next, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([refusedKey]));
    expect(await sendableKeys(artifact)).toEqual([]);
    expect(payloadsOf(next, artifact).some((update) => carries(update, 9001))).toBe(false);
    expect(refused).toEqual([]);
    expect(outsideSchema()).toBe(0);
  });
});

test("a refused-update close with no message and no answer keeps the frame's row to send again, and the next connection's refusal parks it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  const refusedRow = changeOf(browserDoc(9001, server), (doc) => appendParagraph(doc, "refused"));
  const refusedKey = await storedRow(artifact, 9001, refusedRow);
  await withProvider(artifact, async ({ refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toEqual([refusedRow]));
    first.closeWith(DOCUMENT_TOO_LARGE_CLOSE_CODE, DOCUMENT_UPDATE_REFUSED_CLOSE_REASON);
    expect(refused).toHaveLength(1);
    expect(await refused[0], "the close names no update, so nothing parks").toEqual({
      changed: false,
      dropped: 0,
      kept: 0,
      keptInTab: 0,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
    });
    expect(await rowsOf(artifact), "the row the close left unanswered stays").toEqual([refusedKey]);
    expect(await sendableKeys(artifact), "the row stays to send again").toEqual([refusedKey]);
    await settle();
    expect(OpenSocket.opened, "the provider does not reconnect on its own").toHaveLength(1);
  });
  await withProvider(artifact, async ({ refused, socket }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(next, artifact, 2)).toEqual([refusedRow]));
    refuseUpdate(next, artifact, [[9001, 0]]);
    expect(await refused[0]).toEqual({
      changed: true,
      dropped: 1,
      kept: 1,
      keptInTab: 0,
      reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
    });
    expect(await rowsOf(artifact), "the refused row is kept").toContainEqual(refusedKey);
    expect(await sendableKeys(artifact), "the refused row parks").not.toContainEqual(refusedKey);
  });
  await withProvider(artifact, async ({ refused, socket, synced }) => {
    const last = await socket(0);
    serveInYgoOrder(last, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    answerUpdates(last, server, artifact);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([refusedKey]));
    expect(payloadsOf(last, artifact).some((update) => carries(update, 9001))).toBe(false);
    expect(refused).toEqual([]);
  });
});

function serverWithRequirement(): Y.Doc {
  const server = new Y.Doc();
  const { yjs_update_v1_b64: stored } = fixture("editor-frames-requirement");
  Y.applyUpdate(server, Uint8Array.from(Buffer.from(stored, "base64")));
  return server;
}

function requirementIn(doc: Y.Doc): Y.XmlElement {
  const requirement = doc
    .getXmlFragment("prosemirror")
    .toArray()
    .find(
      (node): node is Y.XmlElement =>
        node instanceof Y.XmlElement && node.nodeName === "requirement"
    );
  if (requirement === undefined) {
    throw new Error("the document holds a requirement");
  }
  return requirement;
}

function requirementId(doc: Y.Doc): Y.ID {
  const id = requirementIn(doc)._item?.id;
  if (id === undefined) {
    throw new Error("the requirement is an item of the document");
  }
  return id;
}

function listInRequirement(clientId: number, base: Y.Doc): Uint8Array {
  return changeOf(browserDoc(clientId, base), (doc) => {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("A listed line.")]);
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph]);
    const list = new Y.XmlElement("bullet_list");
    list.insert(0, [item]);
    const requirement = requirementIn(doc);
    requirement.insert(requirement.length, [list]);
  });
}

function deletesItem(update: Uint8Array, id: Y.ID): boolean {
  return (
    Y.decodeUpdate(update)
      .ds.clients.get(id.client)
      ?.some((range) => range.clock <= id.clock && id.clock < range.clock + range.len) ?? false
  );
}

async function mountEditor(doc: Y.Doc): Promise<() => Promise<void>> {
  const root = document.body.appendChild(document.createElement("div"));
  const editor = await createEditor(root, {
    awareness: null,
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    watchPicture: () => () => {},
    user: { color: "#f59e0b", name: "alice" },
    ydoc: doc,
  });
  return async () => {
    await editor.destroy();
    root.remove();
  };
}

test("the editor's repair of a requirement a restored row broke is never written, a reconnect's SyncStep2 carries the row without it, and the refusal's recovery row keeps the requirement", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const requirement = requirementId(server);
  const invalid = listInRequirement(9101, server);
  await storedRow(artifact, 9101, invalid);
  await withProvider(artifact, async ({ connection, refused, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    expect(syncPayloads(first, artifact, 2)).toEqual([invalid]);
    const unmount = await mountEditor(connection.doc);
    try {
      expect(connection.doc.getXmlFragment("prosemirror").toString()).not.toContain("<requirement");
      expect(deletesItem(Y.encodeStateAsUpdate(connection.doc), requirement)).toBe(true);
      await settle();
      expect(payloadsOf(first, artifact).some((update) => deletesItem(update, requirement))).toBe(
        false
      );

      first.drop();
      const second = await socket(1);
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      const step2 = syncPayloads(second, artifact, 1).at(-1);
      if (step2 === undefined) {
        throw new Error("the provider answers the server's SyncStep1 with a SyncStep2");
      }
      expect(carries(step2, 9101)).toBe(true);
      expect(deletesItem(step2, requirement)).toBe(false);
      const taken = browserDoc(9102, server);
      Y.applyUpdate(taken, step2);
      expect(requirementIn(taken).toString()).toContain("A listed line.");
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.receive(authenticatedFrame("read-write", artifact));

      refuseUpdate(second, artifact, [[9101, 0]]);

      expect(await refused[0]).toEqual({
        changed: true,
        dropped: 1,
        kept: 1,
        keptInTab: 0,
        reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      });
      const rows = await (await storeFor(artifact, -1)).restoreRows();
      const recovery = rows.find((row) => row.kind === "recovery");
      const recovered = browserDoc(9103, server);
      Y.applyUpdate(recovered, recovery?.update ?? Uint8Array.of(0, 0));
      expect(recovered.getXmlFragment("prosemirror").toString()).toBe(
        server.getXmlFragment("prosemirror").toString()
      );
    } finally {
      await unmount();
    }
  });
});

test("the editor's repair of a requirement the server sent broken, with no edit unanswered, is written and deletes it", async () => {
  const artifact = artifactId();
  const server = serverWithRequirement();
  const requirement = requirementId(server);
  Y.applyUpdate(server, listInRequirement(9201, server));
  await withProvider(artifact, async ({ connection, socket, synced }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));
    const unmount = await mountEditor(connection.doc);
    quietConsoleError();
    try {
      await waitFor(() =>
        expect(
          syncPayloads(first, artifact, 2).some((update) => deletesItem(update, requirement))
        ).toBe(true)
      );
      answerUpdates(first, server, artifact);
      expect(server.getXmlFragment("prosemirror").toString()).not.toContain("<requirement");
    } finally {
      await unmount();
    }
  });
});

test("a second tab on the document receives nothing of an update the server refuses from the first, since the provider's broadcast channel stays inert", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(artifact, async ({ connection, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    const connect = await loadDocumentTransport();
    const other = connect(artifact, {
      deleteCount: undefined,
      onAdmission() {},
      onBusy() {},
      onDeletedSinceOpened() {},
      onOutsideSchema() {},
      onPending() {},
      onStatus() {},
      onSynced() {},
      onUpdateRefused() {},
      writer: { document: undefined, login: undefined },
      schemaCreatable: 1,
      schemaVersion: 1,
    });
    try {
      const second = await socket(1);
      serveInYgoOrder(second, server, "read-write", artifact);
      const doc = connection.doc;
      const refusedAt = Y.getState(doc.store, doc.clientID);
      appendParagraph(doc, "refused");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      expect(other.doc.getXmlFragment("prosemirror").toString()).not.toContain("refused");

      refuseUpdate(first, artifact, [[doc.clientID, refusedAt]]);

      expect(await refused[0]).toEqual({
        changed: true,
        dropped: 1,
        kept: 1,
        keptInTab: 0,
        reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      });
      await settle();
      expect(other.doc.getXmlFragment("prosemirror").toString()).not.toContain("refused");
      expect(syncPayloads(second, artifact, 2)).toEqual([]);
    } finally {
      other.destroy();
    }
  });
});

test("a reconnect's early Update that parks on the room is cleared by its answer 1, and nothing is refused or dropped", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(
    artifact,
    async ({ connection, outsideSchema, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      typeInto(doc, " p");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      first.drop();
      typeInto(doc, " u");
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(2));
      const second = await socket(1);
      second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
      expect(syncPayloads(second, artifact, 2)).toHaveLength(1);

      second.receive(syncStatusFrame(true, artifact));
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, doc.clientID, 1)])
      );
      second.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), artifact));
      second.receive(awarenessFrame(artifact));
      second.receive(authenticatedFrame("read-write", artifact));
      second.receive(syncStatusFrame(true, artifact));
      await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
      expect(refused).toEqual([]);
      expect(outsideSchema()).toBe(0);
    },
    0.05
  );
});

test("a page with no IndexedDB keeps its rows in memory through a refusal, says what the refusal cost, and its next connection sends the independent edit and nothing of the refused one or the one after it", async () => {
  const realStorage = globalThis.indexedDB;
  const logged = quietConsoleError();
  Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
  try {
    const artifact = artifactId();
    const server = serverWith("shared", 100);
    let independent: Uint8Array | undefined;
    let client = 0;
    let refusedAt = 0;
    let cost: Pick<ShownPending, "refused" | "refusedKept" | "refusedKeptInTab"> = {};
    const notices: (string | undefined)[] = [];
    await withProvider(artifact, async ({ connection, pending, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      client = doc.clientID;
      typeInto(doc, " a");
      refusedAt = Y.getState(doc.store, client);
      appendParagraph(doc, "refused");
      typeInto(doc, " b");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(3));
      independent = syncPayloads(first, artifact, 2)[0];
      first.receive(syncStatusFrame(false, artifact));
      refuseUpdate(first, artifact, [[client, refusedAt]]);
      const answered = await refused[0];
      expect(answered).toEqual({
        changed: true,
        dropped: 2,
        kept: 2,
        keptInTab: 2,
        reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      });
      cost = {
        refused: answered?.dropped,
        refusedKept: answered?.kept,
        refusedKeptInTab: answered?.keptInTab,
      };
      const state = pending.at(-1);
      notices.push(
        state === undefined ? undefined : pendingNotice("connecting", { ...state, ...cost })
      );
    });
    if (independent === undefined) {
      throw new Error("the first connection sent the independent edit");
    }
    const savedIndependent = independent;
    await withProvider(artifact, async ({ pending, socket, synced }) => {
      const next = await socket(0);
      serveInYgoOrder(next, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      await waitFor(() => expect(syncPayloads(next, artifact, 2)).toContainEqual(savedIndependent));
      expect(payloadsOf(next, artifact).some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
      expect(pending.at(-1)).toMatchObject({ stored: false });
      const state = pending.at(-1);
      notices.push(
        state === undefined ? undefined : pendingNotice("connected", { ...state, ...cost })
      );
    });
    const told =
      "Edits typed now will not survive a reload. Your last edit was not saved: it holds content this document does not take. 1 later edit that builds on it was not saved either. Both are kept in this tab.";
    expect(notices).toEqual([told, told]);
  } finally {
    Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: realStorage });
    logged.mockRestore();
  }
});

test("an open page closed as rebuilt keeps its unsent edit stored, and a restored row refused as rebuilt is parked before readmission and never sent again", async () => {
  const artifact = artifactId();
  let key = newFormKey(artifact, 0, 1);
  const kept = async () =>
    (await listKeptRows(artifact, "alice")).rows.map((row) => [row.key, row.parked]);
  await withProvider(artifact, async ({ connection, outsideSchema, socket, whenOutsideSchema }) => {
    whenOutsideSchema(() => connection.destroy());
    const first = await socket(0);
    serveInYgoOrder(first, serverWith("shared", 100), "read-write", artifact);
    first.drop();
    typeInto(connection.doc, " typed");
    key = newFormKey(artifact, connection.doc.clientID, 1);
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([key]));
    const second = await socket(1);
    second.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_REBUILT_CLOSE_REASON);

    await waitFor(() => expect(outsideSchema()).toBe(1));
    expect(await kept()).toEqual([[key, false]]);
  });
  const rebuilt = serverWith("shared", 200);
  const text = rebuilt.getXmlFragment("prosemirror").toString();
  const refusedRow = changeOf(browserDoc(8211, new Y.Doc()), (doc) => typeInto(doc, "typed first"));
  const refusedKey = await storedRow(artifact, 8211, refusedRow);
  const parked = async () => {
    const rows = await kept();
    expect(rows).toHaveLength(2);
    expect(rows).toContainEqual([refusedKey, true]);
    expect(rows).toContainEqual([key, true]);
  };
  await withProvider(artifact, async ({ connection, outsideSchema, socket, whenOutsideSchema }) => {
    let keptAtReadmission: ReturnType<typeof kept> | undefined;
    whenOutsideSchema(() => {
      keptAtReadmission = kept();
      connection.destroy();
    });
    const reloaded = await socket(0);
    serveInYgoOrder(reloaded, rebuilt, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(reloaded, artifact, 2)).toEqual([refusedRow]));
    reloaded.receive(syncStatusFrame(false, artifact));
    reloaded.closeWith(DOCUMENT_SCHEMA_CLOSE_CODE, DOCUMENT_REBUILT_CLOSE_REASON);

    await waitFor(() => expect(outsideSchema()).toBe(1));
    expect(await keptAtReadmission).toContainEqual([refusedKey, true]);
    await parked();
  });
  await withProvider(artifact, async ({ connection, outsideSchema, socket, synced }) => {
    const next = await socket(0);
    serveInYgoOrder(next, rebuilt, "read-write", artifact);
    await waitFor(() => expect(synced()).toBe(true));

    expect(connection.doc.getXmlFragment("prosemirror").toString()).toBe(text);
    expect(syncPayloads(next, artifact, 2)).toEqual([]);
    await waitFor(parked);
    expect(outsideSchema()).toBe(0);
  });
});

test.each(["opens and then fails", "is missing"] as const)(
  "where the browser's store %s, a page of a rebuilt document sends nothing of the whole copy a refusal kept in this tab, and lists it as parked",
  async (store) => {
    const realStorage = globalThis.indexedDB;
    const logged = quietConsoleError();
    let failing: { mockRestore(): void } | undefined;
    if (store === "is missing") {
      Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: undefined });
    }
    try {
      const artifact = artifactId();
      const server = serverWith("shared", 100);
      let client = 0;
      await withProvider(artifact, async ({ connection, refused, socket, synced }) => {
        const first = await socket(0);
        serveInYgoOrder(first, server, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));
        if (store === "opens and then fails") {
          failing = failEveryTransaction();
        }
        const { doc } = connection;
        client = doc.clientID;
        typeInto(doc, " unanswered");
        const refusedAt = Y.getState(doc.store, client);
        appendParagraph(doc, "refused");
        await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(2));
        refuseUpdate(first, artifact, [[client, refusedAt]]);
        expect(await refused[0]).toEqual({
          changed: true,
          dropped: 1,
          kept: 1,
          keptInTab: 1,
          reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
        });
      });
      const rebuilt = serverWith("shared", 200);
      const text = rebuilt.getXmlFragment("prosemirror").toString();
      await withProvider(artifact, async ({ connection, socket, synced }) => {
        const next = await socket(0);
        serveInYgoOrder(next, rebuilt, "read-write", artifact);
        await waitFor(() => expect(synced()).toBe(true));

        expect(connection.doc.getXmlFragment("prosemirror").toString()).toBe(text);
        expect(rebuilt.getXmlFragment("prosemirror").toString()).toBe(text);
        expect(
          payloadsOf(next, artifact).some(
            (update) => carries(update, 100) || carries(update, client)
          )
        ).toBe(false);
        const listed = await listKeptRows(artifact, "alice");
        const copies = listed.rows.filter((row) => row.kind === "recovery");
        expect(copies.map((row) => [row.parked, row.tabOnly])).toEqual([[true, true]]);
        expect(copies.every((row) => carries(row.update, 100) && carries(row.update, client))).toBe(
          true
        );
        expect(listed.storageFailed).toBe(true);
      });
    } finally {
      failing?.mockRestore();
      Object.defineProperty(globalThis, "indexedDB", { configurable: true, value: realStorage });
      logged.mockRestore();
    }
  }
);

test("an update the room parks and answers 1 is cleared, and the page hears nothing more of it", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  await withProvider(artifact, async ({ connection, outsideSchema, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    typeInto(connection.doc, " parked");
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
    first.receive(syncStatusFrame(true, artifact));
    await waitFor(async () => expect(await rowsOf(artifact)).toEqual([]));
    await settle();
    expect(refused).toEqual([]);
    expect(outsideSchema()).toBe(0);
    expect(OpenSocket.opened).toHaveLength(1);
    expect(paragraphText(connection.doc).toString()).toBe("shared parked");
  });
});

async function holdTheStore(): Promise<() => Promise<void>> {
  const opened = Promise.withResolvers<IDBDatabase>();
  const request = indexedDB.open("dispatch-pending-edits", 1);
  request.onsuccess = () => opened.resolve(request.result);
  request.onerror = () => opened.reject(request.error);
  const database = await opened.promise;
  const transaction = database.transaction("edits", "readwrite");
  const store = transaction.objectStore("edits");
  let holding = true;
  const keepOpen = () => {
    if (holding) {
      store.count().onsuccess = keepOpen;
    }
  };
  keepOpen();
  const ended = Promise.withResolvers<void>();
  transaction.oncomplete = () => ended.resolve();
  return async () => {
    holding = false;
    await ended.promise;
    database.close();
  };
}

test("an edit typed while the refusal's IndexedDB transaction is held open is in no row and never sent, and the page says what was not saved and is kept", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  let holdNextRead = false;
  let release: (() => Promise<void>) | undefined;
  const held = Promise.withResolvers<void>();
  const realStart = transport.startPendingSync;
  const started = spyOn(transport, "startPendingSync").mockImplementation((options) =>
    realStart({
      ...options,
      store: options.store.then(
        (edits) =>
          edits && {
            ...edits,
            async restoreRows() {
              const rows = await edits.restoreRows();
              if (holdNextRead) {
                holdNextRead = false;
                release = await holdTheStore();
              }
              return rows;
            },
            replace(...args: Parameters<transport.PendingEdits["replace"]>) {
              const committed = edits.replace(...args);
              held.resolve();
              return committed;
            },
          }
      ),
    })
  );
  let client = 0;
  let refusedAt = 0;
  let typedAt = 0;
  let notice: string | undefined;
  try {
    await withProvider(artifact, async ({ connection, pending, refused, socket }) => {
      const first = await socket(0);
      serveInYgoOrder(first, server, "read-write", artifact);
      const doc = connection.doc;
      client = doc.clientID;
      refusedAt = Y.getState(doc.store, client);
      appendParagraph(doc, "refused");
      await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
      await waitFor(async () => expect(await rowsOf(artifact)).toHaveLength(1));

      holdNextRead = true;
      refuseUpdate(first, artifact, [[client, refusedAt]]);
      await settled("the refusal's drop to reach the held store", held.promise);
      typedAt = Y.getState(doc.store, client);
      typeInto(doc, " typed while held");
      await release?.();

      const answered = await refused[0];
      expect(answered).toEqual({
        changed: true,
        dropped: 1,
        kept: 1,
        keptInTab: 0,
        reason: DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
      });
      const dropped = answered?.dropped;
      const rows = await (await storeFor(artifact, -1)).restoreRows();
      expect(rows.some((row) => carries(row.update, client, typedAt))).toBe(false);
      const state = pending.at(-1);
      notice =
        state === undefined
          ? undefined
          : pendingNotice("connected", { ...state, refused: dropped });
    });
    expect(notice).toBe(
      "Your last edit was not saved: it holds content this document does not take. It is kept in this browser."
    );

    await withProvider(artifact, async ({ socket, synced }) => {
      const next = await socket(0);
      serveInYgoOrder(next, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      answerUpdates(next, server, artifact);
      await waitFor(async () =>
        expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
      );
      expect(payloadsOf(next, artifact).some((update) => carries(update, client, refusedAt))).toBe(
        false
      );
    });
  } finally {
    started.mockRestore();
    await release?.();
  }
});

test("an update the room answers 0 with no close keeps its row, and a reconnect and a reload send the same update again", async () => {
  const artifact = artifactId();
  const server = serverWith("shared", 100);
  let typed: Uint8Array | undefined;
  let client = 0;
  await withProvider(artifact, async ({ connection, refused, socket }) => {
    const first = await socket(0);
    serveInYgoOrder(first, server, "read-write", artifact);
    client = connection.doc.clientID;
    typeInto(connection.doc, " kept");
    await waitFor(() => expect(syncPayloads(first, artifact, 2)).toHaveLength(1));
    typed = syncPayloads(first, artifact, 2)[0];
    first.receive(syncStatusFrame(false, artifact));
    await waitFor(async () =>
      expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)])
    );
    await settle();
    expect(OpenSocket.opened).toHaveLength(1);

    first.drop();
    const second = await socket(1);
    second.receive(syncStep1Frame(Y.encodeStateVector(server), artifact));
    expect(syncPayloads(second, artifact, 1).at(-1)).toEqual(typed);
    second.receive(syncStatusFrame(false, artifact));
    await settle();
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
    expect(refused).toEqual([]);
  });

  if (typed === undefined) {
    throw new Error("the first connection sent the pending edit");
  }
  const savedTyping = typed;
  await withProvider(artifact, async ({ socket }) => {
    const next = await socket(0);
    serveInYgoOrder(next, server, "read-write", artifact);
    await waitFor(() => expect(syncPayloads(next, artifact, 2)).toEqual([savedTyping]));
    next.receive(syncStatusFrame(false, artifact));
    await settle();
    expect(await rowsOf(artifact)).toEqual([newFormKey(artifact, client, 1)]);
  });
});

test("unknown outcome: a connected document whose every edit is acknowledged within half a second names no unconfirmed edit through 35 s of typing", async () => {
  const artifact = artifactId();
  const server = new Y.Doc();
  try {
    await withProvider(artifact, async (harness) => {
      const { connection, pending, statuses, synced } = harness;
      const socket = await harness.socket(0);
      serveInYgoOrder(socket, server, "read-write", artifact);
      await waitFor(() => expect(synced()).toBe(true));
      expect(statuses.at(-1)).toBe("connected");

      await onFakeClock(async () => {
        const seen: string[] = [];
        const indicator = () =>
          createElement(ConnectionDot, {
            artifactId: artifact,
            connection: "connected",
            pending: pending.at(-1),
          });
        const dot = render(indicator());
        const drawn = (at: number) => {
          dot.rerender(indicator());
          const text = dot.getByRole("status").textContent ?? "";
          if (text !== "connected") seen.push(`${at} ms: ${text}`);
        };
        try {
          let answered = 0;
          for (let step = 0; step < 175; step += 1) {
            const at = step * 201;
            typeInto(connection.doc, "x");
            const updates = syncPayloads(socket, artifact, 2);
            expect(updates).toHaveLength(step + 1);
            await onRealTurns(
              () => pending.at(-1)?.count === updates.length - answered,
              "the keystroke is kept"
            );
            drawn(at);
            if (answered < updates.length - 2) {
              Y.applyUpdate(server, updates[answered] as Uint8Array);
              socket.receive(syncStatusFrame(true, artifact));
              answered += 1;
              await onRealTurns(
                () => pending.at(-1)?.count === updates.length - answered,
                "the acknowledged keystroke clears"
              );
              drawn(at);
            }
            await jump(200);
          }
          answerUpdates(socket, server, artifact);
          await onRealTurns(() => pending.at(-1)?.count === 0, "every edit is acknowledged");
          expect(seen).toEqual([]);
        } finally {
          dot.unmount();
        }
      });
    });
  } finally {
    server.destroy();
  }
});
