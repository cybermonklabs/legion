import { describe, expect, test } from "bun:test";

import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WATCH_TTL_MS,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamReplayNeededFrame,
  agentStreamFramesSubject,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until } from "@legion/test-fixtures/wait";
import { olderEvents } from "../test/slow-events";
import {
  type AgentStreamContextTiming,
  type AgentStreamEvent,
  AgentStreamPublisher,
  type AgentStreamSettingsState,
  agentStreamCard,
} from "./agent-stream";
import { LOCAL_ENVOY_NOTICE } from "./envoy-notice";
import { messageTag } from "./injected-user-turns";

function timed(interval: number): AgentStreamContextTiming {
  return { interval, at: interval * 1_000, readAt: interval * 1_000 - 1 };
}

const SUBJECT = "agentstream.s1.frames";

type LiveFrame = AgentStreamFrame | AgentStreamReplayNeededFrame;

const SEQ_START = 1_000 * 1_000;

function harness(startAt = 1_000) {
  const published: LiveFrame[] = [];
  let clock = startAt;
  const publisher = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => {
      const { transcriptSources: _sources, ...frame } = JSON.parse(payload);
      published.push(frame);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    published,
    publisher,
  };
}

function journalHarness() {
  const published: LiveFrame[] = [];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: (_subject, payload) => {
      const { transcriptSources: _sources, ...frame } = JSON.parse(payload);
      published.push(frame);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  return { published, publisher };
}

function unstamped(frames: readonly LiveFrame[]): LiveFrame[] {
  return frames.map((frame) => {
    if (frame.kind !== "message" && frame.kind !== "tool-result") return frame;
    const { publishedAt: _publishedAt, ...rest } = frame;
    return rest;
  });
}

function assistant(timestamp: number, content: unknown[]) {
  return { content, role: "assistant", timestamp };
}

describe("AgentStreamPublisher", () => {
  test("a streamed assistant reply is one message the viewer can key by id", () => {
    const startAt = 1_000;
    const interval = AGENT_STREAM_LIMITS.snapshotIntervalMs;
    const { advance, published, publisher } = harness(startAt);
    publisher.noteViewer();
    publisher.record(SUBJECT, assistant(50, []), true);
    advance(1);
    publisher.record(SUBJECT, assistant(50, [{ text: "H", type: "text" }]), true);
    advance(interval - 1);
    publisher.record(SUBJECT, assistant(50, [{ text: "Hel", type: "text" }]), true);
    advance(interval);
    publisher.record(SUBJECT, assistant(50, [{ text: "Hello", type: "text" }]), false);

    const ids = new Set(
      published.map((frame) => (frame.kind === "message" ? frame.message.id : "tool"))
    );
    expect(ids.size).toBe(1);
    expect(published.map((frame) => (frame.kind === "message" ? frame.message.at : null))).toEqual([
      50, 50, 50,
    ]);
    expect(published.map((frame) => (frame.kind === "message" ? frame.publishedAt : null))).toEqual(
      [startAt, startAt + interval, startAt + 2 * interval]
    );
    expect(published.map((frame) => frame.seq)).toEqual([
      SEQ_START + 1,
      SEQ_START + 3,
      SEQ_START + 4,
    ]);
    const last = published.at(-1);
    expect(last?.kind === "message" && last.message.streaming).toBe(false);
    expect(last?.kind === "message" && last.message.parts).toEqual([
      { text: "Hello", type: "text" },
    ]);

    advance(interval);
    const [replayed] = publisher.replay("s1").frames;
    expect(replayed).toMatchObject({ kind: "message", message: { at: 50 }, seq: last?.seq });
    expect(replayed).not.toHaveProperty("publishedAt");
  });

  test("equal timestamps keep the first insertion order through delayed snapshots and backfill", () => {
    const { advance, published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, assistant(50, []), true);
    const event = {
      id: "z",
      origin: "Oh My Pi background result",
      role: "event",
      timestamp: 50,
    } satisfies AgentStreamEvent;
    publisher.record(SUBJECT, event, false);
    advance(AGENT_STREAM_LIMITS.snapshotIntervalMs);
    publisher.record(SUBJECT, assistant(50, [{ text: "Hello", type: "text" }]), true);
    publisher.record(SUBJECT, assistant(50, [{ text: "Hello there", type: "text" }]), false);
    expect(published.map((frame) => frame.kind === "message" && frame.message.at)).toEqual([
      50, 51, 50, 50,
    ]);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(
      unstamped([published[3], published[1]])
    );

    const resumed = harness();
    resumed.publisher.record(SUBJECT, assistant(50, []), true);
    resumed.publisher.restore([event]);
    resumed.publisher.noteViewer();
    expect(
      resumed.publisher
        .replay("s1")
        .frames.map((frame) => frame.kind === "message" && frame.message.id)
    ).toEqual(["e:z", "a50"]);
  });

  test("the journal commits a settled snapshot without republishing an unchanged position", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const reply = assistant(50, [{ text: "The settled reply.", type: "text" }]);
    const next = user(60, "A later prompt.");
    publisher.record(SUBJECT, reply, false);
    publisher.record(SUBJECT, next, false);
    publisher.record(SUBJECT, reply, false, undefined, "journal");
    publisher.record(SUBJECT, assistant(50, []), false);
    expect(published.map(textOf)).toEqual(["The settled reply.", "A later prompt."]);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(unstamped(published));
  });

  for (const [earlier, wire] of [
    [40, ["The settled reply.", "Oh My Pi background result:", "The settled reply."]],
    [50, ["The settled reply.", "The settled reply.", "Oh My Pi background result:"]],
  ] as const) {
    test(`the journal moves a settled snapshot at ${earlier} written after a row at 50 to a millisecond after that row`, () => {
      const { published, publisher } = journalHarness();
      publisher.noteViewer();
      const reply = assistant(earlier, [{ text: "The settled reply.", type: "text" }]);
      const event = {
        id: "z",
        origin: "Oh My Pi background result",
        role: "event",
        timestamp: 50,
      } satisfies AgentStreamEvent;
      publisher.record(SUBJECT, reply, false);
      publisher.record(SUBJECT, event, false, undefined, "journal");
      publisher.record(SUBJECT, reply, false, undefined, "journal");

      expect(published.map(textOf)).toEqual([...wire]);
      const corrected = [...published]
        .reverse()
        .find((frame) => frame.kind === "message" && frame.message.id === `a${earlier}`);
      const row = published.find((frame) => frame.kind === "message" && frame.message.id === "e:z");
      expect(corrected?.kind === "message" && corrected.message.at).toBe(51);
      expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(
        unstamped([row, corrected].filter((frame) => frame !== undefined))
      );
    });
  }

  test("a picture a person's message carried is the shared placeholder, never its bytes", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [
          { text: "Look at this", type: "text" },
          { data: "the picture's bytes", mime: "image/png", type: "image" },
        ],
        role: "user",
        timestamp: 50,
      },
      false
    );

    const last = published.at(-1);
    expect(last?.kind === "message" && last.message.parts).toEqual([
      { text: "Look at this", type: "text" },
      { text: PICTURE_PLACEHOLDER, type: "text" },
    ]);
  });

  test("an unwatched session neither publishes nor answers a replay, and answers once armed", () => {
    const { published, publisher } = harness();
    publisher.record(SUBJECT, { content: "hi", role: "user", timestamp: 10 }, false);
    publisher.record(SUBJECT, assistant(20, [{ text: "there", type: "text" }]), false);
    expect(published).toEqual([]);
    expect(publisher.replay("s1")).toEqual({
      frames: [],
      session_id: "s1",
      transcriptSources: { kind: "none" },
      v: 1,
    });

    publisher.noteViewer();
    const replay = publisher.replay("s1");
    expect(
      replay.frames.map((frame) => (frame.kind === "message" ? frame.message.role : "tool"))
    ).toEqual(["user", "assistant"]);
    expect(replay).not.toHaveProperty("unwatchedThrough");
    publisher.publishState(SUBJECT);
    expect(published).toEqual([]);
  });

  test("the watch window expires, and a fresh viewer re-arms it", () => {
    const { advance, published, publisher } = harness();
    publisher.attachHistory("s1", { read: () => undefined });
    publisher.restore([assistant(5, [{ text: "native restore", type: "text" }])]);
    publisher.record(agentStreamFramesSubject("other"), assistant(6, []), false);
    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toEqual([{ kind: "replay-needed", seq: SEQ_START + 1, v: 1 }]);
    expect(publisher.replay("s1").unwatchedThrough).toBe(SEQ_START + 1);
    publisher.record(SUBJECT, assistant(10, [{ text: "one", type: "text" }]), false);
    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.record(SUBJECT, assistant(20, [{ text: "two", type: "text" }]), false);
    publisher.record(SUBJECT, assistant(25, [{ text: "also unwatched", type: "text" }]), false);
    expect(published).toHaveLength(2);
    expect(publisher.replay("s1")).toEqual({
      frames: [],
      session_id: "s1",
      transcriptSources: { kind: "none" },
      v: 1,
    });

    publisher.noteViewer();
    expect(publisher.replay("s1").unwatchedThrough).toBe(SEQ_START + 6);
    publisher.publishState(SUBJECT);
    publisher.publishState(SUBJECT);
    expect(published.slice(2)).toEqual([{ kind: "replay-needed", seq: SEQ_START + 6, v: 1 }]);
    publisher.record(SUBJECT, assistant(30, [{ text: "three", type: "text" }]), false);
    expect(published.map(({ kind }) => kind)).toEqual([
      "replay-needed",
      "message",
      "replay-needed",
      "message",
    ]);
    expect(publisher.replay("s1").unwatchedThrough).toBe(published[2]?.seq);

    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toHaveLength(4);
  });

  test("token deltas coalesce, and the settled message is always published", () => {
    const { advance, published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, assistant(50, [{ text: "a", type: "text" }]), true);
    advance(1);
    publisher.record(SUBJECT, assistant(50, [{ text: "ab", type: "text" }]), true);
    advance(1);
    publisher.record(SUBJECT, assistant(50, [{ text: "abc", type: "text" }]), true);
    expect(published).toHaveLength(1);

    publisher.record(SUBJECT, assistant(50, [{ text: "abcd", type: "text" }]), false);
    expect(published).toHaveLength(2);
    const last = published.at(-1);
    expect(last?.kind === "message" && last.message.parts).toEqual([
      { text: "abcd", type: "text" },
    ]);
  });

  test("a tool call and its result travel as separate frames sharing a tool call id", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      assistant(50, [
        { arguments: { command: "ls" }, id: "call-1", name: "bash", type: "toolCall" },
      ]),
      false
    );
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "permission denied", type: "text" }],
        isError: true,
        role: "toolResult",
        timestamp: 60,
        toolCallId: "call-1",
        toolName: "bash",
      },
      false
    );

    const [call, result] = published;
    expect(call?.kind === "message" && call.message.parts).toEqual([
      {
        argsText: '{\n  "command": "ls"\n}',
        title: "ls",
        toolCallId: "call-1",
        toolName: "bash",
        type: "tool-call",
      },
    ]);
    expect(result?.kind === "tool-result" && result.result).toEqual({
      at: 60,
      isError: true,
      output: "permission denied",
      toolCallId: "call-1",
      toolName: "bash",
    });
    expect(result?.kind === "tool-result" && result.publishedAt).toBe(1_000);
  });

  test("a huge tool output is cut to the cap before it leaves the session", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "x".repeat(200_000), type: "text" }],
        role: "toolResult",
        timestamp: 60,
        toolCallId: "call-1",
        toolName: "read",
      },
      false
    );
    const frame = published[0];
    expect(frame?.kind === "tool-result" && frame.result.output).toBe(
      "x".repeat(AGENT_STREAM_LIMITS.toolChars) + AGENT_STREAM_TRUNCATION_SUFFIX
    );
  });

  test("replay keeps the newest frames inside its byte budget, oldest first", () => {
    const { publisher } = harness();
    const body = "y".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    const bytes = JSON.stringify(replay.frames).length;
    expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes);
    expect(replay.frames.length).toBeGreaterThan(0);
    expect(replay.frames.length).toBeLessThan(60);
    const times = replay.frames.flatMap((frame) =>
      frame.kind === "message"
        ? [frame.message.at]
        : frame.kind === "tool-result"
          ? [frame.result.at]
          : []
    );
    expect(times).toEqual([...times].sort((left, right) => left - right));
    expect(times.at(-1)).toBe(60);
  });

  test("a message the host did not stamp stands a millisecond after the row before it", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    expect(publisher.record(SUBJECT, { content: "hi", role: "user" }, false)).toBe(true);
    publisher.record(SUBJECT, assistant(50, [{ text: "A reply.", type: "text" }]), false);
    expect(publisher.record(SUBJECT, { content: "and then", role: "user" }, false)).toBe(true);
    expect(publisher.record(SUBJECT, "not a message", false)).toBe(false);
    const placed = (frames: readonly LiveFrame[]) =>
      frames.flatMap((frame) =>
        frame.kind === "message" ? [[frame.message.id, frame.message.at]] : []
      );
    const expected = [
      ["u0", 0],
      ["a50", 50],
      ["u51", 51],
    ];
    expect(placed(published)).toEqual(expected);
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);
  });

  test("the session's commands are the last frame of a replay inside its UTF-8 budget", () => {
    const { publisher } = harness();
    const body = "🚀".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    publisher.setCommands(
      SUBJECT,
      Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
        description: "界".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars),
        name: `command-${index}`,
        source: "extension" as const,
      }))
    );
    publisher.noteViewer();

    const { frames } = publisher.replay("s1");
    const last = frames.at(-1);
    expect(last).toMatchObject({
      kind: "commands",
    });
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    expect(last?.kind === "commands" && last.commands).toHaveLength(AGENT_STREAM_LIMITS.commands);
  });

  test("the session's commands keep the replay inside its byte budget however their text escapes", () => {
    const { publisher } = harness();
    const body = "🚀".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    const escaped = "\u0001".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars);
    const commands = Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
      description: escaped,
      name: `c-${index}-${"\\".repeat(AGENT_STREAM_LIMITS.commandNameChars - 8)}`.slice(
        0,
        AGENT_STREAM_LIMITS.commandNameChars
      ),
      source: "extension" as const,
    }));
    publisher.setCommands(SUBJECT, commands);
    publisher.noteViewer();

    const { frames } = publisher.replay("s1");
    const last = frames.at(-1);
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    expect(last?.kind).toBe("commands");
    const listed = last?.kind === "commands" ? last.commands.map((command) => command.name) : [];
    expect(listed.length).toBeGreaterThan(0);
    expect(listed.length).toBeLessThan(commands.length);
    expect(listed).toEqual(commands.slice(0, listed.length).map((command) => command.name));
  });

  test("a command name holding a control character is not offered", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setCommands(SUBJECT, [
      { name: "nul\u0000name", source: "extension" },
      { name: "bell\u0007", source: "extension" },
      { name: "del\u007f", source: "extension" },
      { name: "compact", source: "builtin" },
    ]);

    const frame = published.at(-1);
    expect(frame?.kind === "commands" && frame.commands).toEqual([
      { name: "compact", source: "builtin" },
    ]);
  });

  test("a changed command list is published at once, and an unchanged one is not", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.setCommands(SUBJECT, [
      { name: "compact", source: "builtin" },
      { name: "skill:dispatch", source: "skill" },
    ]);

    expect(
      published.map((frame) => (frame.kind === "commands" ? frame.commands.length : -1))
    ).toEqual([1, 2]);
  });

  test("a command list keeps each typable name once", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setCommands(SUBJECT, [
      { name: "compact", source: "builtin", terminalOnly: undefined },
      { name: "two words", source: "prompt" },
      { name: "", source: "extension" },
      { name: "compact", source: "extension" },
      { name: "new", source: "builtin", terminalOnly: true },
    ]);

    const frame = published.at(-1);
    expect(frame?.kind === "commands" && frame.commands).toEqual([
      { name: "compact", source: "builtin" },
      { name: "new", source: "builtin", terminalOnly: true },
    ]);
  });

  test("caps the command count and description, and drops a name it would change", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setCommands(SUBJECT, [
      {
        description: "d".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars + 100),
        name: "n".repeat(AGENT_STREAM_LIMITS.commandNameChars + 1),
        source: "extension" as const,
      },
      ...Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
        description: "d".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars + 100),
        name: `command-${index}`,
        source: "extension" as const,
      })),
      { name: "after-the-cap", source: "extension" as const },
    ]);

    const frame = published.at(-1);
    expect(frame?.kind === "commands" && frame.commands).toHaveLength(AGENT_STREAM_LIMITS.commands);
    expect(
      frame?.kind === "commands" &&
        frame.commands.every(
          (command) => command.name.length <= AGENT_STREAM_LIMITS.commandNameChars
        )
    ).toBe(true);
    expect(
      frame?.kind === "commands" &&
        frame.commands.every(
          (command) =>
            command.description === undefined ||
            command.description.length <=
              AGENT_STREAM_LIMITS.commandDescriptionChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
        )
    ).toBe(true);
    expect(
      frame?.kind === "commands" &&
        frame.commands.some(
          (command) => command.name === "n".repeat(AGENT_STREAM_LIMITS.commandNameChars)
        )
    ).toBe(false);
    expect(
      frame?.kind === "commands" &&
        frame.commands.some((command) => command.name === "after-the-cap")
    ).toBe(false);
  });
});

