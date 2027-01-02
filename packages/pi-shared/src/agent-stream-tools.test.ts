import { describe, expect, test } from "bun:test";
import { isDeepStrictEqual } from "node:util";
import type { TranscriptSources } from "@legion/contracts";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamFrame,
  type AgentStreamPlanEntry,
} from "@legion/contracts/agent-stream";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamToolCallView,
  type AgentStreamToolResultView,
  fitAgentStreamToolCallView,
  fitAgentStreamToolResultView,
} from "@legion/contracts/agent-stream-tools";
import { materializedHistory, older, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";
import { agentStreamFrameWithoutTools, historyCursor } from "./agent-stream-history";
import {
  type AgentStreamHostJob,
  type AgentStreamToolDescriber,
  type AgentStreamWorkEnd,
  agentStreamPlanUpdate,
  TOOL_STARTS_KEPT,
  WAITING_RESULTS_KEPT,
} from "./agent-stream-tools";

const SUBJECT = "agentstream.s1.frames";

function harness(describeTools?: AgentStreamToolDescriber) {
  const published: AgentStreamFrame[] = [];
  const due: { run: () => void; ms: number }[] = [];
  let clock = 1_000;
  const publisher = new AgentStreamPublisher({
    now: () => clock,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as AgentStreamFrame);
    },
    schedule: (run, ms) => {
      due.push({ ms, run });
    },
    transcriptSources: () => ({ kind: "none" }),
    ...(describeTools !== undefined && { describeTools }),
  });
  publisher.noteViewer();
  return {
    advance: (ms: number) => {
      clock += ms;
    },
    due,
    fire: () => {
      for (const { run } of due.splice(0)) run();
    },
    published,
    publisher,
  };
}

const call = {
  content: [{ arguments: { command: "ls" }, id: "call-1", name: "bash", type: "toolCall" }],
  role: "assistant",
  timestamp: 50,
};

function result(fields: Record<string, unknown> = {}) {
  return {
    content: [{ text: "a.ts", type: "text" }],
    details: { exitCode: 2 },
    isError: false,
    role: "toolResult",
    timestamp: 60,
    toolCallId: "call-1",
    toolName: "bash",
    ...fields,
  };
}

const execute: AgentStreamToolDescriber = {
  call: ({ name }) => ({
    kind: "execute",
    view: { command: name === "bash" ? "ls" : "?", kind: "execute" },
  }),
  result: ({ toolName }) => ({
    view: { exitCode: toolName === "bash" ? 2 : 0, kind: "execute" },
  }),
};

function toolCall(frames: readonly AgentStreamFrame[], index = 0) {
  const frame = frames.filter((each) => each.kind === "message")[index];
  return frame?.kind === "message" ? frame.message.parts[0] : undefined;
}

function toolResult(frames: readonly AgentStreamFrame[]) {
  const frame = frames.find((each) => each.kind === "tool-result");
  return frame?.kind === "tool-result" ? frame.result : undefined;
}

describe("a runtime's tool describer", () => {
  test("gives a call its kind and view, and a result its end, end time and view", () => {
    const { published, publisher } = harness(execute);
    publisher.record(SUBJECT, call, false);
    publisher.record(SUBJECT, result(), false);
    expect(toolCall(published)).toEqual({
      argsText: '{\n  "command": "ls"\n}',
      kind: "execute",
      title: "ls",
      toolCallId: "call-1",
      toolName: "bash",
      type: "tool-call",
      view: { command: "ls", kind: "execute" },
    });
    expect(toolResult(published)).toEqual({
      at: 60,
      endedAt: 60,
      isError: false,
      output: "a.ts",
      status: "completed",
      toolCallId: "call-1",
      toolName: "bash",
      view: { exitCode: 2, kind: "execute" },
    });
  });

  test("ends a result that is an error as failed unless the runtime names another end", () => {
    const { published, publisher } = harness({ ...execute, result: () => ({}) });
    publisher.record(SUBJECT, result({ isError: true }), false);
    expect(toolResult(published)?.status).toBe("failed");
    const stopped = harness({ ...execute, result: () => ({ status: "incomplete" }) });
    stopped.publisher.record(SUBJECT, result({ isError: true }), false);
    expect(toolResult(stopped.published)?.status).toBe("incomplete");
  });

  test("is not asked without one, so frames stay as they are today", () => {
    const { published, publisher } = harness();
    publisher.record(SUBJECT, call, false);
    publisher.record(SUBJECT, result(), false);
    expect(toolCall(published)).toEqual({
      argsText: '{\n  "command": "ls"\n}',
      title: "ls",
      toolCallId: "call-1",
      toolName: "bash",
      type: "tool-call",
    });
    expect(toolResult(published)).toEqual({
      at: 60,
      isError: false,
      output: "a.ts",
      toolCallId: "call-1",
      toolName: "bash",
    });
  });

  test("reads a result's details for each entry once, however often a replay asks", () => {
    for (const describer of [undefined, execute]) {
      let reads = 0;
      let asked = 0;
      const kept = result();
      const stored = {
        ...kept,
        get details() {
          reads += 1;
          return kept.details;
        },
      };
      const { publisher } = harness(
        describer === undefined
          ? undefined
          : {
              ...describer,
              result: (outcome) => {
                asked += 1;
                return describer.result({ ...outcome });
              },
            }
      );
      publisher.record(SUBJECT, call, false);
      publisher.record(SUBJECT, stored, false);
      const recorded = reads;
      publisher.replay("s1");
      publisher.replay("s1");
      expect({ asked, reads: reads - recorded }).toEqual({
        asked: describer === undefined ? 0 : 1,
        reads: 0,
      });
    }
  });

  test("loses only the field it got wrong, and a view of another kind than the call's", () => {
    const { published, publisher } = harness({
      call: () => ({
        kind: "read",
        status: "running" as never,
        view: { command: "ls", kind: "execute" },
      }),
      result: () => ({
        endedAt: "later" as never,
        status: "done" as never,
        view: { kind: "edit" } as never,
      }),
      started: () => Number.NaN,
    });
    publisher.record(SUBJECT, call, false);
    publisher.record(SUBJECT, result(), false);
    expect(toolCall(published)).toEqual({
      argsText: '{\n  "command": "ls"\n}',
      kind: "read",
      title: "ls",
      toolCallId: "call-1",
      toolName: "bash",
      type: "tool-call",
    });
    expect(toolResult(published)).toEqual({
      at: 60,
      endedAt: 60,
      isError: false,
      output: "a.ts",
      status: "completed",
      toolCallId: "call-1",
      toolName: "bash",
    });
  });

  test("that throws costs the call its fields, not its frame", () => {
    const { published, publisher } = harness({
      call: () => {
        throw new Error("broken describer");
      },
      result: () => {
        throw new Error("broken describer");
      },
    });
    publisher.record(SUBJECT, call, false);
    publisher.record(SUBJECT, result(), false);
    expect(toolCall(published)).toEqual({
      argsText: '{\n  "command": "ls"\n}',
      title: "ls",
      toolCallId: "call-1",
      toolName: "bash",
      type: "tool-call",
    });
    expect(toolResult(published)?.status).toBe("completed");
  });

  test("speaks in the replay a viewer asks for, as it did live", () => {
    const { publisher } = harness(execute);
    publisher.record(SUBJECT, call, false);
    publisher.record(SUBJECT, result(), false);
    const { frames } = publisher.replay("s1");
    expect(toolCall(frames)).toMatchObject({ kind: "execute" });
    expect(toolResult(frames)).toMatchObject({ status: "completed", view: { exitCode: 2 } });
  });
});

