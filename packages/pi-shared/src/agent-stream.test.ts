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
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamToolStatus,
  readAgentStreamImagePiece,
} from "@legion/contracts/agent-stream-tools";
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
  agentStreamKey,
  failedReplyEvent,
  fitSubagents,
} from "./agent-stream";
import { LOCAL_ENVOY_NOTICE } from "./envoy-notice";
import { messageTag } from "./injected-user-turns";

/** The caller's record of a reading in its `interval`th interval: read a millisecond before it
 *  went out, a second of the caller's clock to each interval. */
function timed(interval: number): AgentStreamContextTiming {
  return { interval, at: interval * 1_000, readAt: interval * 1_000 - 1 };
}

const SUBJECT = "agentstream.s1.frames";

type LiveFrame = AgentStreamFrame | AgentStreamReplayNeededFrame;

/** The sequence number a `harness()` publisher counts on from: its clock's milliseconds at
 *  construction, a thousand to each. */
const SEQ_START = 1_000 * 1_000;

function harness(startAt = 1_000) {
  const published: LiveFrame[] = [];
  let clock = startAt;
  const publisher = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as LiveFrame);
    },
  });
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    published,
    publisher,
  };
}

/** A publisher reading a journal, as Oh My Pi's does, which keeps every frame it publishes. */
function journalHarness() {
  const published: LiveFrame[] = [];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as LiveFrame);
    },
  });
  return { published, publisher };
}

/** Live frames as a replay serves them: only a live send carries `publishedAt`. */
function unstamped(frames: readonly LiveFrame[]): LiveFrame[] {
  return frames.map((frame) => {
    if (frame.kind !== "message" && frame.kind !== "tool-result") return frame;
    const { publishedAt: _publishedAt, ...rest } = frame;
    return rest;
  });
}

/** An assistant message as the host hands it over: `timestamp` is stable for its whole stream. */
function assistant(timestamp: number, content: unknown[]) {
  return { content, role: "assistant", timestamp };
}

describe("AgentStreamPublisher", () => {
  test("a replay says the host streams the card of a delivery that names a Dispatch message only where the publisher's deps say so, before a viewer too", () => {
    const replayed = (watched: boolean, dispatchCards?: true) => {
      const publisher = new AgentStreamPublisher({
        ...(dispatchCards && { dispatchCards }),
        now: () => 1_000,
        publish: () => undefined,
      });
      if (watched) publisher.noteViewer();
      return publisher.replay("s1").dispatchCards;
    };
    expect([replayed(true, true), replayed(false, true), replayed(true), replayed(false)]).toEqual([
      true,
      true,
      undefined,
      undefined,
    ]);
  });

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
    // The event recorded after the reply in the reply's millisecond stands a millisecond after it.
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

  test("a compaction keeps its kind once the host settles it, live and in a replay", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const compaction = {
      content: "The summary the runtime kept.",
      eventKind: "compaction",
      id: "c1",
      origin: "Oh My Pi compaction",
      role: "event",
      timestamp: 70,
    } satisfies AgentStreamEvent;
    publisher.record(SUBJECT, compaction, false);
    const settled = published.at(-1);
    expect(settled?.kind === "message" && settled.message.eventKind).toBe("compaction");
    const replayed = publisher.replay("s1").frames.find((frame) => frame.kind === "message");
    expect(replayed?.kind === "message" && replayed.message.eventKind).toBe("compaction");
  });

  test("a notice keeps the children it names, live and in a replay, and drops a malformed list of them", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const notice = {
      content: 'Agent "Count the files" finished',
      id: "n1",
      origin: "Claude Code task notification",
      role: "event",
      subagentIds: ["a1"],
      timestamp: 70,
    } satisfies AgentStreamEvent;
    publisher.record(SUBJECT, notice, false);
    const live = published.at(-1);
    expect(live?.kind === "message" && live.message.subagentIds).toEqual(["a1"]);
    const replayed = publisher.replay("s1").frames.find((frame) => frame.kind === "message");
    expect(replayed?.kind === "message" && replayed.message.subagentIds).toEqual(["a1"]);
    publisher.record(SUBJECT, { ...notice, id: "n2", subagentIds: [], timestamp: 80 }, false);
    expect(published.at(-1)).toMatchObject({ kind: "message", message: { id: "e:n2" } });
    expect(published.at(-1)).not.toHaveProperty(["message", "subagentIds"]);
  });

  test("the journal commits a settled snapshot without republishing an unchanged position", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const reply = assistant(50, [{ text: "The settled reply.", type: "text" }]);
    const next = user(60, "A later prompt.");
    publisher.record(SUBJECT, reply, false);
    publisher.record(SUBJECT, next, false);
    publisher.record(SUBJECT, reply, false, undefined, "journal");
    // The host can now prune its journal copy without changing the settled snapshot.
    publisher.record(SUBJECT, assistant(50, []), false);
    expect(published.map(textOf)).toEqual(["The settled reply.", "A later prompt."]);
    expect<readonly LiveFrame[]>(publisher.replay("s1").frames).toEqual(unstamped(published));
  });

  // A reply stamped at 40 stands before the row at 50 until its commit moves it after; one stamped
  // at 50 would share that row's place, so it moves first, before the row takes the place.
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

  // The Agents page's guard on what a streamed row may say of a person's message reads this one
  // spelling (`turnSaysBody`, `packages/dispatch/web/src/features/agent-view/conversation.ts`),
  // so the writer and the guard take it from `@legion/contracts`. Spelled in both files, a
  // change to the writer refused every honest picture row and the message showed twice, with no
  // error anywhere (INFRA-1026 review).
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
    // Handing the ring to a caller is publishing too: one bare replay request must not draw
    // the conversation out of a session nobody has opened.
    expect(publisher.replay("s1")).toEqual({ frames: [], session_id: "s1", v: 1 });

    // The ring kept filling while nobody watched, which is what lets the first viewer to open
    // this session see the turn it is already in.
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    expect(
      replay.frames.map((frame) => (frame.kind === "message" ? frame.message.role : "tool"))
    ).toEqual(["user", "assistant"]);
    // Hosts without a history source keep the prior watch and replay behavior.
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
    // A restore or a write to another session did not advance the attachment's notice.
    expect(publisher.replay("s1").unwatchedThrough).toBe(SEQ_START + 1);
    publisher.record(SUBJECT, assistant(10, [{ text: "one", type: "text" }]), false);
    advance(AGENT_STREAM_WATCH_TTL_MS);
    publisher.record(SUBJECT, assistant(20, [{ text: "two", type: "text" }]), false);
    publisher.record(SUBJECT, assistant(25, [{ text: "also unwatched", type: "text" }]), false);
    expect(published).toHaveLength(2);
    expect(publisher.replay("s1")).toEqual({ frames: [], session_id: "s1", v: 1 });

    publisher.noteViewer();
    expect(publisher.replay("s1").unwatchedThrough).toBe(SEQ_START + 6);
    // The same watch can accompany an explicit replay; its queued notice carries no turn bodies.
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
    // The first row of a conversation has no row before it.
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

  // The composer offers what the last commands frame lists: it must reach a viewer who opens the
  // session after the list was set, survive a full history, and change only when the list does.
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

  // The caps count characters, but the replay's budget is UTF-8 bytes of JSON: a control character
  // is one character and a six-byte `\u0000` escape. A list at every cap made of escaped text must
  // still leave the whole replay inside the budget, ending in the host-order prefix that fits.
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

  // A person types a command as one token, so a name they could not type is not offered, and a
  // name two sources share is offered once, as the first source lists it.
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
    // Pad the settings so the full tail would exceed the budget by exactly one byte.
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

// The live view's header shows what the last `settings` frame says: it must reach a viewer who
// opens the session after the settings were read, survive a full history and the longest command
// list, and change only when the session's model or thinking level does.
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
    // What changed unwatched is what the next viewer is answered with.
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

  test("ride in every replay after the history and before the commands, which stay last", () => {
    const { publisher } = harness();
    const body = "🚀".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    publisher.setCommands(SUBJECT, [{ name: "model", source: "builtin" }]);
    publisher.setSettings(SUBJECT, settings);
    publisher.noteViewer();

    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind).slice(-3)).toEqual([
      "message",
      "settings",
      "commands",
    ]);
    expect(frames.at(-2)).toMatchObject(settings);
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
  });

  // A deployment's catalog is a few hundred models; 5,000 ids of about fifty bytes each is the
  // bound the replay budget is sized for, beside a command list at every cap made of escaped text.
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
    // The commands first, filling the budget alone; the settings then take their room from them.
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
    // Whole: the replay carries each frame exactly as the viewer was last sent it.
    expect(replayedSettings).toEqual(published.findLast((frame) => frame.kind === "settings"));
    expect(replayedCommands).toEqual(published.findLast((frame) => frame.kind === "commands"));
  });

  test("go with the conversation when the session is replaced", () => {
    const { published, publisher } = harness();
    publisher.setSettings(SUBJECT, settings);
    publisher.reset();
    publisher.noteViewer();
    expect(publisher.replay("s2").frames).toEqual([]);

    // The next session's first reading is news to its viewer, even when it reads the same.
    publisher.setSettings(SUBJECT, settings);
    expect(published.map((frame) => frame.kind)).toEqual(["settings"]);
  });

  // A page held open while its session is relaunched gets no replay from the new process, so a
  // viewer arming it is sent what the process kept before then.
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