describe("the session's turn state", () => {
  const idle = { reason: "No turn is running.", running: false, stoppable: false } as const;
  const running = { running: true, stoppable: true, turnId: "turn-1" } as const;

  test("a turn state opens every replay's tail, before the settings, the context and the commands, which stay last", () => {
    const { publisher } = harness();
    publisher.record(SUBJECT, assistant(50, [{ text: "Working on it.", type: "text" }]), false);
    publisher.setTurn(SUBJECT, idle);
    publisher.setSettings(SUBJECT, { reported: false });
    publisher.setContext(SUBJECT, { contextWindow: 32_768, percent: 25, tokens: 8_192 });
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.setTurn(SUBJECT, running);
    publisher.noteViewer();

    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind)).toEqual([
      "message",
      "turn",
      "settings",
      "context",
      "commands",
    ]);
    expect(frames[1]).toEqual({
      ...running,
      kind: "turn",
      seq: SEQ_START + 6,
      v: AGENT_STREAM_PROTOCOL,
    });
  });

  test("a turn state that differs is published at once to a watched session, kept unpublished otherwise, and sent to a viewer that arms the publisher", () => {
    const { published, publisher } = harness();
    publisher.setTurn(SUBJECT, running);
    publisher.setTurn(SUBJECT, idle);
    publisher.publishState(SUBJECT);
    expect(published).toEqual([]);
    expect(publisher.replay("s1").frames).toEqual([]);

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toEqual([
      { ...idle, kind: "turn", seq: SEQ_START + 2, v: AGENT_STREAM_PROTOCOL },
    ]);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(published);

    const changed = { ...idle, reason: "This session cannot stop turns." };
    publisher.setTurn(SUBJECT, changed);
    expect(published).toHaveLength(2);
    expect(published[1]).toEqual({
      ...changed,
      kind: "turn",
      seq: SEQ_START + 3,
      v: AGENT_STREAM_PROTOCOL,
    });
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(published.slice(1));
  });

  test("a turn state equal to the slot publishes nothing", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setTurn(SUBJECT, running);
    publisher.setTurn(SUBJECT, { turnId: running.turnId, stoppable: true, running: true });
    expect(published).toHaveLength(1);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(published);

    publisher.setTurn(SUBJECT, { ...running, turnId: "turn-2" });
    expect(published).toHaveLength(2);
    expect(published[1]).toMatchObject({ seq: SEQ_START + 2, turnId: "turn-2" });
  });

  test("the commands keep the prefix that fits the budget after the turn frame", () => {
    const state = { ...idle, reason: "界".repeat(AGENT_STREAM_LIMITS.stopReasonChars) };
    const settings: AgentStreamSettingsState = {
      models: ["custom/model"],
      reported: true,
      thinking: null,
    };
    const commands = [
      { name: "compact", source: "builtin" },
      { name: "resume", source: "builtin" },
    ] as const;
    const encoder = new TextEncoder();

    const sizing = harness().publisher;
    sizing.noteViewer();
    sizing.setSettings(SUBJECT, settings);
    sizing.setCommands(SUBJECT, commands);
    sizing.setTurn(SUBJECT, state);
    const fullTailBytes = encoder.encode(JSON.stringify(sizing.replay("s1").frames)).length;
    const padding = AGENT_STREAM_LIMITS.historyBytes - fullTailBytes + 1;

    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setSettings(SUBJECT, { ...settings, models: [`custom/model${"x".repeat(padding)}`] });
    publisher.setCommands(SUBJECT, commands);
    publisher.record(SUBJECT, assistant(50, [{ text: "Working on it.", type: "text" }]), false);
    const beforeTurn = publisher.replay("s1").frames;
    expect(beforeTurn.map((frame) => frame.kind)).toEqual(["message", "settings", "commands"]);
    expect(beforeTurn.at(-1)).toMatchObject({ commands });

    publisher.setTurn(SUBJECT, state);
    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind)).toEqual(["turn", "settings", "commands"]);
    const last = frames.at(-1);
    expect(last?.kind === "commands" && last.commands).toEqual(commands.slice(0, 1));
    expect(published.slice(-2)).toEqual([frames[0], frames[2]]);
    expect(encoder.encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );

    publisher.setTurn(SUBJECT, running);
    const restored = publisher.replay("s1").frames;
    const restoredTurn = restored.find((frame) => frame.kind === "turn");
    const restoredCommands = restored.at(-1);
    if (restoredTurn === undefined || restoredCommands?.kind !== "commands") {
      throw new Error("The replay lost the turn or command frame");
    }
    expect(restoredCommands.commands).toEqual(commands);
    expect(published.slice(-2)).toEqual([restoredTurn, restoredCommands]);
    expect(encoder.encode(JSON.stringify(restored)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );

    const beforeIdle = published.length;
    publisher.setTurn(SUBJECT, idle);
    const unchanged = publisher.replay("s1").frames;
    const idleTurn = unchanged.find((frame) => frame.kind === "turn");
    if (idleTurn === undefined) throw new Error("The replay lost the idle turn frame");
    expect(published.slice(beforeIdle)).toEqual([idleTurn]);
    expect(unchanged.at(-1)).toEqual(restoredCommands);
  });

  test("reset forgets the turn state, and the sequence keeps rising", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setTurn(SUBJECT, running);
    publisher.reset();

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(publisher.replay("s2").frames).toEqual([]);
    expect(published).toHaveLength(1);

    publisher.setTurn(SUBJECT, running);
    expect(published.map((frame) => frame.seq)).toEqual([SEQ_START + 1, SEQ_START + 2]);
    expect<readonly LiveFrame[]>(publisher.replay("s2").frames).toEqual(published.slice(1));
  });
});

describe("the session's settings", () => {
  const settings: AgentStreamSettingsState = {
    model: "anthropic/claude-opus-5",
    models: ["anthropic/claude-opus-5", "openai/gpt-5.5"],
    reported: true,
    thinking: { level: "auto", levels: ["off", "auto", "low", "high"] },
  };

  test("are published only when they change, and only while a viewer is attached", () => {
    const { advance, published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.setSettings(SUBJECT, settings);
    publisher.setSettings(SUBJECT, { ...settings, model: "openai/gpt-5.5" });
    publisher.setSettings(SUBJECT, { ...settings, model: "openai/gpt-5.5" });
    publisher.setSettings(SUBJECT, { ...settings, model: "openai/gpt-5.5", thinking: null });
    expect(published).toEqual([
      {
        kind: "settings",
        model: "openai/gpt-5.5",
        models: ["anthropic/claude-opus-5", "openai/gpt-5.5"],
        reported: true,
        seq: SEQ_START + 2,
        thinking: { level: "auto", levels: ["off", "auto", "low", "high"] },
        v: 1,
      },
      {
        kind: "settings",
        model: "openai/gpt-5.5",
        models: ["anthropic/claude-opus-5", "openai/gpt-5.5"],
        reported: true,
        seq: SEQ_START + 3,
        thinking: null,
        v: 1,
      },
    ]);

    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.setSettings(SUBJECT, { reported: false });
    expect(published).toHaveLength(2);
    publisher.noteViewer();
    expect(publisher.replay("s1").frames).toEqual([
      { kind: "settings", reported: false, seq: SEQ_START + 4, v: 1 },
    ]);
  });

  test("name a model exactly as the host does, however long its id", () => {
    const { published, publisher } = harness();
    const long = `custom/${"x".repeat(AGENT_STREAM_LIMITS.modelChars * 2)}`;
    publisher.noteViewer();
    publisher.setSettings(SUBJECT, { ...settings, model: long, models: [long] });

    expect(published.at(-1)).toMatchObject({ model: long, models: [long] });
  });

  test("keep 5,000 models whole beside the longest escaped command list, inside the replay budget", () => {
    const { published, publisher } = harness();
    const body = "🚀".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    const escaped = "\u0001".repeat(AGENT_STREAM_LIMITS.commandDescriptionChars);
    const commands = Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
      description: escaped,
      name: `c-${index}-${"\\".repeat(AGENT_STREAM_LIMITS.commandNameChars - 8)}`.slice(
        0,
        AGENT_STREAM_LIMITS.commandNameChars
      ),
      source: "extension" as const,
    }));
    const models = Array.from(
      { length: 5_000 },
      (_, index) =>
        `provider-${index % 7}/model-${String(index).padStart(5, "0")}-preview-2026-10-25`
    );
    publisher.noteViewer();
    publisher.setCommands(SUBJECT, commands);
    publisher.setSettings(SUBJECT, { ...settings, models });

    const { frames } = publisher.replay("s1");
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    const replayedSettings = frames.at(-2);
    const replayedCommands = frames.at(-1);
    expect(replayedSettings?.kind === "settings" && replayedSettings.reported).toBe(true);
    expect(
      replayedSettings?.kind === "settings" && replayedSettings.reported && replayedSettings.models
    ).toEqual(models);
    expect(replayedCommands?.kind).toBe("commands");
    const listed =
      replayedCommands?.kind === "commands"
        ? replayedCommands.commands.map((command) => command.name)
        : [];
    expect(listed.length).toBeGreaterThan(0);
    expect(listed).toEqual(commands.slice(0, listed.length).map((command) => command.name));
    expect(replayedSettings).toEqual(published.findLast((frame) => frame.kind === "settings"));
    expect(replayedCommands).toEqual(published.findLast((frame) => frame.kind === "commands"));
  });

  test("go with the conversation when the session is replaced", () => {
    const { published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    publisher.reset();
    publisher.noteViewer();
    expect(publisher.replay("s2").frames).toEqual([]);

    publisher.setSettings(SUBJECT, settings);
    expect(published.map((frame) => frame.kind)).toEqual(["settings"]);
  });

  test("as kept unwatched, go to a viewer once it is attached, with the command list after them", () => {
    const { published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.publishState(SUBJECT);
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toEqual([...publisher.replay("s1").frames]);
    expect(published.map((frame) => frame.kind)).toEqual(["settings", "commands"]);
  });
});

