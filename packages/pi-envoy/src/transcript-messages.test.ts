import { expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { until } from "@legion/test-fixtures/wait";
import {
  DISPATCH_FIRST_ENTRY,
  journalMessageFingerprint,
  keptBranchProjection,
  nativeUserTurn,
  RUNTIME_CONTEXT_ENTRY,
  transcriptMessage,
  transcriptMessageStream,
  transcriptMessages,
} from "./transcript-messages";

type Projected = { readonly origin?: unknown; readonly content?: unknown } | undefined;

const GENERIC = "Oh My Pi plug-in or hook context";

// If this test fails because it is brittle, delete it.
test("a message another agent sends over IRC names that agent and carries its words", () => {
  const words = "Use a dedicated Chromium context and report the timings.";
  const projected = transcriptMessage({
    attribution: "agent",
    content: `<irc>\nIncoming IRC message from agent \`MeasureBrowser\`:\n\n${words}\n</irc>`,
    customType: "irc:incoming",
    details: { from: "MeasureBrowser", id: "irc-1", message: words },
    display: true,
    id: "9b273587",
    parentId: "5e1f0a21",
    timestamp: "2026-12-03T04:39:56.158Z",
    type: "custom_message",
  }) as Projected;

  expect(projected).toBeDefined();
  expect(projected?.origin).not.toBe(GENERIC);
  expect(String(projected?.origin)).toContain("MeasureBrowser");
  expect(JSON.stringify(projected?.content ?? null)).toContain(words);
});

test("a reminder the Oh My Pi runtime writes is not attributed to a plug-in or hook", () => {
  const projected = transcriptMessage({
    id: "4eda77eb",
    message: {
      attribution: "agent",
      content:
        "<system-reminder>\nEval runtime state is host-retained, not reconstructed from transcript text.\n</system-reminder>",
      customType: "eval-state-context",
      display: false,
      role: "custom",
      timestamp: 1796356032893,
    },
    parentId: "52126bf7",
    timestamp: "2026-12-04T03:47:12.893Z",
    type: "message",
  }) as Projected;

  expect(projected).toBeDefined();
  expect(projected?.origin).toBe("Oh My Pi eval state context");
});

for (const [customType, origin] of [
  ["model-fallback-notice", "Oh My Pi turn recovery"],
  ["memory-recall", "Oh My Pi memory"],
  ["todo-error-reminder", "Oh My Pi todo error reminder"],
  ["legion-cyber-policy-retry", "Legion cyber policy retry"],
] as const) {
  // If this test fails because it is brittle, delete it.
  test(`a ${customType} row names its known sender, not a plug-in or hook`, () => {
    const projected = transcriptMessage({
      content: `Fixture words for ${customType}.`,
      customType,
      display: false,
      id: "6a1f0c2e",
      parentId: "5e1f0a21",
      timestamp: "2026-12-04T07:30:00.000Z",
      type: "custom_message",
    }) as Projected;

    expect(projected).toBeDefined();
    expect(projected?.origin).toBe(origin);
    expect(JSON.stringify(projected?.content ?? null)).toContain(
      `Fixture words for ${customType}.`
    );
  });
}

test("native async results carry recorded jobs and their original words to the stream", async () => {
  const timestamp = "2026-12-04T07:30:00.000Z";
  const at = Date.parse(timestamp);
  const prefix = `printf '%s' '${"x".repeat(420)}`;
  const firstCommand = `${prefix} first'; printf ready`;
  const secondCommand = `${prefix} second'; exit 7`;
  const unrelatedCommand = `${prefix} unrelated'; exit 8`;
  const label = `${prefix.slice(0, 117)}...`;
  const clipped = (command: string) => `${command.slice(0, 200)}…${command.slice(-200)}`;
  const content = [
    "<system-notice>",
    "2 background jobs have completed. Resume your work using the results below.",
    "",
    `── Job bg_9 (${clipped(firstCommand)}) ──`,
    "ready",
    `── Job bg_10 (${clipped(secondCommand)}) ──`,
    "Command exited with code 7",
    "</system-notice>",
  ].join("\n");
  const native = {
    attribution: "agent",
    content,
    customType: "async-result",
    details: {
      jobs: [
        { durationMs: 8_700, jobId: "bg_9", label, status: "completed", type: "bash" },
        { jobId: "bg_10", label, status: "failed", type: "bash" },
      ],
      meta: { source: { type: "report", value: "background job delivery" } },
    },
    display: true,
    id: "native",
    timestamp,
    type: "custom_message",
  };
  const noDetails = { ...native, details: undefined, id: "no-details" };
  const calls = {
    id: "launch",
    message: {
      content: [firstCommand, secondCommand, unrelatedCommand].map((command, index) => ({
        arguments: { async: true, command },
        id: `call-${index + 1}`,
        name: "bash",
        type: "toolCall",
      })),
      role: "assistant",
      timestamp: at - 10_000,
    },
    type: "message",
  };
  const starts = [
    ["bg_10", "call-2"],
    ["bg_9", "call-1"],
    ["bg_other", "call-3"],
  ].map(([jobId, toolCallId], index) => ({
    id: `start-${jobId}`,
    message: {
      content: [{ text: `Background job ${jobId} started.`, type: "text" }],
      details: { async: { jobId, state: "running", type: "bash" } },
      role: "toolResult",
      timestamp: at - 9_000 + index,
      toolCallId,
      toolName: "bash",
    },
    type: "message",
  }));
  for (const [id, state, type, toolName] of [
    ["bash-already-done", "completed", "bash", "bash"],
    ["other-tool", "running", "bash", "python"],
    ["other-job", "running", "task", "bash"],
  ]) {
    starts.push({
      id,
      message: {
        content: [{ text: "ordinary result", type: "text" }],
        details: { async: { jobId: id, state, type } },
        role: "toolResult",
        timestamp: at - 1_000,
        toolCallId: id,
        toolName,
      },
      type: "message",
    });
  }
  const pasted = {
    id: "pasted",
    message: { content, role: "user", timestamp: Date.parse(timestamp) + 2 },
    type: "message",
  };
  const subject = "agentstream.s1.frames";
  const published: AgentStreamFrame[] = [];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => Date.parse(timestamp) + 3,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
  });
  publisher.noteViewer();
  const launch = [calls, ...starts];
  const branch = [...launch, native, noDetails, pasted];
  const projection = keptBranchProjection(() => undefined);
  for (const message of projection.messages(branch, 0, () => undefined)) {
    publisher.record(subject, message, false, undefined, "journal");
  }

  const expected = [
    expect.objectContaining({
      kind: "message",
      message: expect.objectContaining({
        backgroundJobs: [
          {
            durationMs: 8_700,
            jobId: "bg_9",
            status: "completed",
            toolName: "bash",
          },
          { jobId: "bg_10", status: "failed", toolName: "bash" },
        ],
        id: "e:omp:native",
        parts: [
          { text: "Oh My Pi background result:", type: "text" },
          { text: content, type: "text" },
        ],
      }),
    }),
    expect.objectContaining({
      kind: "message",
      message: expect.objectContaining({ backgroundJobs: [], id: "e:omp:no-details" }),
    }),
    expect.objectContaining({
      kind: "message",
      message: expect.objectContaining({
        id: `u${at + 2}`,
        parts: [{ text: content, type: "text" }],
        role: "user",
      }),
    }),
  ];
  const messages = (frames: readonly AgentStreamFrame[]) =>
    frames.filter((frame) => frame.kind === "message" && frame.message.id !== `a${at - 10_000}`);
  const backgroundStarts = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => {
      if (frame.kind !== "tool-result") return [];
      const { backgroundJobId, toolCallId } = frame.result;
      return backgroundJobId === undefined ? [] : [[toolCallId, backgroundJobId]];
    });
  const expectedStarts = [
    ["call-2", "bg_10"],
    ["call-1", "bg_9"],
    ["call-3", "bg_other"],
  ];
  expect(backgroundStarts(published)).toEqual(expectedStarts);
  expect(messages(published)).toEqual(expected);
  const pastedFrame = messages(published).at(-1);
  expect(pastedFrame?.kind === "message" && pastedFrame.message).not.toHaveProperty(
    "backgroundJobs"
  );
  const replayed = publisher.replay("s1").frames;
  expect(messages(replayed)).toEqual(expected);
  expect(backgroundStarts(replayed)).toEqual(expectedStarts);

  for (const retainResult of [true, false]) {
    const restored = new AgentStreamPublisher({
      journalOrder: true,
      now: () => at + 3,
      publish: () => undefined,
    });
    const recent = retainResult ? [native, noDetails, pasted] : [pasted];
    const whole = keptBranchProjection(() => undefined);
    restored.attachHistory(
      "s1",
      {
        read: () => ({
          messages: whole.messages(branch, 0, () => undefined),
          withMessageBodies: (use) => use(async (message) => message),
        }),
      },
      () => true
    );
    restored.restore(transcriptMessages(branch, recent).messages, undefined, () =>
      whole.read(branch, 0, () => undefined)
    );
    restored.noteViewer();
    await until("the whole journal to arm replay", () => restored.watched);
    const replay = restored.replay("s1");
    expect(replay.frames).toEqual(retainResult ? expected : [expected[2]]);
    expect(backgroundStarts(replay.frames)).toEqual([]);
    if (typeof replay.earlier !== "string") throw new Error("Expected a page of earlier turns");
    const earlier = await restored.history("s1", replay.earlier);
    if (earlier === undefined) throw new Error("Expected earlier transcript frames");
    expect(backgroundStarts(earlier.frames)).toEqual(expectedStarts);
    if (!retainResult) expect(earlier.frames).toContainEqual(expected[0]);
  }
});

