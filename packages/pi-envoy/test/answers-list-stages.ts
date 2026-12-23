import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import {
  renderSessionAnswers,
  SESSION_ANSWERS_MARKER,
  SESSION_ANSWERS_MAX_CHARS,
  SESSION_ANSWERS_WINDOW_MS,
  sessionAnswersChanged,
  sessionAnswersWindow,
  sessionAnswersWords,
} from "@legion/envoy-client/session-answers";
import {
  HANDLED_ATTEMPT_ENTRY,
  WRITE_RESERVATION_ENTRY,
} from "@legion/pi-shared/dispatch-user-turn";
import { ownMessages, type Request } from "@legion/pi-shared/test/omp-harness";
import { endsWhole, type Writer, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";
import { COMMAND_RECEIPT_ENTRY } from "../src/dispatch-command-receipts";
import { NATIVE_WRITE_RECEIPT_ENTRY } from "../src/native-write-receipts";
import { ANSWERS_SENT_ENTRY } from "../src/session-answers-context";

export const MINUTE = 60_000;

export const ISSUE = { key: "CARD-1", title: "The card delivery work" } as const;

export type RouteItem = SessionAnswer & { readonly targeted?: boolean };

export interface RouteResponse {
  readonly session_id: string;
  readonly since: string;
  readonly total: number;
  readonly items: readonly RouteItem[];
}

export interface PersonMessage {
  readonly id: string;
  readonly body: string;
}

export function personMessage(kind: string, label: string): PersonMessage {
  return { id: randomUUID(), body: `${kind}-${label}-${randomUUID().slice(0, 8)}` };
}

function marker(kind: string): string {
  return `${kind}-${randomUUID().slice(0, 8)}`;
}

function at(minutesAgo: number, now: number): string {
  return new Date(now - minutesAgo * MINUTE).toISOString();
}

function onIssue(segment: "ask" | "comment" | "message", id: string) {
  return {
    owner: { issue: { key: ISSUE.key, title: ISSUE.title } },
    ref: `dispatch://${ISSUE.key}/${segment}/${id}`,
    href: `/issues/${ISSUE.key}/${segment}s/${id}`,
  };
}

function direct(sid: string) {
  return { owner: null, ref: null, href: `/agents/${encodeURIComponent(sid)}/live` };
}

export function commentItem(
  minutesAgo: number,
  options: {
    readonly relation?: "commented_on_an_issue" | "replied_in_a_comment_thread" | "mentioned_you";
    readonly text?: string;
    readonly now?: number;
  } = {}
): RouteItem {
  const { relation = "commented_on_an_issue", now = Date.now() } = options;
  const id = randomUUID();
  return {
    kind: "comment",
    relation,
    id,
    at: at(minutesAgo, now),
    author: { kind: "user", id: "bob" },
    text: options.text ?? `${marker("COMMENT")}: the queue needs an index.`,
    ...onIssue("comment", id),
  };
}

export function replyItem(minutesAgo: number, now = Date.now()): RouteItem {
  return commentItem(minutesAgo, {
    relation: "replied_in_a_comment_thread",
    text: `${marker("REPLY")}: agreed, index it by session.`,
    now,
  });
}

export function answerItem(minutesAgo: number, now = Date.now()): RouteItem {
  const id = randomUUID();
  return {
    kind: "answer",
    relation: "answered_your_ask",
    id,
    at: at(minutesAgo, now),
    author: { kind: "user", id: "alice" },
    text: `${marker("ANSWER")}: ship it once the index lands.`,
    ask: { id, question: "Should the queue ship before the index?" },
    selected: ["Ship after the index"],
    ...onIssue("ask", id),
  };
}

export function messageItem(
  sid: string,
  message: PersonMessage,
  minutesAgo: number,
  options: { readonly onIssue?: boolean; readonly targeted?: true; readonly now?: number } = {}
): RouteItem {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id: message.id,
    at: at(minutesAgo, options.now ?? Date.now()),
    author: { kind: "user", id: "alice" },
    text: message.body,
    ...(options.targeted === true ? { targeted: true } : {}),
    ...(options.onIssue === true ? onIssue("message", message.id) : direct(sid)),
  };
}