describe("the session's context usage", () => {
  const settings: AgentStreamSettingsState = {
    model: "anthropic/claude-opus-5",
    models: ["anthropic/claude-opus-5"],
    reported: true,
    thinking: null,
  };

  test("reaches a viewer as the newest reading, and an unwatched session sends none", () => {
    const { published, publisher } = harness();
    publisher.setContext(SUBJECT, { contextWindow: 200_000, percent: 5, tokens: 10_000 }, timed(1));
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 20, tokens: 40_000 },
      timed(2)
    );
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 31.5, tokens: 63_000 },
      timed(3)
    );
    expect(published).toEqual([
      {
        contextWindow: 200_000,
        ...timed(2),
        kind: "context",
        seq: SEQ_START + 2,
        tokens: 40_000,
        v: 1,
      },
      {
        contextWindow: 200_000,
        ...timed(3),
        kind: "context",
        seq: SEQ_START + 3,
        tokens: 63_000,
        v: 1,
      },
    ]);
    publisher.setContext(
      SUBJECT,
      { contextWindow: 1_000_000, percent: 6.3, tokens: 63_000 },
      timed(5)
    );
    expect(published.at(-1)).toEqual({
      contextWindow: 1_000_000,
      ...timed(5),
      kind: "context",
      seq: SEQ_START + 4,
      tokens: 63_000,
      v: 1,
    });
    expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });

  test("keeps the interval an unchanged reading went out in", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const usage = { contextWindow: 200_000, percent: 25, tokens: 50_000 };
    publisher.setContext(SUBJECT, usage, timed(1));
    publisher.setContext(SUBJECT, usage, timed(2));

    expect(published.map((frame) => (frame.kind === "context" ? frame.interval : 0))).toEqual([1]);
    expect(publisher.replay("s1").frames).toEqual([published[0] as AgentStreamFrame]);
  });

  test("carries no record of the reading when the caller gives none", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 200_000, percent: 25, tokens: 50_000 });
    publisher.setContext(SUBJECT, undefined);

    expect(published).toEqual([
      { contextWindow: 200_000, kind: "context", seq: SEQ_START + 1, tokens: 50_000, v: 1 },
      { kind: "context-cleared", seq: SEQ_START + 2, v: 1 },
    ]);
    expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });

  test("is not sent for a reading a viewer would draw a false ring from", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 200_000, percent: null, tokens: 0 }, timed(2));
    expect(published).toEqual([]);
    expect(publisher.replay("s1").frames).toEqual([]);

    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 25, tokens: 50_000 },
      timed(4)
    );
    publisher.setContext(SUBJECT, { contextWindow: 200_000, percent: null, tokens: 0 }, timed(5));
    expect(published).toEqual([
      {
        contextWindow: 200_000,
        ...timed(4),
        kind: "context",
        seq: SEQ_START + 1,
        tokens: 50_000,
        v: 1,
      },
    ]);
    expect(publisher.replay("s1").frames).toEqual([published[0] as AgentStreamFrame]);
  });

  for (const [answer, usage] of [
    ["a window of zero", { contextWindow: 0, percent: 0, tokens: 8_192 }],
    ["no usage", undefined],
  ] as const) {
    test(`is cleared when the host answers ${answer}`, () => {
      const { published, publisher } = harness();
      publisher.noteViewer();
      publisher.setContext(
        SUBJECT,
        { contextWindow: 32_768, percent: 25, tokens: 8_192 },
        timed(1)
      );
      publisher.setContext(SUBJECT, usage, timed(2));

      expect(published).toEqual([
        {
          contextWindow: 32_768,
          ...timed(1),
          kind: "context",
          seq: SEQ_START + 1,
          tokens: 8_192,
          v: 1,
        },
        { ...timed(2), kind: "context-cleared", seq: SEQ_START + 2, v: 1 },
      ]);
      expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
    });
  }

  test("is cleared once, however many answers of no window follow", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 32_768, percent: 25, tokens: 8_192 }, timed(1));
    publisher.setContext(SUBJECT, { contextWindow: 0, percent: 0, tokens: 8_192 }, timed(2));
    publisher.setContext(SUBJECT, undefined, timed(3));
    expect(published.map((frame) => frame.kind)).toEqual(["context", "context-cleared"]);
    expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
    expect(published.at(-1)).toMatchObject(timed(2));

    publisher.setContext(SUBJECT, { contextWindow: 32_768, percent: 50, tokens: 16_384 }, timed(4));
    expect(published.at(-1)).toMatchObject({ kind: "context", seq: SEQ_START + 3 });
  });

  test("is sent again after a clear, even when it reads as the reading before the clear", () => {
    const { published, publisher } = harness();
    const usage = { contextWindow: 32_768, percent: 25, tokens: 8_192 };
    publisher.noteViewer();
    publisher.setContext(SUBJECT, usage, timed(1));
    publisher.setContext(SUBJECT, { contextWindow: 0, percent: 0, tokens: 8_192 }, timed(2));
    publisher.setContext(SUBJECT, usage, timed(3));

    expect(published).toEqual([
      {
        contextWindow: 32_768,
        ...timed(1),
        kind: "context",
        seq: SEQ_START + 1,
        tokens: 8_192,
        v: 1,
      },
      { ...timed(2), kind: "context-cleared", seq: SEQ_START + 2, v: 1 },
      {
        contextWindow: 32_768,
        ...timed(3),
        kind: "context",
        seq: SEQ_START + 3,
        tokens: 8_192,
        v: 1,
      },
    ]);
    expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });

  test("is cleared before any reading, since a page may still draw an earlier process's ring", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 0, percent: 0, tokens: 0 }, timed(1));

    expect(published).toEqual([{ ...timed(1), kind: "context-cleared", seq: SEQ_START + 1, v: 1 }]);
    expect(publisher.replay("s1").frames).toEqual([published[0] as AgentStreamFrame]);
  });

  test("is sent for tokens the host reports without a percentage", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: null, tokens: 50_000 },
      timed(1)
    );

    expect(published).toEqual([
      {
        contextWindow: 200_000,
        ...timed(1),
        kind: "context",
        seq: SEQ_START + 1,
        tokens: 50_000,
        v: 1,
      },
    ]);
  });

  test("as kept unwatched, goes to a viewer once it is attached", () => {
    const { published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 25, tokens: 50_000 },
      timed(1)
    );
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.publishState(SUBJECT);
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toEqual([...publisher.replay("s1").frames]);
    expect(published.map((frame) => frame.kind)).toEqual(["settings", "context", "commands"]);
  });

  test("as cleared unwatched, goes to a viewer once it is attached, in the reading's place", () => {
    const { published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 25, tokens: 50_000 },
      timed(1)
    );
    publisher.setContext(SUBJECT, undefined, timed(2));
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.publishState(SUBJECT);
    expect(published).toEqual([]);

    publisher.noteViewer();
    publisher.publishState(SUBJECT);
    expect(published).toEqual([...publisher.replay("s1").frames]);
    expect(published.map((frame) => frame.kind)).toEqual([
      "settings",
      "context-cleared",
      "commands",
    ]);
  });

  const models = Array.from({ length: 5_000 }, (_, index) =>
    `provider-${index % 7}/model-${String(index).padStart(5, "0")}`.padEnd(100, "-")
  );
  const commands = Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
    name: `c-${index}`,
    source: "builtin" as const,
  }));
  const crowded = (): AgentStreamPublisher => {
    const { publisher } = harness();
    publisher.noteViewer();
    publisher.setSettings(SUBJECT, { ...settings, models });
    publisher.setCommands(SUBJECT, commands);
    return publisher;
  };
  const listed = (publisher: AgentStreamPublisher): number => {
    const last = publisher.replay("s1").frames.at(-1);
    return last?.kind === "commands" ? last.commands.length : -1;
  };

  test("takes its room from the command list, not from the replay's budget", () => {
    const withoutContext = crowded();
    const publisher = crowded();
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 25, tokens: 50_000 },
      timed(1)
    );

    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind)).toEqual(["settings", "context", "commands"]);
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    expect(listed(withoutContext)).toBeGreaterThan(0);
    expect(listed(withoutContext)).toBeLessThan(commands.length);
    expect(listed(publisher)).toBeLessThan(listed(withoutContext));
  });

  test("takes the clearing frame's room from the command list too", () => {
    const withoutContext = crowded();
    const publisher = crowded();
    publisher.setContext(SUBJECT, undefined, timed(1));

    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind)).toEqual(["settings", "context-cleared", "commands"]);
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    expect(listed(withoutContext)).toBeLessThan(commands.length);
    expect(listed(publisher)).toBeLessThan(listed(withoutContext));
  });

  test("goes with the conversation when the session is replaced", () => {
    const { published, publisher } = harness();
    const usage = { contextWindow: 200_000, percent: 25, tokens: 50_000 };
    publisher.noteViewer();
    publisher.setContext(SUBJECT, usage, timed(1));
    publisher.reset();
    publisher.noteViewer();
    expect(publisher.replay("s2").frames).toEqual([]);

    publisher.setContext(SUBJECT, usage, timed(2));
    expect(published.map((frame) => frame.kind)).toEqual(["context", "context"]);
    expect(publisher.replay("s2").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });

  test("a clear goes with the conversation when the session is replaced", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 32_768, percent: 25, tokens: 8_192 }, timed(1));
    publisher.setContext(SUBJECT, undefined, timed(2));
    publisher.reset();
    publisher.noteViewer();
    expect(publisher.replay("s2").frames).toEqual([]);

    publisher.setContext(SUBJECT, undefined, timed(3));
    expect(published.map((frame) => frame.kind)).toEqual([
      "context",
      "context-cleared",
      "context-cleared",
    ]);
    expect(publisher.replay("s2").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });
});

describe("a message the host has settled", () => {
  test("is not reopened by the updates that arrive after its end", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, assistant(50, [{ text: "Hello there", type: "text" }]), false);
    for (let index = 0; index < 3; index += 1) {
      const late = publisher.record(
        SUBJECT,
        assistant(50, [{ text: "Hello", type: "text" }]),
        true
      );
      expect(late).toBe(false);
    }

    expect(published).toHaveLength(1);
    const replayed = publisher.replay("s1").frames;
    expect(replayed).toHaveLength(1);
    const frame = replayed[0];
    expect(frame?.kind === "message" && frame.message.streaming).toBe(false);
    expect(frame?.kind === "message" && frame.message.parts).toEqual([
      { text: "Hello there", type: "text" },
    ]);
  });
});

describe("the session this publisher serves", () => {
  test.each(["branch", "session"])(
    "takes none of the previous conversation into a new %s",
    (change) => {
      const { published, publisher } = harness();
      const history = { read: () => undefined };
      publisher.attachHistory("s1", history);
      publisher.record(SUBJECT, assistant(50, [{ text: "the old session", type: "text" }]), false);
      publisher.noteViewer();
      expect(publisher.replay("s1").frames).toHaveLength(1);
      expect(publisher.replay("s1").unwatchedThrough).toBe(SEQ_START + 2);

      if (change === "session") {
        publisher.reset();
        expect(publisher.watched).toBe(false);
        publisher.noteViewer();
      } else {
        publisher.resetConversation();
        expect(publisher.watched).toBe(true);
      }
      const next = change === "session" ? "s2" : "s1";
      publisher.attachHistory(next, history);
      publisher.publishState(agentStreamFramesSubject(next));
      const notice: AgentStreamReplayNeededFrame = {
        kind: "replay-needed",
        seq: SEQ_START + 3,
        v: 1,
      };
      expect(published).toEqual([notice]);
      expect(publisher.replay(next)).toEqual({
        earlier: null,
        frames: [],
        seq: 1_000_003,
        session_id: next,
        transcriptSources: { kind: "none" },
        unwatchedThrough: notice.seq,
        v: 1,
      });
    },
    210_000
  );

  test("numbers every frame of a later process above every frame of an earlier one, across resets", () => {
    const settings: AgentStreamSettingsState = {
      model: "openai/gpt-5-nano",
      models: ["openai/gpt-5-nano"],
      reported: true,
      thinking: { level: "medium", levels: ["minimal", "medium"] },
    };
    const run = (startAt: number) => {
      const { published, publisher } = harness(startAt);
      publisher.noteViewer();
      publisher.setSettings(SUBJECT, settings);
      publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
      for (let index = 0; index < 300; index += 1) {
        publisher.record(SUBJECT, assistant(index, [{ text: `${index}`, type: "text" }]), false);
      }
      const before = [...published, ...publisher.replay("s1").frames].map((frame) => frame.seq);
      published.length = 0;
      publisher.reset();
      publisher.noteViewer();
      publisher.setSettings(SUBJECT, {
        ...settings,
        thinking: { level: "minimal", levels: ["minimal", "medium"] },
      });
      publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
      publisher.record(SUBJECT, assistant(1, [{ text: "after", type: "text" }]), false);
      const after = [...published, ...publisher.replay("s1").frames].map((frame) => frame.seq);
      expect(before.length * after.length).toBeGreaterThan(0);
      return { after, before };
    };

    const earlier = run(1_000);
    expect(Math.min(...earlier.after)).toBeGreaterThan(Math.max(...earlier.before));

    const later = run(1_001);
    expect(Math.min(...later.before, ...later.after)).toBeGreaterThan(
      Math.max(...earlier.before, ...earlier.after)
    );
  });
});

