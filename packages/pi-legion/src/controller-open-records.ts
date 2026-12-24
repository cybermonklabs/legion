import type { RouteAnswer } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import {
  entryMessage,
  failedCalls,
  isHandoffPrompt,
  isPerRequestMessage,
  leadingText,
  messageKey,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { customData } from "@legion/pi-shared/custom-entry";
import { withinBudget } from "@legion/pi-shared/daemon-client";
import {
  DROPPED_KEYS_FORMAT,
  DROPPED_MESSAGE_KEYS_FORMAT,
  DROPPED_POSITIONS_FORMAT,
  type DroppedMessageKeys,
  type DroppedPositions,
  isDroppedKeys,
  isDroppedMessageKeys,
  isDroppedPositions,
  mayHaveDropped,
  mayHaveDroppedMessageKey,
  mayHaveDroppedPosition,
  NO_DROPPED_MESSAGE_KEYS,
  withDropped,
  withDroppedMessageKeys,
  withDroppedPositions,
} from "@legion/pi-shared/dropped-keys";
import type { HistoryFence, SessionReducer } from "@legion/pi-shared/pi-types";

export const REQUEST_LABEL = "person-request";

export const REREAD_ENTRY = "legion-controller-records-reread";

export const REREAD_MARKER = "Legion runtime: your job and your open records";

export const REREAD_DEADLINE_MS = 8_000;

export const FIRST_READ_LOOKBACK_MS = 24 * 60 * 60 * 1_000;

export const SUMMARY_LIMIT = 500;

export const EVENT_PAGE = 200;

export interface RecordsClient {
  readRoute(path: string): Promise<RouteAnswer>;
}

export interface OpenAsk {
  readonly id: string;
  readonly question: string;
}

export interface OpenRecord {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly asks: readonly OpenAsk[] | { readonly failed: string };
  readonly history?: { readonly failed: string };
}

export type ClosedRecord =
  | {
      readonly kind: "issue";
      readonly key: string;
      readonly title: string;
      readonly closedAt: string;
      readonly outcome: string | undefined | { readonly failed: string };
      readonly history?: { readonly failed: string };
    }
  | {
      readonly kind: "label";
      readonly key: string;
      readonly title: string;
      readonly at: string | undefined;
      readonly outcome: string | undefined | typeof OUTCOME_UNREAD | { readonly failed: string };
    }
  | {
      readonly kind: "ask";
      readonly issue: string;
      readonly id: string;
      readonly question: string;
      readonly state: string;
      readonly at: string;
      readonly outcome: string;
    };

export type RecordsRead =
  | {
      readonly kind: "read";
      readonly at: string;
      readonly since: string;
      readonly open: readonly OpenRecord[];
      readonly closed: readonly ClosedRecord[];
    }
  | { readonly kind: "failed"; readonly reason: string };

type Row = Readonly<Record<string, unknown>>;

function text(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function row(value: unknown): Row | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Row)
    : undefined;
}

function summary(words: string): string {
  const line = words.trim().replace(/\s+/g, " ");
  return line.length <= SUMMARY_LIMIT ? line : `${line.slice(0, SUMMARY_LIMIT)}… [cut]`;
}

async function readJSON(client: RecordsClient, path: string): Promise<unknown> {
  const answer = await client.readRoute(path);
  if ("payload" in answer) return answer.payload;
  throw new Error(`Dispatch answered GET ${path} with ${answer.type ?? "bytes"}, not JSON`);
}

function rowsOf(answer: unknown, path: string): Row[] {
  if (!Array.isArray(answer)) throw new Error(`Dispatch answered GET ${path} with no list`);
  return answer.map((value) => {
    const each = row(value);
    if (each === undefined)
      throw new Error(`Dispatch answered GET ${path} with a row that is no object`);
    return each;
  });
}

interface LabelledIssue {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly closedAt: string;
  readonly lastSeq: number | undefined;
}

async function labelledIssues(
  client: RecordsClient,
  project: string,
  filter: string
): Promise<LabelledIssue[]> {
  const path = `/api/v1/issues?project=${encodeURIComponent(project)}&label=${encodeURIComponent(REQUEST_LABEL)}&${filter}`;
  return rowsOf(await readJSON(client, path), path).map((issue) => {
    const key = text(issue.key);
    if (key === "")
      throw new Error(`Dispatch answered GET ${path} with an issue that names no key`);
    return {
      key,
      title: text(issue.title),
      status: text(issue.status),
      closedAt: text(issue.closed_at),
      lastSeq: Number.isSafeInteger(issue.last_seq) ? (issue.last_seq as number) : undefined,
    };
  });
}