// A runtime adapter's table of kinds rides on the call's part and its result, each field as the
// contract reads it: a field that does not check out goes out as no field, and the call as before.
describe("a call the runtime adapter describes", () => {
  const commandOf = (args: unknown): string =>
    typeof args === "object" &&
    args !== null &&
    "command" in args &&
    typeof args.command === "string"
      ? args.command
      : "";
  const describeTools = {
    call: (call: { id: string; name: string; arguments: unknown }) =>
      call.name === "bash"
        ? {
            kind: "execute" as const,
            status: "in_progress" as const,
            title: `$ ${commandOf(call.arguments)}`,
            view: { command: commandOf(call.arguments), kind: "execute" as const },
          }
        : { kind: "teleport" as never, view: { kind: "read" as const, path: 7 as never } },
    result: () => ({
      endedAt: 70,
      status: "completed" as const,
      view: { exitCode: 0, kind: "execute" as const },
    }),
  };

  test("its kind, title, status and views reach the frames, and a field that does not check out does not", () => {
    const published: LiveFrame[] = [];
    const publisher = new AgentStreamPublisher({
      describeTools,
      now: () => 1_000,
      publish: (_subject, payload) => published.push(JSON.parse(payload) as LiveFrame),
    });
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      assistant(60, [
        { arguments: { command: "ls" }, id: "t1", name: "bash", type: "toolCall" },
        { arguments: { path: "a.txt" }, id: "t2", name: "read", type: "toolCall" },
      ]),
      false
    );
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "a.txt", type: "text" }],
        role: "toolResult",
        timestamp: 70,
        toolCallId: "t1",
        toolName: "bash",
      },
      false
    );
    const [message, result] = unstamped(published);
    if (message?.kind !== "message" || result?.kind !== "tool-result") throw new Error("no frames");
    expect(message.message.parts).toEqual([
      {
        argsText: '{\n  "command": "ls"\n}',
        kind: "execute",
        status: "in_progress",
        title: "$ ls",
        toolCallId: "t1",
        toolName: "bash",
        type: "tool-call",
        view: { command: "ls", kind: "execute" },
      },
      // A call the table gives no title takes its tool's name as its title, so no call goes out
      // as its kind's word alone.
      {
        argsText: '{\n  "path": "a.txt"\n}',
        title: "read",
        toolCallId: "t2",
        toolName: "read",
        type: "tool-call",
      },
    ]);
    expect(result.result).toMatchObject({
      endedAt: 70,
      status: "completed",
      view: { exitCode: 0, kind: "execute" },
    });
  });

  test("a cursor the adapter minted is answered by the adapter, and one it did not mint is not", async () => {
    const asked: string[] = [];
    const publisher = new AgentStreamPublisher({
      answerCursor: (sessionID, body) => {
        asked.push(body);
        return Promise.resolve({
          frames: [],
          kind: "history",
          session_id: sessionID,
          v: AGENT_STREAM_PROTOCOL,
        });
      },
      now: () => 1_000,
      publish: () => undefined,
    });
    publisher.noteViewer();
    const cursor = publisher.mintCursor("child:ChronicPerch");
    if (cursor === undefined) throw new Error("no cursor");
    expect(await publisher.answerHistory("s1", cursor)).toEqual({
      frames: [],
      kind: "history",
      session_id: "s1",
      v: 1,
    });
    const forged = cursor.replace("ChronicPerch", "DefiniteSparrow");
    expect(await publisher.answerHistory("s1", forged)).toBeUndefined();
    expect(asked).toEqual(["child:ChronicPerch"]);
    expect(publisher.mintCursor("x".repeat(300))).toBeUndefined();
  });

  test("an adapter's page holds its newest rows that fit, and asks for a cursor only for the rest", () => {
    const publisher = new AgentStreamPublisher({ now: () => 1_000, publish: () => undefined });
    const count = AGENT_STREAM_LIMITS.historyMessages + 2;
    const rows = Array.from({ length: count }, (_, index) => ({
      content: [{ text: `row ${index}`, type: "text" }],
      role: "assistant",
      timestamp: 5_000,
    }));
    const starts: number[] = [];
    const { page, start } = publisher.adapterPage(
      "s1",
      rows,
      (start) => {
        starts.push(start);
        return `before:${start}`;
      },
      false
    );
    expect(start).toBe(2);
    expect(starts).toEqual([2]);
    expect(page.earlier).toBe("before:2");
    const texts = page.frames.map((frame) =>
      frame.kind === "message" && frame.message.parts[0]?.type === "text"
        ? frame.message.parts[0].text
        : ""
    );
    expect(texts).toEqual(rows.slice(2).map((_, index) => `row ${index + 2}`));
    const ats = page.frames.map((frame) => (frame.kind === "message" ? frame.message.at : 0));
    expect(new Set(ats).size).toBe(ats.length);
    expect(ats).toEqual([...ats].sort((left, right) => left - right));
    const ids = page.frames.map((frame) => (frame.kind === "message" ? frame.message.id : ""));
    expect(new Set(ids).size).toBe(ids.length);
    const { page: whole, start: wholeStart } = publisher.adapterPage(
      "s1",
      rows.slice(0, 3),
      () => "never",
      false
    );
    expect(wholeStart).toBe(0);
    expect(whole.frames).toHaveLength(3);
    expect(whole.earlier).toBeUndefined();
  });

  test("an adapter's row larger than a page is clipped to one, so the page before never names it again", () => {
    const publisher = new AgentStreamPublisher({ now: () => 1_000, publish: () => undefined });
    // A character JSON escapes costs six bytes, so six capped parts pass a page together.
    const part = { text: "\u0001".repeat(AGENT_STREAM_LIMITS.partChars), type: "text" };
    const rows = [
      { content: [{ text: "before", type: "text" }], role: "user", timestamp: 1 },
      { content: Array.from({ length: 6 }, () => part), role: "assistant", timestamp: 2 },
    ];
    const { page } = publisher.adapterPage("s1", rows, (start) => `before:${start}`, false);
    expect(page.earlier).toBeUndefined();
    const [first, large, ...rest] = page.frames;
    expect(rest).toEqual([]);
    if (first?.kind !== "message" || large?.kind !== "message") {
      throw new Error("the page does not hold both rows");
    }
    expect(first.message.parts).toEqual([{ text: "before", type: "text" }]);
    expect(large.message.parts.slice(0, -1).length).toBeLessThan(rows[1]?.content.length ?? 0);
    expect(large.message.parts.at(-1)).toEqual({
      text: AGENT_STREAM_TRUNCATION_SUFFIX,
      type: "text",
    });
    expect(new TextEncoder().encode(JSON.stringify(page.frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
  });

  test("an adapter's page returns the exact first handed message it holds, not a count of frames or a capped slice of the messages", () => {
    const publisher = new AgentStreamPublisher({ now: () => 1_000, publish: () => undefined });
    const rows: unknown[] = [
      null,
      ...Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => ({
        content: [{ text: `row ${index}`, type: "text" }],
        role: "assistant",
        timestamp: index,
      })).flatMap((row) => [row, null]),
    ];
    const { page, start } = publisher.adapterPage("s1", rows, () => undefined, false);
    expect(page.frames).toHaveLength(AGENT_STREAM_LIMITS.historyMessages);
    expect(start).toBe(3);
    const first = page.frames[0];
    expect(first?.kind === "message" ? first.message.parts : undefined).toEqual([
      { text: "row 1", type: "text" },
    ]);
    expect(publisher.adapterPage("s1", [null, rows[1], null], () => undefined, false).start).toBe(
      1
    );
    expect(publisher.adapterPage("s1", [null, null], () => undefined, false).start).toBe(2);
  });

  test("the publisher lists a message's first images with cursors it signs, counts the rest, and answers each piece", async () => {
    const data = "QUJD".repeat(200_000);
    const asked: string[] = [];
    const listed = AGENT_STREAM_TOOL_LIMITS.images + 2;
    const publisher = new AgentStreamPublisher({
      describeTools: {
        call: () => undefined,
        images: () =>
          Array.from({ length: listed }, (_, index) => ({
            bytes: (data.length / 4) * 3,
            locator: `image:${index}`,
            mimeType: "image/png",
          })),
        result: () => undefined,
      },
      imageData: (_sessionID, locator) => {
        asked.push(locator);
        return Promise.resolve(locator === "image:0" ? data : undefined);
      },
      now: () => 1_000,
      publish: () => undefined,
    });
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      { content: [{ text: "see these", type: "text" }], role: "user", timestamp: 50 },
      false
    );
    const [frame] = publisher.replay("s1").frames;
    if (frame?.kind !== "message") throw new Error("the replay holds no message");
    const images = frame.message.images ?? [];
    expect(images).toHaveLength(AGENT_STREAM_TOOL_LIMITS.images);
    expect(images[0]).toMatchObject({ bytes: (data.length / 4) * 3, mimeType: "image/png" });
    expect(frame.message.imagesOmitted).toBe(2);

    let cursor: string | undefined = images[0]?.cursor;
    let joined = "";
    let pieces = 0;
    while (cursor !== undefined) {
      const piece = readAgentStreamImagePiece(await publisher.answerHistory("s1", cursor), "s1");
      if (piece === undefined) throw new Error("an image cursor answered no piece");
      expect(new TextEncoder().encode(JSON.stringify(piece)).length).toBeLessThanOrEqual(
        AGENT_STREAM_LIMITS.historyBytes
      );
      joined += piece.image.data;
      pieces += 1;
      cursor = piece.image.next;
    }
    expect(pieces).toBe(2);
    expect(joined).toBe(data);

    const gone = images[1]?.cursor;
    if (gone === undefined) throw new Error("no second image");
    expect(await publisher.answerHistory("s1", gone)).toBeUndefined();
    expect(await publisher.answerHistory("s1", gone.replace("image:1", "image:0"))).toBeUndefined();
    expect(asked).toEqual(["image:0", "image:0", "image:1"]);
  });

  test("a result shown again carries what the adapter's records say of it now, under a new seq", () => {
    let status: "in_progress" | "completed" = "in_progress";
    const published: LiveFrame[] = [];
    const publisher = new AgentStreamPublisher({
      describeTools: { call: () => undefined, result: () => ({ status }) },
      now: () => 1_000,
      publish: (_subject, payload) => published.push(JSON.parse(payload) as LiveFrame),
    });
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [{ text: "Backgrounded as job bg_1", type: "text" }],
        role: "toolResult",
        timestamp: 70,
        toolCallId: "b1",
        toolName: "bash",
      },
      false
    );
    status = "completed";
    publisher.redrawResult(SUBJECT, "b1");
    publisher.redrawResult(SUBJECT, "b2");
    const results = published.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
    expect(results.map((frame) => frame.result.status)).toEqual(["in_progress", "completed"]);
    expect(results[1]?.seq ?? 0).toBeGreaterThan(results[0]?.seq ?? Number.POSITIVE_INFINITY);
    expect(
      publisher
        .replay("s1")
        .frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result.status] : []))
    ).toEqual(["completed"]);
  });

  test("a call shown again carries what the adapter's records say of it now, under a new seq", () => {
    let fields: { status?: "in_progress"; startedAt?: number } = {};
    const published: LiveFrame[] = [];
    const publisher = new AgentStreamPublisher({
      describeTools: { call: () => fields, result: () => undefined },
      now: () => 1_000,
      publish: (_subject, payload) => published.push(JSON.parse(payload) as LiveFrame),
    });
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      assistant(60, [{ arguments: { command: "make" }, id: "b1", name: "bash", type: "toolCall" }]),
      false
    );
    fields = { startedAt: 61, status: "in_progress" };
    publisher.redrawCall(SUBJECT, "b1");
    publisher.redrawCall(SUBJECT, "b2");
    const calls = published.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call"
              ? [{ seq: frame.seq, startedAt: part.startedAt, status: part.status }]
              : []
          )
        : []
    );
    expect(calls.map(({ startedAt, status }) => ({ startedAt, status }))).toEqual([
      { startedAt: undefined, status: undefined },
      { startedAt: 61, status: "in_progress" },
    ]);
    expect(calls[1]?.seq ?? 0).toBeGreaterThan(calls[0]?.seq ?? Number.POSITIVE_INFINITY);
  });
});

