import type { RouteAnswer } from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import {
  branchPosition,
  isHandoffPrompt,
  isPerRequestMessage,
  leadingText,
  messageKey,
  sideTurnStart,
  userTextMessage,
} from "@legion/pi-shared/context-request";
import { withinBudget } from "@legion/pi-shared/daemon-client";
import { grownWalk } from "@legion/pi-shared/grown-fold";
import { readOnce } from "@legion/pi-shared/read-once";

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
  const issue = `/api/v1/issues/${encodeURIComponent(key)}`;
  const comments = `${issue}/comments`;
  const messages = `${issue}/messages`;
  const [written, threads] = await Promise.all([
    readJSON(client, comments),
    readJSON(client, messages),
  ]);
  const posts = [
    ...rowsOf(written, comments).filter(
      (comment) => comment.anchor == null && comment.ask_id == null && comment.artifact_id == null
    ),
    ...rowsOf(threads, messages).map((thread) => row(thread.message)),
  ];
  const closed = Date.parse(closedAt);
  let last: { readonly at: number; readonly body: string } | undefined;
  for (const post of posts) {
    if (post === undefined || post.deleted_at != null) continue;
    const body = text(post.body);
    if (body.trim() === "") continue;
    const at = Date.parse(text(post.created_at));
    if (Number.isNaN(at) || at > closed || (last !== undefined && at < last.at)) continue;
    last = { at, body };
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
    return `${head} The issue holds no comment or message from before its close.${history}`;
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

const rereadOnce = readOnce((entry) => {
  const data: unknown = Reflect.get(entry, "data");
  return isReread(data) ? data : undefined;
});

const rereadsOf = grownWalk((entry) =>
  typeof entry === "object" &&
  entry !== null &&
  "type" in entry &&
  entry.type === "custom" &&
  "customType" in entry &&
  entry.customType === REREAD_ENTRY
    ? rereadOnce(entry)
    : undefined
);

export interface RereadRequest {
  readonly messages: readonly unknown[];
  readonly branch: readonly unknown[];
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
  branch: readonly unknown[]
): { rebuilt: unknown[]; present: Reread[]; recorded: readonly Reread[] } {
  const lastAt = new Map<string, number>();
  for (const [index, message] of messages.entries()) {
    if (!isPerRequestMessage(message)) lastAt.set(messageKey(message), index);
  }
  const recorded = rereadsOf(branch);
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
  return { rebuilt, present, recorded };
}

export async function rereadRecords(
  request: RereadRequest,
  memory: RereadMemory
): Promise<unknown[] | undefined> {
  const { messages, branch } = request;
  const own =
    sideTurnStart(messages) ?? (isHandoffPrompt(messages) ? messages.length - 1 : undefined);
  if (own !== undefined) {
    if (memory.mainCompacting === true) return undefined;
    const sent = withRereadsSent(messages.slice(0, own), branch);
    return sent.present.length === 0 ? undefined : [...sent.rebuilt, ...messages.slice(own)];
  }
  if (branchPosition(messages, branch).at === "before") return undefined;
  memory.mainCompacting = request.compacting;
  if (request.compacting) return undefined;
  if (leadingText(messages.at(-1), "user")?.startsWith(REREAD_MARKER) === true) return undefined;
  const { rebuilt, present, recorded } = withRereadsSent(messages, branch);
  let text = memory.text;
  if (memory.due || text === undefined || present.length === 0) {
    const since =
      memory.readAt ??
      recorded.findLast((reread) => reread.readAt !== undefined)?.readAt ??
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
