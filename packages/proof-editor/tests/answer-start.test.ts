/**
 * The answer-start marker (`DOCUMENT_ANSWER_START_MESSAGE`) as the page's connection reads it
 * (`readAnswerFrame`, `../src/transport.ts`), as the Hocuspocus provider applies it, and as a page of
 * the release before reads it.
 */

import { describe, expect, test } from "bun:test";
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
import {
  createEncoder,
  type Encoder,
  toUint8Array,
  writeVarString,
  writeVarUint,
  writeVarUint8Array,
} from "lib0/encoding";
import { messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";
import { AnswerSeries } from "../src/answer-series";
import { readAnswerFrame } from "../src/transport";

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
  /** Hands the page an Update frame of what the writer types, as the provider does. */
  const types = (text: string): void => {
    const from = Y.encodeStateVector(page);
    writer.getText("t").insert(writer.getText("t").length, text);
    const update = Y.encodeStateAsUpdate(writer, from);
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

describe("the answer-start marker", () => {
  test("a marker before any series runs begins one and ends nothing: no end is reported, and an Update before it is no message of a series, where one after it is", () => {
    const { clock, ends, series, types } = connection();
    types("ab");
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
    readAnswerFrame(series, marker(), SOCKET);
    expect(ends).toEqual([]);
    const from = clock();
    types("c");
    expect(series.addedFrom(WRITER, clock())).toBe(from);
  });

  test("a second marker inside a series ends that series, as the page's next SyncStep1 would, and begins the next with nothing: a server writes one marker for each answer, first, so none comes inside one", () => {
    const { clock, ends, series, types } = connection();
    readAnswerFrame(series, marker(), SOCKET);
    types("ab");
    readAnswerFrame(series, marker(), SOCKET);
    expect(ends).toEqual([false]);
    expect(series.addedFrom(WRITER, clock())).toBe(clock());
  });

  test("a frame of another type, such as a stateless message that is no marker, begins no series and ends none", () => {
    const { clock, ends, series, types } = connection();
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

  test("a page of the release before reads a stateless message only as a refusal, by its prefix, and the marker does not begin with it, so that page ignores the marker", () => {
    const readsAsRefusal = (payload: string) =>
      payload.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX);
    expect(readsAsRefusal(DOCUMENT_ANSWER_START_MESSAGE)).toBe(false);
  });
});
