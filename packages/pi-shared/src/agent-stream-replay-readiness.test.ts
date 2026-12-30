import { expect, jest, spyOn, test } from "bun:test";
import { AGENT_STREAM_REPLAY_WAIT_MS, type AgentStreamReplay } from "@legion/contracts";
import { assistant, ids, materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { LOOP_SLICE_MS } from "./loop-slice";

const SUBJECT = `agentstream.${SESSION}.frames`;

type Reply = ReturnType<AgentStreamPublisher["requestReplay"]>;

function request(stream: AgentStreamPublisher, ready: Promise<unknown>): Reply {
  stream.trackReady(ready);
  return stream.requestReplay(SESSION);
}

function frames(wire: string | undefined): AgentStreamReplay["frames"] | undefined {
  return wire === undefined ? undefined : (JSON.parse(wire) as AgentStreamReplay).frames;
}

function fixture(
  use: (facts: {
    readonly stream: AgentStreamPublisher;
    readonly notices: number[];
    readonly expire: () => void;
    readonly attach: () => void;
  }) => Promise<void>
): Promise<void> {
  jest.useFakeTimers();
  let time = 0;
  const notices: number[] = [];
  const stream = new AgentStreamPublisher({
    monotonic: () => time,
    now: () => 1_000,
    publish: (_, payload) => {
      const frame = JSON.parse(payload);
      if (frame.kind === "replay-needed") notices.push(frame.seq);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  const facts = {
    stream,
    notices,
    expire: () => {
      time += AGENT_STREAM_REPLAY_WAIT_MS;
      jest.advanceTimersByTime(AGENT_STREAM_REPLAY_WAIT_MS);
    },
    attach: () => stream.attachHistory(SESSION, { read: () => materializedHistory([]) }),
  };
  facts.attach();
  return use(facts).finally(() => {
    stream.reset();
    jest.useRealTimers();
  });
}

test("T15d a ready-only replay waits before arming and announces recovery after expiry", () =>
  fixture(async ({ stream, notices, expire }) => {
    const read = Promise.withResolvers<void>();
    const reply = request(stream, read.promise);
    expect(stream.watched).toBe(false);
    expire();
    expect(frames(await reply)).toEqual([]);
    expect(notices).toEqual([]);
    const row = assistant(2, "ready row");
    stream.record(SUBJECT, row, false, undefined, "journal");
    read.resolve();
    await Promise.resolve();
    expect(notices).toHaveLength(1);
    expect(ids(stream.replay(SESSION).frames)).toEqual(["a2"]);
  }));

test("T15d readiness from before reset cannot arm or publish for a newer generation", () =>
  fixture(async ({ stream, notices, attach }) => {
    const old = Promise.withResolvers<void>();
    const reply = request(stream, old.promise);
    stream.reset();
    attach();
    const current = Promise.withResolvers<void>();
    for (let index = 0; index < 9; index++) request(stream, current.promise);
    old.resolve();
    await Promise.resolve();
    expect(notices).toEqual([]);
    expect(stream.watched).toBe(false);
    expect(await reply).toBeUndefined();
  }));

test("T15d repeated expiry and overflow subscribe to each readiness promise once", () =>
  fixture(async ({ stream, notices, expire }) => {
    const read = Promise.withResolvers<void>();
    const observe = spyOn(read.promise, "then");
    for (let round = 0; round < 20; round++) {
      const replies = Array.from({ length: 10 }, () => request(stream, read.promise));
      expect(replies.filter((reply) => reply instanceof Promise)).toHaveLength(8);
      expire();
      expect((await Promise.all(replies)).map(frames)).toEqual(
        Array.from({ length: 10 }, () => [])
      );
    }
    expect(observe).toHaveBeenCalledTimes(1);
    read.reject(new Error("read failed"));
    await Promise.resolve();
    expect(notices).toHaveLength(1);
  }));

test("T15d replacing a conversation after an empty replay still sends a newer recovery notice", () =>
  fixture(async ({ stream, notices, expire }) => {
    stream.noteViewer();
    stream.publishState(SUBJECT);
    const previous = notices[0];
    if (previous === undefined) throw new Error("Expected the old replay watermark");
    const old = Promise.withResolvers<void>();
    const expired = request(stream, old.promise);
    expire();
    expect(frames(await expired)).toEqual([]);
    expect(notices).toEqual([previous]);

    stream.replaceConversation(SUBJECT, [assistant(2, "new conversation")]);
    old.resolve();
    await Promise.resolve();
    expect(notices).toHaveLength(2);
    expect(notices[1]).toBeGreaterThan(previous);
    expect(ids(stream.replay(SESSION).frames)).toEqual(["a2"]);
  }));

test("T15d whole-branch ordering keeps the visible row before a hidden note on first replay", async () => {
  const branch = [
    assistant(1, "retained"),
    {
      content: "",
      hiddenWhenEmpty: true,
      id: "hidden",
      note: true,
      origin: "notes",
      role: "event",
      sourceEntryId: "hidden",
      timestamp: 2,
    },
  ];
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => materializedHistory(branch) });
  stream.restore(branch, undefined, () => branch);
  expect(ids(frames(await stream.requestReplay(SESSION)) ?? [])).toEqual(["a1"]);
  expect(stream.retained().rows.count).toBe(1);
});

test.each(["is unavailable", "throws"] as const)(
  "T15d a whole-branch supplier that %s settles the replay once",
  async (path) => {
    const branch = [assistant(1, "the current order")];
    const failures: string[] = [];
    let calls = 0;
    const stream = new AgentStreamPublisher({
      failed: (_error, work) => failures.push(work),
      now: () => 1_000,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(SESSION, { read: () => materializedHistory(branch) });
    stream.restore(branch, undefined, () => {
      calls += 1;
      if (path === "throws") throw new Error("unreadable branch");
      return undefined;
    });
    expect(ids(frames(await stream.requestReplay(SESSION)) ?? [])).toEqual(["a1"]);
    expect(stream.watched).toBe(true);
    expect(ids(frames(await stream.requestReplay(SESSION)) ?? [])).toEqual(["a1"]);
    expect(calls).toBe(1);
    expect(failures).toEqual(["ordering"]);
  }
);

test("T15d a queued ordering continuation cannot arm the conversation that replaced it", async () => {
  const branch = [assistant(1, "first"), assistant(2, "second"), assistant(3, "third")];
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => materializedHistory(branch) });
  stream.restore(branch, undefined, () => branch.values());
  let clock = 0;
  const now = spyOn(performance, "now").mockImplementation(() => {
    clock += LOOP_SLICE_MS;
    return clock;
  });
  try {
    stream.noteViewer();
  } finally {
    now.mockRestore();
  }
  expect(stream.watched).toBe(false);
  stream.attachHistory(SESSION, { read: () => materializedHistory(branch) });
  stream.resetConversation(true);
  await Promise.resolve();
  expect(stream.watched).toBe(false);

  const next = [assistant(10, "the replacing conversation")];
  stream.attachHistory(SESSION, { read: () => materializedHistory(next) });
  stream.restore(next, undefined, () => next);
  expect(ids(frames(await stream.requestReplay(SESSION)) ?? [])).toEqual(["a10"]);
  expect(stream.watched).toBe(true);
});

test("T15d an old readiness operation cannot arm a newer operation in the same generation", () =>
  fixture(async ({ stream, notices, expire }) => {
    const old = Promise.withResolvers<void>();
    const current = Promise.withResolvers<void>();
    const priorGeneration = stream.generation;
    const first = request(stream, old.promise);
    const second = request(stream, current.promise);
    expect(stream.generation).toBe(priorGeneration);
    old.resolve();
    await Promise.resolve();
    expect(stream.watched).toBe(false);
    expect(notices).toEqual([]);
    expire();
    expect(frames(await first)).toEqual([]);
    expect(frames(await second)).toEqual([]);
    current.resolve();
    await Promise.resolve();
    expect(stream.watched).toBe(true);
    expect(notices).toHaveLength(1);
  }));