function askOutcome(ask: Row): string {
  const answer = row(ask.answer);
  if (answer !== undefined) {
    const selected = Array.isArray(answer.selected)
      ? answer.selected.map(text).filter(Boolean)
      : [];
    return summary([selected.join(", "), text(answer.text)].filter(Boolean).join("; "));
  }
  return summary(text(row(ask.resolution)?.reason));
}

async function issueAsks(
  client: RecordsClient,
  key: string,
  since: number
): Promise<{ readonly open: OpenAsk[]; readonly closed: ClosedRecord[] }> {
  const path = `/api/v1/issues/${encodeURIComponent(key)}/asks`;
  const open: OpenAsk[] = [];
  const closed: ClosedRecord[] = [];
  for (const ask of rowsOf(await readJSON(client, path), path)) {
    const id = text(ask.id);
    const question = summary(text(ask.question));
    const state = text(ask.state);
    if (state === "open") {
      open.push({ id, question });
      continue;
    }
    const at = text(row(ask.answer)?.at) || text(row(ask.resolution)?.at);
    if (at === "" || Date.parse(at) < since) continue;
    closed.push({
      kind: "ask",
      issue: key,
      id,
      question,
      state: state === "answered" ? state : text(row(ask.resolution)?.kind) || state,
      at,
      outcome: askOutcome(ask),
    });
  }
  return { open, closed };
}

async function closingMessage(
  client: RecordsClient,
  key: string,
  closedAt: string
): Promise<string | undefined> {
  const path = `/api/v1/issues/${encodeURIComponent(key)}/messages`;
  const closed = Date.parse(closedAt);
  let last: { readonly at: number; readonly body: string } | undefined;
  for (const thread of rowsOf(await readJSON(client, path), path)) {
    const message = row(thread.message);
    if (message === undefined || message.deleted_at != null) continue;
    const at = Date.parse(text(message.created_at));
    if (Number.isNaN(at) || at > closed || (last !== undefined && at < last.at)) continue;
    last = { at, body: text(message.body) };
  }
  return last === undefined ? undefined : summary(last.body);
}

interface Written {
  readonly id: string;
  body: string;
}

function lacksLabel(event: Row): boolean | undefined {
  const labels = row(event.payload)?.labels;
  if (!text(event.type).startsWith("issue.") || !Array.isArray(labels)) return undefined;
  return !labels.includes(REQUEST_LABEL);
}

export const OUTCOME_UNREAD = { unread: true } as const;

async function labelRemovals(
  client: RecordsClient,
  key: string,
  after: number
): Promise<
  { readonly at: string; readonly outcome: string | undefined | typeof OUTCOME_UNREAD }[]
> {
  const removals: {
    readonly at: string;
    readonly outcome: string | undefined | typeof OUTCOME_UNREAD;
  }[] = [];
  let written: Written[] = [];
  let held = true;
  for (let from = after; ; ) {
    const path = `/api/v1/issues/${encodeURIComponent(key)}/events?after=${from}&limit=${EVENT_PAGE}`;
    const events = rowsOf(await readJSON(client, path), path);
    for (const event of events) {
      const payload = row(event.payload);
      const kind = /^(comment|message)\.(created|edited|deleted)$/.exec(text(event.type))?.[2];
      if (kind !== undefined) {
        const id = text(payload?.id);
        const body = text(payload?.body);
        const index = written.findIndex((entry) => entry.id === id);
        if (kind === "created" && held && body.trim() !== "") written.push({ id, body });
        else if (kind === "edited" && index >= 0) written[index].body = body;
        else if (kind === "deleted" && index >= 0) written.splice(index, 1);
        continue;
      }
      const lacks = lacksLabel(event);
      if (lacks === undefined) continue;
      if (held && lacks) {
        const outcome = written.at(-1)?.body;
        removals.push({
          at: text(event.created_at),
          outcome:
            outcome !== undefined
              ? summary(outcome)
              : removals.length === 0
                ? OUTCOME_UNREAD
                : undefined,
        });
      }
      if (held === lacks) written = [];
      held = !lacks;
    }
    const last = events.at(-1)?.seq;
    if (events.length < EVENT_PAGE || !Number.isSafeInteger(last)) return removals;
    from = last as number;
  }
}