export function commandItem(
  sid: string,
  message: PersonMessage,
  minutesAgo: number,
  outcome: NonNullable<SessionAnswer["command_outcome"]>,
  now = Date.now()
): RouteItem {
  return {
    ...messageItem(sid, message, minutesAgo, { targeted: true, now }),
    command_outcome: outcome,
  };
}

export function withOutcome(
  item: RouteItem,
  outcome: NonNullable<SessionAnswer["command_outcome"]>
): RouteItem {
  return { ...item, command_outcome: outcome };
}

export function routeResponse(
  sid: string,
  items: readonly RouteItem[],
  options: { readonly unsent?: number; readonly now?: number } = {}
): RouteResponse {
  const { unsent = 0, now = Date.now() } = options;
  for (let index = 1; index < items.length; index += 1) {
    const newer = items[index - 1] as RouteItem;
    const older = items[index] as RouteItem;
    if (Date.parse(newer.at) < Date.parse(older.at)) {
      throw new Error(`the fixture lists ${older.id} after ${newer.id}, which is older`);
    }
  }
  return {
    session_id: sid,
    since: new Date(now - SESSION_ANSWERS_WINDOW_MS).toISOString(),
    total: items.length + unsent,
    items,
  };
}

export function withoutTargeted(response: RouteResponse): RouteResponse {
  return {
    ...response,
    items: response.items.map(({ targeted: _targeted, ...item }) => item),
  };
}

export function targetedIds(response: RouteResponse): Set<string> {
  return new Set(
    response.items.flatMap((item) =>
      item.kind === "message" && item.targeted === true ? [item.id] : []
    )
  );
}

export function waitsForATake(item: RouteItem): boolean {
  return (
    item.kind === "message" &&
    item.targeted === true &&
    (item.command_outcome === undefined || item.command_outcome === "not_known")
  );
}

export function newestFirst(items: readonly RouteItem[]): RouteItem[] {
  return [...items].sort((newer, older) => Date.parse(older.at) - Date.parse(newer.at));
}

type RecordedCases = Readonly<
  Record<
    string,
    { readonly id: string; readonly targeted?: boolean; readonly command_outcome?: string }
  >
>;

export interface RecordedAnswers {
  readonly head: RouteResponse;
  readonly main: RouteResponse | undefined;
  readonly cases: RecordedCases;
}

export async function recordedAnswers(): Promise<RecordedAnswers | undefined> {
  const headFile = process.env.LEGION_TEST_ANSWERS_RESPONSE;
  const casesFile = process.env.LEGION_TEST_ANSWERS_CASES;
  if (headFile === undefined && casesFile === undefined) return undefined;
  if (headFile === undefined || casesFile === undefined) {
    throw new Error(
      "LEGION_TEST_ANSWERS_RESPONSE and LEGION_TEST_ANSWERS_CASES name a recording together"
    );
  }
  const read = async (file: string): Promise<unknown> => JSON.parse(await readFile(file, "utf8"));
  const head = (await read(headFile)) as RouteResponse;
  const mainFile = process.env.LEGION_TEST_ANSWERS_MAIN_RESPONSE;
  const main = mainFile === undefined ? undefined : ((await read(mainFile)) as RouteResponse);
  const oldest = Math.min(...head.items.map((item) => Date.parse(item.at)));
  if (oldest < Date.now() - SESSION_ANSWERS_WINDOW_MS + 60 * MINUTE) {
    throw new Error(
      `${headFile} holds an item from ${new Date(oldest).toISOString()}, which leaves the 72-hour window within the hour: record the responses again`
    );
  }
  return { head, main, cases: (await read(casesFile)) as RecordedCases };
}

export function recordedItem(recorded: RecordedAnswers, name: string): RouteItem {
  const id = recorded.cases[name]?.id;
  const item = recorded.head.items.find((each) => each.id === id);
  if (item === undefined) throw new Error(`the recorded responses hold no case "${name}"`);
  return item;
}

export function messageOf(item: RouteItem): PersonMessage {
  return { id: item.id, body: item.text };
}

export function forSession(response: RouteResponse, sid: string): RouteResponse {
  const recordedLink = `/agents/${encodeURIComponent(response.session_id)}/live`;
  return {
    ...response,
    session_id: sid,
    items: response.items.map((item) =>
      item.href === recordedLink
        ? { ...item, href: `/agents/${encodeURIComponent(sid)}/live` }
        : item
    ),
  };
}

