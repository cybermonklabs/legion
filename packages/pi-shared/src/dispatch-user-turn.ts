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

export const SHOWN_BEFORE_UPDATE_REFUSAL =
  "This message reached the agent's session before its plugin was updated, so it was not shown again. If the agent did not act on it, or you want it to act once more, send the words as a new message.";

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

function personRecords(entry: object): readonly HostRecord[] {
  return (hostRecordsFromEntry(entry) ?? []).flatMap((stored) => {
    const person = field(field(field(stored, "payload"), "identity"), "person");
    if (person === undefined && stringField(stored, "kind") !== "display-confirmed") return [];
    const decoded = decodeHostRecord(stored);
    return decoded.kind === "found" && decoded.value.record !== undefined
      ? [decoded.value.record]
      : [];
  });
}

function dispatchPost({ source, person }: HandledIdentity): HandledIdentity["person"] {
  return source === "dispatch" && isTargetedPost(person) ? person : undefined;
}

interface AwaitedRows {
  readonly binding: Binding;
  readonly attempts: Map<string, { readonly message: string; from: number }>;
  readonly rows: object[];
}

interface HandledWalk {
  readonly messages: Set<string>;
  readonly projections: Map<string, RecordProjection>;
  awaited: AwaitedRows | undefined;
}

function dropAttempts({ attempts }: AwaitedRows, message: string): void {
  for (const [key, attempt] of attempts) if (attempt.message === message) attempts.delete(key);
}

function readAwaitedRows({ awaited, messages }: HandledWalk): void {
  if (awaited === undefined) return;
  const { attempts, rows } = awaited;
  for (const [index, row] of rows.entries()) {
    const open = [...attempts.values()].filter(({ from }) => from <= index);
    if (open.length === 0) continue;
    const tag = storedTag(row);
    const found = open.find(({ message }) => message === tag)?.message;
    if (found === undefined) continue;
    messages.add(found);
    dropAttempts(awaited, found);
  }
  rows.length = 0;
  for (const attempt of attempts.values()) attempt.from = 0;
}

function applyRecord(walk: HandledWalk, record: HostRecord): void {
  const binding: Binding = { sessionId: record.sessionId, journalId: record.journalId };
  const key = JSON.stringify([binding.sessionId, binding.journalId]);
  const projection = walk.projections.get(key) ?? createRecordProjection(binding);
  walk.projections.set(key, projection);
  const prepared = projection.prepare([record]);
  const applied = prepared.kind === "found" ? prepared.value.commit() : prepared;
  if (applied.kind !== "found") return;

  let { awaited } = walk;
  if (awaited === undefined || !sameBinding(awaited.binding, binding)) {
    readAwaitedRows(walk);
    awaited = { binding, attempts: new Map(), rows: [] };
    walk.awaited = awaited;
  }
  if (record.kind === "acceptance-attempt") {
    const accepted = dispatchPost(record.payload.identity);
    if (accepted === undefined || walk.messages.has(accepted.id)) return;
    const attempt = handledAttemptKey(accepted.id, accepted.attempt);
    if (awaited.attempts.has(attempt)) return;
    awaited.attempts.set(attempt, { message: accepted.id, from: awaited.rows.length });
    return;
  }
  let completionId: string;
  if (record.kind === "completion") completionId = record.id;
  else if (record.kind === "display-confirmed") completionId = record.payload.completionId;
  else return;
  const completion = applied.value.completionById.get(completionId);
  const ended = completion === undefined ? undefined : dispatchPost(completion.identity);
  if (completion === undefined || ended === undefined) return;
  if (completion.shown === true) {
    walk.messages.add(ended.id);
    dropAttempts(awaited, ended.id);
  } else if (completion.shown === false && completion.outcome.kind !== "stop-not-known") {
    awaited.attempts.delete(handledAttemptKey(ended.id, ended.attempt));
  }
  if (awaited.attempts.size === 0) awaited.rows.length = 0;
}

const handled = grownFold<HandledWalk>(
  () => ({
    messages: new Set(),
    projections: new Map(),
    awaited: undefined,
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
    if (walk.awaited === undefined || walk.awaited.attempts.size === 0) return;
    const holder = type === "message" ? field(entry, "message") : entry;
    if (typeof holder === "object" && holder !== null && "tag" in holder) {
      walk.awaited.rows.push(holder);
    }
  }
);

/**
 * Oh My Pi parses an older message's whole stored record for its tag, so a row is read only for an
 * accepted message that has no end.
 */
export function handledMessages(entries: readonly unknown[]): ReadonlySet<string> {
  const walk = handled(entries);
  readAwaitedRows(walk);
  return walk.messages;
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
