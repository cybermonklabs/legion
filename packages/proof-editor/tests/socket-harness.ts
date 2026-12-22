/**
 * The real transport (`../src/transport.ts`) and Hocuspocus provider over sockets a test answers
 * as Dispatch's server does: each socket the provider opens is one the test receives frames on,
 * reads the frames written to, and closes as the server would.
 */

import { spyOn } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { createDecoder, readVarString, readVarUint, readVarUint8Array } from "lib0/decoding";
import * as Y from "yjs";
import type { BlockSchema } from "../src/block-schema";
import {
  type ConnectionCallbacks,
  type ConnectionStatus,
  createDocumentConnection,
  type DocumentConnection,
  type RefusalOutcome,
} from "../src/transport";
import {
  authenticatedFrame,
  frame,
  statelessFrame,
  syncStatusFrame,
  syncStep1Frame,
  syncStep2Frame,
} from "./pending-fixture";

/** A socket already open, as the browser's is once it connects; the test plays the server. */
export class OpenSocket extends EventTarget {
  static opened: OpenSocket[] = [];
  binaryType = "blob";
  readonly readyState: number = 1;
  readonly sent: Uint8Array[] = [];

  constructor(readonly url: string) {
    super();
    OpenSocket.opened.push(this);
    queueMicrotask(() => this.dispatchEvent(new Event("open")));
  }

  /** The page closes the socket: a browser's close reaches the provider as a close event. */
  close(): void {
    queueMicrotask(() => this.dispatchEvent(new CloseEvent("close", { code: 1000 })));
  }
  send(data: Uint8Array): void {
    this.sent.push(new Uint8Array(data));
  }

  receive(data: Uint8Array): void {
    this.dispatchEvent(new MessageEvent("message", { data: data.slice().buffer }));
  }

  /** The server closes the socket with `code` and `reason`. */
  closeWith(code: number, reason = ""): void {
    this.dispatchEvent(new CloseEvent("close", { code, reason }));
  }
}

/** The payloads of the Sync frames of `step` (1 SyncStep2, 2 Update) `socket` wrote. */
export function syncPayloads(socket: OpenSocket, name: string, step: number): Uint8Array[] {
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

export interface Harness {
  connection: DocumentConnection;
  /** What the host was handed at each update refusal, in order. */
  refused: Promise<RefusalOutcome>[];
  /** How many times each 4409 callback fired. */
  closes: { outsideSchema: number; outsideSchemaClose: number };
  /** Each status the connection reported to the host, in order. */
  statuses: ConnectionStatus[];
  /** The `index`th socket the provider opened, once it has written to it. */
  socket(index: number): Promise<OpenSocket>;
  /** How many sockets the provider has opened. */
  opened(): number;
}

/**
 * Connects `artifact` through the real transport over `OpenSocket`s, with the callbacks of a host
 * that `withOutsideSchemaClose` says gives `onOutsideSchemaClose` or not, runs `body`, and then
 * destroys the connection and puts the browser's WebSocket and `Math.random` back.
 */
export async function withConnection(
  artifact: string,
  blockSchema: BlockSchema,
  body: (harness: Harness) => Promise<void>,
  { withOutsideSchemaClose = true }: { withOutsideSchemaClose?: boolean } = {}
): Promise<void> {
  const realSocket = globalThis.WebSocket;
  globalThis.WebSocket = OpenSocket as unknown as typeof WebSocket;
  OpenSocket.opened = [];
  const random = spyOn(Math, "random").mockReturnValue(0);
  const refused: Promise<RefusalOutcome>[] = [];
  const closes = { outsideSchema: 0, outsideSchemaClose: 0 };
  const statuses: ConnectionStatus[] = [];
  const callbacks: ConnectionCallbacks = {
    blockSchema,
    deleteCount: undefined,
    onAdmission: () => {},
    onDeletedSinceOpened: () => {},
    onOutsideSchema: () => {
      closes.outsideSchema += 1;
    },
    onPending: () => {},
    onStatus: (status) => statuses.push(status),
    onSynced: () => {},
    onUpdateRefused: (outcome) => refused.push(outcome),
    schemaCreatable: blockSchema.version,
    writer: { document: undefined, login: "alice" },
    ...(withOutsideSchemaClose
      ? {
          onOutsideSchemaClose: () => {
            closes.outsideSchemaClose += 1;
          },
        }
      : {}),
  };
  const connection = createDocumentConnection({
    artifactId: artifact,
    callbacks,
    reconnectDelayMs: () => 0,
    url: "ws://dispatch.test/ws/doc",
  });
  try {
    await body({
      closes,
      connection,
      opened: () => OpenSocket.opened.length,
      refused,
      statuses,
      async socket(index) {
        await until(`socket ${index} written to`, () => {
          const socket = OpenSocket.opened[index];
          return socket !== undefined && socket.sent.length > 0 ? socket : undefined;
        });
        return OpenSocket.opened[index] as OpenSocket;
      },
    });
  } finally {
    connection.destroy();
    random.mockRestore();
    globalThis.WebSocket = realSocket;
  }
}

/**
 * Admits `socket` as Dispatch's server does: its SyncStep1 and SyncStep2 of `server`, then
 * Authenticated, then the frame right after it - `after`, this release's creation word or any other
 * frame - then its SyncStep2 again, and a SyncStatus 1 for the SyncStep2 the page wrote, which it
 * applies to `server`.
 */
export function admit(
  socket: OpenSocket,
  server: Y.Doc,
  name: string,
  after: Uint8Array | undefined
): void {
  socket.receive(syncStep1Frame(Y.encodeStateVector(server), name));
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  socket.receive(authenticatedFrame("read-write", name));
  if (after !== undefined) socket.receive(after);
  socket.receive(syncStep2Frame(Y.encodeStateAsUpdate(server), name));
  const answer = syncPayloads(socket, name, 1).at(-1);
  if (answer !== undefined) {
    Y.applyUpdate(server, answer);
    socket.receive(syncStatusFrame(true, name));
  }
}

/** The creation word a process of this release sends right after Authenticated. */
export function creationWord(word: unknown, name: string): Uint8Array {
  return statelessFrame(`dispatch.creation:${JSON.stringify(word)}`, name);
}
