// The declarations of `./sync-wire.mjs`, which says why it is JavaScript.

import type { Decoder } from "lib0/decoding";
import type { Transaction } from "yjs";

export { MessageType } from "@hocuspocus/provider";
export * as Y from "yjs";
export { DERIVED_ATTRIBUTES } from "./derived-attributes";

/** Whether a transaction changed nothing but the attributes the editor derives (`./sync-wire.mjs`). */
export declare function changesOnlyDerived(transaction: Transaction): boolean;

/** Reads one length-prefixed field of a Hocuspocus frame, refusing one that overruns the frame. */
export declare function readField(decoder: Decoder): Uint8Array;
