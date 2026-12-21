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
import { customEntryData } from "@legion/pi-shared/custom-entry";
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

/**
 * The controller's re-read: after each compaction and each restart, the first model request of
 * the controller's main loop carries its job and its open records, read from Dispatch again.
 *
 * Each request of a person becomes an open Dispatch record before the controller starts work on
 * it, on one issue of the controller's project: an issue filed for new work, or the existing issue
 * the request is about (the controller's role text, "Workflow" step 2). The controller puts the
 * label `REQUEST_LABEL` on that issue, and closes the record by closing an issue filed for it or
 * by taking the label off an existing issue. Those records are the list that outlives each
 * session: this module keeps no list of its own, writes nothing to Dispatch, and reads the records
 * afresh at each re-read.
 *
 * How it finds them, and why. Dispatch's issue list filters by project and label on the server
 * (`GET /api/v1/issues?project=&label=&open=true`, and `&closed_since=` for the issues closed since
 * the last read). A label is part of the record, whichever session wrote it, so a new session of
 * the controller, which `fresh_session` starts under a new id, finds every record that its earlier
 * sessions made. A read scoped to a session (`GET /api/v1/asks/open?author_session=`) would find
 * the current session's alone, and a filter on an issue's author would have to list every open
 * issue of the project, thousands for some, since the issue list takes no author. Each labelled
 * issue's own asks (`GET /api/v1/issues/{key}/asks`) give its open asks and the asks answered or
 * resolved since the last read, and a closed issue's messages (`GET /api/v1/issues/{key}/messages`)
 * give its outcome: `dispatch issue-update --status done --reason` posts the reason as the issue's
 * last message before it closes. The same list read at the last read's time (`&as_of=`) gives the
 * issues that held the label then. Each one's events after its `last_seq` at that time (`GET
 * /api/v1/issues/{key}/events?after=`) give each time the label came off since, whether the issue
 * holds it again now or not: an issue event whose labels lack `REQUEST_LABEL` while the issue held
 * it. Each such record's outcome is the last comment or message written while the label was on and
 * after the last read, as it stood when the label came off; what was written before the last read
 * is not read, so a first record with nothing written since says that its outcome was not read. A
 * label put on after the last read and taken off before this one is in no list, so no re-read
 * names that record. A task in a labelled issue's plan is the controller's to read in that plan.
 * Each of these reads exists, so the re-read needs no change to Dispatch.
 *
 * The message is placed the way pi-envoy places people's answers (`withSessionAnswers`): it goes
 * after the request's last message and is recorded in the session (`REREAD_ENTRY`) with that
 * message's key, so every later request rebuilds it at the same place with the same bytes. A
 * compaction summarizes the message its record names, so the first request after it holds none
 * and reads the records again: the re-read is read from the history the request carries, never
 * from a compaction callback, which the host can run after that request. A process that starts,
 * whether it resumes the session or starts a new one, reads them again at its first request.
 */

/** The label the controller puts on each issue that holds a person's request. */
export const REQUEST_LABEL = "person-request";

/** The custom entry recording one re-read message a request carried: `{ after, text, readAt }`,
 *  `readAt` the time of the last read that answered, where one did. */
export const REREAD_ENTRY = "legion-controller-records-reread";

/** How the re-read message begins, which is what tells it apart in a request. */
export const REREAD_MARKER = "Legion runtime: your job and your open records";

/** How long one re-read's reads of Dispatch may take in all. */
export const REREAD_DEADLINE_MS = 8_000;

/** How far back a re-read looks for closed records when its session records no earlier read: a
 *  new session of the controller holds none of its predecessor's, and the daily view covers a day. */
export const FIRST_READ_LOOKBACK_MS = 24 * 60 * 60 * 1_000;

/** The most characters of one outcome or one question that a re-read carries; its link holds the
 *  rest. */
export const SUMMARY_LIMIT = 500;

/** How many of an issue's events one read of them asks for: the most Dispatch answers in one page
 *  of an issue's events. */
export const EVENT_PAGE = 200;

/** What the re-read needs of a Dispatch client: one read of a route, which the host's
 *  `DispatchClient` serves and a test drives with a plain object. */
export interface RecordsClient {
  readRoute(path: string): Promise<RouteAnswer>;
}

/** An open ask on a labelled issue. */
export interface OpenAsk {
  readonly id: string;
  readonly question: string;
}

/** An open issue with the label, its open asks or why they could not be read, and, where it held
 *  the label at the last read, why its events since then could not be read, where they could not:
 *  a record it closed in between is then unread. */
export interface OpenRecord {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly asks: readonly OpenAsk[] | { readonly failed: string };
  readonly history?: { readonly failed: string };
}

/** A record closed since the last read: a labelled issue closed, an issue taken off the label, or
 *  an ask on an open labelled issue. */