// The contract's `incomplete` is a call whose turn ended with no result. The publisher gives a call
// that status on its part, so a viewer reads it from the frame rather than working it out. A turn
// ends only at a boundary the adapter records (`turnEnded`), never at a `turn` frame's idle edge.
describe("a call whose turn ended with no result", () => {
  type Step =
    | { readonly call: string; readonly at: number; readonly status?: AgentStreamToolStatus }
    | { readonly result: string; readonly at: number }
    | { readonly user: number }
    | { readonly turn: "running" | "idle" }
    /** The adapter recorded a turn boundary at this place. */
    | { readonly through: number };

  /** A publisher whose adapter says each call is in progress, or what `statuses` says of it. */
  const describing = (statuses: ReadonlyMap<string, AgentStreamToolStatus> = new Map()) => {
    const published: LiveFrame[] = [];
    const publisher = new AgentStreamPublisher({
      describeTools: {
        call: (call) => ({ status: statuses.get(call.id) ?? "in_progress" }),
        result: () => undefined,
      },
      now: () => 1_000,
      publish: (_subject, payload) => published.push(JSON.parse(payload) as LiveFrame),
    });
    return { published, publisher };
  };
  const running = { running: true, stoppable: true, turnId: "turn-1" } as const;
  const idle = { running: false, stoppable: true } as const;
  const called = (at: number, id: string) =>
    assistant(at, [{ arguments: {}, id, name: "bash", type: "toolCall" }]);
  const answered = (at: number, id: string) => ({
    content: [{ text: "ok", type: "text" }],
    role: "toolResult",
    timestamp: at,
    toolCallId: id,
    toolName: "bash",
  });
  /** The status each frame's part of the call `id` carries, in the frames' order. */
  const statusesOf = (frames: readonly LiveFrame[], id: string) =>
    frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" && part.toolCallId === id ? [part.status] : []
          )
        : []
    );

  // Each row follows the call `c1`: the status of each live frame of its message, then the
  // replay's.
  const rows: readonly (readonly [
    string,
    {
      readonly steps: readonly Step[];
      readonly live: readonly (AgentStreamToolStatus | undefined)[];
      readonly replay: AgentStreamToolStatus | undefined;
    },
  ])[] = [
    [
      "a turn frame's idle edge settles no call",
      {
        steps: [{ turn: "running" }, { at: 10, call: "c1" }, { turn: "idle" }],
        live: ["in_progress"],
        replay: "in_progress",
      },
    ],
    [
      "a call whose result came before its turn ended keeps its own status, as one that put work in the background does",
      {
        steps: [
          { turn: "running" },
          { at: 10, call: "c1" },
          { at: 11, result: "c1" },
          { through: 11 },
        ],
        live: ["in_progress"],
        replay: "in_progress",
      },
    ],
    [
      "a message that reaches the session while its turn runs ends no call",
      {
        steps: [{ turn: "running" }, { at: 10, call: "c1" }, { user: 20 }],
        live: ["in_progress"],
        replay: "in_progress",
      },
    ],
    [
      "a call stays incomplete while the next turn runs and when it ends, and is sent again once",
      {
        steps: [
          { turn: "running" },
          { at: 10, call: "c1" },
          { through: 10 },
          { turn: "running" },
          { user: 20 },
          { through: 20 },
        ],
        live: ["in_progress", "incomplete"],
        replay: "incomplete",
      },
    ],
    [
      "a result after its turn ended answers the call",
      {
        steps: [
          { turn: "running" },
          { at: 10, call: "c1" },
          { through: 10 },
          { at: 30, result: "c1" },
        ],
        live: ["in_progress", "incomplete"],
        replay: "in_progress",
      },
    ],
    [
      "a call the adapter ended keeps the end it gave, also in the frame its turn's end sends again",
      {
        steps: [{ turn: "running" }, { at: 10, call: "c1", status: "failed" }, { through: 10 }],
        live: ["failed", "failed"],
        replay: "failed",
      },
    ],
    [
      "a call recorded while the session reports no turn running ended no turn",
      {
        steps: [{ turn: "idle" }, { at: 10, call: "c1" }],
        live: ["in_progress"],
        replay: "in_progress",
      },
    ],
    [
      "a recorded turn boundary ends a call at or before its place, live and in the replay, and sends it again once",
      {
        steps: [{ turn: "running" }, { at: 10, call: "c1" }, { through: 10 }, { through: 10 }],
        live: ["in_progress", "incomplete"],
        replay: "incomplete",
      },
    ],
    [
      "a call after the newest boundary stays open, live and in the replay",
      {
        steps: [{ turn: "running" }, { at: 5, call: "c0" }, { through: 5 }, { at: 20, call: "c1" }],
        live: ["in_progress"],
        replay: "in_progress",
      },
    ],
    [
      "an older boundary after a newer one ends what the newer one ended",
      {
        steps: [{ turn: "running" }, { at: 10, call: "c1" }, { through: 15 }, { through: 5 }],
        live: ["in_progress", "incomplete"],
        replay: "incomplete",
      },
    ],
    [
      "a call read after a boundary its place stands before goes out incomplete at once",
      {
        steps: [{ through: 10 }, { at: 5, call: "c1" }],
        live: ["incomplete"],
        replay: "incomplete",
      },
    ],
  ];

  test.each(rows)("%s", (_name, row) => {
    const statuses = new Map<string, AgentStreamToolStatus>();
    const { published, publisher } = describing(statuses);
    publisher.noteViewer();
    for (const step of row.steps) {
      if ("call" in step) {
        if (step.status !== undefined) statuses.set(step.call, step.status);
        publisher.record(SUBJECT, called(step.at, step.call), false);
      } else if ("result" in step) {
        publisher.record(SUBJECT, answered(step.at, step.result), false);
      } else if ("user" in step) {
        publisher.record(SUBJECT, user(step.user, "next"), false);
      } else if ("turn" in step) {
        publisher.setTurn(SUBJECT, step.turn === "running" ? running : idle);
      } else {
        publisher.turnEnded(SUBJECT, step.through);
      }
    }
    expect<unknown>({
      live: statusesOf(published, "c1"),
      replay: statusesOf(publisher.replay("s1").frames, "c1"),
    }).toEqual({ live: row.live, replay: [row.replay] });
  });

  test("a page of the transcript keeps a call whose turn ended incomplete, but for one a result outside the page answers", async () => {
    const { publisher } = describing();
    const early = [user(1, "first"), called(2, "c1"), called(3, "c2")];
    const later = [
      answered(4, "c2"),
      ...Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 5 }, (_, index) =>
        assistant(100 + index, [{ text: `row ${index}`, type: "text" }])
      ),
    ];
    const messages = [...early, ...later];
    publisher.attachHistory("s1", {
      read: () => ({ messages, withMessageBodies: (use) => use(async (message) => message) }),
    });
    publisher.restore(early);
    publisher.turnEnded(SUBJECT, 3);
    for (const message of later) publisher.record(SUBJECT, message, false);
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    if (typeof replay.earlier !== "string") throw new Error("Expected an earlier page");
    const earlier = await publisher.history("s1", replay.earlier);
    expect(statusesOf(replay.frames, "c1")).toEqual([]);
    expect(["c1", "c2"].map((id) => statusesOf(earlier?.frames ?? [], id))).toEqual([
      ["incomplete"],
      ["in_progress"],
    ]);
  });

  test("a boundary recorded before a restore ends the restored calls at or before it while no turn runs", () => {
    const { publisher } = describing();
    // Claude Code's runner reports an idle turn before its restore fills the ring.
    publisher.setTurn(SUBJECT, idle);
    publisher.turnEnded(SUBJECT, 3);
    publisher.restore([user(1, "first"), called(2, "c1"), called(4, "c2")]);
    publisher.setTurn(SUBJECT, idle);
    publisher.noteViewer();
    const { frames } = publisher.replay("s1");
    expect(["c1", "c2"].map((id) => statusesOf(frames, id))).toEqual([
      ["incomplete"],
      ["in_progress"],
    ]);
  });

  test("a page past the ring reads a call the boundary reached incomplete, though the ring never held it", async () => {
    const { publisher } = describing();
    const messages = [
      user(1, "first"),
      called(2, "c1"),
      ...Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 5 }, (_, index) =>
        assistant(100 + index, [{ text: `row ${index}`, type: "text" }])
      ),
    ];
    publisher.attachHistory("s1", {
      read: () => ({ messages, withMessageBodies: (use) => use(async (message) => message) }),
    });
    publisher.restore(messages);
    publisher.turnEnded(SUBJECT, publisher.newestPlace() ?? 0);
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    if (typeof replay.earlier !== "string") throw new Error("Expected an earlier page");
    const earlier = await publisher.history("s1", replay.earlier);
    expect(statusesOf(replay.frames, "c1")).toEqual([]);
    expect(statusesOf(earlier?.frames ?? [], "c1")).toEqual(["incomplete"]);
  });

  test("a replacement keeps the boundary before it, in the frames it sends and in the replay", () => {
    const { published, publisher } = describing();
    publisher.noteViewer();
    publisher.setTurn(SUBJECT, running);
    publisher.record(SUBJECT, called(10, "c1"), false);
    publisher.turnEnded(SUBJECT, 10);
    published.length = 0;
    publisher.replaceConversation(SUBJECT, [user(5, "first"), called(10, "c1")]);
    expect({
      sent: statusesOf(published, "c1"),
      replay: statusesOf(publisher.replay("s1").frames, "c1"),
    }).toEqual({ sent: ["incomplete"], replay: ["incomplete"] });
  });

  test("a clear keeps the boundary before it for the rows its next restore brings", () => {
    const { publisher } = describing();
    publisher.setTurn(SUBJECT, running);
    publisher.record(SUBJECT, called(10, "c1"), false);
    publisher.turnEnded(SUBJECT, 10);
    publisher.resetConversation();
    publisher.restore([user(5, "first"), called(10, "c1")]);
    publisher.noteViewer();
    expect(statusesOf(publisher.replay("s1").frames, "c1")).toEqual(["incomplete"]);
  });

  test("a page the ring answers reads a call the boundary reached incomplete", async () => {
    const { publisher } = describing();
    // Rows the ring holds whole, too large for one replay, so the replay leaves the call to a page.
    const large = Array.from({ length: 4 }, () => ({
      text: "x".repeat(AGENT_STREAM_LIMITS.partChars),
      type: "text",
    }));
    const rows = [
      called(1, "c1"),
      ...Array.from({ length: 10 }, (_, index) => assistant(10 + index, large)),
    ];
    publisher.attachHistory("s1", {
      read: () => ({ messages: rows, withMessageBodies: (use) => use(async (message) => message) }),
    });
    for (const row of rows) publisher.record(SUBJECT, row, false);
    publisher.turnEnded(SUBJECT, 1);
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    if (typeof replay.earlier !== "string") throw new Error("Expected an earlier page");
    const earlier = await publisher.history("s1", replay.earlier);
    expect([statusesOf(replay.frames, "c1"), statusesOf(earlier?.frames ?? [], "c1")]).toEqual([
      [],
      ["incomplete"],
    ]);
  });

  test("the adapter's table is told a call's turn ended only for a call with no result at or before the boundary", () => {
    const told = new Map<string, boolean>();
    const publisher = new AgentStreamPublisher({
      describeTools: {
        call: (call, _message, _streaming, turnEnded) => {
          told.set(call.id, turnEnded);
          return { status: "in_progress" };
        },
        result: () => undefined,
      },
      now: () => 1_000,
      publish: () => undefined,
    });
    publisher.noteViewer();
    publisher.record(SUBJECT, called(10, "c1"), false);
    publisher.record(SUBJECT, called(11, "c2"), false);
    publisher.record(SUBJECT, answered(12, "c2"), false);
    publisher.turnEnded(SUBJECT, 20);
    publisher.record(SUBJECT, called(30, "c3"), false);
    publisher.replay("s1");
    expect(["c1", "c2", "c3"].map((id) => told.get(id))).toEqual([true, false, false]);
  });

  test("a host that places no rows names a boundary by the place the ring holds its row at, or the newest place it holds", () => {
    const { publisher } = describing();
    publisher.noteViewer();
    expect(publisher.newestPlace()).toBeUndefined();
    publisher.setTurn(SUBJECT, running);
    publisher.record(SUBJECT, user(5, "go"), false);
    const call = called(5, "c1");
    publisher.record(SUBJECT, call, false);
    const key = agentStreamKey(call);
    const place = key === null ? undefined : publisher.placeOf(key);
    expect([place, publisher.placeOf("m:a99"), publisher.newestPlace()]).toEqual([6, undefined, 6]);
    // The call's own stamp stands before the place its row took, so it would end no call.
    publisher.turnEnded(SUBJECT, 5);
    expect(statusesOf(publisher.replay("s1").frames, "c1")).toEqual(["in_progress"]);
    publisher.turnEnded(SUBJECT, place ?? 0);
    expect(statusesOf(publisher.replay("s1").frames, "c1")).toEqual(["incomplete"]);
  });

  test("a page an adapter reads of an ended child reads each call with no result incomplete", () => {
    const { publisher } = describing();
    publisher.noteViewer();
    const messages = [user(1, "brief"), called(2, "c1"), called(3, "c2"), answered(4, "c2")];
    const endedPage = publisher.adapterPage("s1", messages, () => undefined, true).page.frames;
    const runningPage = publisher.adapterPage("s1", messages, () => undefined, false).page.frames;
    expect(["c1", "c2"].map((id) => statusesOf(endedPage, id))).toEqual([
      ["incomplete"],
      ["in_progress"],
    ]);
    expect(statusesOf(runningPage, "c1")).toEqual(["in_progress"]);
  });
});