async function settled<T>(work: Promise<T>): Promise<T | { readonly failed: string }> {
  try {
    return await work;
  } catch (error) {
    return { failed: messageFor(error) };
  }
}

function failedRead(value: unknown): value is { readonly failed: string } {
  return typeof value === "object" && value !== null && "failed" in value;
}

async function readRecords(
  client: RecordsClient,
  project: string,
  since: string
): Promise<{ readonly open: OpenRecord[]; readonly closed: ClosedRecord[] }> {
  const [openIssues, closedIssues, openThen] = await Promise.all([
    labelledIssues(client, project, "open=true"),
    labelledIssues(client, project, `closed_since=${encodeURIComponent(since)}`),
    labelledIssues(client, project, `open=true&as_of=${encodeURIComponent(since)}`),
  ]);
  const openNow = new Set(openIssues.map(({ key }) => key));
  const closedNow = new Set(closedIssues.map(({ key }) => key));
  const from = Date.parse(since);
  const [opened, closedIssueRecords, histories] = await Promise.all([
    Promise.all(
      openIssues.map(async ({ key, title, status }) => ({
        record: { key, title, status },
        asks: await settled(issueAsks(client, key, from)),
      }))
    ),
    Promise.all(
      closedIssues.map(
        async ({ key, title, closedAt }): Promise<ClosedRecord> => ({
          kind: "issue",
          key,
          title,
          closedAt,
          outcome: await settled(closingMessage(client, key, closedAt)),
        })
      )
    ),
    Promise.all(
      openThen.map(async ({ key, title, lastSeq }) => ({
        key,
        title,
        removals: await settled(
          lastSeq === undefined
            ? Promise.reject(new Error(`Dispatch's list at ${since} named no last_seq for ${key}`))
            : labelRemovals(client, key, lastSeq)
        ),
      }))
    ),
  ]);
  const unreadHistory = new Map<string, { readonly failed: string }>();
  const labelRecords: ClosedRecord[] = [];
  for (const { key, title, removals } of histories) {
    const unlabelled = !openNow.has(key) && !closedNow.has(key);
    if (failedRead(removals)) {
      if (unlabelled) {
        labelRecords.push({ kind: "label", key, title, at: undefined, outcome: removals });
      } else unreadHistory.set(key, removals);
      continue;
    }
    for (const removal of removals) labelRecords.push({ kind: "label", key, title, ...removal });
    if (removals.length === 0 && unlabelled) {
      labelRecords.push({ kind: "label", key, title, at: undefined, outcome: undefined });
    }
  }
  const open: OpenRecord[] = [];
  const closed: ClosedRecord[] = [
    ...closedIssueRecords.map((record) => {
      const history = record.kind === "issue" ? unreadHistory.get(record.key) : undefined;
      return history === undefined ? record : { ...record, history };
    }),
    ...labelRecords,
  ];
  for (const { record, asks } of opened) {
    const history = unreadHistory.get(record.key);
    const withHistory = history === undefined ? record : { ...record, history };
    if (failedRead(asks)) {
      open.push({ ...withHistory, asks });
      continue;
    }
    open.push({ ...withHistory, asks: asks.open });
    closed.push(...asks.closed);
  }
  return { open, closed };
}

export async function readOpenRecords(
  client: RecordsClient,
  project: string,
  since: string,
  options: { readonly now?: () => number; readonly deadlineMs?: number } = {}
): Promise<RecordsRead> {
  const deadlineMs = options.deadlineMs ?? REREAD_DEADLINE_MS;
  const at = new Date((options.now ?? Date.now)()).toISOString();
  try {
    return await withinBudget(
      readRecords(client, project, since).then(
        (read): RecordsRead => ({ kind: "read", at, since, ...read })
      ),
      deadlineMs,
      (): RecordsRead => ({
        kind: "failed",
        reason: `Dispatch did not answer within ${deadlineMs} ms`,
      })
    );
  } catch (error) {
    return { kind: "failed", reason: messageFor(error) };
  }
}