describe("an unwatched session", () => {
  test("does not read a streaming message's content until someone asks for it", () => {
    const { publisher } = harness();
    let reads = 0;
    const parts = [{ text: "x".repeat(4_000), type: "text" }];
    const message = {
      role: "assistant",
      timestamp: 50,
      get content() {
        reads += 1;
        return parts;
      },
    };
    for (let index = 0; index < 500; index += 1) {
      publisher.record(SUBJECT, message, true);
    }
    expect(reads).toBe(0);

    publisher.noteViewer();
    expect(publisher.replay("s1").frames).toHaveLength(1);
    expect(reads).toBe(1);
  });
});

describe("the replay budget", () => {
  test("is measured in the bytes NATS counts, not in characters", () => {
    const { publisher } = harness();
    const wide = "\u2500\u4e2d".repeat(AGENT_STREAM_LIMITS.partChars / 2);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: wide, type: "text" }]), false);
    }
    publisher.noteViewer();
    const frames = publisher.replay("s1").frames;
    const bytes = new TextEncoder().encode(JSON.stringify(frames)).length;
    expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes);
    expect(frames.length).toBeGreaterThan(0);
  });
});

function user(timestamp: number, text: string) {
  return { content: [{ text, type: "text" }], role: "user", timestamp };
}

function dispatchIds(frames: readonly LiveFrame[]): (string | undefined)[] {
  return frames.map((frame) =>
    frame.kind === "message" ? frame.message.dispatchMessageId : undefined
  );
}

describe("a user turn a Dispatch message became", () => {
  test("carries the id it was recorded with on every later frame of that message and in the replay", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, user(10, "Where is the dashboard?"), true, "m-1");
    publisher.record(SUBJECT, user(10, "Where is the dashboard?"), false);
    publisher.record(SUBJECT, user(30, "typed at the terminal"), false);
    publisher.record(SUBJECT, assistant(20, [{ text: "At /dash.", type: "text" }]), false);

    expect(dispatchIds(published)).toEqual(["m-1", "m-1", undefined, undefined]);
    expect(dispatchIds(publisher.replay("s1").frames)).toEqual(["m-1", undefined, undefined]);
  });

  test("keeps two tagged user messages stamped in the same millisecond apart", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, { ...user(10, "ship it"), tag: "m-1" }, false, "m-1");
    publisher.record(SUBJECT, { ...user(10, "ship it"), tag: "m-2" }, false, "m-2");

    const frames = publisher.replay("s1").frames;
    expect(dispatchIds(frames)).toEqual(["m-1", "m-2"]);
    const ids = frames.map((frame) => (frame.kind === "message" ? frame.message.id : undefined));
    expect(new Set(ids).size).toBe(2);
    expect(dispatchIds(published)).toEqual(["m-1", "m-2"]);
  });

  test("goes with the conversation when the session is replaced", () => {
    const { published, publisher } = harness();
    publisher.record(SUBJECT, user(10, "ship it"), false, "m-1");
    publisher.reset();
    publisher.noteViewer();
    publisher.record(SUBJECT, user(10, "ship it"), false);

    expect(dispatchIds(published)).toEqual([undefined]);
  });
});

describe("a message whose host stream id is empty", () => {
  test.each(["user", "assistant"] as const)(
    "keeps two %s messages of different times apart",
    (role) => {
      const { publisher } = harness();
      publisher.noteViewer();
      const message = (timestamp: number, text: string) => ({
        content: [{ text, type: "text" }],
        role,
        streamId: "",
        timestamp,
      });
      publisher.record(SUBJECT, message(10, "first"), false);
      publisher.record(SUBJECT, message(20, "second"), false);

      const frames = publisher.replay("s1").frames.filter((frame) => frame.kind === "message");
      expect(frames.map(textOf)).toEqual(["first", "second"]);
      const ids = frames.map((frame) => (frame.kind === "message" ? frame.message.id : undefined));
      expect(new Set(ids).size).toBe(2);
    },
    210_000
  );
});

describe("the model that produced an assistant turn", () => {
  test("combines provider and model from the host message onto the published frame", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "Hi", type: "text" }],
        model: "claude-opus-5",
        provider: "anthropic",
        role: "assistant",
        timestamp: 50,
      },
      false
    );
    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.model).toBe("anthropic/claude-opus-5");
  });

  test("carries none when the host names only one of the pair", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      { content: [], model: "claude-opus-5", role: "assistant", timestamp: 50 },
      false
    );
    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.model).toBeUndefined();
  });

  test("never reaches a user message, even when its host object names one", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: "ship it",
        model: "claude-opus-5",
        provider: "anthropic",
        role: "user",
        timestamp: 10,
      },
      false
    );
    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.model).toBeUndefined();
  });

  test("switches with the session's own model on the next turn", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "first", type: "text" }],
        model: "claude-opus-5",
        provider: "anthropic",
        role: "assistant",
        timestamp: 10,
      },
      false
    );
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "second", type: "text" }],
        model: "claude-sonnet-5",
        provider: "anthropic",
        role: "assistant",
        timestamp: 20,
      },
      false
    );
    expect(published.map((frame) => frame.kind === "message" && frame.message.model)).toEqual([
      "anthropic/claude-opus-5",
      "anthropic/claude-sonnet-5",
    ]);
  });

  test("carries none when the host names an empty provider or an empty model", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      { content: [], model: "claude-opus-5", provider: "", role: "assistant", timestamp: 50 },
      false
    );
    publisher.record(
      SUBJECT,
      { content: [], model: "", provider: "anthropic", role: "assistant", timestamp: 60 },
      false
    );
    expect(published.map((frame) => frame.kind === "message" && frame.message.model)).toEqual([
      undefined,
      undefined,
    ]);
  });

  test("caps an oversized combined model before it leaves the session", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const oversized = "x".repeat(AGENT_STREAM_LIMITS.modelChars);
    publisher.record(
      SUBJECT,
      { content: [], model: oversized, provider: "anthropic", role: "assistant", timestamp: 50 },
      false
    );
    const frame = published[0];
    const model = frame?.kind === "message" ? frame.message.model : undefined;
    expect(model).toBe(
      `anthropic/${oversized}`.slice(0, AGENT_STREAM_LIMITS.modelChars) +
        AGENT_STREAM_TRUNCATION_SUFFIX
    );
  });
});

const BRIEF = [
  "alice started you with the session launcher; this is their request:",
  "",
  "Work on the Dispatch issue ACME-1: https://dispatch.example/issues/ACME-1.",
].join("\n");

function rendered(fields: Record<string, unknown>): string {
  return renderInbound(
    JSON.stringify({
      event_id: "event-1",
      source: "agent",
      source_event_id: "agent.event-1",
      topic: "notifications.agent.s1",
      dedupe_key: "agent.event-1",
      issued_at: 1,
      payload_summary: "message",
      trace_id: "trace-1",
      ...fields,
    }),
    "s1"
  ).content;
}

function card(timestamp: number, content: unknown, details: object = {}, display = true) {
  return { content, customType: "envoy-message", details, display, role: "custom", timestamp };
}

function textOf(frame: LiveFrame | undefined): string | undefined {
  if (frame?.kind !== "message") return undefined;
  return frame.message.parts.map((part) => (part.type === "text" ? part.text : "")).join("");
}

describe("an Envoy card the session displays", () => {
  test("streams in its place as a user message saying who sent it and the whole of what they wrote", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const brief = rendered({
      payload: BRIEF,
      payload_summary: `${BRIEF.slice(0, 40)}…`,
      source: "envoy",
      topic: "notifications.role.alice-acme-1",
    });
    publisher.record(SUBJECT, card(20, brief, { envoyCard: "card-1", event_id: "event-1" }), true);
    publisher.record(SUBJECT, card(20, brief, { envoyCard: "card-1", event_id: "event-1" }), false);
    publisher.record(SUBJECT, assistant(30, [{ text: "ready", type: "text" }]), false);

    const frame = published[1];
    expect(frame?.kind === "message" && frame.message).toEqual({
      at: 20,
      id: "c20:card-1",
      parts: [{ text: `Envoy message from envoy:\n\n${BRIEF}`, type: "text" }],
      role: "user",
      streaming: false,
    });
    const replayed = publisher.replay("s1").frames;
    expect(replayed.map((each) => (each.kind === "message" ? each.message.id : each.kind))).toEqual(
      ["c20:card-1", "a30"]
    );
    expect(JSON.stringify(replayed)).toContain(BRIEF.split(";")[0] ?? BRIEF);
  });

  test("keeps a long Envoy card intact inside the replay byte budget", () => {
    const { published, publisher } = harness();
    const words = "context ".repeat(3_000) + "The last words.";
    publisher.noteViewer();
    publisher.record(SUBJECT, card(20, rendered({ payload: words })), false);
    expect(textOf(published[0])).toBe(`Envoy message from agent:\n\n${words}`);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(unstamped(published));
  });

  test("names the agent that sent it, and a short message's words from its summary", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const peer = "01a0cccc-dddd-7eee-ffff-0123456789ab";
    publisher.record(
      SUBJECT,
      card(10, rendered({ payload_summary: "The review is done.", source_session: peer })),
      false
    );

    expect(textOf(published[0])).toBe(`Envoy message from ${peer}:\n\nThe review is done.`);
  });

  test("writes the note a card adds under the words it brings", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const peer = "01a0cccc-dddd-7eee-ffff-0123456789ab";
    const named = "01a0aaaa-bbbb-7ccc-dddd-eeeeeeeeeeee";
    publisher.record(
      SUBJECT,
      card(10, rendered({ payload: `Ask ${named} about it.`, source_session: peer })),
      false
    );

    expect(textOf(published[0])).toBe(
      [
        `Envoy message from ${peer}:`,
        `Ask ${named} about it.`,
        `note: body names session ${named}; the sender is ${peer}`,
      ].join("\n\n")
    );
  });

  test("shows a card whose message is empty whole and verbatim", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const empty = rendered({ payload: "", payload_summary: "Nothing here." });
    expect(empty).toContain('  message: ""');
    publisher.record(SUBJECT, card(10, empty), false);

    expect(textOf(published[0])).toBe(`Envoy message from agent:\n\n\`\`\`\n${empty}\n\`\`\``);
  });

  test("shows a Dispatch event's card, and any card with no words of a sender, whole and verbatim", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const event = rendered({
      source: "dispatch",
      payload: JSON.stringify({
        id: 1,
        issue_key: "ACME-1",
        seq: 7,
        type: "issue.updated",
        actor: { kind: "user", id: "alice" },
        notify: true,
        created_at: "2026-11-22T00:00:00Z",
        payload: { title: "Ship it", status: "in_progress" },
      }),
    });
    const notice = "The session id changed.\n```\nkept\n```";
    publisher.record(SUBJECT, card(10, event, { event_id: "dispatch-1" }), false);
    publisher.record(SUBJECT, card(20, notice, LOCAL_ENVOY_NOTICE), false);

    expect(textOf(published[0])).toBe(`Envoy message from dispatch:\n\n\`\`\`\n${event}\n\`\`\``);
    expect(textOf(published[1])).toBe(`Envoy message:\n\n\`\`\`\`\n${notice}\n\`\`\`\``);
  });

  test("names a picture it carries, never its bytes", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      card(10, [
        { text: rendered({ payload_summary: "Look." }), type: "text" },
        { data: "the picture's bytes", mimeType: "image/png", type: "image" },
      ]),
      false
    );

    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.parts).toEqual([
      { text: "Envoy message from agent:\n\nLook.", type: "text" },
      { text: PICTURE_PLACEHOLDER, type: "text" },
    ]);
  });

  test("keeps two cards that name no id, stamped in one millisecond, apart", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const first = card(10, "first notice", LOCAL_ENVOY_NOTICE);
    const second = card(10, "second notice", LOCAL_ENVOY_NOTICE);
    publisher.record(SUBJECT, first, true);
    publisher.record(SUBJECT, second, true);
    publisher.record(SUBJECT, first, false);

    const ids = published.map((frame) => (frame.kind === "message" ? frame.message.id : ""));
    expect(ids[0]).not.toBe(ids[1]);
    expect(ids[2]).toBe(ids[0]);
    expect(publisher.replay("s1").frames.map(textOf)).toEqual([
      "Envoy message:\n\n```\nfirst notice\n```",
      "Envoy message:\n\n```\nsecond notice\n```",
    ]);
  });

  test("keeps one slot for a card that names no id, though the host hands its end as a copy", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const notice = card(10, "Envoy inbound unavailable", LOCAL_ENVOY_NOTICE);
    publisher.record(SUBJECT, notice, true);
    publisher.record(SUBJECT, structuredClone(notice), false);

    const ids = published.map((frame) => (frame.kind === "message" ? frame.message.id : ""));
    expect(ids).toHaveLength(2);
    expect(ids[1]).toBe(ids[0]);
    expect(publisher.replay("s1").frames.map(textOf)).toEqual([
      "Envoy message:\n\n```\nEnvoy inbound unavailable\n```",
    ]);
  });

  test("an agent's copy of a shell report supplies no second Dispatch take", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const copy = card(20, "A report already carried by its own frame", {
      ...LOCAL_ENVOY_NOTICE,
      dispatchMessageId: "command",
    });
    expect(publisher.record(SUBJECT, copy, false)).toBe(false);
    publisher.restore([copy]);
    expect(published).toEqual([]);
    expect(publisher.replay("s1").frames).toEqual([]);
  });

  test("a runtime event is a single version-1 text message with a separate origin", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const toolSecret = fixtureSecret("tool");
    const event = {
      content: [
        { type: "text", text: "Background job finished." },
        { type: "image", data: "private-image-bytes" },
        { type: "private-block-name", text: "opaque-private-bytes" },
        { type: "toolCall", id: "not-a-conversation-call", arguments: { secret: toolSecret } },
      ],
      id: "omp:21c4a3d5",
      origin: "Oh My Pi background result",
      role: "event",
      timestamp: 50,
    } satisfies AgentStreamEvent;
    expect(publisher.record(SUBJECT, event, false, "stored-message")).toBe(true);
    expect(publisher.record(SUBJECT, { ...event }, false)).toBe(false);
    expect(published).toHaveLength(1);
    expect(published[0]).toMatchObject({
      kind: "message",
      message: {
        at: 50,
        id: "e:omp:21c4a3d5",
        parts: [
          { text: "Oh My Pi background result:", type: "text" },
          { text: "Background job finished.", type: "text" },
          { text: PICTURE_PLACEHOLDER, type: "text" },
          { text: expect.any(String), type: "text" },
          { text: expect.any(String), type: "text" },
        ],
        role: "user",
        streaming: false,
      },
      v: 1,
    });
    const serialized = JSON.stringify(published[0]);
    for (const privateValue of [
      "private-image-bytes",
      "private-block-name",
      "opaque-private-bytes",
      "not-a-conversation-call",
      toolSecret,
      "stored-message",
    ]) {
      expect(serialized).not.toContain(privateValue);
    }
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(unstamped(published));
  });
});