describe("a call a describer has described", () => {
  const two = {
    content: ["call-1", "call-2"].map((id) => ({
      arguments: { command: "ls" },
      id,
      name: "bash",
      type: "toolCall",
    })),
    role: "assistant",
    timestamp: 50,
  };

  function counting(starts: ReadonlyMap<string, number>) {
    const described: string[] = [];
    const describer: AgentStreamToolDescriber = {
      call: ({ id, name }) => {
        described.push(id);
        return { kind: "execute", view: { command: name, kind: "execute" } };
      },
      result: () => ({}),
      started: (toolCallId) => starts.get(toolCallId),
    };
    return { described, describer };
  }

  test("is described once for the live frame, each replay and each older page", async () => {
    const starts = new Map<string, number>();
    const { described, describer } = counting(starts);
    const { published, publisher } = harness(describer);
    const secret = new Uint8Array(32);
    publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
    publisher.record(SUBJECT, two, false);
    expect(described).toEqual(["call-1", "call-2"]);
    expect(toolCall(published)).toMatchObject({ view: { command: "bash" } });
    publisher.replay("s1");
    publisher.replay("s1");
    const page = async () => publisher.history("s1", historyCursor(secret, undefined));
    await page();
    await page();
    expect(described).toEqual(["call-1", "call-2"]);

    starts.set("call-1", 1_234);
    const { frames } = publisher.replay("s1");
    expect(toolCall(frames)).toMatchObject({ startedAt: 1_234, view: { command: "bash" } });
    expect(toolCall((await page())?.frames ?? [])).toMatchObject({ startedAt: 1_234 });
    expect(described).toEqual(["call-1", "call-2"]);
  });

  test("is described again as its message streams on, and once more when it settles", () => {
    const { described, describer } = counting(new Map());
    const { advance, publisher } = harness(describer);
    const streaming = () => ({ ...two, content: two.content.map((part) => ({ ...part })) });
    publisher.record(SUBJECT, streaming(), true);
    advance(AGENT_STREAM_LIMITS.snapshotIntervalMs);
    publisher.record(SUBJECT, streaming(), true);
    expect(described).toHaveLength(4);
    publisher.record(SUBJECT, streaming(), false);
    publisher.replay("s1");
    publisher.replay("s1");
    expect(described).toHaveLength(6);
  });
});

const BEFORE_TOOL_KINDS = {
  live: [
    '{"kind":"message","message":{"at":40,"id":"u40","parts":[{"text":"list files","type":"text"}],"role":"user","streaming":false},"seq":1000001,"v":1,"publishedAt":1000}',
    '{"kind":"message","message":{"at":50,"id":"a50","parts":[{"text":"Listing.","type":"text"},{"argsText":"{\\n  \\"command\\": \\"ls\\"\\n}","toolCallId":"call-1","toolName":"bash","type":"tool-call","title":"ls"}],"role":"assistant","streaming":false},"seq":1000002,"v":1,"publishedAt":1000}',
    '{"kind":"tool-result","result":{"at":60,"isError":true,"output":"a.ts","toolCallId":"call-1","toolName":"bash"},"seq":1000003,"v":1,"publishedAt":1000}',
  ],
  replay:
    '{"frames":[{"kind":"message","message":{"at":40,"id":"u40","parts":[{"text":"list files","type":"text"}],"role":"user","streaming":false},"seq":1000001,"v":1},{"kind":"message","message":{"at":50,"id":"a50","parts":[{"text":"Listing.","type":"text"},{"argsText":"{\\n  \\"command\\": \\"ls\\"\\n}","toolCallId":"call-1","toolName":"bash","type":"tool-call","title":"ls"}],"role":"assistant","streaming":false},"seq":1000002,"v":1},{"kind":"tool-result","result":{"at":60,"isError":true,"output":"a.ts","toolCallId":"call-1","toolName":"bash"},"seq":1000003,"v":1}],"session_id":"s1","v":1,"seq":1000003,"transcriptSources":{"kind":"none"}}',
};

