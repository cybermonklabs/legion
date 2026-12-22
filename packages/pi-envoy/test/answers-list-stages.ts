// What the list of what people wrote to a session must be at each stage of a real Oh My Pi case
// (`extensions/card-delivery-omp.test.ts`), and what the host wrote while it got there:
//
// - the items the stand-in Dispatch serves, in the answers route's own shape (`List`, `itemRows` and
//   `place` in packages/envoy/internal/dispatch/sessionanswers/sessionanswers.go), which the
//   stand-in serves as they are, filtering nothing;
// - the initial list and subsequent updates each request should carry, compared with the
//   stand-in's response and the takes the scenario has driven;
// - the lists and the new input a request carries, read off the provider payload;
// - the session file's records, read as the host wrote them.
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

/** The issue a case's messages on an issue, its comments and its ask are on. */
export const ISSUE = { key: "CARD-1", title: "The card delivery work" } as const;

/** One item of the answers route's response. `targeted` is the field the route sets on a message
 *  the session's own delivery reached, and leaves off every other item, as a Dispatch released
 *  before the field leaves it off every item. */
export type RouteItem = SessionAnswer & { readonly targeted?: boolean };

/** The answers route's response (`SessionAnswersResponse`): `total` counts every item of the window,
 *  the ones the route's character cap kept it from sending included. */
export interface RouteResponse {
  readonly session_id: string;
  readonly since: string;
  readonly total: number;
  readonly items: readonly RouteItem[];
}

/** A person's message a case names before Dispatch lists it or its frame reaches the session:
 *  its Dispatch id, and its body, a marker no other text of the case holds. */
export interface PersonMessage {
  readonly id: string;
  readonly body: string;
}

/** A new person's message whose body is `<kind>-<label>-<8 hex>`. */
export function personMessage(kind: string, label: string): PersonMessage {
  return { id: randomUUID(), body: `${kind}-${label}-${randomUUID().slice(0, 8)}` };
}

/** A marker no other text of the case holds: `<kind>-<8 hex>`. */
function marker(kind: string): string {
  return `${kind}-${randomUUID().slice(0, 8)}`;
}

function at(minutesAgo: number, now: number): string {
  return new Date(now - minutesAgo * MINUTE).toISOString();
}

/** Where the route places an item on ISSUE (`place`): its owner, address and link. */
function onIssue(segment: "ask" | "comment" | "message", id: string) {
  return {
    owner: { issue: { key: ISSUE.key, title: ISSUE.title } },
    ref: `dispatch://${ISSUE.key}/${segment}/${id}`,
    href: `/issues/${ISSUE.key}/${segment}s/${id}`,
  };
}

/** Where the route places a message on no issue (`place`): a direct message, with no owner and no
 *  address, linking to the session's conversation. */
function direct(sid: string) {
  return { owner: null, ref: null, href: `/agents/${encodeURIComponent(sid)}/live` };
}

/** A person's comment on ISSUE, `minutesAgo` minutes ago, that reached the session through the
 *  issue (`commented_on_an_issue`, or `relation`), with `text` or a marker of its own. */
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

/** A person's reply in a comment thread the session wrote in, on ISSUE. */
export function replyItem(minutesAgo: number, now = Date.now()): RouteItem {
  return commentItem(minutesAgo, {
    relation: "replied_in_a_comment_thread",
    text: `${marker("REPLY")}: agreed, index it by session.`,
    now,
  });
}

/** A person's answer to the session's own ask on ISSUE, with the option they chose. */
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

/** A person's message in the route's response. `onIssue` gives it ISSUE as its owner and address;
 *  otherwise it is a direct message. `targeted` marks a message the session's own delivery
 *  reached; an ordinary issue message, which reached the session through the issue, has none. */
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

/** A person's command Send to the session, a direct message the route marks with its outcome
 *  (`command_outcome`): the one Dispatch recorded, or `not_known` where it recorded none. A command
 *  Send is a message the session's own delivery reached, so it is targeted. */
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

/** `item` with its command outcome as Dispatch now records it. */
export function withOutcome(
  item: RouteItem,
  outcome: NonNullable<SessionAnswer["command_outcome"]>
): RouteItem {
  return { ...item, command_outcome: outcome };
}

/** The route's response for `items`, newest first, of a window ending `now`, `unsent` more items of
 *  which its character cap kept it from sending. Refuses items out of order, which the route never
 *  answers. */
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

/** `response` as a Dispatch released before the `targeted` field serves the same rows. */
export function withoutTargeted(response: RouteResponse): RouteResponse {
  return {
    ...response,
    items: response.items.map(({ targeted: _targeted, ...item }) => item),
  };
}