export function cappedTail(
  head: readonly RouteItem[],
  probes: readonly string[],
  now = Date.now()
): { readonly items: RouteItem[]; readonly unsent: number; readonly edge: RouteItem } {
  const unsent = 2;
  const edge = commentItem(72 * 60 - 10, { relation: "mentioned_you", text: marker("EDGE"), now });
  const oldest = Math.min(...head.map((item) => Date.parse(item.at)));
  const paddingAge = (now - oldest) / MINUTE + 1;
  if (paddingAge >= 72 * 60 - 10) {
    throw new Error("the cap fixture's head holds an item older than the window's edge item");
  }
  const shows = (items: readonly RouteItem[], id: string): boolean =>
    renderSessionAnswers(items, { now, total: items.length + unsent }).shown.some(
      (shown) => shown.id === id
    );
  for (let length = SESSION_ANSWERS_MAX_CHARS; length > 0; length -= 1) {
    const padding = commentItem(paddingAge, { text: `PADDING ${"p".repeat(length)}`, now });
    const items = [...head, padding, edge];
    const mainKeepsTheCut = shows(items, padding.id) && !shows(items, edge.id);
    const aRenderRefills = probes.every((probe) =>
      shows(
        items.filter((item) => item.id !== probe),
        edge.id
      )
    );
    if (mainKeepsTheCut && aRenderRefills) return { items, unsent, edge };
  }
  throw new Error("no padding makes the cap fixture: main's list never leaves the edge item out");
}

export interface Served {
  readonly response: RouteResponse;
  readonly asOf?: string;
  readonly at: number;
}

function windowEnd(served: Served): number {
  return served.asOf === undefined ? served.at : Date.parse(served.asOf);
}

function gatedItem(item: RouteItem, gated: ReadonlySet<string>): boolean {
  return item.kind === "message" && gated.has(item.id);
}

const MAIN_REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.\nThis read succeeded; it replaces earlier read-failure lines.";

function asCarried(blocks: readonly string[]): string {
  return blocks.join("\n");
}

function renderServed(served: Served) {
  return renderSessionAnswers(served.response.items, {
    now: windowEnd(served),
    total: served.response.total,
    asOf: served.asOf,
  });
}

export function expectedListBlock(
  served: Served,
  gated: ReadonlySet<string>,
  notice = MAIN_REPLACES
): string | undefined {
  const main = renderServed(served);
  if (main.text === undefined) return undefined;
  const paragraphs = main.text.split("\n\n");
  const tail = paragraphs.length - 1 - main.shown.length;
  if (tail !== 0 && tail !== 1) {
    throw new Error(
      "an item of the fixture holds a blank line, so main's list has no block per item"
    );
  }
  const byId = new Map(served.response.items.map((item) => [item.id, item]));
  const kept = main.shown.flatMap((shown, index) => {
    const item = byId.get(shown.id);
    return item !== undefined && gatedItem(item, gated) ? [] : [paragraphs[index + 1] as string];
  });
  const list = [paragraphs[0] as string, ...kept, ...paragraphs.slice(1 + main.shown.length)];
  return asCarried([list.join("\n\n"), notice]);
}

function expectedWords(
  served: Served,
  gated: ReadonlySet<string>
): { readonly words: string[]; readonly since: string } {
  return sessionAnswersWindow(
    served.response.items.filter((item) => !gatedItem(item, gated)),
    windowEnd(served)
  );
}

