/**
 * The values the Dispatch replay stand-in (replay-writes.ts, captured-reads.ts, filed-issue.ts)
 * reads from the capture and a write's body, and the hashes it makes up for its answers: a JSON
 * object (`Json`, `isJson`), a string member (`text`), and the sha256 of a text and the token made
 * from it (`hex`, `tokenOf`).
 */
import { createHash } from "node:crypto";

export type Json = Record<string, unknown>;

export function isJson(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function hex(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}

/** A document or block token, made up from the text it names as Dispatch's is from its tree. */
export function tokenOf(content: string | Uint8Array): string {
  return `sha256:${hex(content)}`;
}