/** The ids of `response`'s messages the session's own delivery reached. */
export function targetedIds(response: RouteResponse): Set<string> {
  return new Set(
    response.items.flatMap((item) =>
      item.kind === "message" && item.targeted === true ? [item.id] : []
    )
  );
}

/** Whether `item` is a message the session's own delivery reached whose item shows no take by
 *  itself: every targeted message but a command Send whose outcome reads `ran`, `refused` or
 *  `not_sent`, which shows the command ended. */
export function waitsForATake(item: RouteItem): boolean {
  return (
    item.kind === "message" &&
    item.targeted === true &&
    (item.command_outcome === undefined || item.command_outcome === "not_known")
  );
}

/** `items` as the route orders its rows: newest first, items of one time in the order given. */
export function newestFirst(items: readonly RouteItem[]): RouteItem[] {
  return [...items].sort((newer, older) => Date.parse(older.at) - Date.parse(newer.at));
}

/** The case map the route's database-backed check records beside its responses (`cases.json`):
 *  each case's name, the id of its item, and what the route marked on it. */
type RecordedCases = Readonly<
  Record<
    string,
    { readonly id: string; readonly targeted?: boolean; readonly command_outcome?: string }
  >
>;

/** What the head's real answers route answered for the rows of its database-backed check: its
 *  response, its case map, and the route's response at main for the same rows where that was
 *  recorded too. */
export interface RecordedAnswers {
  readonly head: RouteResponse;
  readonly main: RouteResponse | undefined;
  readonly cases: RecordedCases;
}

/**
 * The responses the route's database-backed check recorded, which the cases serve in place of
 * the items built here: `LEGION_TEST_ANSWERS_RESPONSE` names the head route's response
 * (`v1-answers.json`), `LEGION_TEST_ANSWERS_CASES` its case map (`cases.json`), and
 * `LEGION_TEST_ANSWERS_MAIN_RESPONSE`, where given, the route's response at main for the same rows.
 * Undefined where neither of the first two is named; one without the other is refused, and so is a
 * recording whose items have left, or are about to leave, the 72-hour window, which no list would
 * show.
 */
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

/** The recorded item of the case named `name`, refused where the recording holds none. */
export function recordedItem(recorded: RecordedAnswers, name: string): RouteItem {
  const id = recorded.cases[name]?.id;
  const item = recorded.head.items.find((each) => each.id === id);
  if (item === undefined) throw new Error(`the recorded responses hold no case "${name}"`);
  return item;
}

/** The person's message an item of the route is: its Dispatch id and its words, which the frame a
 *  case relays for it carries. */
export function messageOf(item: RouteItem): PersonMessage {
  return { id: item.id, body: item.text };
}

/**
 * `response`, recorded for another session, as the route answers session `sid`: each place it
 * names the recorded session, its `session_id` and a direct message's link to that session's
 * conversation (`place`), names `sid`, and nothing else of it changes.
 */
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

/**
 * The oldest items of a list the route cut at its character cap, after `head` (newest first, every
 * one newer than 71 hours): a padding comment a minute older than the oldest of `head`, then
 * `edge`, a short mention 72 hours less ten minutes old, at the edge of the window, and two older
 * items the route counted in `total` and did not send (`unsent`). The padding's length is chosen
 * with main's renderer so that main's list of `head` shows the padding and leaves `edge` out by the
 * cap, while a render of `head` without any one of `probes` (message ids) would show `edge`: a
 * list that took a probe out and rendered again would bring `edge` in, where main's list, and so
 * the list with the probe left out, leaves it out under the same left-out line.
 */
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

/** One answers response the stand-in served: what it served, the cut it named (`Dispatch-As-Of`),
 *  and when, which is when the session rendered the list it read. */
export interface Served {
  readonly response: RouteResponse;
  readonly asOf?: string;
  readonly at: number;
}

/** The instant `served`'s list counts its 72 hours back from: its cut, or when it was served. */
function windowEnd(served: Served): number {
  return served.asOf === undefined ? served.at : Date.parse(served.asOf);
}

function gatedItem(item: RouteItem, gated: ReadonlySet<string>): boolean {
  return item.kind === "message" && gated.has(item.id);
}

/** The sentence main appends as the second text block of every list a request appends
 *  (`SESSION_ANSWERS_REPLACES`, which `addedBlocks` in main's src/session-answers-context.ts
 *  appends as `[text, SESSION_ANSWERS_REPLACES]`), written out rather than imported so that the
 *  model holds main's bytes, not this build's. */