test("without a describer, a publisher sends the bytes it sent before tool kinds, live and in a replay", () => {
  const payloads: string[] = [];
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => {
      payloads.push(payload);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.noteViewer();
  publisher.record(SUBJECT, { content: "list files", role: "user", timestamp: 40 }, false);
  publisher.record(
    SUBJECT,
    {
      content: [
        { text: "Listing.", type: "text" },
        { arguments: { command: "ls" }, id: "call-1", name: "bash", type: "toolCall" },
      ],
      role: "assistant",
      timestamp: 50,
    },
    false
  );
  publisher.toolStarted(SUBJECT, "call-1");
  publisher.record(SUBJECT, result({ isError: true }), false);
  expect(payloads).toEqual(BEFORE_TOOL_KINDS.live);
  expect(JSON.stringify(publisher.replay("s1"))).toBe(BEFORE_TOOL_KINDS.replay);
});

describe("a call the runtime says has started", () => {
  const three = {
    ...call,
    content: ["call-1", "call-2", "call-3"].map((id) => ({
      arguments: { command: "ls" },
      id,
      name: "bash",
      type: "toolCall",
    })),
  };

  test("is sent again once for all calls that started within a tick, each with its start and in_progress", () => {
    const { advance, due, fire, published, publisher } = harness(execute);
    publisher.record(SUBJECT, three, false);
    advance(250);
    publisher.toolStarted(SUBJECT, "call-1");
    advance(10);
    publisher.toolStarted(SUBJECT, "call-2");
    expect(published).toHaveLength(1);
    expect(due.map(({ ms }) => ms)).toEqual([AGENT_STREAM_LIMITS.snapshotIntervalMs]);
    fire();
    expect(published).toHaveLength(2);
    const parts = published[1]?.kind === "message" ? published[1].message.parts : [];
    expect(parts.map((part) => (part.type === "tool-call" ? part.startedAt : null))).toEqual([
      1_250,
      1_260,
      undefined,
    ]);
    expect(parts[0]).toMatchObject({ status: "in_progress" });
    expect(parts[2]).not.toHaveProperty("status");
    expect(published[1]?.seq).toBeGreaterThan(published[0]?.seq ?? 0);
    publisher.toolStarted(SUBJECT, "call-3");
    fire();
    expect(published).toHaveLength(3);
  });

  test("keeps its first start, and a call this publisher never saw sends nothing", () => {
    const { advance, due, fire, published, publisher } = harness(execute);
    publisher.record(SUBJECT, call, false);
    publisher.toolStarted(SUBJECT, "call-1");
    fire();
    advance(100);
    publisher.toolStarted(SUBJECT, "call-1");
    publisher.toolStarted(SUBJECT, "call-9");
    expect(due).toEqual([]);
    expect(published).toHaveLength(2);
    expect(toolCall(published, 1)).toMatchObject({ startedAt: 1_000 });
  });

  test("in a message that still streams is not sent again, and the next partial carries it", () => {
    const { advance, due, published, publisher } = harness(execute);
    publisher.record(SUBJECT, call, true);
    publisher.toolStarted(SUBJECT, "call-1");
    expect(due).toEqual([]);
    expect(published).toHaveLength(1);
    advance(AGENT_STREAM_LIMITS.snapshotIntervalMs);
    publisher.record(SUBJECT, call, true);
    expect(published).toHaveLength(2);
    expect(toolCall(published, 1)).toMatchObject({ startedAt: 1_000, status: "in_progress" });
  });

  test("replaces the message it sends again, so a replay holds each message once and nothing else changes", () => {
    const ids = Array.from({ length: 10 }, (_, index) => `call-${index}`);
    const ten = {
      ...call,
      content: ids.map((id) => ({
        arguments: { command: "ls" },
        id,
        name: "bash",
        type: "toolCall",
      })),
    };
    const replayed = (starts: readonly string[]) => {
      const { fire, publisher } = harness(execute);
      publisher.record(SUBJECT, { content: "go", role: "user", timestamp: 40 }, false);
      publisher.record(SUBJECT, ten, false);
      publisher.record(SUBJECT, result({ toolCallId: "call-0" }), false);
      for (const id of starts) publisher.toolStarted(SUBJECT, id);
      fire();
      return publisher.replay("s1").frames;
    };
    const strip = (frames: readonly AgentStreamFrame[]) =>
      JSON.parse(
        JSON.stringify(frames, (key, value) =>
          key === "seq" || key === "startedAt" || key === "status" ? undefined : value
        )
      );
    const started = replayed(ids);
    const quiet = replayed([]);
    expect(started).toHaveLength(quiet.length);
    expect(started.filter((frame) => frame.kind === "message")).toHaveLength(2);
    expect(strip(started)).toEqual(strip(quiet));
    const message = started.find(
      (frame) => frame.kind === "message" && frame.message.role === "assistant"
    );
    const parts = message?.kind === "message" ? message.message.parts : [];
    expect(
      parts.filter((part) => part.type === "tool-call" && part.startedAt === 1_000)
    ).toHaveLength(10);
  });

  test("is not sent again without a describer, so frames stay as they are today", () => {
    const { due, published, publisher } = harness();
    publisher.record(SUBJECT, call, false);
    publisher.toolStarted(SUBJECT, "call-1");
    expect(due).toEqual([]);
    expect(published).toHaveLength(1);
  });

  test("that ended before it is sent again carries its start and no longer reads as in progress", () => {
    const { fire, published, publisher } = harness(execute);
    publisher.record(SUBJECT, call, false);
    publisher.toolStarted(SUBJECT, "call-1");
    publisher.record(SUBJECT, result(), false);
    fire();
    const resent = published.filter((frame) => frame.kind === "message");
    expect(resent).toHaveLength(2);
    expect(toolCall(resent, 1)).toMatchObject({ startedAt: 1_000 });
    expect(toolCall(resent, 1)).not.toHaveProperty("status");
    expect(toolCall(publisher.replay("s1").frames)).not.toHaveProperty("status");
  });

  test("past the number of starts kept forgets the oldest start", () => {
    const ids = Array.from({ length: TOOL_STARTS_KEPT + 1 }, (_, index) => `call-${index}`);
    const many = {
      ...call,
      content: ids.map((id) => ({ arguments: {}, id, name: "bash", type: "toolCall" })),
    };
    const { fire, published, publisher } = harness(execute);
    publisher.record(SUBJECT, many, false);
    for (const id of ids) publisher.toolStarted(SUBJECT, id);
    fire();
    const resent = published.at(-1);
    const parts = resent?.kind === "message" ? resent.message.parts : [];
    expect(parts).toHaveLength(ids.length);
    expect(parts[0]).not.toHaveProperty("startedAt");
    expect(parts[1]).toMatchObject({ startedAt: 1_000, status: "in_progress" });
    expect(parts.at(-1)).toMatchObject({ startedAt: 1_000, status: "in_progress" });
  });

  test("whose send fails reports the failure and throws nothing", () => {
    const failures: unknown[][] = [];
    const due: (() => void)[] = [];
    let broken = false;
    const publisher = new AgentStreamPublisher({
      describeTools: execute,
      failed: (...failure) => {
        failures.push(failure);
      },
      now: () => 1_000,
      publish: () => {
        if (broken) throw new Error("bus down");
      },
      schedule: (run) => {
        due.push(run);
      },
      transcriptSources: () => ({ kind: "none" }),
    });
    publisher.noteViewer();
    publisher.record(SUBJECT, call, false);
    publisher.toolStarted(SUBJECT, "call-1");
    broken = true;
    for (const run of due.splice(0)) run();
    expect(failures).toEqual([[new Error("bus down"), "starts"]]);
  });

  test("whose message left the kept history before the tick sends nothing", () => {
    const sent = (later: number) => {
      const { fire, published, publisher } = harness(execute);
      publisher.record(SUBJECT, call, false);
      publisher.toolStarted(SUBJECT, "call-1");
      for (let index = 0; index < later; index += 1) {
        publisher.record(
          SUBJECT,
          { content: `m${index}`, role: "user", timestamp: 100 + index },
          false
        );
      }
      const before = published.length;
      fire();
      return published.length - before;
    };
    expect(sent(AGENT_STREAM_LIMITS.historyMessages - 1)).toBe(1);
    expect(sent(AGENT_STREAM_LIMITS.historyMessages)).toBe(0);
  });
});

describe("a call whose turn ended with no result", () => {
  type Step =
    | { readonly call: readonly string[]; readonly at: number }
    | { readonly result: string; readonly at: number }
    | { readonly started: string }
    | { readonly ended: number | "newest" };

  const called = (at: number, ids: readonly string[]) => ({
    content: ids.map((id) => ({
      arguments: { command: "ls" },
      id,
      name: "bash",
      type: "toolCall",
    })),
    role: "assistant",
    timestamp: at,
  });
  const statusesOf = (frames: readonly AgentStreamFrame[], id: string) =>
    frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) =>
            part.type === "tool-call" && part.toolCallId === id ? [part.status] : []
          )
        : []
    );
  const run = (steps: readonly Step[], describer: AgentStreamToolDescriber = execute) => {
    const { fire, published, publisher } = harness(describer);
    for (const step of steps) {
      if ("call" in step) publisher.record(SUBJECT, called(step.at, step.call), false);
      else if ("result" in step) {
        publisher.record(SUBJECT, result({ timestamp: step.at, toolCallId: step.result }), false);
      } else if ("started" in step) {
        publisher.toolStarted(SUBJECT, step.started);
        fire();
      } else if (step.ended === "newest") publisher.turnEnded(SUBJECT);
      else publisher.turnEnded(SUBJECT, step.ended);
    }
    return { published, replay: publisher.replay("s1").frames };
  };

  test.each([
    [
      "is sent again once as incomplete when its turn ends, and the replay keeps it incomplete",
      [{ at: 10, call: ["c1"] }, { started: "c1" }, { ended: "newest" }, { ended: "newest" }],
      [undefined, "in_progress", "incomplete"],
      "incomplete",
    ],
    [
      "that never started reads incomplete once the end reaches it",
      [{ at: 10, call: ["c1"] }, { ended: 10 }],
      [undefined, "incomplete"],
      "incomplete",
    ],
    [
      "runs on when the end stands before it, as a call of the turn that runs now",
      [{ at: 5, call: ["c0"] }, { ended: "newest" }, { at: 20, call: ["c1"] }, { started: "c1" }],
      [undefined, "in_progress"],
      "in_progress",
    ],
    [
      "keeps what its result says when the result came before the end",
      [{ at: 10, call: ["c1"] }, { started: "c1" }, { at: 11, result: "c1" }, { ended: "newest" }],
      [undefined, "in_progress"],
      undefined,
    ],
    [
      "is answered by a result that comes after the end",
      [{ at: 10, call: ["c1"] }, { ended: "newest" }, { at: 30, result: "c1" }],
      [undefined, "incomplete"],
      undefined,
    ],
    [
      "is not sent again by an end older than one that already reached it",
      [{ at: 10, call: ["c1"] }, { ended: 15 }, { ended: 5 }],
      [undefined, "incomplete"],
      "incomplete",
    ],
    [
      "read after an end that its place stands before goes out incomplete at once",
      [{ ended: 10 }, { at: 5, call: ["c1"] }],
      ["incomplete"],
      "incomplete",
    ],
  ] as const)("%s", (_name, steps, live, replay) => {
    const sent = run(steps);
    expect({
      live: statusesOf(sent.published, "c1"),
      replay: statusesOf(sent.replay, "c1"),
    }).toEqual({ live: [...live], replay: [replay] });
  });

  test("two calls side by side in the turn that runs keep running while an earlier turn's call ends", () => {
    const sent = run([
      { at: 5, call: ["c0"] },
      { ended: "newest" },
      { at: 20, call: ["c1", "c2"] },
      { started: "c1" },
      { started: "c2" },
      { at: 21, result: "c2" },
    ]);
    expect(statusesOf(sent.replay, "c0")).toEqual(["incomplete"]);
    expect(statusesOf(sent.replay, "c1")).toEqual(["in_progress"]);
    expect(statusesOf(sent.replay, "c2")).toEqual([undefined]);
  });

  test("keeps an end the runtime gave the call", () => {
    const failed = {
      ...execute,
      call: () => ({ kind: "execute" as const, status: "failed" as const }),
    };
    const sent = run([{ at: 10, call: ["c1"] }, { ended: "newest" }], failed);
    expect(statusesOf(sent.published, "c1").every((status) => status === "failed")).toBe(true);
    expect(statusesOf(sent.replay, "c1")).toEqual(["failed"]);
  });

  test("is not settled by an end from before the conversation was replaced", () => {
    const { published, publisher } = harness(execute);
    publisher.record(SUBJECT, called(10, ["c0"]), false);
    publisher.turnEnded(SUBJECT, 100);
    publisher.resetConversation();
    publisher.replaceConversation(SUBJECT);
    publisher.record(SUBJECT, called(10, ["c1"]), false);
    expect(statusesOf(published, "c1")).toEqual([undefined]);
    expect(statusesOf(publisher.replay("s1").frames, "c1")).toEqual([undefined]);
  });

  test("a page of earlier turns reads each call with no result incomplete, but one whose result stands in another page done", async () => {
    const filler = (from: number) =>
      Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 20 }, (_, index) => ({
        content: [{ text: `row ${from + index}`, type: "text" }],
        role: "assistant",
        timestamp: from + index,
      }));
    const transcript = [
      called(1, ["c1"]),
      called(2, ["c2"]),
      ...filler(3),
      result({ timestamp: 1_000, toolCallId: "c2" }),
      ...filler(1_001),
      called(2_000, ["c3"]),
    ];
    const stream = new AgentStreamPublisher({
      describeTools: execute,
      now: () => 5_000,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    stream.attachHistory(SESSION, { read: () => materializedHistory(transcript) });
    stream.restore(transcript);
    stream.noteViewer();
    stream.turnEnded(SUBJECT);
    const replay = stream.replay(SESSION);
    expect(statusesOf(replay.frames, "c3")).toEqual(["incomplete"]);
    const frames: AgentStreamFrame[] = [];
    for (let before = replay.earlier; typeof before === "string"; ) {
      const page = await older(stream, before);
      frames.push(...page.frames);
      before = page.earlier;
    }
    expect(statusesOf(frames, "c1")).toEqual(["incomplete"]);
    expect(statusesOf(frames, "c2")).toEqual([undefined]);
  });
});