function openLines(project: string, open: readonly OpenRecord[]): string[] {
  const lines = [
    `Open records: each open issue of project ${project} with the label \`${REQUEST_LABEL}\`, and each open ask on it.`,
  ];
  if (open.length === 0) return [...lines, "- None is open."];
  for (const record of open) {
    lines.push(`- dispatch://${record.key} · ${record.status} · ${record.title}`);
    if (record.history !== undefined) {
      lines.push(
        `  - Its events since the last read could not be read, so a record it closed in between may be missing here: ${record.history.failed}. Read them with \`dispatch read --issue ${record.key} --all-events\`.`
      );
    }
    if (failedRead(record.asks)) {
      lines.push(
        `  - Its asks could not be read: ${record.asks.failed}. Read them with \`dispatch read --issue ${record.key}\`.`
      );
      continue;
    }
    for (const ask of record.asks) {
      lines.push(`  - Open ask dispatch://${record.key}/ask/${ask.id}: ${ask.question}`);
    }
  }
  return lines;
}

function closedLine(record: ClosedRecord): string {
  if (record.kind === "ask") {
    return `- dispatch://${record.issue}/ask/${record.id} · ${record.question}: ${record.state} at ${record.at}. Outcome: ${record.outcome || "no words"}.`;
  }
  const read = `Read it with \`dispatch read --issue ${record.key}\`.`;
  if (record.kind === "label") {
    const taken = `- dispatch://${record.key} · ${record.title}: the label \`${REQUEST_LABEL}\` came off`;
    if (failedRead(record.outcome)) {
      return `${taken}. Its outcome could not be read: ${record.outcome.failed}. ${read}`;
    }
    if (record.at === undefined) {
      return `${taken}, and no event of the issue since the last read shows when. ${read}`;
    }
    if (record.outcome === OUTCOME_UNREAD) {
      return `${taken} at ${record.at}. Its outcome was not read: nothing was posted on it between the last read and then. ${read}`;
    }
    if (record.outcome === undefined) {
      return `${taken} at ${record.at}. The issue holds no comment or message from while the label was on.`;
    }
    return `${taken} at ${record.at}. Outcome: ${record.outcome}`;
  }
  const head = `- dispatch://${record.key} · ${record.title}: closed at ${record.closedAt}.`;
  const history =
    record.history === undefined
      ? ""
      : ` Its events since the last read could not be read, so a record it closed before then may be missing here: ${record.history.failed}.`;
  if (record.outcome === undefined)
    return `${head} The issue holds no message from before its close.${history}`;
  if (failedRead(record.outcome)) {
    return `${head} Its outcome could not be read: ${record.outcome.failed}.${history} ${read}`;
  }
  return `${head} Outcome: ${record.outcome}${history}`;
}

export function rereadText(project: string, read: RecordsRead): string {
  const job = [
    "Your job is the controller part of your system prompt. Start each turn from the ranked work and these open records.",
  ];
  const repeat =
    "The runtime gives you this message after each compaction and each restart. It replaces each earlier copy in this conversation.";
  if (read.kind === "failed") {
    return [
      `${REREAD_MARKER}. ${repeat}`,
      "",
      ...job,
      "",
      `Your open records could not be read from Dispatch: ${read.reason}. A failed read is not an empty list. Read them with \`dispatch issues --project ${project} --label ${REQUEST_LABEL}\` before you act on a request.`,
    ].join("\n");
  }
  return [
    `${REREAD_MARKER}, as the runtime read them from Dispatch at ${read.at}. ${repeat}`,
    "",
    ...job,
    "",
    ...openLines(project, read.open),
    "",
    `Records closed since ${read.since}:`,
    ...(read.closed.length === 0 ? ["- None."] : read.closed.map(closedLine)),
  ].join("\n");
}

interface Reread {
  readonly after: string;
  readonly text: string;
  readonly readAt?: string;
}

function isReread(data: unknown): data is Reread {
  return (
    typeof data === "object" &&
    data !== null &&
    "after" in data &&
    typeof data.after === "string" &&
    "text" in data &&
    typeof data.text === "string" &&
    data.text.startsWith(REREAD_MARKER) &&
    (!("readAt" in data) || data.readAt === undefined || typeof data.readAt === "string")
  );
}

interface MessagePosition {
  readonly role?: unknown;
  readonly timestamp?: unknown;
  readonly failed: boolean;
  readonly call: string;
}

interface ControllerRecordsState {
  messages: MessagePosition[];
  records: Reread[];
  failedCalls: string[];
  readAt: string | null;
  cursorDropped: boolean;
  uncertainPositions: boolean;
  droppedPositions: DroppedPositions[];
  droppedAnchors: DroppedMessageKeys;
  droppedCalls: string;
}