const MAIN_REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.\nThis read succeeded; it replaces earlier read-failure lines.";

/** A message's text blocks as a request carries them: the stand-in model takes text only
 *  (`input: [text]`, `writeStandinProfile`), and the binary sends such a model a message's text
 *  blocks joined with a newline in one text. */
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

/**
 * The list message a request decided on `served` carries with the messages `gated` names left
 * out: main's list of the same response, block for block, without the gated messages' blocks, and
 * nothing else changed, followed by the full-list or update notice,
 * as the request carries the two (`asCarried`). Every other item keeps its words and place, the
 * header and the left-out line stay as main wrote them, and an item main's cap left out stays
 * out. Undefined where main's list is none. The fixtures write no blank line inside an item, so
 * main's blocks are its text's paragraphs; one that does is refused.
 */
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

/** The read's words (`sessionAnswersWords`) and window start for `served` with the messages `gated`
 *  names left out: what main compares two lists by (`sessionAnswersChanged`). */
function expectedWords(
  served: Served,
  gated: ReadonlySet<string>
): { readonly words: string[]; readonly since: string } {
  return sessionAnswersWindow(
    served.response.items.filter((item) => !gatedItem(item, gated)),
    windowEnd(served)
  );
}

/** The expected answers history on the delivery path, with takes supplied by each scenario. */
export class ListHistory {
  readonly #lists: {
    readonly served: Served;
    readonly gated: ReadonlySet<string>;
    readonly shown: readonly RouteItem[];
    readonly notice: string;
  }[] = [];
  #words: readonly string[] | undefined;

  /** The list messages a request decided on `served`, with the messages `gated` names left out,
   *  carries, oldest first, each as the request carries it (`expectedListBlock`). */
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

/** The texts of a request message: its string content, or each of its text blocks. */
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

/** Whether a request message is a list of what people wrote to the session: a user message whose
 *  first text starts with SESSION_ANSWERS_MARKER. */
function isAnswersList(message: unknown): boolean {
  return (
    typeof message === "object" &&
    message !== null &&
    "role" in message &&
    message.role === "user" &&
    textsOf(message)[0]?.startsWith(SESSION_ANSWERS_MARKER) === true
  );
}

/** The lists a request carries, oldest first: the text of each list message, its text blocks as
 *  the request carries them (`asCarried`), so the list and the sentence after it. */
export function listBlocks(request: Request): string[] {
  return ownMessages(request.body)
    .filter(isAnswersList)
    .map((message) => asCarried(textsOf(message)));
}

/** A request's new input: its own messages after its last reply (`role: "assistant"`), or all of
 *  them where it has none, but its lists of what people wrote, as one string. */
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

/** Whether a request carries `text` as its new input: `text` as JSON writes it inside a string,
 *  which is how `newInput` holds it. */
export function carriesAsNewInput(request: Request, text: string): boolean {
  return newInput(request).includes(JSON.stringify(text).slice(1, -1));
}

/** The ids of `response`'s targeted messages a request carries as its new input, by their words:
 *  the provider payload holds no Dispatch id, only the words the host put in. */
export function newInputIds(request: Request, response: RouteResponse): Set<string> {
  return new Set(
    response.items.flatMap((item) =>
      item.kind === "message" && item.targeted === true && carriesAsNewInput(request, item.text)
        ? [item.id]
        : []
    )
  );
}

/** One entry of a session file as the host wrote it. */
export type JournalEntry = Readonly<Record<string, unknown>>;

/** One entry of a session file with its place in the file, from 0. */
interface Placed {
  readonly index: number;
  readonly entry: JournalEntry;
}

/**
 * Every entry of the session file `file`, read once it ends on a finished line, in the order
 * written. `writer` is "alive" while the pane may still be appending, where an unfinished last line
 * is withheld, and "gone" once it cannot be (`@legion/test-fixtures/transcript-lines`).
 */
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

/** The entries of `entries` that `matches`, with their places. */
export function entriesWhere(
  entries: readonly JournalEntry[],
  matches: (entry: JournalEntry) => boolean
): Placed[] {
  return entries.flatMap((entry, index) => (matches(entry) ? [{ index, entry }] : []));
}

/** A user message the host wrote with `tag`, the Dispatch id of the typed input it submitted. */
export function userMessageTagged(id: string): (entry: JournalEntry) => boolean {
  return (entry) => {
    const message = record(entry.message);
    return entry.type === "message" && message?.role === "user" && message.tag === id;
  };
}

/** A user message the host wrote with no tag, whose text holds `body`: a turn sent through
 *  `pi.sendUserMessage`, which names no Dispatch message. */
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