export type ClosedRecord =
  | {
      readonly kind: "issue";
      readonly key: string;
      readonly title: string;
      readonly closedAt: string;
      /** The issue's last message before its close, none, or why it could not be read. */
      readonly outcome: string | undefined | { readonly failed: string };
      /** Where it held the label at the last read, why its events since then could not be read,
       *  where they could not: a record it closed before its close is then unread. */
      readonly history?: { readonly failed: string };
    }
  | {
      readonly kind: "label";
      readonly key: string;
      readonly title: string;
      /** When the label came off, as the issue event that took it off gives it; undefined for an
       *  issue that no longer holds the label where no event read took it off. */
      readonly at: string | undefined;
      /** The last comment or message written while the issue held the label and after the last
       *  read, as it stood when the label came off (`labelRemovals`); `OUTCOME_UNREAD` where none
       *  was and the label went on before the last read; none; or why the issue's events could not
       *  be read. */
      readonly outcome: string | undefined | typeof OUTCOME_UNREAD | { readonly failed: string };
    }
  | {
      readonly kind: "ask";
      readonly issue: string;
      readonly id: string;
      readonly question: string;
      /** `answered`, or how it was resolved (`resolved`, `declined`). */
      readonly state: string;
      readonly at: string;
      readonly outcome: string;
    };

/** What one re-read of the records came to. A failed read is never a read of no records. */
export type RecordsRead =
  | {
      readonly kind: "read";
      /** When the read started: the next read looks for records closed since then. */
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

/** `words` on one line, cut at `SUMMARY_LIMIT` characters with a mark that says so. */
function summary(words: string): string {
  const line = words.trim().replace(/\s+/g, " ");
  return line.length <= SUMMARY_LIMIT ? line : `${line.slice(0, SUMMARY_LIMIT)}… [cut]`;
}

/** Dispatch's JSON answer to `GET path`; any other answer is a failed read. */
async function readJSON(client: RecordsClient, path: string): Promise<unknown> {
  const answer = await client.readRoute(path);
  if ("payload" in answer) return answer.payload;
  throw new Error(`Dispatch answered GET ${path} with ${answer.type ?? "bytes"}, not JSON`);
}

/** The rows of a list Dispatch answered for `path`; an answer that is no list fails the read. */
function rowsOf(answer: unknown, path: string): Row[] {
  if (!Array.isArray(answer)) throw new Error(`Dispatch answered GET ${path} with no list`);
  return answer.map((value) => {
    const each = row(value);
    if (each === undefined)
      throw new Error(`Dispatch answered GET ${path} with a row that is no object`);
    return each;
  });
}

/** An issue with the label, as Dispatch lists it: `closedAt` is "" while it is open, and `lastSeq`
 *  the sequence of its newest event as the list read it, undefined where the row names none. */
interface LabelledIssue {
  readonly key: string;
  readonly title: string;
  readonly status: string;
  readonly closedAt: string;
  readonly lastSeq: number | undefined;
}

/** The labelled issues of `project` that `filter` keeps, as Dispatch lists them. */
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

/** What a closed ask came to: the options chosen and the words of its answer, or its resolution. */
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

/** The asks on labelled issue `key`: the open ones, and the ones closed at or after `since`. */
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
    // When it closed: its answer's time, else its resolution's.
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

/** The last message closed issue `key` holds from before its close, `closedAt`: the reason that a
 *  close with `--reason` posts. Undefined when it holds none. */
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

/** A comment or a message an issue's events name: its id and its words as its newest event gives
 *  them. */
interface Written {
  readonly id: string;
  body: string;
}

/** Whether `event` is an issue event whose labels lack `REQUEST_LABEL`: undefined for an event
 *  that carries no labels. */
function lacksLabel(event: Row): boolean | undefined {
  const labels = row(event.payload)?.labels;
  if (!text(event.type).startsWith("issue.") || !Array.isArray(labels)) return undefined;
  return !labels.includes(REQUEST_LABEL);
}

/** A label record whose outcome no read event holds: nothing was posted on the issue between the
 *  last read and the label's removal, and what was posted before the last read is not read. */
export const OUTCOME_UNREAD = { unread: true } as const;

/** Each time the label came off issue `key` after event `after`, when the issue held the label at
 *  `after`: its events after `after` read page by page, an issue event whose labels lack
 *  `REQUEST_LABEL` while the issue held it one removal, and one whose labels hold it again the
 *  start of the next record. A record's outcome is the last comment or message written while the
 *  label was on and after `after`, as it stood at the removal; where none was, `OUTCOME_UNREAD` for
 *  the first record, whose label went on before `after`, and none for a later one. */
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
      // A removal fixes the record's outcome, and a later edit of what it held changes nothing.
      if (held === lacks) written = [];
      held = !lacks;
    }
    const last = events.at(-1)?.seq;
    if (events.length < EVENT_PAGE || !Number.isSafeInteger(last)) return removals;
    from = last as number;
  }
}

/** `work`'s value, or why it failed. */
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

/** The open and the closed records, read in two rounds: the three lists of labelled issues (open
 *  now, closed since `since`, and open at `since`), then each issue's asks, outcome or label
 *  history since `since`. A list that cannot be read fails the read; one issue's read that fails
 *  is named as such on that issue. */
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
    // Every issue that held the label at the last read: each time the label came off since is a
    // record closed, whether the issue holds the label again now or not.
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