describe("a call whose work runs on in the background", () => {
  type Step =
    | { readonly result: string; readonly at: number; readonly work: readonly string[] }
    | { readonly ended: AgentStreamWorkEnd }
    | { readonly listed: readonly AgentStreamHostJob[] }
    | { readonly settled: readonly AgentStreamHostJob[] }
    | { readonly clock: number }
    | { readonly over: true };

  const background: AgentStreamToolDescriber = {
    ...execute,
    work: ({ details }) => {
      const work = typeof details === "object" && details !== null && "work" in details;
      return work && Array.isArray(details.work) ? { work: details.work.map(String) } : {};
    },
  };
  const job = (id: string, startedAt: number, status: AgentStreamHostJob["status"]) => ({
    id,
    startedAt,
    status,
  });
  const run = (steps: readonly Step[], starts?: ReadonlyMap<string, number>) => {
    const { advance, published, publisher } = harness({
      ...background,
      started: (id) => starts?.get(id),
    });
    let clock = 1_000;
    for (const step of steps) {
      if ("result" in step) {
        publisher.record(
          SUBJECT,
          result({ details: { work: step.work }, timestamp: step.at, toolCallId: step.result }),
          false
        );
      } else if ("ended" in step) publisher.workEnded(SUBJECT, [step.ended]);
      else if ("listed" in step) publisher.hostJobs(SUBJECT, () => step.listed, true);
      else if ("settled" in step) publisher.hostJobs(SUBJECT, () => step.settled);
      else if ("clock" in step) {
        advance(step.clock - clock);
        clock = step.clock;
      } else publisher.endWork(SUBJECT);
    }
    const read = (frames: readonly AgentStreamFrame[]) => {
      const rows: Record<string, readonly string[]> = {};
      for (const frame of frames) {
        if (frame.kind !== "tool-result") continue;
        const { endedAt, status, toolCallId } = frame.result;
        rows[toolCallId] = [...(rows[toolCallId] ?? []), `${status}@${endedAt}`];
      }
      return rows;
    };
    return { live: read(published), replay: read(publisher.replay("s1").frames) };
  };
  const started = (id: string, work: readonly string[] = [`job-${id}`]) => ({
    at: 60,
    result: id,
    work,
  });
  const end = (
    id: string,
    at: number,
    status: AgentStreamWorkEnd["status"] = "completed",
    endedAt?: number
  ) => ({ ended: { at, id, status, ...(endedAt !== undefined && { endedAt }) } });
  const over = (at: number) => [{ clock: at }, { over: true }] as const;

  test.each([
    [
      "reads in progress while its job runs and ends when the job's end is recorded",
      [started("c1"), end("job-c1", 90)],
      { c1: ["in_progress@60", "completed@90"] },
      { c1: ["completed@90"] },
    ],
    [
      "runs on until every job of the call ends, and reads failed when one failed",
      [started("c1", ["a", "b"]), end("a", 70), end("b", 80, "failed")],
      { c1: ["in_progress@60", "failed@80"] },
      { c1: ["failed@80"] },
    ],
    [
      "is not ended by an end recorded before the call, which was another job with its id",
      [end("job-c1", 40), started("c1")],
      { c1: ["in_progress@60"] },
      { c1: ["in_progress@60"] },
    ],
    [
      "is judged by the host's list: running stays running, gone reads incomplete, ended gives its end, at the read when it has no time",
      [
        started("c1"),
        started("c2"),
        started("c3"),
        { listed: [job("job-c1", 55, "in_progress"), job("job-c3", 55, "failed")] },
      ],
      {
        c1: ["in_progress@60"],
        c2: ["in_progress@60", "incomplete@60"],
        c3: ["in_progress@60", "failed@1000"],
      },
      { c1: ["in_progress@60"], c2: ["incomplete@60"], c3: ["failed@1000"] },
    ],
    [
      "reads incomplete when the host runs a later job under its id",
      [started("c1"), { listed: [job("job-c1", 500, "in_progress")] }],
      { c1: ["in_progress@60", "incomplete@60"] },
      { c1: ["incomplete@60"] },
    ],
    [
      "made after the host's list is not judged by it",
      [{ listed: [] }, { at: 2_000, result: "c1", work: ["job-c1"] }],
      { c1: ["in_progress@2000"] },
      { c1: ["in_progress@2000"] },
    ],
    [
      "ends by an end recorded after the list while the host ran its job",
      [started("c1"), { listed: [job("job-c1", 55, "in_progress")] }, end("job-c1", 1_500)],
      { c1: ["in_progress@60", "completed@1500"] },
      { c1: ["completed@1500"] },
    ],
    [
      "stays incomplete when its id ends after a list that no longer held its job",
      [started("c1"), { listed: [] }, end("job-c1", 1_500)],
      { c1: ["in_progress@60", "incomplete@60"] },
      { c1: ["incomplete@60"] },
    ],
    [
      "keeps an end recorded before a list that no longer holds its job",
      [started("c1"), end("job-c1", 90), { listed: [] }],
      { c1: ["in_progress@60", "completed@90"] },
      { c1: ["completed@90"] },
    ],
    [
      "shows the end time the job's record gives, also when a record without one came first",
      [
        started("c1"),
        started("c2"),
        end("job-c1", 120, "completed", 85),
        end("job-c2", 90),
        end("job-c2", 130, "completed", 80),
      ],
      {
        c1: ["in_progress@60", "completed@85"],
        c2: ["in_progress@60", "completed@90", "completed@80"],
      },
      { c1: ["completed@85"], c2: ["completed@80"] },
    ],
    [
      "gives the host's end time to a job its list holds as ended",
      [started("c1"), { listed: [{ ...job("job-c1", 55, "failed"), endedAt: 75 }] }],
      { c1: ["in_progress@60", "failed@75"] },
      { c1: ["failed@75"] },
    ],
    [
      "counts a run length without a recorded end time from the call, never past its record",
      [
        started("c1"),
        started("c2"),
        { ended: { at: 200, id: "job-c1", status: "completed", took: 50 } },
        { ended: { at: 200, id: "job-c2", status: "completed", took: 500 } },
      ],
      { c1: ["in_progress@60", "completed@110"], c2: ["in_progress@60", "completed@200"] },
      { c1: ["completed@110"], c2: ["completed@200"] },
    ],
    [
      "keeps each call's end when its job's id runs again, and a late older record changes neither",
      [
        started("c1"),
        end("job-c1", 90),
        { at: 100, result: "c2", work: ["job-c1"] },
        end("job-c1", 150),
        end("job-c1", 95, "failed"),
      ],
      { c1: ["in_progress@60", "completed@90"], c2: ["in_progress@100", "completed@150"] },
      { c1: ["completed@90"], c2: ["completed@150"] },
    ],
    [
      "ends live as in a replay when an earlier end of its job is read after a later one",
      [started("c1"), end("job-c1", 100), end("job-c1", 80)],
      { c1: ["in_progress@60", "completed@100", "completed@80"] },
      { c1: ["completed@80"] },
    ],
    [
      "ends by the host's list a job that settled with no record, at its end time, or at the read when a cancelled job has none yet",
      [
        started("c1"),
        started("c2"),
        { settled: [{ ...job("job-c1", 55, "completed"), endedAt: 700 }] },
        { settled: [job("job-c2", 55, "incomplete")] },
      ],
      { c1: ["in_progress@60", "completed@700"], c2: ["in_progress@60", "incomplete@1000"] },
      { c1: ["completed@700"], c2: ["incomplete@1000"] },
    ],
    [
      "is not ended by the host's list while it runs its job or no longer holds it",
      [started("c1"), { settled: [job("job-c1", 55, "in_progress")] }, { settled: [] }],
      { c1: ["in_progress@60"] },
      { c1: ["in_progress@60"] },
    ],
    [
      "is not ended by the host's end of a later job under its id, which ends the later call",
      [
        started("c1"),
        { at: 100, result: "c2", work: ["job-c1"] },
        { settled: [{ ...job("job-c1", 80, "failed"), endedAt: 900 }] },
      ],
      { c1: ["in_progress@60"], c2: ["in_progress@100", "failed@900"] },
      { c1: ["in_progress@60"], c2: ["failed@900"] },
    ],
    [
      "reads incomplete from the session's end, and gives way live to a recorded end of its run that comes after it",
      [
        started("c1"),
        started("c2"),
        ...over(500),
        end("job-c1", 1_500),
        end("job-c2", 1_600, "failed", 400),
      ],
      {
        c1: ["in_progress@60", "incomplete@500", "completed@1500"],
        c2: ["in_progress@60", "incomplete@500", "failed@400"],
      },
      { c1: ["completed@1500"], c2: ["failed@400"] },
    ],
    [
      "keeps a recorded end that came before the session's end",
      [started("c1"), end("job-c1", 90), ...over(500)],
      { c1: ["in_progress@60", "completed@90"] },
      { c1: ["completed@90"] },
    ],
    [
      "keeps each run's end when its job's id runs again: neither a session's end nor a recorded end of one run ends the other",
      [
        started("c1"),
        ...over(500),
        { at: 700, result: "c2", work: ["job-c1"] },
        ...over(1_200),
        { ended: { at: 1_500, id: "job-c1", startedAt: 650, status: "completed" } },
      ],
      {
        c1: ["in_progress@60", "incomplete@500"],
        c2: ["in_progress@700", "incomplete@1200", "completed@1500"],
      },
      { c1: ["incomplete@500"], c2: ["completed@1500"] },
    ],
    [
      "takes the end the host's list gives after the session's end, also when the list is read on a restart",
      [
        started("c1"),
        started("c2"),
        ...over(500),
        { clock: 1_000 },
        { listed: [{ ...job("job-c1", 55, "completed"), endedAt: 800 }] },
        { settled: [{ ...job("job-c2", 55, "failed"), endedAt: 900 }] },
      ],
      {
        c1: ["in_progress@60", "incomplete@500", "completed@800"],
        c2: ["in_progress@60", "incomplete@500", "failed@900"],
      },
      { c1: ["completed@800"], c2: ["failed@900"] },
    ],
  ] as const)("%s", (_name, steps, live, replay) => {
    expect(run(steps)).toEqual({ live, replay });
  });

  test("each call ends with its own run of a job id that runs several times, whatever reports of the runs come, in any order", () => {
    let seed = 20_270_102;
    const below = (limit: number) => {
      seed = (seed * 48_271) % 2_147_483_647;
      return seed % limit;
    };
    const wrong: unknown[] = [];
    for (let scene = 0; scene < 2_000; scene += 1) {
      const known = below(4) > 0;
      const restarted = below(2) === 0;
      const starts = new Map<string, number>();
      const steps: Step[] = [];
      const jobs: AgentStreamHostJob[] = [];
      const expected: Record<string, string> = {};
      const runs = 1 + below(3);
      let now = 10;
      for (let index = 0; index < runs; index += 1) {
        const call = `c${index}`;
        const asked = now + below(5);
        const startedAt = asked + below(5);
        const at = startedAt + 1 + below(20);
        const endedAt = (known ? startedAt : at) + 1 + below(60);
        const told = Math.max(at, endedAt) + below(10);
        const status = (["completed", "failed", "incomplete"] as const)[below(3)] ?? "failed";
        now = told + 1;
        if (known) starts.set(call, asked);
        steps.push({ at, result: call, work: ["job"] });
        if (index === runs - 1 && below(3) === 0) {
          if (restarted && below(2) === 0) jobs.push(job("job", startedAt, "in_progress"));
          const gone = restarted && !jobs.some((listed) => listed.startedAt === startedAt);
          expected[call] = `${gone ? "incomplete" : "in_progress"}@${at}`;
          continue;
        }
        const took = endedAt - startedAt;
        const reports: readonly Step[] = [
          { ended: { at: told, endedAt, id: "job", status } },
          { ended: { at: told, id: "job", status, took } },
          { ended: { at: told, id: "job", status } },
          { ended: { at: endedAt, endedAt, id: "job", status } },
          { ended: { at: 1_000, endedAt, id: "job", startedAt, status } },
        ];
        const first = below(reports.length);
        const given = reports.filter((_, kind) => kind === first || below(3) === 0);
        steps.push(...given);
        if (restarted && below(2) === 0) jobs.push({ ...job("job", startedAt, status), endedAt });
        const exact =
          jobs.some((listed) => listed.startedAt === startedAt) ||
          given.some((step) => "ended" in step && step.ended.endedAt !== undefined);
        const counted = given.some((step) => "ended" in step && step.ended.took !== undefined);
        const shown = exact ? endedAt : counted ? Math.min(at + took, told) : told;
        expected[call] = `${status}@${shown}`;
      }
      if (restarted) steps.push({ listed: jobs });
      for (let left = steps.length - 1; left > 0; left -= 1) {
        const other = below(left + 1);
        const [one, two] = [steps[left], steps[other]];
        if (one !== undefined && two !== undefined) [steps[left], steps[other]] = [two, one];
      }
      const { live, replay } = run(steps, starts);
      const last = (rows: Readonly<Record<string, readonly string[]>>) =>
        Object.fromEntries(Object.entries(rows).map(([id, states]) => [id, states.at(-1)]));
      for (const shown of [last(live), last(replay)]) {
        if (!isDeepStrictEqual(shown, expected)) wrong.push({ expected, shown, steps });
      }
    }
    expect(wrong.slice(0, 2)).toEqual([]);
  });

  test("while more calls run than the ring holds, the oldest of them still ends live", () => {
    const steps = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) =>
      started(`c${index}`)
    );
    expect(run([...steps, end("job-c0", 300)]).live.c0).toEqual([
      "in_progress@60",
      "completed@300",
    ]);
  });

  test("when more calls wait than the publisher keeps, a call that ended leaves them before one that runs, which still ends live", () => {
    const more = WAITING_RESULTS_KEPT - 1;
    const steps = [
      started("c0"),
      started("c1"),
      end("job-c1", 70),
      ...Array.from({ length: more }, (_, index) => started(`c${index + 2}`)),
      end("job-c0", 300),
    ];
    expect(run(steps).live.c0).toEqual(["in_progress@60", "completed@300"]);
  });

  test("reads the host's list only while a call waits on its work", () => {
    const { publisher } = harness(background);
    let reads = 0;
    const read = () => {
      reads += 1;
      return [{ ...job("job-c1", 55, "completed"), endedAt: 700 }];
    };
    publisher.hostJobs(SUBJECT, read);
    publisher.record(
      SUBJECT,
      result({ details: { work: ["job-c1"] }, timestamp: 60, toolCallId: "c1" }),
      false
    );
    publisher.hostJobs(SUBJECT, read);
    publisher.hostJobs(SUBJECT, read);
    expect(reads).toBe(1);
  });
});

