// The declarations of `./sync-wire.mjs`, which says why it is JavaScript.

import type { Decoder } from "lib0/decoding";
import type { Transaction } from "yjs";

export { MessageType } from "@hocuspocus/provider";
export * as Y from "yjs";

/** Whether a transaction changed nothing but the attributes the editor derives (`./sync-wire.mjs`). */
export declare function changesOnlyDerived(transaction: Transaction): boolean;

/** Reads one length-prefixed field of a Hocuspocus frame, refusing one that overruns the frame. */
export declare function readField(decoder: Decoder): Uint8Array;

/** Reads a Hocuspocus document frame's name and message type; answers the type and a decoder past it. */
export declare function readFrame(frame: Uint8Array): {
  readonly decoder: Decoder;
  readonly type: number;
};

/** The y-protocols sync message a document frame carries, or undefined for any other frame. */
export declare function syncMessageOf(frame: Uint8Array): number | undefined;

/** The payload of a Hocuspocus Stateless message a document frame carries, or undefined for any other frame. */
export declare function statelessMessageOf(frame: Uint8Array): string | undefined;
