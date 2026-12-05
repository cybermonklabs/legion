import { createHash } from "node:crypto";
import {
  type CreateArtifactInput,
  type EditArtifactInput,
  IDEMPOTENCY_KEY_REUSED,
} from "@legion/contracts";
import { DispatchServiceError, DispatchWriteLandedError } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import {
  branchPosition,
  isHandoffPrompt,
  isSideTurn,
  leadingText,
  messageKey,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { type CapturedRequest, capturedRequests } from "@legion/pi-shared/controller-requests";
import { customEntries } from "@legion/pi-shared/custom-entry";

/**
 * Store each person's request in the project's Dispatch document `controller-requests-md`.
 * The document outlives every session. Restore its open items before the next model request
 * after compaction or restart.
 *
 * pi-envoy records each person's request it delivers to the controller's session in the session's
 * transcript (`CONTROLLER_REQUEST_ENTRY`, `@legion/pi-shared/controller-requests`). Before each
 * model request of the controller's main loop, this module writes each such request the list does
 * not hold yet as an open item, and puts the list's open items into the request as one message
 * (`restore`). The controller itself writes the next step of an item and closes it with its
 * outcome, through `dispatch doc-edit`.
 *
 * The message is placed the way pi-envoy places people's answers (`withSessionAnswers`): it goes
 * after the request's last message and is recorded in the session (`RESTORED_ENTRY`) with that
 * message's key, so every later request rebuilds it at the same place with the same bytes, and a
 * request whose read shows other open items adds a new one after its own last message. A
 * compaction summarizes the message its record names, so the first request after it holds none
 * and adds one: the restoration is read from the history the request carries, never from a
 * compaction callback, which the host can run after that request. A process that resumes the
 * session rebuilds what its transcript records, and reads the list again at its first request.
 */

/** The list's file name, and the slug Dispatch gives it. */
export const REQUEST_LIST_NAME = "controller-requests.md";
export const REQUEST_LIST_SLUG = "controller-requests-md";

/** The custom entry recording one restoration message a request carried: `{ after, text }`. */
export const RESTORED_ENTRY = "legion-controller-requests-restored";

/** The custom entry recording that a request is in the list: `{ id }`. */
export const WRITTEN_ENTRY = "legion-controller-request-written";

/** How the restoration message begins, which is what tells it apart in a request. */
export const RESTORED_MARKER = "Legion runtime: the request list";

/** How long one request's reads and writes of the list may take in all. */
export const REQUEST_LIST_DEADLINE_MS = 8_000;

/** The list's first text, which a create writes once: what it is and how an item is kept. */
export const REQUEST_LIST_HEADER = [
  "# Controller requests",
  "",
  "Each request a person sent this project's Legion controller. The runtime adds each one as an open item (`- [ ]`). The controller writes its next step under the item (`next:`), and closes it (`- [x]`) with its outcome (`outcome:`): done with its evidence, declined with the reason, or merged into the item or issue it names.",
  "",
].join("\n");

/** What the list needs of a Dispatch client: four calls, declared over the real input types so the
 *  host's `DispatchClient` satisfies it and a test drives it with a plain object. */
export interface RequestListClient {
  getProjectArtifact(project: string, slug: string): Promise<{ readonly id: string }>;
  projectArtifact(
    project: string,
    input: CreateArtifactInput,
    key: string
  ): Promise<{ readonly artifact: { readonly id: string } }>;
  docRead(id: string): Promise<{ readonly markdown: string }>;
  docEdit(id: string, input: EditArtifactInput, key: string): Promise<unknown>;
}

/** The fence an item's words go in: longer than any run of backticks in them, so no word of the
 *  person's ends it, and so nothing in them is read as a block of the document. */
function fenceFor(text: string): string {
  const longest = Math.max(0, ...[...text.matchAll(/`+/g)].map((run) => run[0].length));
  return "`".repeat(Math.max(3, longest + 1));
}

/** One open item of the list, as the runtime writes it: its name, where the person's words are,
 *  who sent them and how, when, and the words themselves. */
export function requestItem(request: CapturedRequest): string {
  const fence = fenceFor(request.text);
  const words = request.text.split("\n").map((line) => (line === "" ? "" : `  ${line}`));
  return [
    `- [ ] ${request.id} · ${request.link} · from ${request.person} via ${request.origin} · ${request.at}`,
    `  ${fence}text`,
    ...words,
    `  ${fence}`,
  ].join("\n");
}

/** The open items of the list's text: each top-level `- [ ]` item with the indented and blank
 *  lines under it, in the list's order. A closed item (`- [x]`), and any other line that starts at
 *  its margin, ends the item before it. */
export function openItems(markdown: string): string[] {
  const items: string[][] = [];
  let open = false;
  for (const line of markdown.split("\n")) {
    if (/^\S/.test(line)) {
      open = /^[-*] \[ \] /.test(line);
      if (open) items.push([line]);
      continue;
    }
    if (open) items.at(-1)?.push(line);
  }
  return items.map((lines) => lines.join("\n").trimEnd());
}

/** What one request's sync of the list came to. */
export type ListSync =
  | { readonly kind: "read"; readonly markdown: string; readonly written: readonly string[] }
  | {
      readonly kind: "failed";
      readonly reason: string;
      readonly refused?: boolean;
      readonly written: readonly string[];
    };

/** One caller's `Idempotency-Key` for one intent, inside `IDEMPOTENCY_KEY_PATTERN` whatever a
 *  project key or a request id holds. */
function intentKey(prefix: string, ...of: readonly string[]): string {
  return `${prefix}.${createHash("sha256").update(of.join("\n")).digest("hex")}`;
}

/** Whether Dispatch answered that the project holds no document of that name. */
function notFound(error: unknown): boolean {
  return error instanceof DispatchServiceError && error.fromDispatch && error.status === 404;
}

/** Whether this failure says Dispatch may have made the write already: it landed and its answer
 *  is gone, or another writer of this same intent used the key with another body. */
function mayHaveLanded(error: unknown): boolean {
  return (
    error instanceof DispatchWriteLandedError ||
    (error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.status === 422 &&
      error.code === IDEMPOTENCY_KEY_REUSED)
  );
}

/**
 * Writes each of `pending` the list does not hold yet as an open item, and reads the list: the
 * project's document, created once (under a key of its own, so two attempts make one document) when
 * the project holds none. A request the list already names is not written again, and each append
 * goes under a key of its own request, so an append sent again is replayed, never written twice.
 * `written` names each request now in the list. It never throws: a failure is a failed sync, which
 * is no empty list.
 */
export async function syncRequestList(
  client: RequestListClient,
  project: string,
  actor: { readonly kind: "session"; readonly id: string },
  pending: readonly CapturedRequest[]
): Promise<ListSync> {
  const written: string[] = [];
  try {
    let id: string;
    let markdown: string;
    try {
      id = (await client.getProjectArtifact(project, REQUEST_LIST_SLUG)).id;
      markdown = (await client.docRead(id)).markdown;
    } catch (error) {
      if (!notFound(error)) throw error;
      try {
        id = (
          await client.projectArtifact(
            project,
            { name: REQUEST_LIST_NAME, content: REQUEST_LIST_HEADER, actor },
            intentKey("ctlreq-doc", project)
          )
        ).artifact.id;
      } catch (created) {
        if (!mayHaveLanded(created)) throw created;
        id = (await client.getProjectArtifact(project, REQUEST_LIST_SLUG)).id;
      }
      markdown = (await client.docRead(id)).markdown;
    }
    for (const request of pending) {
      if (markdown.includes(request.id)) {
        written.push(request.id);
        continue;
      }
      const item = requestItem(request);
      try {
        await client.docEdit(
          id,
          { ops: [{ op: "insert", markdown: item, after: "end" }], actor },
          intentKey("ctlreq", project, request.id)
        );
      } catch (error) {
        if (!mayHaveLanded(error)) throw error;
      }
      written.push(request.id);
      markdown = `${markdown.trimEnd()}\n\n${item}\n`;
    }
    return { kind: "read", markdown, written };
  } catch (error) {
    const refused =
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      [400, 403, 404, 422].includes(error.status);
    return { kind: "failed", reason: messageFor(error), refused, written };
  }
}

/** Where the list is, as the restoration names it. */
function listName(project: string): string {
  return `\`${REQUEST_LIST_SLUG}\` of project ${project} (dispatch://${project}/artifact/${REQUEST_LIST_SLUG})`;
}

/**
 * The restoration message's text for what a sync of the list came to. `pending` are the requests
 * the sync could not write, which the controller is told to add itself. The text names no time, so
 * two reads of one list give one text and add no second message.
 */
export function restorationText(
  project: string,
  sync: ListSync,
  pending: readonly CapturedRequest[]
): string {
  const lines: string[] = [];
  if (sync.kind === "read") {
    const items = openItems(sync.markdown);
    lines.push(
      `${RESTORED_MARKER} ${listName(project)}, as the runtime read it; it replaces each earlier copy in this conversation. The runtime gives you its open items after each compaction and restart and when they change; your job is the controller part of your system prompt. Close an item only with its outcome.`,
      "",
      ...(items.length === 0 ? ["It holds no open item."] : items.flatMap((item) => [item, ""]))
    );
  } else {
    lines.push(
      `${RESTORED_MARKER} ${listName(project)} could not be read: ${sync.reason}. A failed read is not an empty list: read it with \`dispatch doc-read --project ${project} --artifact ${REQUEST_LIST_SLUG}\` before you act on a request.`
    );
  }
  if (pending.length > 0) {
    lines.push(
      "",
      "These requests of a person are not in the list yet. Add each one as an open item, in this form, before you act on it:",
      "",
      ...pending.flatMap((request) => [requestItem(request), ""])
    );
  }
  return lines.join("\n").trimEnd();
}

/** One restoration message a request carried, as the session records it. */
interface Restored {
  readonly after: string;
  readonly text: string;
}

function isRestored(data: unknown): data is Restored {
  return (
    typeof data === "object" &&
    data !== null &&
    "after" in data &&
    typeof data.after === "string" &&
    "text" in data &&
    typeof data.text === "string" &&
    data.text.startsWith(RESTORED_MARKER)
  );
}

/** What one restoration needs from its host. */
export interface RestoreRequest {
  /** The messages the request is about to carry. */
  readonly messages: readonly unknown[];
  /** The session's branch (`sessionManager.getBranch`). */
  readonly branch: readonly unknown[];
  /** Whether the host is compacting the session now: its conversions carry nothing of this. */
  readonly compacting: boolean;
  /** The list's sync, run only when the request reads the list (`syncRequestList` with its
   *  client, project and actor bound). */
  readonly sync: (pending: readonly CapturedRequest[]) => Promise<ListSync>;
  /** Records a custom entry in the session (`pi.appendEntry`). */
  readonly record: (customType: string, data: unknown) => void;
  /** The project's Dispatch key. */
  readonly project: string;
}

/** What the restoration keeps of one session between its requests. */
export interface RestoreMemory {
  /** The text the last sync gave, which a request that reads nothing compares with. */
  text: string | undefined;
  /** Whether the next request reads the list whatever the session holds: set by the host at each
   *  process start, session change and run start, and kept set by a sync that failed. */
  due: boolean;
}

/** Whether `message` is one a `context` handler added for one request alone (stamped 0, as
 *  `userTextMessage` stamps it), which no branch entry holds. */
function perCall(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "timestamp" in message &&
    message.timestamp === 0
  );
}

/** The last message of `messages` the session's branch holds, which a new restoration message is
 *  anchored to: a message another handler added for this request alone is rebuilt by that handler
 *  at a place of its own, so it anchors nothing. */
function anchorOf(messages: readonly unknown[]): unknown {
  return messages.findLast((message) => !perCall(message)) ?? messages.at(-1);
}

/**
 * The messages one main-loop provider request of the controller carries: every restoration
 * message the branch records whose anchor the request holds, rebuilt where it went (after its
 * anchor and the messages other handlers added right after it), and a new one after the last
 * message when the request holds none (the first request ever, or after a compaction) or the
 * list's open items differ from the newest it holds. The list is read when `memory.due` says so,
 * when the request holds no restoration, when a person's request waits to be written, and when the
 * process has read nothing yet; a sync that fails leaves the next request due. Undefined when the
 * request carries no such message, and for a request that is not the main loop's: a side turn, the
 * handoff prompt, a conversion up to a compaction's cut, or any request while the host compacts.
 */
export async function restoreRequestList(
  request: RestoreRequest,
  memory: RestoreMemory
): Promise<unknown[] | undefined> {
  const { messages, branch } = request;
  if (isSideTurn(messages) || isHandoffPrompt(messages) || request.compacting) return undefined;
  if (branchPosition(messages, branch).at === "before") return undefined;
  // A copy of the message the request already carries, as another handler left it, is not added
  // twice.
  if (leadingText(messages.at(-1), "user")?.startsWith(RESTORED_MARKER) === true) return undefined;
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) {
    if (!perCall(message)) lastAt.set(messageKey(message), index);
  }
  const after = new Map<number, Restored[]>();
  const present: Restored[] = [];
  for (const restored of customEntries(branch, RESTORED_ENTRY).filter(isRestored)) {
    let index = lastAt.get(restored.after);
    if (index === undefined) continue;
    while (index + 1 < messages.length && perCall(messages[index + 1])) index += 1;
    present.push(restored);
    after.set(index, [...(after.get(index) ?? []), restored]);
  }
  const rebuilt: unknown[] = [];
  for (const [index, message] of messages.entries()) {
    rebuilt.push(message);
    for (const restored of after.get(index) ?? []) rebuilt.push(userTextMessage(restored.text));
  }
  const writtenIds = new Set(
    customEntries(branch, WRITTEN_ENTRY).flatMap((data) =>
      typeof data === "object" && data !== null && "id" in data && typeof data.id === "string"
        ? [data.id]
        : []
    )
  );
  const pending = capturedRequests(branch).filter((captured) => !writtenIds.has(captured.id));
  let text = memory.text;
  if (memory.due || text === undefined || present.length === 0 || pending.length > 0) {
    const sync = await request.sync(pending);
    for (const id of sync.written) request.record(WRITTEN_ENTRY, { id });
    const unwritten = pending.filter((captured) => !sync.written.includes(captured.id));
    text = restorationText(request.project, sync, unwritten);
    memory.text = text;
    memory.due = sync.kind === "failed";
  }
  if (present.at(-1)?.text === text) return rebuilt;
  request.record(RESTORED_ENTRY, {
    after: messageKey(anchorOf(messages)),
    text,
  } satisfies Restored);
  return [...rebuilt, userTextMessage(text)];
}