/**
 * Reads the open records of `project` and the records closed at or after `since` (RFC 3339), in
 * `deadlineMs` at most. It never throws: a read that fails or outlasts the deadline is a failed
 * read with its reason, never a read of no records.
 */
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

/**
 * The re-read message's text for what a read of the records came to. A failed read names no time,
 * so a read that fails again in the same way gives the same text and adds no second message.
 */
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

/** One re-read message a request carried, as the session records it. */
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
  /** The positions, re-read records and failed calls met since the cut: a record keeps none. */
  messages: MessagePosition[];
  records: Reread[];
  failedCalls: string[];
  readAt: string | null;
  cursorDropped: boolean;
  /** A dropped position held a value JSON does not keep, or its roles passed their bound. */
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

/**
 * Only identities decide whether a conversion ends before the branch's last usable message. A
 * record keeps no position, re-read record or failed call: of the dropped positions it keeps each
 * role's timestamp span (`DroppedPositions`), of the dropped records their anchors' time span and
 * filter (`DroppedMessageKeys`), and of the failed calls a filter of their own. A request ends at
 * the branch's last message or one not yet written, both after the cut, and carries messages
 * from the cut on, so it reads the history only for a pre-cut message, a reused or stamp-0 key
 * among them. The stored state is under 24 KiB: two 10,924-byte base64 filters, 32 roles'
 * spans, a 256-byte cursor and fixed field overhead.
 */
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
      const record = customEntryData(entry, REREAD_ENTRY);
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

/** What one re-read needs from its host. */
export interface RereadRequest {
  /** The messages the request is about to carry. */
  readonly messages: readonly unknown[];
  /** The canonical reducer's answer, read on this request's session manager. */
  readonly history: () =>
    | ControllerRecordsHistory
    | undefined
    | Promise<ControllerRecordsHistory | undefined>;
  /** Whether the host is compacting the session now: its conversions carry nothing of this. */
  readonly compacting: boolean;
  /** The read of the records closed since `since` and the open ones (`readOpenRecords` with its
   *  client and project bound), run only when the request reads them again. */
  readonly read: (since: string) => Promise<RecordsRead>;
  /** Records a custom entry in the session (`pi.appendEntry`). */
  readonly record: (customType: string, data: unknown) => void;
  /** The project's Dispatch key. */
  readonly project: string;
  /** The time now, in ms since the epoch. */
  readonly now: () => number;
}

/** What the re-read keeps of one session between its requests. */
export interface RereadMemory {
  /** The text the last read gave, which a request that reads nothing compares with. */
  text: string | undefined;
  /** Whether the next request reads the records whatever the session holds: set at each process
   *  start and session change, and kept set by a read that failed. */
  due: boolean;
  /** When the last read that answered started, which the next read takes closed records since. */
  readAt: string | undefined;
  /** Whether the session's last main-loop request was made while the host compacted, and so
   *  carried no re-read: a side turn or the handoff after it carries none either. */
  mainCompacting?: boolean;
}

/** The last message of `messages` the session's branch holds, which a new re-read message is
 *  anchored to: a message another handler added for this request alone is rebuilt by that handler
 *  at a place of its own, so it anchors nothing. */
function anchorOf(messages: readonly unknown[]): unknown {
  return messages.findLast((message) => !isPerRequestMessage(message)) ?? messages.at(-1);
}

/**
 * `messages` with every re-read message of `recorded`, the records the branch holds, whose anchor
 * they hold rebuilt where it went (after its anchor and the messages other handlers added right
 * after it), with those records in branch order (`present`).
 */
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

/**
 * The messages one main-loop provider request of the controller carries: every re-read message the
 * branch records whose anchor the request holds, rebuilt where it went (`withRereadsSent`), and a
 * new one after the last message when the request holds none (the first request ever, or the first
 * after a compaction) or `memory.due` says so (the first request of a process or a session, or the
 * one after a read that failed). The read takes the records closed since the last read that
 * answered: this process's, else the one the branch records, else `FIRST_READ_LOOKBACK_MS` back.
 * Where the request ends, the re-reads the branch records and that cursor come from the
 * controller-records reducer (`request.history`), never from a walk of the branch.
 *
 * A side turn or the handoff goes out over the conversation the main loop sent: it carries the
 * re-read messages that conversation holds, where they went, before its own messages (a side turn's
 * notice, history and prompt, or the handoff prompt). It finds them through the same reducer read,
 * reads no records from Dispatch and records nothing. Without them it would change bytes from the
 * first of them on, and the provider would write the whole conversation after it to its cache
 * again. It repeats the main loop's last request, so it carries none after a main-loop request
 * made while the host compacted, and carries them while a compaction that started after that
 * request runs, as during Oh My Pi's handoff.
 *
 * Undefined when the request carries no re-read message, and for a conversion up to a compaction's
 * cut and any main-loop request while the host compacts.
 */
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
  // A copy of the message the request already carries, as another handler left it, is not added
  // twice. Stamped 0, that copy ends no request before the branch's last message, so the request
  // is the main loop's without a read of where it ends.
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