describe("a to-do update", () => {
  const entry = (content: string, status: AgentStreamPlanEntry["status"]) => ({ content, status });

  test("lists what changed: a new status, an added entry and a removed one", () => {
    expect(
      agentStreamPlanUpdate(
        [entry("Write", "in_progress"), entry("Test", "pending"), entry("Drop", "pending")],
        [entry("Write", "completed"), entry("Test", "pending"), entry("Ship", "pending")]
      )
    ).toEqual({
      changes: [
        { content: "Write", from: "in_progress", to: "completed" },
        { content: "Ship", to: "pending" },
        { content: "Drop", from: "pending" },
      ],
      kind: "plan",
      plan: {
        entries: [entry("Write", "completed"), entry("Test", "pending"), entry("Ship", "pending")],
      },
    });
  });

  test("with nothing changed carries the list alone", () => {
    expect(agentStreamPlanUpdate([entry("Write", "pending")], [entry("Write", "pending")])).toEqual(
      {
        kind: "plan",
        plan: { entries: [entry("Write", "pending")] },
      }
    );
  });

  test("keeps the capped number of entries and changes, and counts the rest", () => {
    const many = Array.from({ length: AGENT_STREAM_WORK_LIMITS.planEntries + 3 }, (_, index) =>
      entry(`Task ${index}`, "pending")
    );
    const update = agentStreamPlanUpdate([], many);
    expect(update.plan.entries).toHaveLength(AGENT_STREAM_WORK_LIMITS.planEntries);
    expect(update.plan.omitted).toBe(3);
    expect(update.changes).toHaveLength(AGENT_STREAM_WORK_LIMITS.planEntries);
    expect(update.changesOmitted).toBe(3);
  });
});

