import { MOVED_SESSION_REASON } from "@legion/contracts/agent-stream";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import type { HandledIdentity } from "@legion/envoy-client/host/identity";
import {
  type Binding,
  createRecordProjection,
  decodeHostRecord,
  type HostRecord,
  type RecordProjection,
  sameBinding,
} from "@legion/envoy-client/host/records";
import type { UserInputResult } from "@legion/pi-shared/pi-types";
import { customData } from "./custom-entry";
import { grownFold } from "./grown-fold";
import { readOnce, storedTag, stringField } from "./read-once";

export interface AcceptedUserTurn {
  readonly messageId: string;
  readonly body: string;
  readonly mode: "aside" | "steer";
}

export function isTargetedPost<
  Post extends Pick<DispatchDelivery, "resource"> & { readonly direct?: true | undefined },
>(post: Post | undefined): post is Post {
  return post?.resource === "message" || post?.direct === true;
}

export const MOVED_BTW_REFUSAL = `The message was not sent: ${MOVED_SESSION_REASON}`;

export const MOVED_COMMAND_REFUSAL =
  "The message was not sent: this session closed before the command ran.";

export const HANDLED_ATTEMPT_ENTRY = "envoy-dispatch-handled-attempt";

export const HOST_RECORD_ENTRY = "envoy-host-record";

export function handledAttemptKey(messageId: string, attempt: number): string {
  return `${messageId}#${attempt}`;
}

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

const storedRecords = readOnce((entry): readonly unknown[] | undefined => {
  const records = field(customData(entry, HOST_RECORD_ENTRY), "records");
  return Array.isArray(records) ? records : undefined;
});

export function hostRecordsFromEntry(entry: unknown): readonly unknown[] | undefined {
  return typeof entry === "object" && entry !== null ? storedRecords(entry) : undefined;
}

/** The host records of `entry` that tell what became of a person's message. */
export function personRecords(entry: object): readonly HostRecord[] {
  return (hostRecordsFromEntry(entry) ?? []).flatMap((stored) => {
    const person = field(field(field(stored, "payload"), "identity"), "person");
    if (person === undefined && stringField(stored, "kind") !== "display-confirmed") return [];
    const decoded = decodeHostRecord(stored);
    return decoded.kind === "found" && decoded.value.record !== undefined
      ? [decoded.value.record]
      : [];
  });
}

/** The Dispatch message `identity` names, where its words were addressed to a session. */
export function dispatchMessage({ source, person }: HandledIdentity): string | undefined {
  return source === "dispatch" && isTargetedPost(person) ? person.id : undefined;
}

interface HandledWalk {
  readonly messages: Set<string>;
  readonly projections: Map<string, RecordProjection>;
  awaitingRow: { readonly binding: Binding; readonly messages: Set<string> } | undefined;
}

function applyRecord(walk: HandledWalk, record: HostRecord): void {
  const binding: Binding = { sessionId: record.sessionId, journalId: record.journalId };
  const key = JSON.stringify([binding.sessionId, binding.journalId]);
  const projection = walk.projections.get(key) ?? createRecordProjection(binding);
  walk.projections.set(key, projection);
  const prepared = projection.prepare([record]);
  const applied = prepared.kind === "found" ? prepared.value.commit() : prepared;
  if (applied.kind !== "found") return;

  if (walk.awaitingRow === undefined || !sameBinding(walk.awaitingRow.binding, binding)) {
    walk.awaitingRow = { binding, messages: new Set() };
  }
  if (record.kind === "acceptance-attempt") {
    const accepted = dispatchMessage(record.payload.identity);
    if (accepted !== undefined && !walk.messages.has(accepted)) {
      walk.awaitingRow.messages.add(accepted);
    }
    return;
  }
  let completionId: string;
  if (record.kind === "completion") completionId = record.id;
  else if (record.kind === "display-confirmed") completionId = record.payload.completionId;
  else return;
  const completion = applied.value.completionById.get(completionId);
  if (completion?.shown !== true) return;
  const shown = dispatchMessage(completion.identity);
  if (shown === undefined) return;
  walk.messages.add(shown);
  walk.awaitingRow.messages.delete(shown);
}

const handled = grownFold<HandledWalk>(
  () => ({
    messages: new Set(),
    projections: new Map(),
    awaitingRow: undefined,
  }),
  (walk, entry) => {
    if (typeof entry !== "object" || entry === null) return;
    const type = stringField(entry, "type");
    if (type === "custom") {
      const legacy = stringField(customData(entry, HANDLED_ATTEMPT_ENTRY), "message_id");
      if (legacy !== undefined) walk.messages.add(legacy);
      for (const record of personRecords(entry)) applyRecord(walk, record);
      return;
    }
    const awaiting = walk.awaitingRow?.messages;
    if (awaiting === undefined || awaiting.size === 0) return;
    const tag = storedTag(type === "message" ? field(entry, "message") : entry);
    if (tag !== undefined && awaiting.delete(tag)) walk.messages.add(tag);
  }
);

/** The attempt that a handled-attempt entry records. */
export function handledRecord(
  entry: unknown
): { readonly messageId: string; readonly attempt: number } | undefined {
  const data = customData(entry, HANDLED_ATTEMPT_ENTRY);
  if (typeof data !== "object" || data === null) return undefined;
  if (!("message_id" in data) || typeof data.message_id !== "string") return undefined;
  if (!("attempt" in data) || typeof data.attempt !== "number") return undefined;
  return { attempt: data.attempt, messageId: data.message_id };
}

const attempts = grownFold(
  () => new Set<string>(),
  (keys, entry) => {
    const record = handledRecord(entry);
    if (record !== undefined) keys.add(handledAttemptKey(record.messageId, record.attempt));
  }
);

export function handledAttempts(entries: readonly unknown[]): Set<string> {
  return new Set(attempts(entries));
}

export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  return handled(entries).messages;
}

export type TypedInputOutcome =
  | UserInputResult
  | { readonly error: string }
  | { readonly hostVersion: string };

export function slashCommandFrom(text: string): string | undefined {
  return /^\/\S+/.exec(text)?.[0];
}

export function typedInputReply(text: string, outcome: TypedInputOutcome): string | undefined {
  const typed = slashCommandFrom(text);
  const command = typed ?? "This message";
  if ("error" in outcome) return `${command} was not run: ${outcome.error}`;
  if ("hostVersion" in outcome) {
    return typed === undefined
      ? undefined
      : `${typed} was not run: this session's agent, version ${outcome.hostVersion}, cannot run commands sent from Dispatch; nothing was sent.`;
  }
  if (outcome.handled === "withdrawn") return undefined;
  if (outcome.handled === "terminal-only") {
    return `${command} runs only in the session's own terminal; nothing was sent.`;
  }
  if (outcome.handled === "unavailable") {
    return `${command} was not run: this session's host cannot run typed input from Dispatch; nothing was sent.`;
  }
  return outcome.output?.trim() ? outcome.output : undefined;
}