/** A card the host wrote (`envoy-message`) whose details name Dispatch message `id`
 *  (`DispatchMessageCardDetails`). */
export function cardNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom_message" &&
    entry.customType === "envoy-message" &&
    record(entry.details)?.dispatchMessageId === id;
}

/** pi-envoy's record that it handled an attempt of Dispatch message `id`, which it writes before
 *  Dispatch is asked to accept it, and so before any take. */
export function handledAttemptNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom" &&
    entry.customType === HANDLED_ATTEMPT_ENTRY &&
    record(entry.data)?.message_id === id;
}

/** The records pi-envoy writes with a Dispatch `message_id` that are no take: the handled
 *  attempt and the command receipt, and the native-write store's write reservation and receipt
 *  (`NativeWriteReceipts`), each written before the take or with no take at all. */
const NON_TAKE_MESSAGE_RECORDS: ReadonlySet<unknown> = new Set([
  HANDLED_ATTEMPT_ENTRY,
  COMMAND_RECEIPT_ENTRY,
  WRITE_RESERVATION_ENTRY,
  NATIVE_WRITE_RECEIPT_ENTRY,
]);

/**
 * A take record of Dispatch message `id`: a custom entry (`pi.appendEntry`) whose data names the
 * message as its `message_id`, of any type but those that are no take
 * (`NON_TAKE_MESSAGE_RECORDS`). Read by its message id rather than by its type, so the witness
 * holds whatever the record is called.
 */
export function takeRecordNaming(id: string): (entry: JournalEntry) => boolean {
  return (entry) =>
    entry.type === "custom" &&
    !NON_TAKE_MESSAGE_RECORDS.has(entry.customType) &&
    record(entry.data)?.message_id === id;
}

/** The lists the session recorded sending (`envoy-answers-sent`), each with its place in the file
 *  and its blocks, in the order written. */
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

/** What a failure names of the entries naming any of `ids`: each one's place, type, custom type
 *  and id, and no person's words. */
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

/**
 * An Oh My Pi extension that writes, through the host's own extension API, the records pi-envoy at
 * main writes for a person's Dispatch message, one RPC prompt each: `/main-handled-attempt {"id"}`
 * its handled attempt (`HANDLED_ATTEMPT_ENTRY`, which main writes before it asks Dispatch to
 * accept the attempt); `/main-typed-turn {"id","body"}` the person's typed turn, sent as main's
 * `runTypedInput` sends it (`pi.sendUserInput` with the message's id as its tag), once the command
 * that asked for it has returned; and `/main-card {"id","content"}` the card of a message on an
 * issue, whose details name the message (`dispatchMessageId`), as main's card send writes it. The
 * host writes each record in its own format, so a session file it leaves is one main's plugin
 * leaves.
 */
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

/** The command `silentCommandExtension` registers, as a person's Send names it. */
export const SILENT_COMMAND = "/silent";

/**
 * An Oh My Pi extension that registers `/silent`, a command that prints nothing: its handler only
 * appends the line `ran` to `ranFile`, which a case reads as the proof that the host ran it, and
 * returns, so the host answers the typed input of it as a command it handled with no output.
 */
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

/** The command `heldCommandExtension` registers, as a person's Send names it. Oh My Pi has no
 *  built-in of that name, so the host runs the extension's handler (a built-in such as `/slow`
 *  would run in its place). */
export const HELD_COMMAND = "/held";

/**
 * An Oh My Pi extension that registers `/held`, a command that prints nothing and runs until
 * `holdFile` is gone: its handler appends `started` to `startedFile`, waits while `holdFile`
 * exists, then appends `ran` to `ranFile`, so a case reads when the host started the command and
 * when it ended it. Oh My Pi runs an extension's command as soon as it is typed, during a running
 * turn too, and answers the typed input once the handler returns.
 */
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

/**
 * An Oh My Pi extension, to be written at `file`, that loads the plugin at `entry` on a host
 * without typed input: the host's own extension API, every member as the host gives it, but with
 * no `sendUserInput`, as an Oh My Pi built without it has none. Each other member is bound to the
 * host's API as pi-envoy's own wrapper binds it (`scrubbedHost`, src/scrubbed-host.ts), so the
 * plugin runs as it would on such a host, and nothing of the plugin is changed. It imports the
 * plugin by a path relative to `file`: the pinned Oh My Pi resolves each package import of an
 * extension's module graph itself, and follows a relative or package import into that graph but
 * not an absolute one, so a plugin imported by its absolute path fails to load on its first
 * package import (`Cannot find package '@legion/contracts'`).
 */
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