const DELIVERED_ID = "44444444-4444-4444-8444-444444444444";

function dispatchMessageCard(
  body: string,
  actor: { readonly id: string; readonly kind: string; readonly origin?: object },
  bodyTruncated = false,
  issue: string | null = "CORE-1"
): string {
  return renderInbound(
    JSON.stringify({
      dedupe_key: "dispatch-1",
      event_id: "dispatch-1",
      issued_at: 1,
      payload: JSON.stringify({
        event: {
          actor,
          issue_key: issue,
          payload: {
            author: actor,
            body,
            ...(bodyTruncated && { body_truncated: true }),
            created_at: "2026-09-12T00:00:00Z",
            deliveries: [],
            id: DELIVERED_ID,
            in_reply_to: null,
            issue_key: issue,
            target: "session:s1",
          },
          type: "message.created",
        },
        delivery: { attempt: 1, mode: "steer" },
      }),
      payload_summary: body,
      source: "dispatch",
      ...(actor.kind === "session" && { source_session: actor.id }),
      source_event_id: "1",
      topic: "notifications.agent.s1",
      trace_id: "dispatch-1",
    }),
    "s1"
  ).content;
}

const ARCHITECT = {
  id: "01a0aaaa-bbbb-7ccc-dddd-eeeeeeeeeeee",
  kind: "session",
  origin: { session_title: "Architect" },
};

describe("a card that delivers a Dispatch message", () => {
  const body = "Ship the fix.\n\nThen tell me what changed.";

  test("is tagged, its heading then its body, live, replayed and restored", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const delivered = card(
      20,
      [
        { text: dispatchMessageCard(body, ARCHITECT), type: "text" },
        { data: "the picture's bytes", mimeType: "image/png", type: "image" },
      ],
      { dispatchMessageId: DELIVERED_ID, event_id: "dispatch-1" }
    );
    const before = assistant(10, [{ text: "Before the card", type: "text" }]);
    const after = assistant(30, [{ text: "After the card", type: "text" }]);
    publisher.record(SUBJECT, before, false);
    publisher.record(SUBJECT, delivered, true);
    publisher.record(SUBJECT, structuredClone(delivered), false);
    publisher.record(SUBJECT, after, false);

    const turn: AgentStreamMessage = {
      at: 20,
      dispatchMessageId: DELIVERED_ID,
      id: "c20:dispatch-1",
      imagesOmitted: 1,
      parts: [
        { text: "Envoy message from Architect · CORE-1:", type: "text" },
        { text: body, type: "text" },
        { text: PICTURE_PLACEHOLDER, type: "text" },
      ],
      role: "user",
      sender: "Architect · CORE-1",
      streaming: false,
    };
    expect(published[1]?.kind === "message" && published[1].message).toEqual(turn);
    expect(published[2]?.kind === "message" && published[2].message).toEqual(turn);
    const messages = (frames: readonly AgentStreamFrame[]) =>
      frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));
    const replay = messages(publisher.replay("s1").frames);
    expect(replay.map(({ id }) => id)).toEqual(["a10", "c20:dispatch-1", "a30"]);
    expect(replay[1]).toEqual(turn);
    const restored = harness().publisher;
    restored.restore([before, delivered, after]);
    restored.noteViewer();
    expect(messages(restored.replay("s1").frames)).toEqual(replay);
  });

  test.each([
    ["a person's", { id: "alice", kind: "user" }, null, "alice"],
    ["another session's", ARCHITECT, "CORE-1", "Architect · CORE-1"],
    ["an untitled session's", { id: ARCHITECT.id, kind: "session" }, null, "session:01a0aaaa…"],
    ["an issue's", { id: "legion", kind: "system" }, "CORE-1", "legion · CORE-1"],
  ])(
    "names %s message by who wrote it",
    (_, actor, issue, sender) => {
      const { published, publisher } = harness();
      publisher.noteViewer();
      publisher.record(
        SUBJECT,
        card(20, dispatchMessageCard(body, actor, false, issue), {
          dispatchMessageId: DELIVERED_ID,
          event_id: "dispatch-1",
        }),
        false
      );

      expect(published[0]?.kind === "message" && published[0].message).toMatchObject({
        dispatchMessageId: DELIVERED_ID,
        parts: [
          { text: `Envoy message from ${sender}:`, type: "text" },
          { text: body, type: "text" },
        ],
        sender,
      });
    },
    210_000
  );

  test("whose picture comes before its text keeps the body the second part", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      card(
        20,
        [
          { data: "the picture's bytes", mimeType: "image/png", type: "image" },
          { text: dispatchMessageCard(body, ARCHITECT), type: "text" },
        ],
        { dispatchMessageId: DELIVERED_ID, event_id: "dispatch-1" }
      ),
      false
    );

    expect(published[0]?.kind === "message" && published[0].message.parts).toEqual([
      { text: "Envoy message from Architect · CORE-1:", type: "text" },
      { text: body, type: "text" },
      { text: PICTURE_PLACEHOLDER, type: "text" },
    ]);
  });

  test("whose body Dispatch cut is tagged, the cut words its body and the note a part of its own", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      card(20, dispatchMessageCard("Ship the", ARCHITECT, true), {
        dispatchMessageId: DELIVERED_ID,
        event_id: "dispatch-1",
      }),
      false
    );

    expect(published[0]?.kind === "message" && published[0].message).toEqual({
      at: 20,
      dispatchMessageId: DELIVERED_ID,
      id: "c20:dispatch-1",
      parts: [
        { text: "Envoy message from Architect · CORE-1:", type: "text" },
        { text: "Ship the", type: "text" },
        {
          text: `body_note: the body is its first part only; read it whole with GET /api/v1/messages/${DELIVERED_ID}`,
          type: "text",
        },
      ],
      role: "user",
      sender: "Architect · CORE-1",
      streaming: false,
    });
  });

  test("that holds no Dispatch message is the card it is, untagged", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      card(20, rendered({ payload: "The person's message." }), {
        dispatchMessageId: DELIVERED_ID,
        event_id: "dispatch-1",
      }),
      false
    );

    expect(published[0]?.kind === "message" && published[0].message).toEqual({
      at: 20,
      id: "c20:dispatch-1",
      parts: [{ text: "Envoy message from agent:\n\nThe person's message.", type: "text" }],
      role: "user",
      streaming: false,
    });
  });

  test("of a million characters is published", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const long = `${"x".repeat(1_000_000)} the end`;
    const written = dispatchMessageCard(long, ARCHITECT);
    expect(written.length).toBeGreaterThan(1_000_000);
    const delivered = card(20, written, {
      dispatchMessageId: DELIVERED_ID,
      event_id: "dispatch-1",
    });

    publisher.record(SUBJECT, delivered, false);

    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.dispatchMessageId).toBe(DELIVERED_ID);
    const parts = frame?.kind === "message" ? frame.message.parts : [];
    expect(parts[0]).toEqual({ text: "Envoy message from Architect · CORE-1:", type: "text" });
    const text = parts[1]?.type === "text" ? parts[1].text : "";
    expect(text.startsWith("xxxxxxxx")).toBe(true);
    expect(text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  });
});

describe("a runtime's user message that carries a delivered message", () => {
  test("is the card frame, its heading first, tagged as the caller says", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const note = "body_note: the body is its first part only";
    publisher.record(
      SUBJECT,
      {
        content: [],
        delivered: { body: "Ship the", notes: [note], sender: "alice" },
        role: "user",
        streamId: "u:row-1",
        tag: "row-1",
        timestamp: 20,
      },
      false,
      DELIVERED_ID
    );

    expect(published[0]?.kind === "message" && published[0].message).toEqual({
      at: 20,
      dispatchMessageId: DELIVERED_ID,
      id: "u:row-1",
      parts: [
        { text: "Envoy message from alice:", type: "text" },
        { text: "Ship the", type: "text" },
        { text: note, type: "text" },
      ],
      role: "user",
      sender: "alice",
      streaming: false,
    });
  });

  test("keeps an empty body the second part, and reads none of the content", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [
          { data: "the picture's bytes", mimeType: "image/png", type: "image" },
          { text: "Words the content holds.", type: "text" },
        ],
        delivered: { body: "", notes: ["note: n"], sender: "alice" },
        role: "user",
        timestamp: 20,
      },
      false,
      DELIVERED_ID
    );

    expect(published[0]?.kind === "message" && published[0].message.parts).toEqual(
      ["Envoy message from alice:", "", "note: n"].map((text) => ({ text, type: "text" }))
    );
  });

  test.each([
    ["no sender", { body: "Ship it.", notes: [] }],
    ["an empty sender", { body: "Ship it.", notes: [], sender: "" }],
    ["a body that is no text", { body: 7, notes: [], sender: "alice" }],
    ["a note that is no text", { body: "Ship it.", notes: [7], sender: "alice" }],
  ] as const)(
    "is a plain user message where the delivered message has %s",
    (_, delivered) => {
      const { published, publisher } = harness();
      publisher.noteViewer();
      publisher.record(
        SUBJECT,
        { content: [{ text: "Ship it.", type: "text" }], delivered, role: "user", timestamp: 20 },
        false,
        DELIVERED_ID
      );

      expect(published[0]?.kind === "message" && published[0].message).toMatchObject({
        parts: [{ text: "Ship it.", type: "text" }],
      });
      expect(published[0]?.kind === "message" && published[0].message.sender).toBeUndefined();
    },
    210_000
  );

  test("keeps a body past a user part's cap whole, and cuts a million characters", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const body = "y".repeat(AGENT_STREAM_LIMITS.partChars * 2);
    const long = `${"x".repeat(1_000_000)} the end`;
    for (const [at, text] of [
      [20, body],
      [30, long],
    ] as const) {
      publisher.record(
        SUBJECT,
        {
          content: [],
          delivered: { body: text, notes: [], sender: "alice" },
          role: "user",
          timestamp: at,
        },
        false,
        DELIVERED_ID
      );
    }
    const bodies = published.map((frame) =>
      frame.kind === "message" && frame.message.parts[1]?.type === "text"
        ? frame.message.parts[1].text
        : undefined
    );
    expect(bodies[0]).toBe(body);
    expect(bodies[1]?.startsWith("xxxxxxxx")).toBe(true);
    expect(bodies[1]?.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  });

  test("names no sender on a user message that is no card", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      { content: [{ text: "Ship it.", type: "text" }], role: "user", tag: "t1", timestamp: 20 },
      false,
      DELIVERED_ID
    );

    expect(published[0]?.kind === "message" && published[0].message).toEqual({
      at: 20,
      dispatchMessageId: DELIVERED_ID,
      id: "u20:t1",
      parts: [{ text: "Ship it.", type: "text" }],
      role: "user",
      streaming: false,
    });
  });
});