// The to-do list and the subagents are state a viewer pins: a replay carries them only to a viewer
// that names them, since an older viewer counts a frame of a kind it does not know in a replay as
// an unreadable record; live, every viewer gets them.
describe("the session's plan and subagents", () => {
  const plan = {
    entries: [
      { content: "read a.txt", status: "completed" as const },
      { content: "count its letters", status: "in_progress" as const },
    ],
  };
  const child = {
    id: "ChronicPerch",
    state: "running" as const,
    title: "Print the current date using bash",
    toolCallId: "toolu_task",
  };

  test("a replay carries each state frame only when its request names it", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, plan, "toolu_todo");
    publisher.setSubagents(SUBJECT, [child], 0, 0);
    expect(published.map((frame) => frame.kind)).toEqual(["plan", "subagents"]);

    const kinds = (frames: readonly AgentStreamFrame[]) => frames.map((frame) => frame.kind);
    expect(kinds(publisher.replay("s1").frames)).toEqual([]);
    expect(kinds(publisher.replay("s1", ["subagents"]).frames)).toEqual(["subagents"]);
    expect(publisher.replay("s1", ["plan", "subagents"]).frames).toEqual([
      { kind: "plan", plan, seq: SEQ_START + 1, toolCallId: "toolu_todo", v: 1 },
      { kind: "subagents", seq: SEQ_START + 2, subagents: [child], v: 1 },
    ]);
  });

  test("the same list again is no news, and an arming viewer gets both live", () => {
    const { published, publisher } = harness();
    publisher.setPlan(SUBJECT, plan);
    publisher.setSubagents(SUBJECT, [child], 0, 0);
    expect(published).toEqual([]);
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, plan);
    expect(published).toEqual([]);
    publisher.publishState(SUBJECT);
    expect(published.map((frame) => frame.kind)).toEqual(["plan", "subagents"]);
  });

  test("a plan past one state frame's bound keeps its first entries and counts the rest", () => {
    const { publisher } = harness();
    publisher.noteViewer();
    const long = "x".repeat(AGENT_STREAM_TOOL_LIMITS.planEntryChars);
    const entries = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.planEntries + 20 }, () => ({
      content: long,
      status: "pending" as const,
    }));
    publisher.setPlan(SUBJECT, { entries });
    const [frame] = publisher.replay("s1", ["plan"]).frames;
    if (frame?.kind !== "plan") throw new Error("the replay carries no plan");
    expect(new TextEncoder().encode(JSON.stringify(frame)).length).toBeLessThanOrEqual(
      AGENT_STREAM_TOOL_LIMITS.stateFrameBytes
    );
    expect(frame.plan.entries.length + (frame.plan.omitted ?? 0)).toBe(entries.length);
    expect(frame.plan.entries.length).toBeGreaterThan(0);
  });

  test("a list past the cap or the frame's bound keeps every running child before a finished one and counts every child left out", () => {
    const { publisher } = harness();
    publisher.noteViewer();
    const running = Array.from({ length: 10 }, (_, index) => ({ ...child, id: `run${index}` }));
    const finished = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents }, (_, index) => ({
      ...child,
      id: `done${index}`,
      state: "completed" as const,
      title: "y".repeat(AGENT_STREAM_TOOL_LIMITS.entryChars),
    }));
    // Three more children the adapter itself no longer keeps, none of them running.
    publisher.setSubagents(SUBJECT, [...running, ...finished], 3, 0);
    const [frame] = publisher.replay("s1", ["subagents"]).frames;
    if (frame?.kind !== "subagents") throw new Error("the replay carries no subagents");
    expect(new TextEncoder().encode(JSON.stringify(frame)).length).toBeLessThanOrEqual(
      AGENT_STREAM_TOOL_LIMITS.stateFrameBytes
    );
    expect(frame.subagents.slice(0, running.length).map(({ id }) => id)).toEqual(
      running.map(({ id }) => id)
    );
    const kept = frame.subagents.slice(running.length).map(({ id }) => id);
    expect(kept).toEqual(finished.slice(finished.length - kept.length).map(({ id }) => id));
    expect(frame.subagents.length + (frame.omitted ?? 0)).toBe(
      running.length + finished.length + 3
    );
  });

  test("a frame counts, of the children it leaves out, those with no end", () => {
    const { publisher } = harness();
    publisher.noteViewer();
    const subagentsFrame = () => {
      const [frame] = publisher.replay("s1", ["subagents"]).frames;
      if (frame?.kind !== "subagents") throw new Error("the replay carries no subagents");
      return frame;
    };
    const running = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents + 2 }, (_, index) => ({
      ...child,
      id: `run${index}`,
    }));
    // Three children the adapter no longer keeps, one of them still running.
    publisher.setSubagents(SUBJECT, running, 3, 1);
    expect(subagentsFrame()).toMatchObject({ omitted: 5, runningOmitted: 3 });
    publisher.setSubagents(SUBJECT, [child], 2, 0);
    expect(subagentsFrame()).toMatchObject({ omitted: 2, runningOmitted: 0 });
    publisher.setSubagents(SUBJECT, [child], 0, 0);
    expect(subagentsFrame()).not.toHaveProperty("omitted");
    expect(subagentsFrame()).not.toHaveProperty("runningOmitted");
  });

  test("a child the frame's bound drops while it runs counts among the running left out", () => {
    const subagents = ["c1", "c2", "c3"].map((id) => ({
      ...child,
      id,
      outcome: "x".repeat(20_000),
    }));
    const fitted = fitSubagents(subagents, 0, 0, (listed, left, running) => ({
      kind: "subagents",
      seq: 1,
      subagents: listed,
      v: AGENT_STREAM_PROTOCOL,
      ...(left === 0 ? {} : { omitted: left, runningOmitted: running }),
    }));
    expect(fitted).toEqual({
      omitted: 1,
      runningOmitted: 1,
      subagents: subagents.slice(1),
    });
  });

  test("a cleared conversation's plan and subagents leave every replay, and the next list goes out even when empty", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setPlan(SUBJECT, plan, "toolu_todo");
    publisher.setSubagents(SUBJECT, [child], 0, 0);
    publisher.resetConversation();
    publisher.replaceConversation(SUBJECT);
    expect(
      publisher
        .replay("s1", ["plan", "subagents"])
        .frames.filter(({ kind }) => kind === "plan" || kind === "subagents")
    ).toEqual([]);
    published.length = 0;
    publisher.setPlan(SUBJECT, { entries: [] });
    publisher.setSubagents(SUBJECT, [], 0, 0);
    expect(published).toMatchObject([
      { kind: "plan", plan: { entries: [] } },
      { kind: "subagents", subagents: [] },
    ]);
  });
});