test("a user turn the transcript holds with no time reaches the live view a millisecond after the row before it", () => {
  const daemonTurn = { content: "Go on.", role: "user" };
  const branch = [
    {
      id: "e1",
      message: { content: "A request.", role: "user", timestamp: 100 },
      parentId: null,
      type: "message",
    },
    { id: "e2", message: daemonTurn, parentId: "e1", type: "message" },
    { id: "e3", message: { content: "And then.", role: "user" }, parentId: "e2", type: "message" },
  ];
  expect(nativeUserTurn(daemonTurn)).toBe(true);
  const { messages } = transcriptMessages(branch, branch, (entry) =>
    entry === branch[1] ? "legion-daemon" : undefined
  );
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  publisher.restore(messages);
  publisher.noteViewer();

  const shown = publisher
    .replay("s1")
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));
  expect(shown.map(({ at, id }) => [id, at])).toEqual([
    ["u100", 100],
    ["e:omp:e2", 101],
    ["u102", 102],
  ]);
  expect(JSON.stringify(shown[1]?.parts)).toContain("Legion daemon");
});

test("a branch projected a message at a time reads an entry's message only once its reader reaches it, and gives what the one-call projection gives", () => {
  let reads = 0;
  const branch = Array.from({ length: 50 }, (_, index) => {
    const message = {
      content: [{ text: `Reply ${index}.`, type: "text" }],
      role: "assistant",
      timestamp: 100 + index,
    };
    return Object.defineProperty(
      { id: `e${index}`, parentId: index === 0 ? null : `e${index - 1}`, type: "message" },
      "message",
      {
        enumerable: true,
        get() {
          reads += 1;
          return message;
        },
      }
    );
  });
  const stream = transcriptMessageStream(branch, branch);
  const shown: unknown[] = [];
  let step = stream.next();
  const readsForTheFirst = reads;
  while (step.done !== true) {
    shown.push(step.value);
    step = stream.next();
  }
  expect(readsForTheFirst * branch.length).toBe(reads);
  expect(step.value).toEqual({ hasDispatchFirst: false, placedByWholeBranch: false });
  expect(shown).toEqual(transcriptMessages(branch, branch).messages);
});