describe("the projection of an Envoy card", () => {
  test("names an agent's message by its sender, with its words and its note under them", () => {
    const peer = "01a0cccc-dddd-7eee-ffff-0123456789ab";
    const named = "01a0aaaa-bbbb-7ccc-dddd-eeeeeeeeeeee";
    expect(agentStreamCard(rendered({ payload: `Ask ${named}.`, source_session: peer }))).toEqual({
      from: peer,
      message: undefined,
      words: `Ask ${named}.\n\nnote: body names session ${named}; the sender is ${peer}`,
    });
  });

  test("gives a Dispatch message's author and body, and no sender's words, for its card", () => {
    expect(
      agentStreamCard(dispatchMessageCard("Line one\nline two", { id: "bob", kind: "user" }))
    ).toEqual({
      from: "dispatch",
      message: { body: "Line one\nline two", notes: [], sender: "bob · CORE-1" },
      words: undefined,
    });
  });

  test("gives the part a Dispatch message's card holds, with the note that says so", () => {
    const cut = agentStreamCard(dispatchMessageCard("Line", { id: "bob", kind: "user" }, true));
    expect(cut?.message).toEqual({
      body: "Line",
      notes: [
        `body_note: the body is its first part only; read it whole with GET /api/v1/messages/${DELIVERED_ID}`,
      ],
      sender: "bob · CORE-1",
    });
    expect(cut?.words).toBeUndefined();
  });

  test("reads a card of a million characters", () => {
    const long = `${"x".repeat(1_000_000)} the end`;
    const written = dispatchMessageCard(long, { id: "bob", kind: "user" });
    const read = agentStreamCard(written);
    expect(read?.message?.body).toBe(long);
  });

  test("reads no card in text that opens with no card", () => {
    expect(agentStreamCard("The session id changed.")).toBeUndefined();
  });
});

test("keeps a 109,033-character native event body whole live and on restored replay", () => {
  const lead = "result: ";
  const tail = " final words.";
  const body = lead + "x".repeat(109_033 - lead.length - tail.length) + tail;
  const event = {
    content: [
      { text: body, type: "text" },
      { data: "not public", type: "image" },
      { text: "After the image.", type: "text" },
    ],
    id: "omp:background",
    origin: "Oh My Pi background result",
    role: "event",
    timestamp: 50,
  } satisfies AgentStreamEvent;
  const { published, publisher } = harness();
  publisher.noteViewer();
  publisher.record(SUBJECT, event, false);
  expect(published).toEqual([
    expect.objectContaining({
      kind: "message",
      message: expect.objectContaining({
        id: "e:omp:background",
        parts: [
          { text: "Oh My Pi background result:", type: "text" },
          { text: body, type: "text" },
          { text: PICTURE_PLACEHOLDER, type: "text" },
          { text: "After the image.", type: "text" },
        ],
      }),
    }),
  ]);
  expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(unstamped(published));
  const restored = harness().publisher;
  restored.restore([event]);
  restored.noteViewer();
  expect<readonly LiveFrame[]>(restored.replay("s1").frames).toEqual(unstamped(published));
});

test("caps native events only at the serialized replay byte limit", () => {
  const encoder = new TextEncoder();
  const bytes = (value: unknown) => encoder.encode(JSON.stringify(value)).length;
  const publish = (text: string, following?: string) => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [
          { text, type: "text" },
          ...(following === undefined ? [] : [{ text: following, type: "text" }]),
        ],
        id: "omp:large",
        origin: "Oh My Pi background result",
        role: "event",
        timestamp: 50,
      } satisfies AgentStreamEvent,
      false
    );
    const { frames } = publisher.replay("s1");
    expect<readonly LiveFrame[]>(frames).toEqual(unstamped(published));
    const frame = frames[0];
    if (frame?.kind !== "message") throw new Error("no native event frame");
    return frame;
  };
  const sample = '\u0000\b\t\n\f\r"\\\ud800界🚀'.repeat(12_000);
  const limit = AGENT_STREAM_LIMITS.historyBytes;
  const full = sample + "x".repeat(limit - bytes([publish(sample)]));
  const fits = publish(full);
  expect(bytes([fits])).toBe(limit);
  expect(fits.message.parts[1]).toEqual({ text: full, type: "text" });

  const marker = AGENT_STREAM_TRUNCATION_SUFFIX;
  const markerBytes = bytes(marker) - 2;
  const prefix = full.slice(0, -markerBytes - 1);
  const overflow = publish(`${prefix}🚀 plus more text`);
  expect(bytes([overflow])).toBe(limit - 1);
  expect(overflow.message.parts).toEqual([
    { text: "Oh My Pi background result:", type: "text" },
    { text: prefix + marker, type: "text" },
  ]);

  const afterFull = publish(full, "This part no longer fits.");
  expect(bytes([afterFull])).toBe(limit);
  expect(afterFull.message.parts[1]).toEqual({
    text: full.slice(0, -markerBytes) + marker,
    type: "text",
  });
});

test("a large newest event stays in replay alongside the session header", () => {
  const { published, publisher } = harness();
  publisher.noteViewer();
  publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
  const body = "a".repeat(2 * AGENT_STREAM_LIMITS.historyBytes);
  publisher.record(
    SUBJECT,
    {
      content: body,
      id: "omp:large",
      origin: "Oh My Pi background result",
      role: "event",
      timestamp: 50,
    } satisfies AgentStreamEvent,
    false
  );
  const { frames } = publisher.replay("s1");
  expect(frames.map((frame) => frame.kind)).toEqual(["message", "commands"]);
  const live = published.find((frame) => frame.kind === "message");
  const replayed = frames.find((frame) => frame.kind === "message");
  const whole = live?.message.parts[1];
  const prefix = replayed?.message.parts[1];
  if (whole?.type !== "text" || prefix?.type !== "text") {
    throw new Error("missing the bounded event text");
  }
  expect(replayed?.message.id).toBe(live?.message.id);
  expect(prefix.text.length).toBeLessThan(whole.text.length);
  expect(prefix.text).toBe(
    body.slice(0, prefix.text.length - AGENT_STREAM_TRUNCATION_SUFFIX.length) +
      AGENT_STREAM_TRUNCATION_SUFFIX
  );
  expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBe(
    AGENT_STREAM_LIMITS.historyBytes
  );
});

describe("a session this process takes up with turns already in its transcript", () => {
  const transcript = (): Record<string, unknown>[] => [
    { ...user(10, "What changed?"), tag: "m-1" },
    assistant(20, [
      { text: "Reading it.", type: "text" },
      { arguments: { path: "a.ts" }, id: "call-1", name: "read", type: "toolCall" },
    ]),
    {
      content: [{ text: "export {};", type: "text" }],
      isError: false,
      role: "toolResult",
      timestamp: 30,
      toolCallId: "call-1",
      toolName: "read",
    },
    card(40, rendered({ payload_summary: "The review is done." }), { envoyCard: "card-1" }),
    assistant(50, [{ text: "Done.", type: "text" }]),
  ];

  test("replays them as the frames the process that ran them recorded", () => {
    const ran = harness();
    for (const message of transcript()) {
      ran.publisher.record(SUBJECT, message, false, messageTag(message));
    }
    ran.publisher.noteViewer();
    const before = ran.publisher.replay("s1").frames;
    expect(before).toHaveLength(5);

    const resumed = harness(2_000);
    resumed.publisher.restore(transcript(), messageTag);
    resumed.publisher.noteViewer();
    const after = resumed.publisher.replay("s1").frames;

    const withoutSequence = ({ seq: _seq, ...frame }: AgentStreamFrame) => frame;
    expect(after.map(withoutSequence)).toEqual(before.map(withoutSequence));
    expect(dispatchIds(after)[0]).toBe("m-1");
  });

  test("publishes none of them, even while a viewer is attached", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.restore(transcript(), messageTag);

    expect(published).toEqual([]);
    expect(publisher.replay("s1").frames).toHaveLength(5);
  });

  test("keeps the newest messages within the ring's bound, and the replay within its bytes", () => {
    const { publisher } = harness();
    const total = AGENT_STREAM_LIMITS.historyMessages + 50;
    publisher.restore(
      Array.from({ length: total }, (_, index) =>
        assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
      )
    );
    publisher.noteViewer();
    const kept = publisher.replay("s1").frames.map(textOf);
    expect(kept).toHaveLength(AGENT_STREAM_LIMITS.historyMessages);
    expect(kept[0]).toBe(`turn ${total - AGENT_STREAM_LIMITS.historyMessages + 1}`);
    expect(kept.at(-1)).toBe(`turn ${total}`);

    const large = harness();
    const body = "y".repeat(AGENT_STREAM_LIMITS.partChars);
    large.publisher.restore(
      Array.from({ length: 60 }, (_, index) => assistant(index + 1, [{ text: body, type: "text" }]))
    );
    large.publisher.noteViewer();
    const frames = large.publisher.replay("s1").frames;
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
    expect(frames.length).toBeGreaterThan(0);
    expect(frames.length).toBeLessThan(60);
    const newest = frames.at(-1);
    expect(newest?.kind === "message" && newest.message.at).toBe(60);
  });

  test("reads the body of no assistant message but those its bound kept, once each", () => {
    const { publisher } = harness();
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const reads = new Map<number, number>();
    const total = historyMessages * 5;
    const messages = Array.from({ length: total }, (_, index) => ({
      role: "assistant",
      timestamp: index + 1,
      get content() {
        reads.set(index, (reads.get(index) ?? 0) + 1);
        return [{ text: `turn ${index}`, type: "text" }];
      },
    }));
    publisher.restore(messages);
    const kept = Array.from({ length: historyMessages }, (_, at) => total - historyMessages + at);
    expect([...reads.keys()].sort((left, right) => left - right)).toEqual(kept);
    expect(new Set(reads.values())).toEqual(new Set([1]));

    publisher.noteViewer();
    const frames = publisher.replay("s1").frames.map(textOf);
    expect(frames).toHaveLength(historyMessages);
    expect(frames.at(-1)).toBe(`turn ${total - 1}`);
    expect(new Set(reads.values())).toEqual(new Set([1]));
  });

  test("keeps what a restored tool result said, though the host blanks its object later", () => {
    const { publisher } = harness();
    const result = {
      content: [{ text: "export {};", type: "text" }],
      isError: false,
      role: "toolResult",
      timestamp: 30,
      toolCallId: "call-1",
      toolName: "read",
    };
    publisher.restore([result]);
    result.content = [{ text: "[Superseded by a newer read of this file]", type: "text" }];
    publisher.noteViewer();

    const [frame] = publisher.replay("s1").frames;
    expect(frame?.kind === "tool-result" && frame.result.output).toBe("export {};");
  });

  test("keeps the messages the ring itself would hold when one turn is recorded twice", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const messages = [
      ...Array.from({ length: historyMessages }, (_, index) =>
        assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
      ),
      assistant(1, [{ text: "turn 1 again", type: "text" }]),
      assistant(historyMessages + 1, [{ text: "the last turn", type: "text" }]),
    ];
    const ran = harness();
    for (const message of messages) ran.publisher.record(SUBJECT, message, false);
    ran.publisher.noteViewer();
    const resumed = harness();
    resumed.publisher.restore(messages);
    resumed.publisher.noteViewer();

    const live = ran.publisher.replay("s1").frames.map(textOf);
    expect(live).toHaveLength(historyMessages);
    expect(live.slice(0, 2)).toEqual(["turn 2", "turn 3"]);
    expect(live.at(-1)).toBe("the last turn");
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(live);
  });

  test("leaves a ring that holds a twice-recorded turn where the running session's ring does", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const filled = [
      ...Array.from({ length: historyMessages - 1 }, (_, index) =>
        assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
      ),
      assistant(1, [{ text: "turn 1 again", type: "text" }]),
    ];
    const later = [historyMessages, historyMessages + 1].map((at) =>
      assistant(at, [{ text: `turn ${at}`, type: "text" }])
    );
    const ran = harness();
    for (const message of filled) ran.publisher.record(SUBJECT, message, false);
    const resumed = harness();
    resumed.publisher.restore(filled);
    for (const { publisher } of [ran, resumed]) publisher.noteViewer();

    const inside = resumed.publisher.replay("s1").frames.map(textOf);
    expect(inside).toHaveLength(historyMessages - 1);
    expect(inside.slice(0, 2)).toEqual(["turn 1 again", "turn 2"]);
    expect(inside).toEqual(ran.publisher.replay("s1").frames.map(textOf));

    for (const message of later) {
      for (const { publisher } of [ran, resumed]) publisher.record(SUBJECT, message, false);
    }
    const live = ran.publisher.replay("s1").frames.map(textOf);
    expect(live.slice(0, 2)).toEqual(["turn 2", "turn 3"]);
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(live);
  });

  test("keeps the turn this process recorded when a later turn takes the ring past its bound", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const newest = assistant(historyMessages, [{ text: `turn ${historyMessages}`, type: "text" }]);
    const transcript = [
      ...Array.from({ length: historyMessages - 1 }, (_, index) =>
        assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
      ),
      newest,
    ];
    const ran = harness();
    for (const message of transcript) ran.publisher.record(SUBJECT, message, false);
    const resumed = harness();
    resumed.publisher.record(SUBJECT, newest, false);
    resumed.publisher.restore(transcript);
    for (const { publisher } of [ran, resumed]) publisher.noteViewer();
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(
      ran.publisher.replay("s1").frames.map(textOf)
    );

    const next = assistant(historyMessages + 1, [{ text: "the next turn", type: "text" }]);
    for (const { publisher } of [ran, resumed]) publisher.record(SUBJECT, next, false);
    const live = ran.publisher.replay("s1").frames.map(textOf);
    expect(live).toHaveLength(historyMessages);
    expect(live[0]).toBe("turn 2");
    expect(live.at(-1)).toBe("the next turn");
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(live);
  });

  test("keeps the turn this process recorded when the fill itself reaches the bound", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const transcript = Array.from({ length: historyMessages }, (_, index) =>
      assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
    );
    const own = assistant(historyMessages + 1, [
      { text: "the turn this process ran", type: "text" },
    ]);
    const ran = harness();
    for (const message of [...transcript, own]) ran.publisher.record(SUBJECT, message, false);
    const resumed = harness();
    resumed.publisher.record(SUBJECT, own, false);
    resumed.publisher.restore(transcript);
    for (const { publisher } of [ran, resumed]) publisher.noteViewer();

    const live = ran.publisher.replay("s1").frames.map(textOf);
    expect(live).toHaveLength(historyMessages);
    expect(live[0]).toBe("turn 2");
    expect(live.at(-1)).toBe("the turn this process ran");
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(live);
  });

  test("leaves a slot the ring holds behind the slots the fill brings back", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const transcript = Array.from({ length: historyMessages }, (_, index) =>
      assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
    );
    const { publisher } = harness();
    publisher.record(SUBJECT, assistant(1, [{ text: "turn 1 again", type: "text" }]), false);
    publisher.restore(transcript);
    publisher.record(
      SUBJECT,
      assistant(historyMessages + 1, [{ text: "the next turn", type: "text" }]),
      false
    );
    publisher.noteViewer();

    const kept = publisher.replay("s1").frames.map(textOf);
    expect(kept).toHaveLength(historyMessages);
    expect(kept.slice(0, 3)).toEqual(["turn 1 again", "turn 3", "turn 4"]);
    expect(kept.at(-1)).toBe("the next turn");
  });

  test("of an empty transcript keeps nothing: the session replays as a fresh one does", () => {
    const fresh = harness();
    const resumed = harness();
    resumed.publisher.restore([]);
    for (const { publisher } of [fresh, resumed]) {
      publisher.noteViewer();
      publisher.record(SUBJECT, assistant(10, [{ text: "the first turn", type: "text" }]), false);
    }

    expect(resumed.publisher.replay("s1")).toEqual(fresh.publisher.replay("s1"));
    expect(resumed.published).toEqual(fresh.published);
  });
});

