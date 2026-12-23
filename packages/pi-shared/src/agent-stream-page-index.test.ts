import { expect, test } from "bun:test";
import { AGENT_STREAM_WATCH_TTL_MS, type AgentStreamHistoryPage } from "@legion/contracts";
import {
  type AssistantMessage,
  type AssistantMetadata,
  assistant,
  ids,
  materializedHistory,
  messagesOf,
  older,
  publisher,
  SESSION,
} from "../test/history-pages";
import { olderEvents } from "../test/slow-events";
import { type AgentStreamHistoryRead, AgentStreamPublisher } from "./agent-stream";

/** A row of the transcript whose role read adds it to `read()`, the set a test counts reads into:
 *  each row once however many of its fields a page read. */
const countedRow = (timestamp: number, read: () => Set<object>): AssistantMetadata => ({
  get role(): "assistant" {
    read().add(this);
    return "assistant";
  },
  timestamp,
});

// A page of a long session's history reads the rows it sends, not the whole transcript: the first
// page places the source's messages once, a later page reads none of them again, and rows the
// source's array gains are read once, as they come.
test("after the first page, a page reads no transcript row again, and rows the source's array gains are read once", async () => {
  const stream = publisher();
  // The messages a page read.
  let read = new Set<object>();
  const row = (timestamp: number) => countedRow(timestamp, () => read);
  const messages = Array.from({ length: 5_000 }, (_, index) => row(index + 1));
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages,
    withMessageBodies: (use) => use(async (raw) => assistant(raw.timestamp, "a reply")),
  };
  stream.attachHistory(SESSION, { read: () => transcript }, () => true);
  stream.restore([assistant(10_000, "live")]);
  stream.noteViewer();

  const first = await older(stream, stream.replay(SESSION).earlier);
  expect(read.size).toBe(messages.length);
  read = new Set();
  const second = await older(stream, first.earlier);
  expect(second.frames.length).toBeGreaterThan(0);
  expect(read.size).toBe(0);
  messages.push(...Array.from({ length: 100 }, (_, index) => row(5_001 + index)));
  const third = await older(stream, second.earlier);
  expect(read.size).toBe(100);
  expect(third.frames.length).toBeGreaterThan(0);
  expect(ids(third.frames).filter((id) => ids(second.frames).includes(id))).toEqual([]);
});

/** Each message of a page with its place and its words. */
const wordsOf = (page: AgentStreamHistoryPage) =>
  messagesOf(page.frames).map(({ at, id, parts }) => ({
    at,
    id,
    words: parts.flatMap((part) => (part.type === "text" ? [part.text] : [])).join(""),
  }));

/** A publisher whose source hands `messages`, the same array at each read as Codex's index does,
 *  behind one live row, and the cursor of the page before that row. */
function pagedFromOneArray(messages: AssistantMessage[]) {
  const stream = publisher();
  stream.attachHistory(SESSION, { read: () => materializedHistory(messages) }, () => true);
  stream.restore([assistant(100, "live")]);
  stream.noteViewer();
  return { before: stream.replay(SESSION).earlier, stream };
}

// Codex's index draws a row again by replacing its record in place, with the row's newer words.
test("a page draws a transcript row from the record the source's array holds now, though the source replaced it in place after an earlier page", async () => {
  const messages = [assistant(1, "first words"), assistant(2, "next")];
  const { before, stream } = pagedFromOneArray(messages);
  expect(wordsOf(await older(stream, before))).toEqual([
    { at: 1, id: "a1", words: "first words" },
    { at: 2, id: "a2", words: "next" },
  ]);
  messages[0] = assistant(1, "redrawn words");
  expect(wordsOf(await older(stream, before))).toEqual([
    { at: 1, id: "a1", words: "redrawn words" },
    { at: 2, id: "a2", words: "next" },
  ]);
});

test("a page draws a slot the transcript holds twice from its last record, at the place its first record took", async () => {
  const { before, stream } = pagedFromOneArray([
    assistant(1, "first words"),
    assistant(5, "older words"),
    assistant(7, "between"),
    assistant(5, "newer words"),
    assistant(9, "last"),
  ]);
  expect(wordsOf(await older(stream, before))).toEqual([
    { at: 1, id: "a1", words: "first words" },
    { at: 5, id: "a5", words: "newer words" },
    { at: 7, id: "a7", words: "between" },
    { at: 9, id: "a9", words: "last" },
  ]);
});

// Claude Code's reader hands a new array at each read, so two reads that overlap walk two arrays.
test("a page whose walk of the transcript a later page's read overtook places its own array to its end, reading each row once", async () => {
  const count = 20_000;
  const reads: number[] = [];
  const read = () => {
    const at = reads.push(0) - 1;
    // Read once each time the row is read, and slow enough that a walk of the array takes more
    // than one slice of the event loop.
    return materializedHistory(
      olderEvents(count, 5, () => {
        reads[at] = (reads[at] ?? 0) + 1;
      })
    );
  };
  const stream = publisher();
  stream.attachHistory(SESSION, { read }, () => true);
  stream.restore([assistant(100_000, "live")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;

  const [first, second] = await Promise.all([older(stream, before), older(stream, before)]);
  expect(first).toEqual(second);
  // Each page placed each row of its own array once, and read again each row it drew.
  expect(reads).toEqual([
    count + messagesOf(first.frames).length,
    count + messagesOf(second.frames).length,
  ]);
});

test("the page index goes with the watch: the first page after a viewer arms a lapsed ring again places the transcript again", async () => {
  let now = 1_000;
  const stream = new AgentStreamPublisher({ now: () => now, publish: () => undefined });
  let read = new Set<object>();
  const row = (timestamp: number) => countedRow(timestamp, () => read);
  const messages = Array.from({ length: 1_000 }, (_, index) => row(index + 1));
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages,
    withMessageBodies: (use) => use(async (raw) => assistant(raw.timestamp, "a reply")),
  };
  stream.attachHistory(SESSION, { read: () => transcript }, () => true);
  stream.restore([assistant(10_000, "live")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  const page = await older(stream, before);
  expect(read.size).toBe(messages.length);

  now += AGENT_STREAM_WATCH_TTL_MS;
  read = new Set();
  stream.noteViewer();
  expect(await older(stream, before)).toEqual(page);
  expect(read.size).toBe(messages.length);
});