function reply(at: number, reads = new Map<number, number>()): Record<string, unknown> {
  const message = {
    content: [{ text: `Reply ${at}.`, type: "text" }],
    model: "a-model",
    provider: "a-provider",
    responseId: `response-${at}`,
    role: "assistant",
    stopReason: "stop",
    timestamp: at,
  };
  return Object.defineProperty({ id: `e${at}`, type: "message" }, "message", {
    enumerable: true,
    get() {
      reads.set(at, (reads.get(at) ?? 0) + 1);
      return message;
    },
  });
}

const shown = (messages: Iterable<unknown>) =>
  [...messages].map((message) => {
    const { id, timestamp } = message as { readonly id?: string; readonly timestamp?: number };
    return id ?? timestamp;
  });

const noOrigin = () => undefined;

test("while a branch grows at its tip, each read of its kept projection hands the same array, grown by the projection of the entries it gained alone", () => {
  const reads = new Map<number, number>();
  const projection = keptBranchProjection(() => undefined);
  const branch = [reply(100, reads), reply(101, reads)];
  const first = projection.messages(branch, 0, noOrigin);
  expect(shown(first)).toEqual([100, 101]);
  const readsOfTheFirst = reads.get(100);

  const daemonTurn = {
    id: "u102",
    message: { content: "Go on.", role: "user", timestamp: 102 },
    type: "message",
  };
  const grown = [...branch, daemonTurn, reply(103, reads)];
  const origins = (entry: unknown) => (entry === daemonTurn ? "legion-daemon" : undefined);
  expect(projection.messages(grown, 0, origins)).toBe(first);
  expect(projection.read([...grown, reply(104, reads)], 0, origins)).toBe(first);
  expect(shown(first)).toEqual([100, 101, "omp:u102", 103, 104]);
  expect(reads.get(100)).toBe(readsOfTheFirst);
});