test("journal event positions and displayed times survive an earlier history page", async () => {
  const messages = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 5 }, (_, index) => ({
    role: "event",
    id: `journal-${index}`,
    origin: "Oh My Pi",
    timestamp: 100 - index,
    content: `event ${index}`,
  }));
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    journalOrder: true,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.replaceConversation(SUBJECT);
  publisher.attachHistory("s1", {
    read: () => ({
      messages,
      withMessageBodies: (use) => use(async (message) => message),
    }),
  });
  publisher.restore(messages);
  publisher.noteViewer();
  const replay = publisher.replay("s1");
  if (typeof replay.earlier !== "string") throw new Error("Expected an earlier page");
  const earlier = await publisher.history("s1", replay.earlier);
  const shown = [...(earlier?.frames ?? []), ...replay.frames].flatMap((frame) =>
    frame.kind === "message" ? [frame.message] : []
  );
  expect(shown.map(({ id }) => id)).toEqual(messages.map(({ id }) => `e:${id}`));
  expect(shown.map(({ at }) => at)).toEqual(messages.map((_message, index) => 100 + index));
  expect(earlier?.earlier).toBeUndefined();
  expect(
    earlier?.frames.every(
      (frame) =>
        (frame.kind !== "message" && frame.kind !== "tool-result") ||
        frame.conversationSeq === undefined
    )
  ).toBe(true);
});

test("a full journal walk after compaction places a row cut off from the rows before it after them", () => {
  const before = { role: "event", id: "before-cut", origin: "Oh My Pi", timestamp: 100 };
  const after = { role: "event", id: "after-cut", origin: "Oh My Pi", timestamp: 50 };
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    journalOrder: true,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.attachHistory("s1", { read: () => undefined }, () => true);
  publisher.restore([after], undefined, () => [before, after]);
  publisher.noteViewer();
  const frame = publisher.replay("s1").frames[0];
  expect(frame?.kind === "message" && frame.message.at).toBe(101);
});