// How full the session's context window is, which a viewer draws as a ring (INFRA-812). The
// figures come from the host's own `getContextUsage()`. A reading that would draw a ring at
// nought for a conversation that is nothing of the sort is not sent at all, and an answer of no
// window sends the frame that takes the ring away (INFRA-4325).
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
    // The window moves with the model the session switched to, and the frame follows it.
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

  // The interval number is when a reading went out, not what it says: the same figures in a later
  // interval are no news, send nothing, and keep the number they went out with.
  test("keeps the interval an unchanged reading went out in", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const usage = { contextWindow: 200_000, percent: 25, tokens: 50_000 };
    publisher.setContext(SUBJECT, usage, timed(1));
    publisher.setContext(SUBJECT, usage, timed(2));

    expect(published.map((frame) => (frame.kind === "context" ? frame.interval : 0))).toEqual([1]);
    expect(publisher.replay("s1").frames).toEqual([published[0] as AgentStreamFrame]);
  });

  // A caller that keeps no record of its readings (pi-envoy's at this head) still sends each
  // reading and each clear, each frame with the figures alone.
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

  // An older pinned build's status-line startup wiring answered
  // `{tokens: 0, contextWindow, percent: null}`. Sending it draws a ring at nought per cent over a
  // conversation that is well underway, and it does report a window, so it clears nothing either.
  test("is not sent for a reading a viewer would draw a false ring from", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 200_000, percent: null, tokens: 0 }, timed(2));
    expect(published).toEqual([]);
    expect(publisher.replay("s1").frames).toEqual([]);

    // A reading the session did send stands: the same answer after it neither replaces it nor
    // clears it.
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

  // A model with no window, no model at all, or a host with no usage to answer leaves nothing to
  // draw a share of, and a ring kept from before would claim a share of a window that is gone.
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

      // The clearing frame carries the caller's record of the answer of no window, as a reading
      // does.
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
      // The replay holds the clearing frame in the reading's place, and the reading no more.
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
    // The clear kept is the first, with the record it went out with.
    expect(publisher.replay("s1").frames).toEqual([published.at(-1) as AgentStreamFrame]);
    expect(published.at(-1)).toMatchObject(timed(2));

    // The second clear took no sequence number either: the next reading is the one after it.
    publisher.setContext(SUBJECT, { contextWindow: 32_768, percent: 50, tokens: 16_384 }, timed(4));
    expect(published.at(-1)).toMatchObject({ kind: "context", seq: SEQ_START + 3 });
  });

  // The clear forgot the reading, so the same figures after it are news to a viewer whose ring
  // the clear took away.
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

  // A page held open while its session is relaunched with `--resume` still draws the earlier
  // process's ring, and only a clearing frame numbered above that reading takes it away.
  test("is cleared before any reading, since a page may still draw an earlier process's ring", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.setContext(SUBJECT, { contextWindow: 0, percent: 0, tokens: 0 }, timed(1));

    expect(published).toEqual([{ ...timed(1), kind: "context-cleared", seq: SEQ_START + 1, v: 1 }]);
    expect(publisher.replay("s1").frames).toEqual([published[0] as AgentStreamFrame]);
  });

  // A host that reports a window with no percentage of its own is still worth drawing, as long as
  // it names tokens: the share is the viewer's to work out.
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

  test("rides in every replay between the settings and the commands", () => {
    const { publisher } = harness();
    const body = "🚀".repeat(AGENT_STREAM_LIMITS.partChars);
    for (let index = 0; index < 60; index += 1) {
      publisher.record(SUBJECT, assistant(index + 1, [{ text: body, type: "text" }]), false);
    }
    publisher.setCommands(SUBJECT, [{ name: "compact", source: "builtin" }]);
    publisher.setSettings(SUBJECT, settings);
    publisher.setContext(
      SUBJECT,
      { contextWindow: 200_000, percent: 25, tokens: 50_000 },
      timed(1)
    );
    publisher.noteViewer();

    const { frames } = publisher.replay("s1");
    expect(frames.map((frame) => frame.kind).slice(-4)).toEqual([
      "message",
      "settings",
      "context",
      "commands",
    ]);
    expect(frames.at(-2)).toMatchObject({ contextWindow: 200_000, tokens: 50_000, ...timed(1) });
    expect(new TextEncoder().encode(JSON.stringify(frames)).length).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes
    );
  });

  // A page held open while its session is relaunched gets no replay from the new process: its
  // ring would stay blank until the session's next turn without this.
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

  // A catalog filling most of the budget, so the command list is cut where it runs out.
  const models = Array.from({ length: 5_000 }, (_, index) =>
    `provider-${index % 7}/model-${String(index).padStart(5, "0")}`.padEnd(100, "-")
  );
  const commands = Array.from({ length: AGENT_STREAM_LIMITS.commands }, (_, index) => ({
    name: `c-${index}`,
    source: "builtin" as const,
  }));
  /** A watched publisher holding that catalog and every command, the list cut to what fits. */
  const crowded = (): AgentStreamPublisher => {
    const { publisher } = harness();
    publisher.noteViewer();
    publisher.setSettings(SUBJECT, { ...settings, models });
    publisher.setCommands(SUBJECT, commands);
    return publisher;
  };
  /** How many commands a replay's last frame lists, or -1 when that frame is no command list. */
  const listed = (publisher: AgentStreamPublisher): number => {
    const last = publisher.replay("s1").frames.at(-1);
    return last?.kind === "commands" ? last.commands.length : -1;
  };

  // The command list is the one frame of the three a replay may cut, so the room the context
  // frame takes is room the list gives up. A replay over the budget is a reply the NATS server
  // refuses, which costs the viewer its whole history.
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
    // The list was already cut by the catalog, and the context frame cuts it further.
    expect(listed(withoutContext)).toBeGreaterThan(0);
    expect(listed(withoutContext)).toBeLessThan(commands.length);
    expect(listed(publisher)).toBeLessThan(listed(withoutContext));
  });

  // The clearing frame rides in the reading's place, so the list pays for its bytes instead.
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

    // The next session's first reading is news to its viewer, even when it reads the same.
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

    // The next session's first answer is news to its viewer, even when it is another clear.
    publisher.setContext(SUBJECT, undefined, timed(3));
    expect(published.map((frame) => frame.kind)).toEqual([
      "context",
      "context-cleared",
      "context-cleared",
    ]);
    expect(publisher.replay("s2").frames).toEqual([published.at(-1) as AgentStreamFrame]);
  });
});