export class ListHistory {
  readonly #lists: {
    readonly served: Served;
    readonly gated: ReadonlySet<string>;
    readonly shown: readonly RouteItem[];
    readonly notice: string;
  }[] = [];
  #words: readonly string[] | undefined;

  carried(served: Served, gated: ReadonlySet<string>): string[] {
    const known = new Set(
      this.#lists.flatMap((list) =>
        sessionAnswersWords(list.shown.filter((item) => !gatedItem(item, gated)))
      )
    );
    const delta = this.#lists.length > 0;
    const delivered = served.response.items;
    const items = delta
      ? delivered.filter(
          (item) =>
            !gatedItem(item, gated) && !sessionAnswersWords([item]).some((word) => known.has(word))
        )
      : delivered;
    const expected = {
      ...served,
      response: {
        ...served.response,
        items,
        total: served.response.total - delivered.length + items.length,
      },
    };
    const rendered = renderServed(expected);
    const next = expectedWords(served, gated);
    if (
      rendered.text !== undefined &&
      (this.#words === undefined || sessionAnswersChanged(this.#words, next.words, next.since))
    ) {
      const shown = items.filter(
        (item) =>
          !gatedItem(item, gated) &&
          rendered.shown.some(({ id, kind }) => id === item.id && kind === item.kind)
      );
      this.#lists.push({
        served: expected,
        gated: new Set(gated),
        shown,
        notice: delta ? UPDATE : MAIN_REPLACES,
      });
      this.#words = next.words;
    }
    return this.#lists.map(
      (list) =>
        expectedListBlock(list.served, new Set([...list.gated, ...gated]), list.notice) ?? ""
    );
  }
}

function textsOf(message: unknown): string[] {
  if (typeof message !== "object" || message === null || !("content" in message)) return [];
  const { content } = message;
  if (typeof content === "string") return [content];
  return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
    typeof block === "object" && block !== null && "text" in block && typeof block.text === "string"
      ? [block.text]
      : []
  );
}

function isAnswersList(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "role" in message &&
    message.role === "user" &&
    textsOf(message)[0]?.startsWith(SESSION_ANSWERS_MARKER) === true
  );
}

export function listBlocks(request: Request): string[] {
  return ownMessages(request.body)
    .filter(isAnswersList)
    .map((message) => asCarried(textsOf(message)));
}

export function newInput(request: Request): string {
  const messages = ownMessages(request.body);
  const reply = messages.findLastIndex(
    (message) =>
      typeof message === "object" &&
      message !== null &&
      "role" in message &&
      message.role === "assistant"
  );
  return JSON.stringify(messages.slice(reply + 1).filter((message) => !isAnswersList(message)));
}

export function carriesAsNewInput(request: Request, text: string): boolean {
  return newInput(request).includes(JSON.stringify(text).slice(1, -1));
}

export function newInputIds(request: Request, response: RouteResponse): Set<string> {
  return new Set(
    response.items.flatMap((item) =>
      item.kind === "message" && item.targeted === true && carriesAsNewInput(request, item.text)
        ? [item.id]
        : []
    )
  );
}

export type JournalEntry = Readonly<Record<string, unknown>>;

interface Placed {
  readonly index: number;
  readonly entry: JournalEntry;
}

export async function readJournal(file: string, writer: Writer): Promise<JournalEntry[]> {
  const { read } = await until(`the session file ${file} to end on a finished line`, async () => {
    const text = await readFile(file, "utf8");
    return writer === "gone" || endsWhole(text) ? { read: text } : undefined;
  });
  return writtenLines(read, writer)
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as JournalEntry);
}

function record(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null
    ? (value as Readonly<Record<string, unknown>>)
    : undefined;
}

export function entriesWhere(
  entries: readonly JournalEntry[],
  matches: (entry: JournalEntry) => boolean
): Placed[] {
  return entries.flatMap((entry, index) => (matches(entry) ? [{ index, entry }] : []));
}

export function userMessageTagged(id: string): (entry: JournalEntry) => boolean {
  return (entry) => {
    const message = record(entry.message);
    return entry.type === "message" && message?.role === "user" && message.tag === id;
  };
}

export function userMessageUntagged(body: string): (entry: JournalEntry) => boolean {
  return (entry) => {
    const message = record(entry.message);
    return (
      entry.type === "message" &&
      message?.role === "user" &&
      !("tag" in message) &&
      textsOf(message).some((text) => text.includes(body))
    );
  };
}

export function cardNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom_message" &&
    entry.customType === "envoy-message" &&
    record(entry.details)?.dispatchMessageId === id;
}

export function handledAttemptNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom" &&
    entry.customType === HANDLED_ATTEMPT_ENTRY &&
    record(entry.data)?.message_id === id;
}

const NON_TAKE_MESSAGE_RECORDS: ReadonlySet<unknown> = new Set([
  HANDLED_ATTEMPT_ENTRY,
  COMMAND_RECEIPT_ENTRY,
  WRITE_RESERVATION_ENTRY,
  NATIVE_WRITE_RECEIPT_ENTRY,
]);