describe("a row's place in the conversation", () => {
  const placed = (frames: readonly LiveFrame[]) =>
    frames.flatMap((frame) => {
      if (frame.kind === "message") return [[frame.message.id, frame.message.at] as const];
      if (frame.kind === "tool-result") {
        return [[`t:${frame.result.toolCallId}`, frame.result.at] as const];
      }
      return [];
    });

  const sameMillisecond = () => ({
    rows: [
      user(100, "A request."),
      assistant(100, [
        { arguments: { command: "ls" }, id: "call-1", name: "bash", type: "toolCall" },
      ]),
      {
        content: [{ text: "a.ts", type: "text" }],
        isError: false,
        role: "toolResult",
        timestamp: 100,
        toolCallId: "call-1",
        toolName: "bash",
      },
      { id: "done", origin: "Oh My Pi background result", role: "event", timestamp: 100 },
    ],
    expected: [
      ["u100", 100],
      ["a100", 101],
      ["t:call-1", 102],
      ["e:done", 103],
    ] as [string, number][],
  });

  test("rows a host without a journal hands over in one millisecond each stand a millisecond after the row before, live, in a replay and after a restart", () => {
    const { rows, expected } = sameMillisecond();
    const { published, publisher } = harness();
    publisher.noteViewer();
    for (const row of rows) publisher.record(SUBJECT, row, false);
    expect(placed(published)).toEqual(expected);
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);

    const restarted = harness().publisher;
    restarted.restore(rows);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  test("a tool result the journal holds carries the place the conversation order gives it, not its stamp, live, in a replay and after a restart", () => {
    const { rows, expected } = sameMillisecond();
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    for (const row of rows) publisher.record(SUBJECT, row, false, undefined, "journal");
    expect(placed(published)).toEqual(expected);
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);

    const restarted = journalHarness().publisher;
    restarted.restore(rows);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  test("a row the journal holds with no time stands a millisecond after the row before it, live, in a replay and after a restart", () => {
    const journal = [
      user(100, "A request."),
      { id: "unstamped", origin: "Oh My Pi background result", role: "event" },
      { content: [{ text: "A follow-up.", type: "text" }], role: "user" },
    ];
    const expected: [string, number][] = [
      ["u100", 100],
      ["e:unstamped", 101],
      ["u102", 102],
    ];
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    for (const message of journal) publisher.record(SUBJECT, message, false, undefined, "journal");
    expect(placed(published)).toEqual(expected);
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);

    const restarted = journalHarness().publisher;
    restarted.restore(journal);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  // If this test fails because it is brittle, delete it.
  test("rows a journal holds in one millisecond each stand a millisecond after the row before, live, in a replay and after a restart", () => {
    const journal = [
      user(100, "A request."),
      assistant(100, [{ text: "An answer.", type: "text" }]),
      { id: "done", origin: "Oh My Pi background result", role: "event", timestamp: 100 },
      user(99, "A request the host stamped before the answer."),
    ];
    const expected: [string, number][] = [
      ["u100", 100],
      ["a100", 101],
      ["e:done", 102],
      ["u99", 103],
    ];
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    for (const message of journal) publisher.record(SUBJECT, message, false, undefined, "journal");
    expect(placed(published)).toEqual(expected);
    const replayed = publisher.replay("s1").frames;
    expect(placed(replayed)).toEqual(expected);
    expect(JSON.stringify([...published, ...replayed])).not.toMatch(/"sortAt"|"order"/);

    const restarted = journalHarness().publisher;
    restarted.restore(journal);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  const oneRowEachPlace = (frames: readonly LiveFrame[]): boolean => {
    const places = new Map(placed(frames));
    return new Set(places.values()).size === places.size;
  };

  test("a row the host hands over before its journal holds it moves to the place its commit gives it, as a restart places it", () => {
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    const request = user(100, "A request.");
    const draft = assistant(100, []);
    const reply = assistant(100, [{ text: "The reply.", type: "text" }]);
    const written = {
      id: "written-while-it-streamed",
      origin: "Oh My Pi background result",
      role: "event",
      timestamp: 100,
    };
    publisher.record(SUBJECT, request, false, undefined, "journal");
    publisher.record(SUBJECT, draft, true);
    publisher.record(SUBJECT, written, false, undefined, "journal");
    publisher.record(SUBJECT, reply, false);
    publisher.record(SUBJECT, reply, false, undefined, "journal");

    expect(placed(published)).toEqual([
      ["u100", 100],
      ["a100", 101],
      ["a100", 102],
      ["e:written-while-it-streamed", 101],
      ["a100", 102],
    ]);
    expect(oneRowEachPlace(published)).toBe(true);
    const expected: [string, number][] = [
      ["u100", 100],
      ["e:written-while-it-streamed", 101],
      ["a100", 102],
    ];
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);
    const restarted = journalHarness().publisher;
    restarted.restore([request, written, reply]);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  test("rows handed over before the journal holds them stand one after another, never at one place", () => {
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    publisher.record(SUBJECT, user(100, "A request."), false, undefined, "journal");
    publisher.record(SUBJECT, assistant(100, [{ text: "A reply.", type: "text" }]), false);
    publisher.record(
      SUBJECT,
      { id: "noted", origin: "Oh My Pi background result", role: "event", timestamp: 100 },
      false
    );
    publisher.record(
      SUBJECT,
      { id: "held", origin: "Oh My Pi background result", role: "event", timestamp: 100 },
      false,
      undefined,
      "journal"
    );

    expect(oneRowEachPlace(published)).toBe(true);
    expect(new Map(placed(published))).toEqual(
      new Map([
        ["u100", 100],
        ["e:held", 101],
        ["a100", 102],
        ["e:noted", 103],
      ])
    );
  });

  test("a report the host never writes shares its place with no row, before the rows after it", () => {
    const { published, publisher } = journalHarness();
    publisher.noteViewer();
    const event = (id: string) => ({ id, origin: "Oh My Pi", role: "event", timestamp: 100 });
    const report = (tag: string) => ({ content: "!ls\n\na.ts", role: "user", tag, timestamp: 100 });
    publisher.record(SUBJECT, event("before"), false, undefined, "journal");
    publisher.record(SUBJECT, report("m-1"), false, "m-1", undefined, false);
    publisher.record(SUBJECT, report("m-2"), false, "m-2", undefined, false);
    publisher.record(SUBJECT, event("after"), false, undefined, "journal");

    const places = placed(published);
    expect(places.map(([id]) => id)).toEqual(["e:before", "u100:m-1", "u100:m-2", "e:after"]);
    expect(oneRowEachPlace(published)).toBe(true);
    const ats = places.map(([, at]) => at);
    expect(ats).toEqual([...ats].sort((left, right) => left - right));
    expect([ats[0], ats[3]]).toEqual([100, 101]);
  });

  test("a row with no time the journal does not hold yet keeps its slot when it is recorded again", () => {
    const { publisher } = journalHarness();
    publisher.noteViewer();
    publisher.record(SUBJECT, user(100, "A request."), false, undefined, "journal");
    const draft = { content: [{ text: "A reply.", type: "text" }], role: "assistant" };
    publisher.record(SUBJECT, draft, true);
    publisher.record(SUBJECT, draft, false);

    expect(placed(publisher.replay("s1").frames)).toEqual([
      ["u100", 100],
      ["a101", 101],
    ]);
  });

  test("a report with no time keeps its slot when it is recorded again", () => {
    const { publisher } = journalHarness();
    publisher.noteViewer();
    publisher.record(SUBJECT, user(100, "A request."), false, undefined, "journal");
    const report = { content: "!ls\n\na.ts", role: "user", tag: "m-1" };
    publisher.record(SUBJECT, report, false, "m-1", undefined, false);
    publisher.record(SUBJECT, report, false, "m-1", undefined, false);

    expect(placed(publisher.replay("s1").frames)).toEqual([
      ["u100", 100],
      ["u100.5:m-1", 100.5],
    ]);
  });

  test("a draft a partial restore's walk places stands after a draft a viewer has read", () => {
    let clock = 1_000;
    const publisher = new AgentStreamPublisher({
      journalOrder: true,
      now: () => clock,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    const request = user(100, "A request.");
    publisher.attachHistory("s1", { read: () => undefined }, () => true);
    publisher.noteViewer();
    publisher.record(SUBJECT, request, false, undefined, "journal");
    publisher.record(SUBJECT, assistant(100, [{ text: "A reply.", type: "text" }]), false);
    clock += AGENT_STREAM_WATCH_TTL_MS;
    publisher.record(
      SUBJECT,
      { id: "noted", origin: "Oh My Pi background result", role: "event", timestamp: 100 },
      false
    );
    publisher.restore([request], undefined, () => [request]);
    publisher.noteViewer();

    expect(placed(publisher.replay("s1").frames)).toEqual([
      ["u100", 100],
      ["a100", 101],
      ["e:noted", 102],
    ]);
  });

  test("a partial restore while a viewer watches moves a draft the viewer has read past the transcript rows the walk places at its place", () => {
    const { published, publisher } = journalHarness();
    publisher.attachHistory("s1", { read: () => undefined }, () => true);
    publisher.noteViewer();
    const request = user(100, "A request.");
    const restored = {
      id: "restored",
      origin: "Oh My Pi background result",
      role: "event",
      timestamp: 100,
    };
    publisher.record(SUBJECT, request, false, undefined, "journal");
    publisher.record(SUBJECT, assistant(100, [{ text: "A reply.", type: "text" }]), false);
    publisher.restore([restored], undefined, () => [request, restored]);

    expect(placed(publisher.replay("s1").frames)).toEqual([
      ["u100", 100],
      ["e:restored", 101],
      ["a100", 102],
    ]);
    const draft = published.filter(
      (frame) => frame.kind === "message" && frame.message.id === "a100"
    );
    expect(placed(draft)).toEqual([
      ["a100", 101],
      ["a100", 102],
    ]);
    expect(draft[1]?.seq).toBeGreaterThan(draft[0]?.seq ?? Number.POSITIVE_INFINITY);
  });

  test.each([
    ["a read that ends in the call", 500, 0],
    ["a read in slices", 20_000, 5],
  ])(
    "a draft a viewer has read that its host commits once a restore's read began stands after the rows the read places at its place, and a row the journal places after the arm after it (%s)",
    async (_read, count, micros) => {
      const older = olderEvents(count, micros);
      const { publisher } = journalHarness();
      publisher.attachHistory("s1", { read: () => undefined }, () => true);
      publisher.noteViewer();
      const reply = assistant(100, [{ text: "A reply.", type: "text" }]);
      const request = user(100, "A request.");
      const restored = {
        id: "restored",
        origin: "Oh My Pi background result",
        role: "event",
        timestamp: 100,
      };
      publisher.record(SUBJECT, request, false, undefined, "journal");
      publisher.record(SUBJECT, reply, false);
      publisher.restore([restored], undefined, () => [...older, request, restored]);
      publisher.record(SUBJECT, reply, false, undefined, "journal");
      await until("the read arms the ring", () => publisher.watched);

      publisher.record(SUBJECT, user(200, "A later Send."), false, undefined, "journal");
      const rows = placed(publisher.replay("s1").frames).slice(-3);
      expect(rows.map(([id]) => id)).toEqual(["e:restored", "a100", "u200"]);
      expect(rows[1]?.[1]).toBe((rows[0]?.[1] ?? Number.NaN) + 1);
      expect(rows[2]?.[1]).toBeGreaterThan(rows[1]?.[1] ?? Number.POSITIVE_INFINITY);
    }
  );

  test.each(["placed by its host", "moved by its host"])(
    "a draft its host places moves past a row the journal then places at its place (%s)",
    (how) => {
      const { published, publisher } = journalHarness();
      publisher.noteViewer();
      publisher.record(SUBJECT, user(100, "A request."), false, undefined, "journal");
      const draft = assistant(100, [{ text: "A reply.", type: "text" }]);
      if (how === "placed by its host") {
        publisher.record(SUBJECT, draft, false, undefined, { at: 110 });
      } else {
        publisher.record(SUBJECT, draft, false);
        publisher.reposition(SUBJECT, "m:a100", { at: 110 });
      }
      publisher.record(
        SUBJECT,
        { id: "held", origin: "Oh My Pi background result", role: "event", timestamp: 110 },
        false,
        undefined,
        "journal"
      );

      expect(new Map(placed(published))).toEqual(
        new Map([
          ["u100", 100],
          ["e:held", 110],
          ["a100", 111],
        ])
      );
    },
    210_000
  );

  test("a correction made while nobody watches marks the replay stale through it", () => {
    const { advance, publisher } = harness();
    publisher.attachHistory("s1", { read: () => undefined });
    publisher.noteViewer();
    const prompt = { content: "A prompt.", role: "user", streamId: "u:prompt", timestamp: 50 };
    publisher.record(SUBJECT, prompt, false);
    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.reposition(SUBJECT, "m:u:prompt", { at: 53 });
    publisher.noteViewer();

    const replay = publisher.replay("s1");
    const corrected = replay.frames.find((frame) => frame.kind === "message");
    expect(placed(replay.frames)).toEqual([["u:prompt", 53]]);
    expect(replay.unwatchedThrough).toBe(corrected?.seq);
  });

  test("a row a millisecond after a row of its own millisecond is published once when its commit leaves it there", () => {
    const { published, publisher } = journalHarness();
    publisher.attachHistory("s1", { read: () => undefined });
    publisher.noteViewer();
    const turn = { id: "daemon-turn", origin: "Legion daemon", role: "event", timestamp: 101 };
    const send = { ...user(101, "Take the assigned review."), tag: "m-1" };
    publisher.record(SUBJECT, turn, false, undefined, "journal");
    publisher.record(SUBJECT, send, false, "m-1");
    publisher.record(SUBJECT, send, false, "m-1", "journal");

    const expected: [string, number][] = [
      ["e:daemon-turn", 101],
      ["u101:m-1", 102],
    ];
    expect(placed(published)).toEqual(expected);
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);
  });

  test("a row its host placed itself carries that place as `at`, a row it has not placed yet stands after it, and a correction moves that place", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const context = { origin: "Claude Code date context", role: "event", timestamp: 50 };
    const first = { ...context, id: "first" };
    const second = { ...context, id: "second" };
    publisher.record(SUBJECT, first, false, undefined, { at: 50 });
    publisher.record(SUBJECT, second, false, undefined, { at: 51 });
    const prompt = { content: "A prompt.", role: "user", streamId: "u:prompt", timestamp: 50 };
    publisher.record(SUBJECT, prompt, false);
    publisher.reposition(SUBJECT, "m:u:prompt", { at: 53 });
    publisher.reposition(SUBJECT, "m:u:prompt", { at: 53 });
    const reply = {
      content: [{ text: "A reply.", type: "text" }],
      role: "assistant",
      streamId: "a:reply",
      timestamp: 50,
    };
    publisher.record(SUBJECT, reply, false);

    expect(placed(published)).toEqual([
      ["e:first", 50],
      ["e:second", 51],
      ["u:prompt", 52],
      ["u:prompt", 53],
      ["a:reply", 54],
    ]);
    expect(placed(publisher.replay("s1").frames)).toEqual([
      ["e:first", 50],
      ["e:second", 51],
      ["u:prompt", 53],
      ["a:reply", 54],
    ]);
  });

  test("an event that follows a row stands a quarter after it, live and restored, moves no row after it, and is not drawn while that row is not held", () => {
    const reply = { content: [], role: "assistant", stopReason: "error", timestamp: 50 };
    const event = (id: string, timestamp: number, follows?: string) =>
      ({
        id,
        origin: "Oh My Pi",
        role: "event",
        timestamp,
        ...(follows !== undefined && { follows }),
      }) satisfies AgentStreamEvent;
    const notice = event("failed", 50, "m:a50");
    const { publisher } = journalHarness();
    publisher.noteViewer();
    publisher.record(SUBJECT, reply, false, undefined, "journal");
    expect(
      publisher.record(SUBJECT, event("orphan", 50, "m:a49"), false, undefined, "journal")
    ).toBe(false);
    publisher.record(SUBJECT, notice, false, undefined, "journal");
    publisher.record(SUBJECT, event("next", 51), false, undefined, "journal");
    const expected: (readonly [string, number])[] = [
      ["a50", 50],
      ["e:failed", 50.25],
      ["e:next", 51],
    ];
    expect(placed(publisher.replay("s1").frames)).toEqual(expected);

    const restored = journalHarness().publisher;
    restored.restore([reply, notice, event("next", 51)]);
    restored.noteViewer();
    expect(placed(restored.replay("s1").frames)).toEqual(expected);

    for (const watched of [false, true]) {
      const ordered = journalHarness().publisher;
      ordered.attachHistory("s1", { read: () => undefined });
      if (watched) {
        ordered.noteViewer();
        ordered.record(SUBJECT, reply, false, undefined, "journal");
        ordered.record(SUBJECT, notice, false, undefined, "journal");
      }
      ordered.restore(watched ? [] : [reply, notice], undefined, () => [reply, notice]);
      ordered.noteViewer();
      ordered.record(SUBJECT, event("next", 51), false, undefined, "journal");
      expect(placed(ordered.replay("s1").frames)).toEqual(expected);
    }
  });

  test("a message that supersedes a copy names it on its frames and the ring keeps it alone", () => {
    const { published, publisher } = harness();
    publisher.attachHistory("s1", { read: () => undefined });
    publisher.noteViewer();
    const text = [{ text: "An answer.", type: "text" }];
    const earlier = {
      content: text,
      role: "assistant",
      streamId: "a:native:msg_old",
      timestamp: 20,
    };
    const copy = { content: text, role: "assistant", streamId: "a:native:msg_row", timestamp: 51 };
    const step = { content: text, role: "assistant", streamId: "a:turn:0", timestamp: 50 };
    publisher.record(SUBJECT, earlier, false);
    publisher.record(SUBJECT, copy, false);
    publisher.record(SUBJECT, step, false);
    const before = published.length;
    publisher.supersede(SUBJECT, "m:a:turn:0", "m:a:native:msg_none");
    publisher.supersede(SUBJECT, "m:a:turn:0", "m:a:turn:0");
    expect(published.length).toBe(before);

    publisher.supersede(SUBJECT, "m:a:turn:0", "m:a:native:msg_row");
    const named = published.slice(before);
    expect(named).toHaveLength(1);
    expect(named[0]).toMatchObject({
      message: { id: "a:turn:0" },
      supersedes: ["a:native:msg_row"],
    });
    expect(named[0]?.seq).toBeGreaterThan(published[before - 1]?.seq ?? Number.POSITIVE_INFINITY);
    publisher.record(
      SUBJECT,
      { ...step, content: [{ text: "An answer, revised.", type: "text" }] },
      false
    );
    expect(published.at(-1)).toMatchObject({ supersedes: ["a:native:msg_row"] });
    const replay = publisher.replay("s1").frames;
    expect(replay.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []))).toEqual(
      ["a:native:msg_old", "a:turn:0"]
    );
    expect(
      replay.find((frame) => frame.kind === "message" && frame.message.id === "a:native:msg_old")
    ).not.toHaveProperty("supersedes");
  });

  test("a row a live frame carried gets no second frame when a catch-up reads it again", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const dated = {
      id: "dated",
      origin: "Claude Code date context",
      role: "event",
      timestamp: 50,
    } satisfies AgentStreamEvent;
    publisher.record(SUBJECT, dated, false, undefined, { at: 50 });
    publisher.backfill(SUBJECT, [{ event: dated, position: { at: 50 } }]);
    expect(placed(published)).toEqual([["e:dated", 50]]);
  });
});

test("an event's kind rides on its row live, in a replay, after a restore and on an earlier page, and an event with no kind carries none", async () => {
  const rows = [
    { content: "Ran the hook.", eventKind: "notice", id: "hook", origin: "Oh My Pi hook context" },
    { content: "The summary.", eventKind: "compaction", id: "cut", origin: "Oh My Pi compaction" },
    { content: "Hello.", id: "peer", origin: "Oh My Pi IRC message" },
    { content: "Odd.", eventKind: "teammate", id: "odd", origin: "A newer runtime" },
  ].map((row, index) => ({ ...row, role: "event", timestamp: 100 + index }));
  const kinds = (frames: readonly LiveFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "message" ? [[frame.message.id, frame.message.eventKind ?? null]] : []
    );
  const expected = [
    ["e:hook", "notice"],
    ["e:cut", "compaction"],
    ["e:peer", null],
    ["e:odd", null],
  ];

  const { published, publisher } = harness();
  publisher.noteViewer();
  for (const row of rows) publisher.record(SUBJECT, row, false);
  expect(kinds(published)).toEqual(expected);
  expect(kinds(publisher.replay("s1").frames)).toEqual(expected);

  const restored = harness().publisher;
  restored.restore(rows);
  restored.noteViewer();
  expect(kinds(restored.replay("s1").frames)).toEqual(expected);

  const older = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) => ({
    content: `later ${index}`,
    id: `later-${index}`,
    origin: "Oh My Pi",
    role: "event",
    timestamp: 200 + index,
  }));
  const transcript = [...rows, ...older];
  const paged = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  paged.replaceConversation(SUBJECT);
  paged.attachHistory("s1", {
    read: () => ({
      messages: transcript,
      withMessageBodies: (use) => use(async (message) => message),
    }),
  });
  paged.restore(transcript);
  paged.noteViewer();
  const replay = paged.replay("s1");
  if (typeof replay.earlier !== "string") throw new Error("Expected an earlier page");
  const earlier = await paged.history("s1", replay.earlier);
  expect(kinds(earlier?.frames ?? [])).toEqual(expected);
});