/**
 * Oh My Pi 18.3.2 hands `message_update` to extensions through its own queue while
 * `message_start` and `message_end` are emitted directly, so a message's last few updates arrive
 * after it has already settled — measured at about three per assistant message. Nothing below
 * may let one of those turn a finished turn back into a running one.
 */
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

    // Nothing late reached the wire, and the replay a viewer opening this session gets shows
    // the turn finished. A streaming replay here is what disables assistant-ui's composer.
    expect(published).toHaveLength(1);
    const replayed = publisher.replay("s1").frames;
    expect(replayed).toHaveLength(1);
    const frame = replayed[0];
    expect(frame?.kind === "message" && frame.message.streaming).toBe(false);
    expect(frame?.kind === "message" && frame.message.parts).toEqual([
      { text: "Hello there", type: "text" },
    ]);
  });

  /** A row's event as a host sends its own copy of it, without the words it keeps private. */
  const wordless = {
    role: "event",
    id: "row-1",
    origin: "Claude Code",
    timestamp: 50,
  } satisfies AgentStreamEvent;
  const worded = {
    ...wordless,
    origin: "Claude Code mcp_resource",
    content: "The public words.",
  } satisfies AgentStreamEvent;
  const shown = (frames: readonly LiveFrame[]): unknown[] =>
    frames.map((frame) =>
      frame.kind === "message" ? [frame.message.at, frame.message.parts] : []
    );

  test("takes the words an event of its row that went out without any lacked, at its place, once", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, wordless, false, undefined, { at: 70 });
    expect(publisher.record(SUBJECT, worded, false)).toBe(true);
    expect(publisher.record(SUBJECT, { ...worded, content: "Other words." }, false)).toBe(false);

    const words = [
      70,
      [
        { text: "Claude Code mcp_resource:", type: "text" },
        { text: "The public words.", type: "text" },
      ],
    ];
    expect(shown(published)).toEqual([[70, [{ text: "Claude Code:", type: "text" }]], words]);
    expect(shown(publisher.replay("s1").frames)).toEqual([words]);
  });

  test("takes the words a backfill brings for an event of its row that went out without any", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, wordless, false, undefined, { at: 70 });
    publisher.backfill(SUBJECT, [{ event: worded, position: { at: 70 } }]);

    expect(shown(published).at(-1)).toEqual([
      70,
      [
        { text: "Claude Code mcp_resource:", type: "text" },
        { text: "The public words.", type: "text" },
      ],
    ]);
  });

  test("is sent again by no backfill of a row a live frame already carried", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(SUBJECT, worded, false, undefined, { at: 70 });
    publisher.backfill(SUBJECT, [{ event: worded, position: { at: 70 } }]);

    expect(published).toHaveLength(1);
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
        session_id: next,
        unwatchedThrough: notice.seq,
        v: 1,
      });
    }
  );

  // A page held open while its session is relaunched with `--resume` keeps every frame the earlier
  // process sent, and keeps a later `settings` or `commands` frame only when its `seq` beats the one
  // already applied: the resumed process must number above everything the earlier one reached.
  test("numbers every frame of a later process above every frame of an earlier one, across resets", () => {
    const settings: AgentStreamSettingsState = {
      model: "openai/gpt-5-nano",
      models: ["openai/gpt-5-nano"],
      reported: true,
      thinking: { level: "medium", levels: ["minimal", "medium"] },
    };
    /** One process's life, its clock at `startAt`: a session, then the one `/new`, `/resume`, a
     *  fork or a tree navigation replaces it with; each the seq of every frame it published or
     *  replayed. */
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
    // A reset never moves the counter back.
    expect(Math.min(...earlier.after)).toBeGreaterThan(Math.max(...earlier.before));

    // The relaunch: a new process, its clock one millisecond on.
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
    // The host replaces a streaming message's content on every delta; this counts the reads a
    // delta costs. Building a frame per delta serialises the whole growing message each time,
    // which is quadratic in its size and was measured at 1.2 s of CPU for one 100 KB tool call.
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
    // Box-drawing and CJK text is three UTF-8 bytes per character, so a character budget lets
    // through a reply three times its measured size — past the server's 1 MiB max_payload,
    // which the publish then throws on, killing the control pump with it.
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

/** A user message as the host records one: a prompt's text part, stamped once. */
function user(timestamp: number, text: string) {
  return { content: [{ text, type: "text" }], role: "user", timestamp };
}

function dispatchIds(frames: readonly LiveFrame[]): (string | undefined)[] {
  return frames.map((frame) =>
    frame.kind === "message" ? frame.message.dispatchMessageId : undefined
  );
}

/**
 * A person's direct message from Dispatch becomes the session's own user turn, and the viewer
 * also shows Dispatch's stored copy of it. Which user message that is, only the caller knows
 * (`matchInjectedUserTurn`), so it passes the id with the record, and every frame of that message
 * carries it.
 */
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

  // Two Sends can be submitted in one host millisecond, so two tagged user messages can share a
  // timestamp. Each is its own message on the page, which keys messages by their id.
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

// A host's `streamId` keys a message across its live and persisted copies. An empty one names no
// message: two that carry it take the timestamp slot a message with no id takes, so the second
// does not replace the first.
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
    }
  );
});

// The provider/model that produced an assistant turn (LEGION-548), read off the host's own
// assistant message, so the live view's header and transcript can show it without guessing.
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

  // An empty string still satisfies `typeof x === "string"`, so the type check alone would
  // combine it into a malformed `/claude-opus-5` or `anthropic/`.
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

/** A reply Oh My Pi ended in an `error` stop, as its `message_end` hands it over (`AssistantMessage`,
 *  `packages/ai/src/types.ts:1570-1598` at the pinned tag). */
function failedReply(timestamp: number, ending: Record<string, unknown>, content: unknown[] = []) {
  return {
    content,
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    stopReason: "error",
    timestamp,
    ...ending,
  };
}

/** A watched publisher that reads a reply's failure as pi-envoy's does (`failedReplyEvent`). */
function failureHarness() {
  const published: LiveFrame[] = [];
  const publisher = new AgentStreamPublisher({
    failedReply: failedReplyEvent,
    now: () => 1_000,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as LiveFrame);
    },
  });
  publisher.noteViewer();
  return { published, publisher };
}

/** What a viewer that applied every live frame holds, in place order: each row's newest frame, and
 *  none from before the newest conversation-cleared fence. */
function heldRows(frames: readonly LiveFrame[]): LiveFrame[] {
  const rows = new Map<string, LiveFrame>();
  for (const frame of frames) {
    if (frame.kind === "conversation-cleared") rows.clear();
    else if (frame.kind === "message") rows.set(frame.message.id, frame);
    else if (frame.kind === "tool-result") rows.set(`t:${frame.result.toolCallId}`, frame);
  }
  return unstamped([...rows.values()]).sort(
    (left, right) =>
      (left.kind === "message" ? left.message.at : 0) -
      (right.kind === "message" ? right.message.at : 0)
  );
}

function replayedRows(publisher: AgentStreamPublisher): LiveFrame[] {
  return publisher
    .replay("s1")
    .frames.filter((frame) => frame.kind === "message" || frame.kind === "tool-result");
}

function rowsOf(frames: readonly LiveFrame[]) {
  return frames.flatMap((frame) =>
    frame.kind === "message"
      ? [
          {
            at: frame.message.at,
            id: frame.message.id,
            model: frame.message.model,
            parts: frame.message.parts,
            role: frame.message.role,
          },
        ]
      : []
  );
}

const HELD_CALL =
  "The route is cooling; no request goes to anthropic/claude-opus-5 until 2026-12-20T15:04:00.000Z (rate limited).";
const REFUSAL =
  "cyber_policy: This content was flagged for possible cybersecurity risk. If this seems wrong, try rephrasing your request.";