test("entries a branch gains that hold a runtime note placed by the whole branch make its projection again, and that projection is not kept", () => {
  const projection = keptBranchProjection(() => undefined);
  const branch = [reply(100), reply(101)];
  const first = projection.messages(branch, 0, noOrigin);

  const late = reply(103);
  const note = {
    customType: RUNTIME_CONTEXT_ENTRY,
    data: { after: journalMessageFingerprint(late), kind: "prewalk-plan", text: "The plan." },
    id: "n1",
    timestamp: new Date(1_000).toISOString(),
    type: "custom",
  };
  const noted = [...branch, note, reply(102)];
  const second = projection.messages(noted, 0, noOrigin);
  expect(second).not.toBe(first);
  expect(shown(second)).toEqual([100, 101, "omp:n1", 102]);

  const third = projection.messages([...noted, late], 0, noOrigin);
  expect(third).not.toBe(second);
  expect(shown(third)).toEqual([100, 101, 102, 103, "omp:n1"]);
});

test("a projection made again is handed to its reader a message at a time, and kept only once read to its end", () => {
  const reads = new Map<number, number>();
  const projection = keptBranchProjection(() => undefined);
  const branch = [reply(100, reads), reply(101, reads), reply(102, reads)];
  const read = projection.read(branch, 0, noOrigin);
  expect(Array.isArray(read)).toBe(false);
  expect([...reads.keys()]).toEqual([]);
  expect(shown([read[Symbol.iterator]().next().value])).toEqual([100]);
  expect([...reads.keys()]).toEqual([100]);

  const grown = [...branch, reply(103, reads)];
  const again = projection.read(grown, 0, noOrigin);
  expect(Array.isArray(again)).toBe(false);
  expect(shown(again)).toEqual([100, 101, 102, 103]);

  const kept = projection.read(grown, 0, noOrigin);
  expect(Array.isArray(kept)).toBe(true);
  expect(shown(kept)).toEqual([100, 101, 102, 103]);
  expect<Iterable<unknown>>(projection.messages(grown, 0, noOrigin)).toBe(kept);
});

test("a branch that moves at its tip, or starts again after a reset, is projected again into a new array", () => {
  const projection = keptBranchProjection(() => undefined);
  const branch = [reply(100), reply(101), reply(102)];
  const first = projection.messages(branch, 0, noOrigin);

  const moved = [branch[0], branch[1], reply(202)];
  const second = projection.messages(moved, 0, noOrigin);
  expect(second).not.toBe(first);
  expect(shown(second)).toEqual([100, 101, 202]);

  const cleared = [...moved, { id: "reset", type: "reset_boundary" }, reply(300)];
  const third = projection.messages(cleared, 4, noOrigin);
  expect(third).not.toBe(second);
  expect(shown(third)).toEqual([300]);
});

test("a kept projection tells its caller whether its branch holds the Dispatch instructions, and a growth without them leaves what it told", () => {
  const told: boolean[] = [];
  const projection = keptBranchProjection((hasDispatchFirst) => told.push(hasDispatchFirst));
  const marker = {
    customType: DISPATCH_FIRST_ENTRY,
    data: { content: "Read Dispatch first." },
    id: "d1",
    timestamp: new Date(1_000).toISOString(),
    type: "custom",
  };
  const marked = [marker, reply(100)];
  projection.messages(marked, 0, noOrigin);
  expect(told).toEqual([true]);
  projection.messages([...marked, reply(101)], 0, noOrigin);
  expect(told).toEqual([true]);

  const moved = [reply(200)];
  const read = projection.read(moved, 0, noOrigin);
  expect(told).toEqual([true]);
  expect(shown(read)).toEqual([200]);
  expect(told).toEqual([true, false]);
  projection.messages([...moved, marker, reply(201)], 0, noOrigin);
  expect(told).toEqual([true, false, true]);
});
