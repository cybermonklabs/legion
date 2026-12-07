// The digest of a session's whole message array as `get_messages` serializes it, which the
// in-host driver takes of the live array and the outer proof of a parsed `get_messages` reply.
// Pure, and importing node:crypto alone, since the driver loads it inside the compiled host.
import { createHash } from "node:crypto";

/** A message array's digest: its count, its text's UTF-8 bytes and that text's SHA-256. */
export interface ContextDigest {
  readonly messages: number;
  readonly bytes: number;
  readonly sha256: string;
}

/**
 * The SHA-256 of `messages` as `get_messages` writes them, with the message count and the text's
 * UTF-8 byte count beside it. The host writes that reply with `JSON.stringify`
 * (`stringifyDeepJson` in rpc-frame.ts), so the array's text is `[`, each element as
 * `JSON.stringify` writes an array element (`null` for a value it leaves out), `,` between them,
 * and `]`; it is hashed one element at a time. Stringifying what parsing such a text gave writes
 * the same text again, so a parsed reply's digest is that of the reply's own array text.
 */
export function contextDigest(messages: readonly unknown[]): ContextDigest {
  const hash = createHash("sha256");
  let bytes = 0;
  const write = (text: string) => {
    hash.update(text);
    bytes += Buffer.byteLength(text);
  };
  write("[");
  for (let index = 0; index < messages.length; index++) {
    if (index > 0) write(",");
    write(JSON.stringify(messages[index]) ?? "null");
  }
  write("]");
  return { messages: messages.length, bytes, sha256: hash.digest("hex") };
}