// Oh My Pi's terminal draws the turn-ending `Error: …` line under a failed reply
// (`tui/src/chat/assistant-message.ts:2159-2171`, the line at `:1731-1743`, at the pinned tag), and
// nothing else of a reply that failed before any word: the live view shows those words as an
// `Oh My Pi:` notice in the reply's place, and no empty row with a model line.
describe("a reply Oh My Pi ended in an error", () => {
  for (const [name, ending, words] of [
    ["held call", { errorMessage: HELD_CALL, heldByModelCallGuard: true }, `Error: ${HELD_CALL}`],
    ["provider refusal", { errorMessage: REFUSAL, errorStatus: 400 }, `Error: ${REFUSAL}`],
    [
      "rate limit",
      {
        errorDisplayMessage: "429 Too Many Requests (retry after 30s)",
        errorMessage: "429 Too Many Requests",
        errorStatus: 429,
      },
      "Error: 429 Too Many Requests (retry after 30s)",
    ],
  ] as const) {
    test(`a ${name} shows its words as an Oh My Pi notice in the reply's place, live and in a replay`, () => {
      const { published, publisher } = failureHarness();
      publisher.record(SUBJECT, failedReply(50, { ...ending }), true);
      publisher.record(SUBJECT, failedReply(50, { ...ending }), false);

      const held = heldRows(published);
      expect(rowsOf(held)).toEqual([
        { at: 50, id: "a50", model: undefined, parts: [], role: "assistant" },
        {
          at: 51,
          id: "e:omp:failed:a50",
          model: undefined,
          parts: [
            { text: "Oh My Pi:", type: "text" },
            { text: words, type: "text" },
          ],
          role: "user",
        },
      ]);
      expect(replayedRows(publisher)).toEqual(held);
    });
  }

  test("a reply that failed after words and a call keeps them, and its error follows them", () => {
    const { published, publisher } = failureHarness();
    const reply = failedReply(50, { errorMessage: "Provider stream ended: socket hang up" }, [
      { text: "Reading the file.", type: "text" },
      { arguments: { path: "a.ts" }, id: "call-1", name: "read", type: "toolCall" },
    ]);
    publisher.record(SUBJECT, reply, false);

    const held = heldRows(published);
    expect(rowsOf(held)).toEqual([
      {
        at: 50,
        id: "a50",
        model: "anthropic/claude-opus-5",
        parts: [
          { text: "Reading the file.", type: "text" },
          {
            argsText: '{\n  "path": "a.ts"\n}',
            toolCallId: "call-1",
            toolName: "read",
            type: "tool-call",
          },
        ],
        role: "assistant",
      },
      {
        at: 51,
        id: "e:omp:failed:a50",
        model: undefined,
        parts: [
          { text: "Oh My Pi:", type: "text" },
          { text: "Error: Provider stream ended: socket hang up", type: "text" },
        ],
        role: "user",
      },
    ]);
    expect(replayedRows(publisher)).toEqual(held);
  });

  // A person's interrupt and a silent abort draw no line (`resolveAssistantErrorPresentation`,
  // `tui/src/chat/transcript-render-helpers.ts:397-400`; `shouldRenderAbortReason`,
  // `tui/src/chat/messages.ts:103-109`); any other abort draws its reason, or `Operation aborted`
  // for one with none (`resolveAbortLabel`, `messages.ts:129-141`), with no `Error:` before it
  // (`assistant-message.ts:2156-2158`).
  test("an interrupt shows no notice, and another abort shows its reason", () => {
    const { published, publisher } = failureHarness();
    const aborted = (timestamp: number, ending: Record<string, unknown>, content: unknown[] = []) =>
      failedReply(timestamp, { stopReason: "aborted", ...ending }, content);
    publisher.record(
      SUBJECT,
      aborted(10, { errorMessage: "Interrupted by user" }, [{ text: "Hel", type: "text" }]),
      false
    );
    publisher.record(
      SUBJECT,
      aborted(20, { errorId: 0x0400_0000, errorMessage: "The operation was aborted" }),
      false
    );
    publisher.record(SUBJECT, aborted(30, { errorMessage: "__omp.silent_abort__" }), false);
    publisher.record(SUBJECT, aborted(40, { errorMessage: "Request was aborted" }), false);
    publisher.record(
      SUBJECT,
      aborted(50, { errorMessage: "Previous OMP process exited before completing the turn" }),
      false
    );

    const held = heldRows(published);
    expect(
      rowsOf(held).map(({ id, model, parts }) => [
        id,
        model,
        parts.map((part) => (part.type === "text" ? part.text : part.type)),
      ])
    ).toEqual([
      ["a10", "anthropic/claude-opus-5", ["Hel"]],
      ["a20", undefined, []],
      ["a30", undefined, []],
      ["a40", undefined, []],
      ["e:omp:failed:a40", undefined, ["Oh My Pi:", "Operation aborted"]],
      ["a50", undefined, []],
      [
        "e:omp:failed:a50",
        undefined,
        ["Oh My Pi:", "Previous OMP process exited before completing the turn"],
      ],
    ]);
    expect(replayedRows(publisher)).toEqual(held);
  });

  // A retry saga stamps each attempt it settled (`#markPendingRetryErrors`,
  // `session/turn-recovery.ts:1839-1898` at the pinned tag), and the terminal then draws a recovered
  // attempt as its note and a superseded one as nothing (`transcript-render-helpers.ts:389-396`,
  // `assistant-message.ts:2152-2154`), live at the saga's end (`event-controller.ts:3168-3179`).
  test("an attempt a retry recovered shows the retry's note under the same id, live and in a replay", () => {
    const { published, publisher } = failureHarness();
    const attempt = failedReply(50, { errorMessage: "429 Too Many Requests", errorStatus: 429 });
    publisher.record(SUBJECT, attempt, false);
    const recovered = {
      ...attempt,
      retryRecovery: {
        attempt: 1,
        kind: "auto-retry",
        note: "rate-limited;  retried",
        recoveredAt: "2026-12-20T15:04:00.000Z",
        recovery: "plain",
        status: "recovered",
      },
    };
    publisher.reviseEvent(SUBJECT, "omp:failed:a50", failedReplyEvent(recovered));

    const notices = published.flatMap((frame) =>
      frame.kind === "message" && frame.message.id === "e:omp:failed:a50" ? [frame] : []
    );
    expect(notices.map((frame) => frame.message.parts.at(-1))).toEqual([
      { text: "Error: 429 Too Many Requests", type: "text" },
      { text: "rate-limited; retried", type: "text" },
    ]);
    expect((notices[1]?.seq ?? 0) > (notices[0]?.seq ?? Infinity)).toBe(true);
    expect(rowsOf(heldRows(published)).at(-1)).toEqual({
      at: 51,
      id: "e:omp:failed:a50",
      model: undefined,
      parts: [
        { text: "Oh My Pi:", type: "text" },
        { text: "rate-limited; retried", type: "text" },
      ],
      role: "user",
    });
    expect(replayedRows(publisher)).toEqual(heldRows(published));

    const resumed = failureHarness();
    resumed.publisher.restore([recovered, failedReplyEvent(recovered)]);
    expect(rowsOf(replayedRows(resumed.publisher))).toEqual(rowsOf(heldRows(published)));
  });

  test("an attempt a later one superseded leaves the conversation, live and in a replay", () => {
    const { published, publisher } = failureHarness();
    const attempt = failedReply(50, { errorMessage: "529 Overloaded", errorStatus: 529 });
    publisher.record(SUBJECT, user(40, "Go on."), false);
    publisher.record(SUBJECT, attempt, false);
    publisher.record(SUBJECT, assistant(60, [{ text: "Done.", type: "text" }]), false);
    const superseded = {
      ...attempt,
      retryRecovery: {
        attempt: 1,
        kind: "auto-retry",
        note: "error; retried",
        recovery: "plain",
        status: "superseded",
      },
    };
    expect(failedReplyEvent(superseded)).toBeUndefined();
    publisher.reviseEvent(SUBJECT, "omp:failed:a50", undefined);

    const held = heldRows(published);
    expect(rowsOf(held).map(({ id }) => id)).toEqual(["u40", "a50", "a60"]);
    expect(replayedRows(publisher)).toEqual(held);
    // Every row the fence keeps goes out again above it, as a replay after it numbers them.
    const fence = published.findLast((frame) => frame.kind === "conversation-cleared");
    expect(held.every((frame) => frame.seq > (fence?.seq ?? Infinity))).toBe(true);
    // The viewer then reads a replay, which brings the cursor to the pages before the fence.
    const last = published.at(-1);
    expect(last?.kind).toBe("replay-needed");
    expect(published.every((frame) => frame.seq <= (last?.seq ?? 0))).toBe(true);

    const resumed = failureHarness();
    resumed.publisher.restore([
      user(40, "Go on."),
      superseded,
      assistant(60, [{ text: "Done.", type: "text" }]),
    ]);
    expect(rowsOf(replayedRows(resumed.publisher))).toEqual(rowsOf(held));
  });

  // Oh My Pi appends a reply as its `message_end` copy holds it, then can set the `AIError.Flag.Abort`
  // bit of its `errorId` on the object the entry holds (`session/turn-recovery.ts:2431` at the pinned
  // tag), which a reload never reads; a walk of the journal can reach the entry before the journal's
  // commit of it does.
  test("a reply the ring heard end reads its stop as that copy held it, in a walk that reaches it before the journal commits it", () => {
    const { publisher } = failureHarness();
    const appended = {
      content: [],
      errorMessage: "The operation was aborted",
      role: "assistant",
      stopReason: "aborted",
      timestamp: 50,
    };
    publisher.record(SUBJECT, structuredClone(appended), false);
    const entry = { ...structuredClone(appended), errorId: 0x0800_0000 };
    publisher.keepHeardStop(entry);
    expect(failedReplyEvent(entry)?.content).toBe("The operation was aborted");
  });
});

// A runtime can learn which subagents a notice is about after the notice went out: Claude Code's
// notice of a subagent's own subagent can be read before the rows that start that subagent.
test("a notice revised only to name its subagents goes out again under its id and place, live and in a replay", () => {
  const { published, publisher } = failureHarness();
  const notice = {
    content: 'Agent "grandchild-g" finished',
    id: "n1",
    origin: "Claude Code task notification",
    role: "event",
    timestamp: 70,
  } satisfies AgentStreamEvent;
  publisher.record(SUBJECT, user(60, "Go on."), false);
  publisher.record(SUBJECT, notice, false);
  publisher.record(SUBJECT, user(80, "And now?"), false);
  publisher.reviseEvent(SUBJECT, "n1", { ...notice, subagentIds: ["a1"] });

  const notices = published.flatMap((frame) =>
    frame.kind === "message" && frame.message.id === "e:n1" ? [frame] : []
  );
  expect(notices.map(({ message }) => message.subagentIds)).toEqual([undefined, ["a1"]]);
  expect(notices[1]?.message.at).toBe(notices[0]?.message.at);
  expect((notices[1]?.seq ?? 0) > (notices[0]?.seq ?? Infinity)).toBe(true);
  expect(replayedRows(publisher)).toEqual(heldRows(published));

  const sent = published.length;
  publisher.reviseEvent(SUBJECT, "n1", { ...notice, subagentIds: ["a1"] });
  expect(published).toHaveLength(sent);
});

/** The brief a session launcher has its claimer publish to the new agent's role. Its opening,
 *  up to the `;`, is what the red check greps the live view's stream for. */
const BRIEF = [
  "alice started you with the session launcher; this is their request:",
  "",
  "Work on the Dispatch issue ACME-1: https://dispatch.example/issues/ACME-1.",
].join("\n");

/** The card pi-envoy shows an Envoy envelope in (`renderInbound`), read as session `s1`. */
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

/** An `envoy-message` card as Oh My Pi hands it to `message_start` and `message_end`. */
function card(timestamp: number, content: unknown, details: object = {}, display = true) {
  return { content, customType: "envoy-message", details, display, role: "custom", timestamp };
}

/** The text of a message frame's parts, joined. */
function textOf(frame: LiveFrame | undefined): string | undefined {
  if (frame?.kind !== "message") return undefined;
  return frame.message.parts.map((part) => (part.type === "text" ? part.text : "")).join("");
}

// pi-envoy shows every Envoy message the session receives as an `envoy-message` card, and the
// terminal draws it; the live view drew none of them, so a session's first message, the brief a
// session launcher sends, was in the terminal and not on the page (dispatch://INFRA-5271, R1).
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
    // Both records of the card are one message, before the reply it started.
    const replayed = publisher.replay("s1").frames;
    expect(replayed.map((each) => (each.kind === "message" ? each.message.id : each.kind))).toEqual(
      ["c20:card-1", "a30"]
    );
    // What the red check reads off the live view's stream: the brief's opening.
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

  // The terminal's card shows the agent `renderInbound`'s warning that a body names a session
  // other than its sender; the person reading the live view reads it under the words too.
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

  // An empty `message` is no words: drawn as words, it would be a bubble with nothing under its
  // header, so the card is shown whole as one with no words is.
  test("shows a card whose message is empty whole and verbatim", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const empty = rendered({ payload: "", payload_summary: "Nothing here." });
    expect(empty).toContain('  message: ""');
    publisher.record(SUBJECT, card(10, empty), false);

    expect(textOf(published[0])).toBe(`Envoy message from agent:\n\n\`\`\`\n${empty}\n\`\`\``);
  });

  // The live view renders a message as Markdown, which reads a card's indented TOON as code
  // blocks and joins its lines, so a card that brings no words of a sender is fenced whole.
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
    // A fence longer than any run of backticks inside, so the card's own fence ends nothing.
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

  // A notice the plugin writes names neither a wake id nor an event, and two of them can be
  // stamped in one millisecond: each keeps a slot of its own, and each record of one keeps its own.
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

  // The pinned Oh My Pi hands `message_end` a copy of the message `message_start` was handed
  // (`cloneMessageNotification`, `extensibility/extensions/lifecycle-mirror.ts`), so nothing of
  // the host's object is the same across a card's two records but what the card says. Keyed by
  // the object, the one notice was two rows in the live view, and one in the terminal.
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

/** The Dispatch message every delivered card below brings. */
const DELIVERED_ID = "44444444-4444-4444-8444-444444444444";

/** The card pi-envoy shows a Dispatch message `body` to session `s1` in (`renderInbound`), written
 *  by `actor` on `issue` (none for a direct message); `bodyTruncated` says the event carried the
 *  body's first part alone. */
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