describe("a description at the byte budget", () => {
  const { questionChoices, tasks, viewBytes } = AGENT_STREAM_TOOL_LIMITS;
  const encoder = new TextEncoder();
  const bytesOf = (value: unknown) => encoder.encode(JSON.stringify(value)).length;
  const wide = (mark: string, units: number) => `${mark}${"界".repeat(units)}`;
  const choices = Array.from({ length: questionChoices }, (_, index) => wide(`c${index}`, 300));
  const asked = (index: number) => ({ choices, question: wide(`q${index}`, 300) });
  const views: Record<string, AgentStreamToolCallView> = {
    plan: {
      kind: "plan",
      plan: {
        entries: Array.from({ length: AGENT_STREAM_WORK_LIMITS.planEntries }, (_, index) => ({
          content: wide(`e${index}`, 150),
          status: "pending",
        })),
      },
    },
    question: { kind: "question", more: [asked(1), asked(2), asked(3)], question: asked(0) },
    subagent: {
      kind: "subagent",
      tasks: Array.from({ length: tasks }, (_, index) => ({ title: wide(`t${index}`, 300) })),
    },
  };
  const results: Record<string, AgentStreamToolResultView> = {
    edit: {
      diff: {
        files: ["a", "b", "c", "d"].map((mark) => ({
          hunks: [
            {
              lines: Array.from({ length: 100 }, (_, index) => ({
                kind: "added" as const,
                text: wide(`${mark}${index}`, 30),
              })),
              newStart: 1,
              oldStart: 1,
            },
          ],
          path: wide(mark, 100),
        })),
      },
      kind: "edit",
    },
    subagent: {
      children: Array.from({ length: tasks }, (_, index) => ({
        id: `child-${index}`,
        seq: 1 + index,
        state: "running" as const,
        title: wide(`t${index}`, 300),
      })),
      kind: "subagent",
    },
  };

  test.each(Object.keys(views))(
    "cuts a %s call's view in the live frame, a replay and an older page",
    async (kind) => {
      const view = views[kind];
      const { published, publisher } = harness({
        call: () => ({ kind: view?.kind, view }),
        result: () => ({}),
      });
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      publisher.record(SUBJECT, call, false);
      const live = toolCall(published);
      const sent = live?.type === "tool-call" ? live.view : undefined;
      expect(bytesOf(view)).toBeGreaterThan(viewBytes);
      expect(sent).toBeDefined();
      expect(bytesOf(sent)).toBeLessThanOrEqual(viewBytes);
      expect(sent).toEqual(fitAgentStreamToolCallView(view));
      expect(toolCall(publisher.replay("s1").frames)).toEqual(live);
      const page = await publisher.history("s1", historyCursor(secret, undefined));
      expect(toolCall(page?.frames ?? [])).toEqual(live);
    }
  );

  test.each(Object.keys(results))(
    "cuts a %s result's view in the live frame, a replay and an older page",
    async (kind) => {
      const view = results[kind];
      const { published, publisher } = harness({
        call: () => ({ kind: "execute" }),
        result: () => ({ view }),
      });
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      publisher.record(SUBJECT, call, false);
      publisher.record(SUBJECT, result(), false);
      const live = toolResult(published);
      expect(bytesOf(view)).toBeGreaterThan(viewBytes);
      expect(live?.view).toBeDefined();
      expect(bytesOf(live?.view)).toBeLessThanOrEqual(viewBytes);
      expect(live?.view).toEqual(fitAgentStreamToolResultView(view));
      const replayed = publisher.replay("s1").frames.find((frame) => frame.kind === "tool-result");
      expect(replayed?.kind === "tool-result" ? replayed.result : undefined).toEqual(live);
      const page = await publisher.history("s1", historyCursor(secret, undefined));
      const earlier = page?.frames.find((frame) => frame.kind === "tool-result");
      expect(earlier?.kind === "tool-result" ? earlier.result : undefined).toEqual(live);
    }
  );

  test("that cannot be fitted costs the call its view, never its kind or the call", () => {
    const { published, publisher } = harness({
      call: () => ({ kind: "execute", view: { command: "x".repeat(50_000), kind: "execute" } }),
      result: () => ({}),
    });
    publisher.record(SUBJECT, call, false);
    expect(toolCall(published)).toEqual({
      argsText: '{\n  "command": "ls"\n}',
      kind: "execute",
      title: "ls",
      toolCallId: "call-1",
      toolName: "bash",
      type: "tool-call",
    });
  });

  test("costs an older page's message no part that it keeps without a describer", async () => {
    const many = {
      content: Array.from({ length: 20 }, (_, index) => ({
        arguments: { command: "ls" },
        id: `call-${index}`,
        name: "bash",
        type: "toolCall",
      })),
      role: "assistant",
      timestamp: 50,
    };
    const page = async (describer?: AgentStreamToolDescriber) => {
      const { publisher } = harness(describer);
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      publisher.record(SUBJECT, many, false);
      publisher.toolStarted(SUBJECT, "call-0");
      return publisher.history("s1", historyCursor(secret, undefined));
    };
    const described = await page({
      call: () => ({ kind: "question", view: views["question"] }),
      result: () => ({}),
    });
    const plain = await page();
    const frame = described?.frames[0];
    expect(frame?.kind === "message" ? frame.message.parts : []).toHaveLength(many.content.length);
    expect(JSON.stringify(described?.frames)).toBe(JSON.stringify(plain?.frames));
  });

  test("cuts an older page's message too large without its descriptions as it does without a describer", async () => {
    const long = "x".repeat(3_500);
    const page = async (describer?: AgentStreamToolDescriber) => {
      const { publisher } = harness(describer);
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      publisher.record(
        SUBJECT,
        {
          content: Array.from({ length: 160 }, (_, index) => ({
            arguments: { command: long },
            id: `call-${index}`,
            name: "bash",
            type: "toolCall",
          })),
          role: "assistant",
          timestamp: 50,
        },
        false
      );
      return publisher.history("s1", historyCursor(secret, undefined));
    };
    const plain = await page();
    const frame = plain?.frames[0];
    const parts = frame?.kind === "message" ? frame.message.parts.length : 0;
    expect(parts).toBeGreaterThan(1);
    expect(parts).toBeLessThan(160);
    const described = await page({
      call: () => ({ kind: "execute", view: { command: long, kind: "execute" } }),
      result: () => ({}),
    });
    expect(JSON.stringify(described?.frames)).toBe(JSON.stringify(plain?.frames));
  });

  test("keeps an older page's result that only its description pushes past a frame's size", async () => {
    const page = async (length: number, describer?: AgentStreamToolDescriber) => {
      const { publisher } = harness(describer);
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      publisher.record(SUBJECT, call, false);
      publisher.record(SUBJECT, result({ toolCallId: `call-1${"d".repeat(length)}` }), false);
      const held = await publisher.history("s1", historyCursor(secret, undefined));
      return held?.frames.filter((frame) => frame.kind === "tool-result") ?? [];
    };
    const overhead = bytesOf((await page(0))[0]);
    const length = AGENT_STREAM_LIMITS.historyBytes - overhead - 12;
    const plain = await page(length);
    expect(plain).toHaveLength(1);
    expect(bytesOf(plain[0])).toBe(AGENT_STREAM_LIMITS.historyBytes - 12);
    expect(JSON.stringify(await page(length, execute))).toBe(JSON.stringify(plain));
    const smaller = await page(length - 200, execute);
    expect(smaller[0]?.kind === "tool-result" ? smaller[0].result.view : undefined).toBeDefined();
  });

  test("costs a frame without its descriptions none of its pictures", () => {
    const images = [{ bytes: 68, cursor: "c1", mimeType: "image/png" }];
    const described = {
      kind: "tool-result",
      result: {
        at: 60,
        status: "completed",
        endedAt: 60,
        view: { exitCode: 2, kind: "execute" },
        isError: false,
        output: "a.ts",
        toolCallId: "call-1",
        toolName: "bash",
        images,
        imagesOmitted: 1,
      },
      seq: 3,
      v: 1,
    } as const satisfies AgentStreamFrame;
    const plain = agentStreamFrameWithoutTools(described);
    expect(JSON.stringify(plain)).toBe(
      JSON.stringify({
        kind: "tool-result",
        result: {
          at: 60,
          isError: false,
          output: "a.ts",
          toolCallId: "call-1",
          toolName: "bash",
          images,
          imagesOmitted: 1,
        },
        seq: 3,
        v: 1,
      })
    );
  });

  test("holds the frames in a replay and an older page that it holds without a describer", async () => {
    const long = "x".repeat(1_950);
    const message = (index: number) => ({
      content: Array.from({ length: 30 }, (_, call) => ({
        arguments: { command: long, cwd: long },
        id: `call-${index}-${call}`,
        name: "bash",
        type: "toolCall",
      })),
      role: "assistant",
      timestamp: 50 + index,
    });
    const held = (frames: readonly AgentStreamFrame[] = []) => ({
      calls: frames
        .flatMap((frame) => (frame.kind === "message" ? frame.message.parts : []))
        .filter((part) => part.type === "tool-call").length,
      frames: frames.filter((frame) => frame.kind === "message").length,
    });
    const read = async (describer?: AgentStreamToolDescriber) => {
      const { publisher } = harness(describer);
      const secret = new Uint8Array(32);
      publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
      for (let index = 0; index < 4; index += 1) publisher.record(SUBJECT, message(index), false);
      const page = await publisher.history("s1", historyCursor(secret, undefined));
      return { page: held(page?.frames), replay: held(publisher.replay("s1").frames) };
    };
    const described = await read({
      call: () => ({ kind: "execute", view: { command: long, cwd: long, kind: "execute" } }),
      result: () => ({}),
    });
    expect(described.replay.frames).toBeGreaterThan(0);
    expect(described).toEqual(await read());
  });

  test("says which sessions the transcript comes from in a replay and an older page it cuts", async () => {
    const sources: TranscriptSources = { kind: "sessions", sessions: ["parent", "root"] };
    const long = "x".repeat(1_950);
    const publisher = new AgentStreamPublisher({
      describeTools: {
        call: () => ({ kind: "execute", view: { command: long, cwd: long, kind: "execute" } }),
        result: () => ({}),
      },
      now: () => 1_000,
      publish: () => undefined,
      transcriptSources: () => sources,
    });
    publisher.noteViewer();
    const secret = new Uint8Array(32);
    publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
    for (let index = 0; index < 8; index += 1) {
      publisher.record(
        SUBJECT,
        {
          content: Array.from({ length: 30 }, (_, call) => ({
            arguments: { command: long, cwd: long },
            id: `call-${index}-${call}`,
            name: "bash",
            type: "toolCall",
          })),
          role: "assistant",
          timestamp: 50 + index,
        },
        false
      );
    }
    const replay = publisher.replay("s1");
    const page = await publisher.history("s1", historyCursor(secret, undefined));
    expect(replay.earlier).toBeDefined();
    expect(page?.earlier).toBeDefined();
    expect([replay.transcriptSources, page?.transcriptSources]).toEqual([sources, sources]);
  });

  test("sends a live frame too large for the bus as the frame without the describer", () => {
    const live = (calls: number, describer?: AgentStreamToolDescriber) => {
      const { published, publisher } = harness(describer);
      publisher.record(
        SUBJECT,
        {
          content: Array.from({ length: calls }, (_, index) => ({
            arguments: { command: "ls" },
            id: `call-${index}`,
            name: "bash",
            type: "toolCall",
          })),
          role: "assistant",
          timestamp: 50,
        },
        false
      );
      return published;
    };
    const describer: AgentStreamToolDescriber = {
      call: () => ({ kind: "subagent", view: views["subagent"] }),
      result: () => ({}),
    };
    const many = live(40, describer);
    expect(bytesOf(many[0])).toBeLessThanOrEqual(AGENT_STREAM_LIMITS.historyBytes);
    expect(JSON.stringify(many)).toBe(JSON.stringify(live(40)));
    const few = live(2, describer);
    expect(bytesOf(few[0])).toBeGreaterThan(AGENT_STREAM_TOOL_LIMITS.viewBytes);
    expect(toolCall(few)).toMatchObject({ view: { kind: "subagent" } });
  });
});

