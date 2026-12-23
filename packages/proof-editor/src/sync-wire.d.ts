
import type { Decoder } from "lib0/decoding";
import type { Transaction } from "yjs";

export { MessageType } from "@hocuspocus/provider";
export * as Y from "yjs";

export declare function changesOnlyDerived(transaction: Transaction): boolean;

/** Whether the editor derives attribute `key` of a `nodeName` element, or of any element where
 *  `nodeName` is undefined (`./sync-wire.mjs`). */
export declare function derivesAttribute(nodeName: string | undefined, key: string): boolean;

/** Whether the editor stamps attribute `key` on a block, its block id (`./sync-wire.mjs`). */
export declare function stampsAttribute(key: string): boolean;

/** Whether `value` of attribute `key` is the default the editor writes for a `nodeName` element, or
 *  for any element where `nodeName` is undefined (`./sync-wire.mjs`). */
export declare function writesDefault(
  nodeName: string | undefined,
  key: string,
  value: unknown
): boolean;

export declare function readField(decoder: Decoder): Uint8Array;
