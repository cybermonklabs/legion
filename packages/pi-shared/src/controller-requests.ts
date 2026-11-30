import { createHash } from "node:crypto";
import { customEntries } from "./custom-entry";

/**
 * pi-envoy appends one `CONTROLLER_REQUEST_ENTRY` custom entry to the
 * controller session's transcript for each person's input it delivers there, before the model
 * sees it, and pi-legion records each such entry in the project's request list
 * (`controller-requests-md`). Nothing is shared by call: the transcript is the hand-over, so a
 * request delivered just before a process ended is still in the session file its resume reads.
 */
export const CONTROLLER_REQUEST_ENTRY = "legion-controller-request";

/** The most of a person's words one request carries; its `link` reads the whole of them. */
export const REQUEST_TEXT_LIMIT = 2_000;

/** One request a person sent the controller. */
export interface CapturedRequest {
  /** `R-` and eight hex digits of the sha256 of `key`: the item's name in the list. */
  readonly id: string;
  /** What the request is, whatever copy of it arrived: the Dispatch item, the Slack message, the
   *  terminal input. Two copies of one message have one key. */
  readonly key: string;
  /** Where the person's words are: a `dispatch://` reference, a Slack message, or the session. */
  readonly link: string;
  /** The way it came: `dispatch`, `slack`, `terminal`, or the Envoy source that carried it. */
  readonly origin: string;
  /** Who sent it: a Dispatch actor (`user:<id>`), a Slack user (`slack:<id>`), or `operator`. */
  readonly person: string;
  /** When it reached the session, in RFC 3339 UTC. */
  readonly at: string;
  /** The person's words, cut at `REQUEST_TEXT_LIMIT` characters with a note that says so. */
  readonly text: string;
}

/** The list's name for the request whose key is `key`. */
export function requestId(key: string): string {
  return `R-${createHash("sha256").update(key).digest("hex").slice(0, 8)}`;
}

/** `text` as a request carries it: trimmed, and cut where it passes `REQUEST_TEXT_LIMIT`. */
export function requestText(text: string): string {
  const trimmed = text.trim();
  if (trimmed.length <= REQUEST_TEXT_LIMIT) return trimmed;
  return `${trimmed.slice(0, REQUEST_TEXT_LIMIT)}\n[cut at ${REQUEST_TEXT_LIMIT} characters; the link has the rest]`;
}

/** The request `key` names, built from its parts. */
export function capturedRequest(
  parts: Omit<CapturedRequest, "id" | "text"> & { readonly text: string }
): CapturedRequest {
  return { ...parts, id: requestId(parts.key), text: requestText(parts.text) };
}

const FIELDS = ["id", "key", "link", "origin", "person", "at", "text"] as const;

/** `data` read as a request, or undefined when a field is missing or is not a string. */
function readRequest(data: unknown): CapturedRequest | undefined {
  if (typeof data !== "object" || data === null) return undefined;
  const record = data as Record<string, unknown>;
  for (const field of FIELDS) if (typeof record[field] !== "string") return undefined;
  const request = Object.fromEntries(FIELDS.map((field) => [field, record[field]]));
  return request as unknown as CapturedRequest;
}

/**
 * Every request the transcript `entries` record (`CONTROLLER_REQUEST_ENTRY`), once each, in the
 * order they arrived: a second copy of one request, which a frame sent again leaves, is passed
 * over. An entry this build cannot read is passed over too.
 */
export function capturedRequests(entries: readonly unknown[]): CapturedRequest[] {
  const seen = new Set<string>();
  const found: CapturedRequest[] = [];
  for (const data of customEntries(entries, CONTROLLER_REQUEST_ENTRY)) {
    const request = readRequest(data);
    if (request === undefined || seen.has(request.id)) continue;
    seen.add(request.id);
    found.push(request);
  }
  return found;
}
