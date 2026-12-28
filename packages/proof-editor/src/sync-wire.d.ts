import type { Decoder } from "lib0/decoding";
import type { Transaction } from "yjs";

export { MessageType } from "@hocuspocus/provider";
export * as Y from "yjs";

export declare function changesOnlyDerived(transaction: Transaction): boolean;

export declare function derivesAttribute(nodeName: string | undefined, key: string): boolean;

export declare function stampsAttribute(key: string): boolean;

export declare function writesDefault(
  nodeName: string | undefined,
  key: string,
  value: unknown
): boolean;

export declare function readField(decoder: Decoder): Uint8Array;
