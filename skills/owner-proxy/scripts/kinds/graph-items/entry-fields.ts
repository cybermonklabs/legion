import { asObject, isStrings } from "../../lib/json.ts";

// The field readers and act shapes that entry.ts and entry-act.ts share.
export type GraphVerdict = "close" | "link" | "hand_on" | "ask";
export type CloseStatus = "completed" | "answered" | "decided" | "closed";

export interface Evidence {
  source: string;
  quote: string;
  tier: 1 | 2 | 3;
}

export type GraphAct =
  | { type: "close"; status: CloseStatus; evidence: Evidence }
  | { type: "link"; urls: string[] }
  | { type: "hand_on"; via: "comment" | "issue"; url: string; to: string; tracked_by: string }
  | {
      type: "ask";
      ask_id: string | null;
      project: string;
      reused: boolean;
      tracked_by: string | null;
      question: string;
      options: { label: string; description: string }[];
      drafts: string[];
    };

export class GraphEntryError extends Error {}

export const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
export const CLOSE_STATUSES: readonly CloseStatus[] = [
  "completed",
  "answered",
  "decided",
  "closed",
];
const HASH = /^[0-9a-f]{64}$/;

export function fail(message: string): never {
  throw new GraphEntryError(message);
}

export function objectOf(value: unknown, what: string): Record<string, unknown> {
  return asObject(value) ?? fail(`${what} must be an object`);
}

export function stringOf(value: unknown, what: string): string {
  if (typeof value !== "string") fail(`${what} must be a string`);
  return value;
}

export function nullableOf<T>(value: unknown, read: (v: unknown) => T): T | null {
  return value === null || value === undefined ? null : read(value);
}

export function stringsOf(value: unknown, what: string): string[] {
  if (!isStrings(value)) fail(`${what} must be a list of strings`);
  return value;
}

export function oneOf<T extends string>(value: unknown, allowed: readonly T[], what: string): T {
  if (!allowed.includes(value as T)) fail(`${what} must be one of ${allowed.join(", ")}`);
  return value as T;
}

export function hashOf(value: unknown, what: string): string {
  const text = stringOf(value, what);
  if (!HASH.test(text)) fail(`${what} must be 64 lowercase hex characters`);
  return text;
}