// A card that delivers a Dispatch message is published as Claude Code and Codex publish one: the
// heading that names who wrote the message as a part of its own, then the body, tagged with the
// message and naming its sender. The view checks the body part against its stored copy and draws
// that copy where the session took it, whoever wrote it.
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
  ])("names %s message by who wrote it", (_, actor, issue, sender) => {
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
  });

  // The layout is the one `formatAgentStreamDeliveredMessage` writes: a picture the card carries
  // before its text still goes after the body, so the body stays the second part.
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

  // The session could not read the body its event carried in part: the card still delivers the
  // message, with the part the server cut as its body and the note that says so as a part of its
  // own, so the view compares the body part alone with its own cut of the stored body.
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

  test("of a million characters is published within a second", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const long = `${"x".repeat(1_000_000)} the end`;
    const written = dispatchMessageCard(long, ARCHITECT);
    expect(written.length).toBeGreaterThan(1_000_000);
    const delivered = card(20, written, {
      dispatchMessageId: DELIVERED_ID,
      event_id: "dispatch-1",
    });

    const started = performance.now();
    publisher.record(SUBJECT, delivered, false);
    const elapsed = performance.now() - started;

    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.dispatchMessageId).toBe(DELIVERED_ID);
    const parts = frame?.kind === "message" ? frame.message.parts : [];
    expect(parts[0]).toEqual({ text: "Envoy message from Architect · CORE-1:", type: "text" });
    const text = parts[1]?.type === "text" ? parts[1].text : "";
    expect(text.startsWith("xxxxxxxx")).toBe(true);
    expect(text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
    expect(elapsed).toBeLessThan(1_000);
  });
});

// Claude Code and Codex hand a card that delivers a Dispatch message over as a user message that
// carries the message whole (`delivered`): the publisher writes the same frame Oh My Pi's card
// becomes, bounded by the frame's bytes rather than by a user part's cap, and reads nothing of the
// message's content for it.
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

  test("whose delivery it cannot read carries no tag, so a viewer never draws it as a person's own turn", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    publisher.record(
      SUBJECT,
      {
        content: [],
        delivered: { body: "Ship the", notes: [], sender: "" },
        role: "user",
        streamId: "u:row-2",
        tag: "row-2",
        timestamp: 30,
      },
      false,
      DELIVERED_ID
    );
    const frame = published[0];
    expect(frame?.kind === "message" && frame.message.dispatchMessageId).toBeUndefined();
    expect(frame?.kind === "message" && frame.message.sender).toBeUndefined();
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
  ] as const)("is a plain user message where the delivered message has %s", (_, delivered) => {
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
  });

  test("keeps a body past a user part's cap whole, and a million characters within a second", () => {
    const { published, publisher } = harness();
    publisher.noteViewer();
    const body = "y".repeat(AGENT_STREAM_LIMITS.partChars * 2);
    const long = `${"x".repeat(1_000_000)} the end`;
    const started = performance.now();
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
    expect(performance.now() - started).toBeLessThan(1_000);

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

// What the live view shows of an Envoy card, which Oh My Pi's publisher, Claude Code's and
// Codex's read alike: who sent it, the words of a sender with the card's notes, or the Dispatch
// message the card brings, with who wrote it, its body and the card's notes, each on its own.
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

  test("reads a card of a million characters within a second", () => {
    const long = `${"x".repeat(1_000_000)} the end`;
    const written = dispatchMessageCard(long, { id: "bob", kind: "user" });
    const started = performance.now();
    const read = agentStreamCard(written);
    expect(performance.now() - started).toBeLessThan(1_000);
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

/**
 * A process that takes up a session whose transcript already holds turns (a pod's restart, `omp
 * --continue`, a `/resume`) recorded none of them, and a viewer who opened the session was
 * replayed none of the turns its terminal still showed (dispatch://INFRA-5990). The caller fills
 * the ring from that transcript, each message as the host handed it to `message_end` when it ran.
 */
describe("a session this process takes up with turns already in its transcript", () => {
  /** One turn of a session, each message as its host hands it over once it has settled: a
   *  person's typed Send (its tag the Dispatch message), a reply with a tool call, the call's
   *  result, an Envoy card and the last reply. */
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

    // Each process numbers frames independently. The order within a replay is the same.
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

  // A long session's live context holds thousands of messages. Choosing the ones the ring keeps
  // reads the slot each takes, and no assistant message's body; the fill then reads the body of
  // each message its bound kept, once, to copy it. A replay reads the copies. (A card that names
  // no id is read for its slot too, kept or not: `keyFor`.)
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

  // The host keeps its own message objects and rewrites them in place: a prune pass blanks a stale
  // tool result's content (`blankToolResult` in Oh My Pi's `packages/agent/src/compaction/
  // pruning.ts`). The ring keeps what a restored message said when the session was taken up, as
  // it keeps what a live message said at its `message_end`.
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

  // The ring drops the slot first taken, and a later message of a slot it holds keeps that slot's
  // place: a turn recorded again is the slot the next turn past the bound drops, its newer text
  // with it. A fill that kept the newest messages by their last record would bring that turn back
  // and drop the one the ring still held.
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

  // A turn recorded twice inside the bound keeps its first place and its newest text, and the
  // ring a fill leaves drops the same slot as the running session's ring once later turns push it
  // past the bound: the fill takes each slot in the order the ring first took it.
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

    // Inside the bound: the row is the first turn's, in its place, with what it says last.
    const inside = resumed.publisher.replay("s1").frames.map(textOf);
    expect(inside).toHaveLength(historyMessages - 1);
    expect(inside.slice(0, 2)).toEqual(["turn 1 again", "turn 2"]);
    expect(inside).toEqual(ran.publisher.replay("s1").frames.map(textOf));

    // Past it: both rings drop the slot first taken, the first turn's.
    for (const message of later) {
      for (const { publisher } of [ran, resumed]) publisher.record(SUBJECT, message, false);
    }
    const live = ran.publisher.replay("s1").frames.map(textOf);
    expect(live.slice(0, 2)).toEqual(["turn 2", "turn 3"]);
    expect(resumed.publisher.replay("s1").frames.map(textOf)).toEqual(live);
  });

  // The ring a fill leaves is the running session's ring from then on, so a turn this process
  // recorded before the fill — the session's newest — must outlive the turns the fill brought
  // back. Filled behind them, it was the slot first taken, and the next turn past the bound
  // dropped it: the live view lost the newest turn and showed the oldest instead.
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
    // The process that takes the session up records the turn that ends under it, and the pass
    // fills the turns before it in.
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

  // The same turn, where the fill alone reaches the bound: the turn this process ran is past
  // every turn the transcript holds, and a fill that put it behind them dropped it as its last
  // message went in, leaving the view without the turn a person had just watched arrive.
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

  // A slot the ring already holds was taken by this process, after the ring was made, so the
  // fill leaves it behind every slot it brings back, whatever place the transcript gives that
  // slot. The turn this process recorded is the one a viewer is watching for, and the bound
  // drops a filled turn before it.
  test("leaves a slot the ring holds behind the slots the fill brings back", () => {
    const { historyMessages } = AGENT_STREAM_LIMITS;
    const transcript = Array.from({ length: historyMessages }, (_, index) =>
      assistant(index + 1, [{ text: `turn ${index + 1}`, type: "text" }])
    );
    const { publisher } = harness();
    // The first turn's slot, recorded again under this process before the pass fills the ring.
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
    // The bound dropped the oldest filled turn, the second, and kept both of this process's own.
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
  });
  publisher.attachHistory("s1", { read: () => undefined }, () => true);
  publisher.restore([after], undefined, () => [before, after]);
  publisher.noteViewer();
  const frame = publisher.replay("s1").frames[0];
  expect(frame?.kind === "message" && frame.message.at).toBe(101);
});

describe("a row's place in the conversation", () => {
  /** Each message and tool result frame's id and `at`, in the order the frames came. */
  const placed = (frames: readonly LiveFrame[]) =>
    frames.flatMap((frame) => {
      if (frame.kind === "message") return [[frame.message.id, frame.message.at] as const];
      if (frame.kind === "tool-result") {
        return [[`t:${frame.result.toolCallId}`, frame.result.at] as const];
      }
      return [];
    });

  /** A request, a reply that calls a tool, the tool's result and an event, all stamped in one
   *  millisecond, and where the conversation order stands each. */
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
    // `at` is the one position a frame carries.
    expect(JSON.stringify([...published, ...replayed])).not.toMatch(/"sortAt"|"order"/);

    const restarted = journalHarness().publisher;
    restarted.restore(journal);
    restarted.noteViewer();
    expect(placed(restarted.replay("s1").frames)).toEqual(expected);
  });

  /** Whether no two rows stand at one `at` on the wire: each row at the place its newest frame
   *  gives it, as a viewer keeps it. */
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
    // Handed over as it starts, before the journal holds it: it stands after the request.
    publisher.record(SUBJECT, draft, true);
    // The journal holds this row before the reply, which it writes as the reply ends: the row
    // takes its journal place, and the reply, which its commit will place after it, moves there
    // first, so the two never share a place on the wire.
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

  // A report the host never writes is in no page, so the rows the transcript holds keep the places
  // a page gives them, and the report stands within the millisecond before the place a row of its
  // time takes, where no such row stands.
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

  // A row with no time of its own is known by the place its slot names, so it is the same row
  // again only where it is read at that place.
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
    });
    const request = user(100, "A request.");
    publisher.attachHistory("s1", { read: () => undefined }, () => true);
    publisher.noteViewer();
    publisher.record(SUBJECT, request, false, undefined, "journal");
    // Handed over before the journal holds it while a viewer watches, so the viewer has its place.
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
    // The viewer holds the draft's first frame, so its move goes out under a newer `seq`.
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
      // Events behind the restored tail, each read taking `micros` µs.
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
    }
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
    // Handed over before its journal holds it, a millisecond after the turn of its millisecond.
    publisher.record(SUBJECT, send, false, "m-1");
    // Its commit places it there too, so the frame already published stands.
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
    // Drawn before the host has placed it, a millisecond after the rows the host placed.
    const prompt = { content: "A prompt.", role: "user", streamId: "u:prompt", timestamp: 50 };
    publisher.record(SUBJECT, prompt, false);
    // Placed once the host reads its row, after a row of the host's that the stream does not draw.
    publisher.reposition(SUBJECT, "m:u:prompt", { at: 53 });
    publisher.reposition(SUBJECT, "m:u:prompt", { at: 53 });
    // A row the host has not placed yet stands after the corrected place.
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
    // Nothing changes for a copy the ring does not hold, or a key that names itself.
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
    // A later snapshot of the step keeps the field; the replay holds no copy.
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
