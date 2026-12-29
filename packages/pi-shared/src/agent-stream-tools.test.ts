import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamFrame,
  type AgentStreamPlanEntry,
} from "@legion/contracts/agent-stream";
import { AgentStreamPublisher } from "./agent-stream";
import {
  type AgentStreamToolDescriber,
  agentStreamPlanUpdate,
  TOOL_STARTS_KEPT,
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

  test("reads a result's details once for each entry however often a replay asks, and never without one", () => {
    for (const describer of [undefined, execute]) {
      let reads = 0;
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
          : { ...describer, result: (outcome) => describer.result({ ...outcome }) }
      );
      publisher.record(SUBJECT, call, false);
      publisher.record(SUBJECT, stored, false);
      publisher.replay("s1");
      publisher.replay("s1");
      expect(reads).toBe(describer === undefined ? 0 : 1);
    }
  });

  test("loses only the field it got wrong, and a view of another kind than the call's", () => {
    const { published, publisher } = harness({
      call: () => ({
        kind: "read",
        status: "running" as never,
        startedAt: Number.NaN,
        view: { command: "ls", kind: "execute" },
      }),
      result: () => ({
        endedAt: "later" as never,
        status: "done" as never,
        view: { kind: "edit" } as never,
      }),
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

const BEFORE_TOOL_KINDS = {
  live: [
    '{"kind":"message","message":{"at":40,"id":"u40","parts":[{"text":"list files","type":"text"}],"role":"user","streaming":false},"seq":1000001,"v":1,"publishedAt":1000}',
    '{"kind":"message","message":{"at":50,"id":"a50","parts":[{"text":"Listing.","type":"text"},{"argsText":"{\\n  \\"command\\": \\"ls\\"\\n}","toolCallId":"call-1","toolName":"bash","type":"tool-call","title":"ls"}],"role":"assistant","streaming":false},"seq":1000002,"v":1,"publishedAt":1000}',
    '{"kind":"tool-result","result":{"at":60,"isError":true,"output":"a.ts","toolCallId":"call-1","toolName":"bash"},"seq":1000003,"v":1,"publishedAt":1000}',
  ],
  replay:
    '{"frames":[{"kind":"message","message":{"at":40,"id":"u40","parts":[{"text":"list files","type":"text"}],"role":"user","streaming":false},"seq":1000001,"v":1},{"kind":"message","message":{"at":50,"id":"a50","parts":[{"text":"Listing.","type":"text"},{"argsText":"{\\n  \\"command\\": \\"ls\\"\\n}","toolCallId":"call-1","toolName":"bash","type":"tool-call","title":"ls"}],"role":"assistant","streaming":false},"seq":1000002,"v":1},{"kind":"tool-result","result":{"at":60,"isError":true,"output":"a.ts","toolCallId":"call-1","toolName":"bash"},"seq":1000003,"v":1}],"session_id":"s1","v":1}',
};

test("without a describer, a publisher sends the bytes it sent before tool kinds, live and in a replay", () => {
  const payloads: string[] = [];
  const publisher = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => {
      payloads.push(payload);
    },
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