export interface ControllerRecordsHistory {
  readonly before: boolean;
  readonly records: readonly Reread[];
  readonly readAt?: string;
}

export function controllerRecordsReducer(
  fence: HistoryFence
): SessionReducer<ControllerRecordsState, ControllerRecordsHistory, readonly unknown[]> {
  return {
    id: "pi-legion.controller-records",
    version: 3,
    scope: "path",
    retains: `no message position, re-read record or failed call; of the dropped positions, ${DROPPED_POSITIONS_FORMAT}, or a fence for a position value JSON does not keep; of the dropped re-read records' anchors, ${DROPPED_MESSAGE_KEYS_FORMAT}; ${DROPPED_KEYS_FORMAT} of the dropped failed calls; the newest successful cursor up to 256 JSON bytes or a fence`,
    init: () => ({
      messages: [],
      records: [],
      failedCalls: [],
      readAt: null,
      cursorDropped: false,
      uncertainPositions: false,
      droppedPositions: [],
      droppedAnchors: NO_DROPPED_MESSAGE_KEYS,
      droppedCalls: "",
    }),
    step(state, entry) {
      const message = entryMessage(entry);
      if (message !== undefined) {
        for (const call of failedCalls(message)) {
          if (!state.failedCalls.includes(call)) state.failedCalls.push(call);
        }
        state.messages.push({
          role: message.role,
          timestamp: message.timestamp,
          failed:
            message.role === "assistant" &&
            (message.stopReason === "error" || message.stopReason === "aborted"),
          call: String(message.toolCallId),
        });
      }
      const record = customData(entry, REREAD_ENTRY);
      if (!isReread(record)) return;
      state.records.push({
        after: record.after,
        text: record.text,
        ...(record.readAt === undefined ? {} : { readAt: record.readAt }),
      });
      if (record.readAt !== undefined) {
        state.readAt = record.readAt;
        state.cursorDropped = false;
      }
    },
    bound(state) {
      const positions = state.uncertainPositions
        ? undefined
        : withDroppedPositions(state.droppedPositions, state.messages);
      const cursorDropped =
        state.cursorDropped || Buffer.byteLength(JSON.stringify(state.readAt), "utf8") > 256;
      return {
        messages: [],
        records: [],
        failedCalls: [],
        readAt: cursorDropped ? null : state.readAt,
        cursorDropped,
        uncertainPositions: positions === undefined,
        droppedPositions: positions ?? [],
        droppedAnchors: withDroppedMessageKeys(
          state.droppedAnchors,
          state.records.map((record) => record.after)
        ),
        droppedCalls: withDropped(state.droppedCalls, state.failedCalls),
      };
    },
    read(state, _now, messages) {
      const last = messages.at(-1);
      if (typeof last === "object" && last !== null && "role" in last && "timestamp" in last) {
        if (state.uncertainPositions)
          throw fence("read pi-legion.controller-records (a position not preserved by JSON)");
        const found = state.messages.findLastIndex(
          (message) => message.role === last.role && message.timestamp === last.timestamp
        );
        if (found === -1) {
          if (mayHaveDroppedPosition(state.droppedPositions, last.role, last.timestamp))
            throw fence("read pi-legion.controller-records (a request position before the cut)");
        } else {
          let uncertain = false;
          for (let index = found + 1; index < state.messages.length; index++) {
            const message = state.messages[index];
            if (message === undefined || message.failed) continue;
            if (message.role === "toolResult") {
              if (state.failedCalls.includes(message.call)) continue;
              if (mayHaveDropped(state.droppedCalls, message.call)) {
                uncertain = true;
                continue;
              }
            }
            return { before: true, records: [] };
          }
          if (uncertain) throw fence("read pi-legion.controller-records (a dropped failed call)");
        }
      }
      const anchors = new Set<string>();
      for (const message of messages) {
        if (isPerRequestMessage(message)) continue;
        const key = messageKey(message);
        if (mayHaveDroppedMessageKey(state.droppedAnchors, key))
          throw fence("read pi-legion.controller-records (a re-read anchor before the cut)");
        anchors.add(key);
      }
      if (state.cursorDropped)
        throw fence("read pi-legion.controller-records (a dropped closed-record cursor)");
      return {
        before: false,
        records: state.records.filter((record) => anchors.has(record.after)),
        ...(state.readAt === null ? {} : { readAt: state.readAt }),
      };
    },
    validate: (state): state is ControllerRecordsState => {
      const value = row(state);
      return (
        value !== undefined &&
        Array.isArray(value.messages) &&
        value.messages.every((message: unknown) => {
          const position = row(message);
          return (
            position !== undefined &&
            typeof position.failed === "boolean" &&
            typeof position.call === "string"
          );
        }) &&
        Array.isArray(value.records) &&
        value.records.every(isReread) &&
        Array.isArray(value.failedCalls) &&
        value.failedCalls.every((call: unknown) => typeof call === "string") &&
        (value.readAt === null || typeof value.readAt === "string") &&
        typeof value.cursorDropped === "boolean" &&
        typeof value.uncertainPositions === "boolean" &&
        isDroppedPositions(value.droppedPositions) &&
        isDroppedMessageKeys(value.droppedAnchors) &&
        isDroppedKeys(value.droppedCalls)
      );
    },
  };
}