export function takeRecordNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom" &&
    !NON_TAKE_MESSAGE_RECORDS.has(entry.customType) &&
    record(entry.data)?.message_id === id;
}

export function answersSent(
  entries: readonly JournalEntry[]
): { readonly index: number; readonly id: unknown; readonly blocks: readonly string[] }[] {
  return entriesWhere(
    entries,
    (entry) => entry.type === "custom" && entry.customType === ANSWERS_SENT_ENTRY
  ).map(({ index, entry }) => {
    const blocks = record(entry.data)?.blocks;
    return {
      index,
      id: entry.id,
      blocks: Array.isArray(blocks) ? blocks.filter((block) => typeof block === "string") : [],
    };
  });
}

export function journalEvidence(entries: readonly JournalEntry[], ids: readonly string[]): string {
  const named = entries.flatMap((entry, index) => {
    const text = JSON.stringify(entry);
    const which = ids.filter((id) => text.includes(id));
    return which.length === 0
      ? []
      : [
          `#${index} ${String(entry.type)}${entry.customType === undefined ? "" : `/${String(entry.customType)}`} id=${String(entry.id)} names ${which.join(",")}`,
        ];
  });
  return named.length === 0 ? "no entry names them" : named.join("; ");
}

export function mainRecordsExtension(): string {
  return `export default function mainRecords(pi) {
  const command = (name, run) =>
    pi.registerCommand(name, {
      description: "Write a record as pi-envoy at main writes it",
      handler: async (args) => run(JSON.parse(args)),
    });
  command("main-handled-attempt", ({ id }) => {
    pi.appendEntry(${JSON.stringify(HANDLED_ATTEMPT_ENTRY)}, { attempt: 1, message_id: id });
  });
  command("main-typed-turn", ({ id, body }) => {
    setTimeout(() => {
      Promise.resolve(pi.sendUserInput(body, { tag: id })).catch((error) => console.error(error));
    }, 0);
  });
  command("main-card", ({ id, content }) => {
    Promise.resolve(
      pi.sendMessage(
        { customType: "envoy-message", content, display: true, details: { dispatchMessageId: id } },
        { deliverAs: "steer", triggerTurn: true }
      )
    ).catch((error) => console.error(error));
  });
}
`;
}

export const SILENT_COMMAND = "/silent";

export function silentCommandExtension(ranFile: string): string {
  return `import { appendFileSync } from "node:fs";

export default function silentCommand(pi) {
  pi.registerCommand(${JSON.stringify(SILENT_COMMAND.slice(1))}, {
    description: "Run, and print nothing",
    handler: async () => {
      appendFileSync(${JSON.stringify(ranFile)}, "ran\\n");
    },
  });
}
`;
}

export const HELD_COMMAND = "/held";

export function heldCommandExtension(
  startedFile: string,
  ranFile: string,
  holdFile: string
): string {
  return `import { appendFileSync, existsSync } from "node:fs";

export default function heldCommand(pi) {
  pi.registerCommand(${JSON.stringify(HELD_COMMAND.slice(1))}, {
    description: "Run until released, and print nothing",
    handler: async () => {
      appendFileSync(${JSON.stringify(startedFile)}, "started\\n");
      while (existsSync(${JSON.stringify(holdFile)})) {
        const { promise, resolve } = Promise.withResolvers();
        setTimeout(resolve, 50);
        await promise;
      }
      appendFileSync(${JSON.stringify(ranFile)}, "ran\\n");
    },
  });
}
`;
}

export function untypedHostExtension(entry: string, file: string): string {
  const relative = path.relative(path.dirname(file), entry);
  const specifier = relative.startsWith("../") ? relative : `./${relative}`;
  return `import plugin from ${JSON.stringify(specifier)};

export default function untypedHost(pi) {
  const host = new Proxy(pi, {
    get(target, key) {
      if (key === "sendUserInput") return undefined;
      const value = Reflect.get(target, key, target);
      return typeof value === "function" ? value.bind(target) : value;
    },
    has(target, key) {
      return key !== "sendUserInput" && Reflect.has(target, key);
    },
  });
  return plugin(host);
}
`;
}