describe("a call that started subagents", () => {
  const delegate: AgentStreamToolDescriber = {
    call: () => ({ kind: "subagent" }),
    result: () => ({}),
  };
  const task = {
    content: [{ arguments: { tasks: [] }, id: "task-1", name: "task", type: "toolCall" }],
    role: "assistant",
    timestamp: 50,
  };
  const done = {
    content: [{ text: "Started 2 subagents", type: "text" }],
    isError: false,
    role: "toolResult",
    timestamp: 60,
    toolCallId: "task-1",
    toolName: "task",
  };
  const reader = {
    activity: "grep parser",
    agent: "scout",
    id: "reader",
    startedAt: 55,
    state: "running" as const,
    title: "Read the parser",
    toolCallId: "task-1",
    toolCount: 1,
  };
  const writer = {
    id: "writer",
    state: "pending" as const,
    title: "Write the fix",
    toolCallId: "task-1",
  };
  const results = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame] : []));
  const viewOf = (frame: ReturnType<typeof results>[number] | undefined) => {
    const view = frame?.result.view;
    return view?.kind === "subagent"
      ? { ...view, children: view.children.map(({ seq: _, ...child }) => child) }
      : view;
  };

  test("names each child in its result in the order they started, with title, kind and state, and no live figures", () => {
    const { published, publisher } = harness(delegate);
    publisher.record(SUBJECT, task, false);
    publisher.setSubagents(SUBJECT, [reader, writer]);
    publisher.record(SUBJECT, done, false);
    expect(results(published).map(viewOf)).toEqual([
      {
        children: [
          { agent: "scout", id: "reader", state: "running", title: "Read the parser" },
          { id: "writer", state: "pending", title: "Write the fix" },
        ],
        kind: "subagent",
      },
    ]);
    const [frame] = published.filter((each) => each.kind === "subagents");
    expect(frame?.kind === "subagents" && frame.subagents.map((each) => each.toolCallId)).toEqual([
      "task-1",
      "task-1",
    ]);
  });

  test("sends the result again when a child's state, title or transcript cursor changes, and not for its activity or tool count", () => {
    const { published, publisher } = harness(delegate);
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    publisher.setSubagents(SUBJECT, [reader, writer]);
    publisher.setSubagents(SUBJECT, [
      { ...reader, activity: "read parser.ts", toolCount: 4 },
      writer,
    ]);
    const ended = { ...reader, endedAt: 70, state: "completed" as const };
    publisher.setSubagents(SUBJECT, [{ ...ended, transcriptCursor: "child.reader" }, writer]);
    publisher.setSubagents(SUBJECT, [
      { ...ended, transcriptCursor: "child.reader" },
      { ...writer, title: "Write the parser fix" },
    ]);
    const sent = results(published);
    expect(sent.map(viewOf)).toEqual([
      undefined,
      {
        children: [
          { agent: "scout", id: "reader", state: "running", title: "Read the parser" },
          { id: "writer", state: "pending", title: "Write the fix" },
        ],
        kind: "subagent",
      },
      {
        children: [
          {
            agent: "scout",
            id: "reader",
            state: "completed",
            title: "Read the parser",
            transcriptCursor: "child.reader",
          },
          { id: "writer", state: "pending", title: "Write the fix" },
        ],
        kind: "subagent",
      },
      {
        children: [
          {
            agent: "scout",
            id: "reader",
            state: "completed",
            title: "Read the parser",
            transcriptCursor: "child.reader",
          },
          { id: "writer", state: "pending", title: "Write the parser fix" },
        ],
        kind: "subagent",
      },
    ]);
    const seqs = sent.map(({ seq }) => seq);
    expect(seqs).toEqual(seqs.toSorted((left, right) => left - right));
    expect(new Set(seqs).size).toBe(seqs.length);
  });

  test("keeps a child that left the pinned list in its result, in a replay too", () => {
    const { published, publisher } = harness(delegate);
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    publisher.setSubagents(SUBJECT, [{ ...reader, state: "failed" }, writer]);
    const before = results(published).length;
    publisher.setSubagents(SUBJECT, []);
    expect(results(published)).toHaveLength(before);
    expect(results(publisher.replay("s1").frames).map(viewOf)).toEqual([
      {
        children: [
          { agent: "scout", id: "reader", state: "failed", title: "Read the parser" },
          { id: "writer", state: "pending", title: "Write the fix" },
        ],
        kind: "subagent",
      },
    ]);
  });

  test("says in an earlier page the state of the last list sent before the page was asked for, though the child left the list", async () => {
    const { publisher } = harness(delegate);
    const secret = new Uint8Array(32);
    publisher.attachHistory("s1", { read: () => undefined }, () => false, secret);
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    const asked = async () => {
      const page = await publisher.history("s1", historyCursor(secret, undefined));
      const view = viewOf(results(page?.frames ?? [])[0]);
      return view?.kind === "subagent" ? view.children.map(({ state }) => state) : [];
    };
    publisher.setSubagents(SUBJECT, [reader]);
    expect(await asked()).toEqual(["running"]);
    publisher.setSubagents(SUBJECT, [{ ...reader, state: "completed" }]);
    expect(await asked()).toEqual(["completed"]);
    publisher.setSubagents(SUBJECT, []);
    expect(await asked()).toEqual(["completed"]);
  });

  test("learns a child from a list the runtime holds back, and sends its call's result once when the next list goes out", () => {
    const { published, publisher } = harness(delegate);
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    publisher.noteSubagents([reader]);
    publisher.noteSubagents([{ ...reader, state: "completed" }]);
    publisher.noteSubagents([]);
    expect(published.filter(({ kind }) => kind === "subagents")).toEqual([]);
    expect(results(published)).toHaveLength(1);
    publisher.setSubagents(SUBJECT, []);
    expect(results(published).map(viewOf)).toEqual([
      undefined,
      {
        children: [{ agent: "scout", id: "reader", state: "completed", title: "Read the parser" }],
        kind: "subagent",
      },
    ]);
  });

  test("numbers each child with the frame count at which its state was last learned, so a list sent before that is older and one sent after it is newer", () => {
    const { published, publisher } = harness(delegate);
    const seqs = () => {
      const view = results(published).at(-1)?.result.view;
      return view?.kind === "subagent" ? view.children.map(({ seq }) => seq) : [];
    };
    const listSeq = () => published.findLast(({ kind }) => kind === "subagents")?.seq ?? 0;
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    publisher.setSubagents(SUBJECT, [reader, writer]);
    const [first = 0, second = 0] = seqs();
    expect(first).toBeLessThan(listSeq());
    expect(second).toBeLessThan(listSeq());

    publisher.noteSubagents([{ ...reader, state: "completed" }, writer]);
    publisher.record(SUBJECT, { ...done, content: [{ text: "Done", type: "text" }] }, false);
    const [ended = 0, unchanged = 0] = seqs();
    expect(ended).toBeGreaterThan(listSeq());
    expect(unchanged).toBe(second);

    publisher.setSubagents(SUBJECT, [{ ...reader, state: "completed", toolCount: 2 }, writer]);
    expect(listSeq()).toBeGreaterThan(ended);
    expect(seqs()).toEqual([ended, second]);
  });

  test("leaves a result as the runtime describes it when no child names its call, and forgets the children on reset", () => {
    const { published, publisher } = harness(delegate);
    publisher.record(SUBJECT, task, false);
    const { toolCallId: _, ...unnamed } = reader;
    publisher.setSubagents(SUBJECT, [unnamed]);
    publisher.record(SUBJECT, done, false);
    expect(results(published).map(viewOf)).toEqual([undefined]);

    publisher.setSubagents(SUBJECT, [reader]);
    publisher.reset();
    publisher.noteViewer();
    publisher.record(SUBJECT, task, false);
    publisher.record(SUBJECT, done, false);
    expect(results(published).at(-1)?.result.view).toBeUndefined();
  });

  test("remembers the children of the newest calls up to the tool start bound", () => {
    const { published, publisher } = harness(delegate);
    const named = (index: number) => ({ ...writer, id: `w-${index}`, toolCallId: `task-${index}` });
    publisher.setSubagents(
      SUBJECT,
      Array.from({ length: TOOL_STARTS_KEPT + 1 }, (_, index) => named(index))
    );
    for (const index of [0, TOOL_STARTS_KEPT]) {
      const id = `task-${index}`;
      publisher.record(
        SUBJECT,
        { ...task, content: [{ ...task.content[0], id }], timestamp: 50 + index },
        false
      );
      publisher.record(SUBJECT, { ...done, timestamp: 60 + index, toolCallId: id }, false);
    }
    expect(results(published).map(({ result }) => result.view?.kind)).toEqual([
      undefined,
      "subagent",
    ]);
  });

  test("names the first children of one call up to the list's bound in its result, and counts the rest", () => {
    const { published, publisher } = harness(delegate);
    const { tasks } = AGENT_STREAM_TOOL_LIMITS;
    const many = (count: number) =>
      Array.from({ length: count }, (_, index) => ({ ...writer, id: `w-${index}` }));
    const shown = () => {
      const view = results(published).at(-1)?.result.view;
      return view?.kind === "subagent"
        ? {
            ids: view.children.map(({ id }) => id),
            omitted: view.omitted,
            sent: results(published).length,
          }
        : view;
    };
    const first = many(tasks).map(({ id }) => id);
    publisher.record(SUBJECT, task, false);
    publisher.setSubagents(SUBJECT, many(tasks + 1));
    publisher.record(SUBJECT, done, false);
    expect(shown()).toEqual({ ids: first, omitted: 1, sent: 1 });

    publisher.setSubagents(SUBJECT, many(200));
    expect(shown()).toEqual({ ids: first, omitted: 200 - tasks, sent: 2 });

    const later = many(200).map((child, index) =>
      index === 100 ? { ...child, state: "completed" as const } : child
    );
    publisher.setSubagents(SUBJECT, later);
    expect(shown()).toEqual({ ids: first, omitted: 200 - tasks, sent: 2 });

    publisher.setSubagents(SUBJECT, [{ ...writer, id: "w-0", state: "completed" as const }]);
    const view = viewOf(results(published).at(-1));
    expect(view?.kind === "subagent" && view.children[0]).toEqual({
      id: "w-0",
      state: "completed",
      title: "Write the fix",
    });
    expect(shown()).toEqual({ ids: first, omitted: 200 - tasks, sent: 3 });
  });
});
