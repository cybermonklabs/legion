import { expect, spyOn, test } from "bun:test";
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
import { LOOP_SLICE_MS } from "./loop-slice";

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

for (const answers of ["at once", "after a load"] as const) {
  test(`a page whose read the host left in the settlement before the page resumes places no row and keeps no index, when the source answers ${answers}`, async () => {
    const stream = publisher();
    let read = new Set<object>();
    const row = (timestamp: number) => countedRow(timestamp, () => read);
    const messages = Array.from({ length: 50 }, (_, index) => row(index + 1));
    let current = true;
    let leaves = true;
    const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
      messages,
      current: () => current,
      withMessageBodies: (use) => use(async (raw) => assistant(raw.timestamp, "a reply")),
    };
    const answered = () => {
      if (leaves) {
        leaves = false;
        queueMicrotask(() => {
          current = false;
        });
      }
      return transcript;
    };
    const source = {
      read: () => (answers === "at once" ? answered() : Promise.resolve().then(answered)),
    };
    stream.attachHistory(SESSION, source, () => true);
    stream.restore([assistant(10_000, "live")]);
    stream.noteViewer();
    const before = stream.replay(SESSION).earlier;
    if (typeof before !== "string") throw new Error("Expected an earlier cursor");

    const left = await stream.history(SESSION, before);
    expect(read.size).toBe(0);
    expect(left).toBeUndefined();

    current = true;
    read = new Set();
    expect((await older(stream, before)).frames.length).toBeGreaterThan(0);
    expect(read.size).toBe(messages.length);
  });
}

test("a page whose host moves to another session while its index walk yields between slices reads no row after the move and keeps no index", async () => {
  const stream = publisher();
  const sliceRows = 10;
  let current = true;
  let read = new Set<object>();
  const readWhileMoved = new Set<object>();
  const realNow = performance.now.bind(performance);
  let skipped = 0;
  const rows = () => {
    if (!current) return readWhileMoved;
    if (skipped === 0 && read.size === sliceRows) {
      skipped += LOOP_SLICE_MS;
      queueMicrotask(() => {
        current = false;
      });
    }
    return read;
  };
  const messages = Array.from({ length: 50 }, (_, index) => countedRow(index + 1, rows));
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages,
    current: () => current,
    withMessageBodies: (use) => use(async (raw) => assistant(raw.timestamp, "a reply")),
  };
  stream.attachHistory(SESSION, { read: () => transcript }, () => true);
  stream.restore([assistant(10_000, "live")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");

  const clock = spyOn(performance, "now").mockImplementation(() => realNow() + skipped);
  try {
    const left = await stream.history(SESSION, before);
    expect(readWhileMoved.size).toBe(0);
    expect(read.size).toBe(sliceRows);
    expect(left).toBeUndefined();
  } finally {
    clock.mockRestore();
  }

  current = true;
  read = new Set();
  expect((await older(stream, before)).frames.length).toBeGreaterThan(0);
  expect(read.size).toBe(messages.length);
});

test("a page whose host moves to another session as its index walk ends opens no message body and answers nothing", async () => {
  const stream = publisher();
  let current = true;
  let openedWhileMoved = 0;
  const read = new Set<object>();
  const messages = Array.from({ length: 50 }, (_, index) =>
    countedRow(index + 1, () => {
      if (index === 49) {
        queueMicrotask(() => {
          current = false;
        });
      }
      return read;
    })
  );
  const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
    messages,
    current: () => current,
    withMessageBodies: (use) => {
      if (!current) openedWhileMoved += 1;
      return use(async (raw) => assistant(raw.timestamp, "a reply"));
    },
  };
  stream.attachHistory(SESSION, { read: () => transcript }, () => true);
  stream.restore([assistant(10_000, "live")]);
  stream.noteViewer();
  const before = stream.replay(SESSION).earlier;
  if (typeof before !== "string") throw new Error("Expected an earlier cursor");

  const page = await stream.history(SESSION, before);
  expect(read.size).toBe(messages.length);
  expect(openedWhileMoved).toBe(0);
  expect(page).toBeUndefined();
});

for (const moves of [
  "while a body is read",
  "between two bodies",
  "after the last body",
] as const) {
  test(`a page whose host moves to another session ${moves} reads no body and names no message after the move, and answers nothing`, async () => {
    const stream = publisher();
    const messages: AssistantMetadata[] = Array.from({ length: 50 }, (_, index) => ({
      role: "assistant",
      timestamp: index + 1,
    }));
    let current = true;
    let bodies = 0;
    const whileMoved = { bodies: 0, named: 0 };
    const leave = () => {
      current = false;
    };
    const transcript: AgentStreamHistoryRead<AssistantMetadata, AssistantMessage> = {
      messages,
      current: () => current,
      dispatchMessageIdOf: () => {
        if (!current) whileMoved.named += 1;
        if (moves === "between two bodies" && bodies === 1) queueMicrotask(leave);
        return undefined;
      },
      withMessageBodies: async (use) => {
        const page = await use(async (raw) => {
          if (!current) whileMoved.bodies += 1;
          bodies += 1;
          if (moves === "while a body is read" && bodies === 1) queueMicrotask(leave);
          return assistant(raw.timestamp, "a reply");
        });
        if (moves === "after the last body") leave();
        return page;
      },
    };
    stream.attachHistory(SESSION, { read: () => transcript }, () => true);
    stream.restore([assistant(10_000, "live")]);
    stream.noteViewer();
    const before = stream.replay(SESSION).earlier;
    if (typeof before !== "string") throw new Error("Expected an earlier cursor");

    const page = await stream.history(SESSION, before);
    expect(whileMoved).toEqual({ bodies: 0, named: 0 });
    expect(bodies).toBe(moves === "after the last body" ? messages.length : 1);
    expect(page).toBeUndefined();
  });
}
