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
import { historyCursor } from "./agent-stream-history";

const countedRow = (timestamp: number, read: () => Set<object>): AssistantMetadata => ({
  get role(): "assistant" {
    read().add(this);
    return "assistant";
  },
  timestamp,
});

test("after the first page, a page reads no transcript row again, and rows the source's array gains are read once", async () => {
  const stream = publisher();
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

const wordsOf = (page: AgentStreamHistoryPage) =>
  messagesOf(page.frames).map(({ at, id, parts }) => ({
    at,
    id,
    words: parts.flatMap((part) => (part.type === "text" ? [part.text] : [])).join(""),
  }));

function pagedFromOneArray(messages: AssistantMessage[]) {
  const stream = publisher();
  stream.attachHistory(SESSION, { read: () => materializedHistory(messages) }, () => true);
  stream.restore([assistant(100, "live")]);
  stream.noteViewer();
  return { before: stream.replay(SESSION).earlier, stream };
}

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

test("a page whose walk of the transcript a later page's read overtook places its own array to its end, reading each row once", async () => {
  const count = 20_000;
  const reads: number[] = [];
  const read = () => {
    const at = reads.push(0) - 1;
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
  expect(reads).toEqual([
    count + messagesOf(first.frames).length,
    count + messagesOf(second.frames).length,
  ]);
});

test("the page index goes with the watch: the first page after a viewer arms a lapsed ring again places the transcript again", async () => {
  let now = 1_000;
  const stream = new AgentStreamPublisher({
    now: () => now,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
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

test.each([15, 40])(
  "a transcript page survives repositioning a retained row to %i during a body read",
  async (at) => {
    const reading = Promise.withResolvers<void>();
    const resume = Promise.withResolvers<void>();
    const row = assistant(20, "read after the move");
    const stream = publisher();
    const secret = new Uint8Array(32);
    stream.attachHistory(
      SESSION,
      {
        read: () => ({
          messages: [row],
          withMessageBodies: (use) =>
            use(async (raw) => {
              reading.resolve();
              await resume.promise;
              return raw;
            }),
        }),
      },
      () => true,
      secret
    );
    stream.noteViewer();
    const subject = `agentstream.${SESSION}.frames`;
    stream.record(subject, assistant(10, "will move"), false);
    stream.record(subject, assistant(30, "boundary"), false);
    const paging = stream.history(SESSION, historyCursor(secret, { at: 30, key: "m:a30" }));
    await reading.promise;
    stream.reposition(subject, "m:a10", { at });
    resume.resolve();
    const page = await paging;
    expect(page && wordsOf(page)).toEqual([
      ...(at === 15 ? [{ at: 15, id: "a10", words: "will move" }] : []),
      { at: 20, id: "a20", words: "read after the move" },
    ]);
    expect(messagesOf(stream.replay(SESSION).frames).find(({ id }) => id === "a10")?.at).toBe(at);
  }
);

test("an older page cannot answer when restore takes ownership during final source validation", async () => {
  const projected = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const stream = publisher();
  const rows = [assistant(10, "old source"), assistant(20, "boundary")];
  const secret = new Uint8Array(32);
  stream.attachHistory(
    SESSION,
    {
      read: () => ({
        messages: rows,
        withMessageBodies: async (use) => {
          const page = await use(async (raw) => raw);
          projected.resolve();
          await release.promise;
          return page;
        },
      }),
    },
    () => true,
    secret
  );
  stream.restore(rows.slice(1));
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  if (typeof before !== "string") throw new Error("Expected a cursor into the older source");
  const read = stream.history(SESSION, before);
  await projected.promise;
  stream.restore(rows.slice(1));
  release.resolve();
  expect(await read).toBeUndefined();
});