export interface RereadRequest {
  readonly messages: readonly unknown[];
  readonly history: () =>
    | ControllerRecordsHistory
    | undefined
    | Promise<ControllerRecordsHistory | undefined>;
  readonly compacting: boolean;
  readonly read: (since: string) => Promise<RecordsRead>;
  readonly record: (customType: string, data: unknown) => void;
  readonly project: string;
  readonly now: () => number;
}

export interface RereadMemory {
  text: string | undefined;
  due: boolean;
  readAt: string | undefined;
  mainCompacting?: boolean;
}

function anchorOf(messages: readonly unknown[]): unknown {
  return messages.findLast((message) => !isPerRequestMessage(message)) ?? messages.at(-1);
}

function withRereadsSent(
  messages: readonly unknown[],
  recorded: readonly Reread[]
): { rebuilt: unknown[]; present: Reread[] } {
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) {
    if (!isPerRequestMessage(message)) lastAt.set(messageKey(message), index);
  }
  const after = new Map<number, Reread[]>();
  const present: Reread[] = [];
  for (const reread of recorded) {
    let index = lastAt.get(reread.after);
    if (index === undefined) continue;
    while (index + 1 < messages.length && isPerRequestMessage(messages[index + 1])) index += 1;
    present.push(reread);
    after.set(index, [...(after.get(index) ?? []), reread]);
  }
  const rebuilt: unknown[] = [];
  for (const [index, message] of messages.entries()) {
    rebuilt.push(message);
    for (const reread of after.get(index) ?? []) rebuilt.push(userTextMessage(reread.text));
  }
  return { rebuilt, present };
}

export async function rereadRecords(
  request: RereadRequest,
  memory: RereadMemory
): Promise<unknown[] | undefined> {
  const { messages } = request;
  const own =
    sideTurnStart(messages) ?? (isHandoffPrompt(messages) ? messages.length - 1 : undefined);
  if (own !== undefined) {
    if (memory.mainCompacting === true) return undefined;
    const reading = request.history();
    const history = reading instanceof Promise ? await reading : reading;
    const sent = withRereadsSent(messages.slice(0, own), history?.records ?? []);
    return sent.present.length === 0 ? undefined : [...sent.rebuilt, ...messages.slice(own)];
  }
  if (leadingText(messages.at(-1), "user")?.startsWith(REREAD_MARKER) === true) {
    memory.mainCompacting = request.compacting;
    return undefined;
  }
  const reading = request.history();
  const history = reading instanceof Promise ? await reading : reading;
  if (history === undefined || history.before) return undefined;
  memory.mainCompacting = request.compacting;
  if (request.compacting) return undefined;
  const { rebuilt, present } = withRereadsSent(messages, history.records);
  let text = memory.text;
  if (memory.due || text === undefined || present.length === 0) {
    const since =
      memory.readAt ??
      history.readAt ??
      new Date(request.now() - FIRST_READ_LOOKBACK_MS).toISOString();
    const read = await request.read(since);
    text = rereadText(request.project, read);
    memory.text = text;
    memory.due = read.kind === "failed";
    if (read.kind === "read") memory.readAt = read.at;
  }
  if (present.at(-1)?.text === text) return rebuilt;
  request.record(REREAD_ENTRY, {
    after: messageKey(anchorOf(messages)),
    text,
    ...(memory.readAt === undefined ? {} : { readAt: memory.readAt }),
  } satisfies Reread);
  return [...rebuilt, userTextMessage(text)];
}
