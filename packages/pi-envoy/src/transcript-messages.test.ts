import { expect, test } from "bun:test";
import { AGENT_STREAM_LIMITS, type AgentStreamFrame } from "@legion/contracts";
import {
  type AgentStreamEvent,
  AgentStreamPublisher,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream";
import { until } from "@legion/test-fixtures/wait";
import {
  DISPATCH_FIRST_ENTRY,
  journalMessageFingerprint,
  keptBranchProjection,
  nativeUserTurn,
  RUNTIME_CONTEXT_ENTRY,
  retriedFailedReplies,
  transcriptMessage,
  transcriptMessageStream,
  transcriptMessages,
} from "./transcript-messages";

type Projected = { readonly origin?: unknown; readonly content?: unknown } | undefined;

const GENERIC = "Oh My Pi plug-in or hook context";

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

test("a picture in context a plug-in writes keeps its bytes and its own part in the projection", () => {
  const picture = { data: "aGVsbG8=", mimeType: "image/png", type: "image" };
  const entry = {
    id: "ctx-1",
    message: {
      content: [{ text: "The screen it saw:", type: "text" }, picture],
      role: "developer",
      timestamp: 20,
    },
    parentId: null,
    timestamp: "2026-12-29T04:39:56.158Z",
    type: "message",
  };

  const projected = transcriptMessage(entry) as Projected;
  const parts = projected?.content;
  expect(Array.isArray(parts) && parts.at(-1)).toBe(picture);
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
  ["tool-command-mount-notice", "Oh My Pi tool command mount notice"],
  ["legion-cyber-policy-retry", "Legion cyber policy retry"],
] as const) {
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
  const shellDetailReads: string[] = [];
  const starts = [
    ["bg_10", "call-2"],
    ["bg_9", "call-1"],
    ["bg_other", "call-3"],
  ].map(([jobId, toolCallId], index) => ({
    id: `start-${jobId}`,
    message: {
      content: [{ text: `Background job ${jobId} started.`, type: "text" }],
      get details() {
        shellDetailReads.push(toolCallId);
        return { async: { jobId, state: "running", type: "bash" } };
      },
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
        get details() {
          shellDetailReads.push(id);
          return { async: { jobId: id, state, type } };
        },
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
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.noteViewer();
  const launch = [calls, ...starts];
  const branch = [...launch, native, noDetails, pasted];
  const projection = keptBranchProjection(() => undefined);
  for (const message of projection.messages(branch, 0, () => undefined)) {
    publisher.record(subject, message, false, undefined, "journal");
  }

  const nativeParts = [
    { text: expect.stringMatching(/^Oh My Pi (?!plug-in or hook context)/), type: "text" },
    { text: content, type: "text" },
  ];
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
        parts: nativeParts,
      }),
    }),
    expect.objectContaining({
      kind: "message",
      message: expect.objectContaining({
        backgroundJobs: [],
        id: "e:omp:no-details",
        parts: nativeParts,
      }),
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
  const toolResults = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => {
      if (frame.kind !== "tool-result") return [];
      expect(frame.result).not.toHaveProperty("backgroundJobId");
      return [[frame.result.toolCallId, frame.result.toolName, frame.result.output]];
    });
  const expectedResults = [
    ["call-2", "bash", "Background job bg_10 started."],
    ["call-1", "bash", "Background job bg_9 started."],
    ["call-3", "bash", "Background job bg_other started."],
    ["bash-already-done", "bash", "ordinary result"],
    ["other-tool", "python", "ordinary result"],
    ["other-job", "bash", "ordinary result"],
  ];
  expect(shellDetailReads.splice(0)).toEqual(expectedResults.map(([id]) => id));
  expect(toolResults(published)).toEqual(expectedResults);
  expect(messages(published)).toEqual(expected);
  const pastedFrame = messages(published).at(-1);
  expect(pastedFrame?.kind === "message" && pastedFrame.message).not.toHaveProperty(
    "backgroundJobs"
  );
  const replayed = publisher.replay("s1").frames;
  expect(messages(replayed)).toEqual(expected);
  expect(toolResults(replayed)).toEqual(expectedResults);
  expect(shellDetailReads).toEqual([]);

  for (const retainResult of [true, false]) {
    const restored = new AgentStreamPublisher({
      journalOrder: true,
      now: () => at + 3,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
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
    expect(toolResults(replay.frames)).toEqual([]);
    if (typeof replay.earlier !== "string") throw new Error("Expected a page of earlier turns");
    const earlier = await restored.history("s1", replay.earlier);
    if (earlier === undefined) throw new Error("Expected earlier transcript frames");
    expect(shellDetailReads.splice(0)).toEqual(
      retainResult ? [...expectedResults].reverse().map(([id]) => id) : []
    );
    expect(toolResults(earlier.frames)).toEqual(expectedResults);
    if (!retainResult) expect(earlier.frames).toContainEqual(expected[0]);
    const retry = await restored.history("s1", replay.earlier);
    expect(retry).toEqual(earlier);
    expect(shellDetailReads).toEqual([]);
  }
});

test("cold background facts are read once across a metadata boundary and a history retry", async () => {
  const { historyBytes } = AGENT_STREAM_LIMITS;
  const job = { durationMs: 4_739, jobId: "bg_42", status: "failed", toolName: "bash" } as const;
  const earlierNotice = "界".repeat(174_640);
  const notice = "Recorded notice 🚀\nCommand exited with code 42";
  const wireBytes = (frames: readonly AgentStreamFrame[]) =>
    Buffer.byteLength(JSON.stringify(frames));
  const messageIds = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) => (frame.kind === "message" ? [frame.message.id] : []));

  const fixture = async (padding: number, typed: boolean) => {
    const detailReads: string[] = [];
    const bodyReads: string[] = [];
    const stored = (id: string, at: number, content: string, jobId: string) => ({
      id,
      get message() {
        return {
          attribution: "agent",
          get content() {
            bodyReads.push(id);
            return content;
          },
          customType: "async-result",
          get details() {
            detailReads.push(id);
            return { jobs: [{ durationMs: 4_739, jobId, status: "failed", type: "bash" }] };
          },
          role: "custom",
        };
      },
      timestamp: new Date(at).toISOString(),
      type: "message",
    });
    const oldest = stored("old", 1, earlierNotice, "bg_41");
    const boundary = stored("probe", 2, notice, job.jobId);
    const olderRow = transcriptMessage(oldest);
    const boundaryRow = transcriptMessage(boundary);
    const filler = {
      content: `界${"x".repeat(padding)}`,
      id: "filler",
      origin: "Fixture filler",
      role: "event",
      timestamp: 3,
    } satisfies AgentStreamEvent;
    const anchor = {
      content: "x".repeat(historyBytes),
      id: "anchor",
      origin: "Fixture anchor",
      role: "event",
      timestamp: 4,
    } satisfies AgentStreamEvent;
    const messages = [olderRow, boundaryRow, filler, anchor];
    let requests = 0;
    const publisher = new AgentStreamPublisher({
      now: () => 10,
      publish: () => undefined,
      transcriptSources: () => ({ kind: "none" }),
    });
    publisher.attachHistory(
      "s1",
      {
        read: () => {
          const origin = ++requests % 2 === 0 ? "legion-controller" : undefined;
          return {
            messages,
            withMessageBodies: (use) =>
              use(async (row) => {
                const raw = row === boundaryRow ? boundary : row === olderRow ? oldest : undefined;
                if (raw === undefined) return row;
                const event = transcriptMessage(raw, origin) as AgentStreamEvent;
                if (typed) return event;
                const { readBackgroundJobs: _read, ...untyped } = event;
                return untyped;
              }),
          };
        },
      },
      () => true
    );
    publisher.restore([anchor]);
    publisher.noteViewer();
    const replay = publisher.replay("s1");
    expect(messageIds(replay.frames)).toEqual(["e:anchor"]);
    expect(detailReads).toEqual([]);
    expect(bodyReads).toEqual([]);
    const page = async (before: string | null | undefined) => {
      if (typeof before !== "string") throw new Error("Expected a cursor for the earlier rows");
      const value = await publisher.history("s1", before);
      if (value === undefined) throw new Error("Expected a page of earlier rows");
      expect(wireBytes(value.frames)).toBeLessThanOrEqual(historyBytes);
      return value;
    };
    return { bodyReads, detailReads, first: await page(replay.earlier), page };
  };

  const sizing = await fixture(1, false);
  const sizedPair = sizing.first.frames.slice(-2);
  expect(messageIds(sizedPair)).toEqual(["e:omp:probe", "e:filler"]);
  const padding = historyBytes - wireBytes(sizedPair) + 1;
  const control = await fixture(padding, false);
  expect(messageIds(control.first.frames)).toEqual(["e:omp:probe", "e:filler"]);
  expect(wireBytes(control.first.frames)).toBe(historyBytes);
  expect(control.detailReads).toEqual([]);

  const { bodyReads, detailReads, first, page } = await fixture(padding, true);
  expect(messageIds(first.frames)).toEqual(["e:filler"]);
  expect(wireBytes(first.frames)).toBe(wireBytes(control.first.frames.slice(1)));
  expect(bodyReads).toEqual(["probe"]);
  expect(detailReads).toEqual(["probe"]);
  const second = await page(first.earlier);
  expect(messageIds(second.frames)).toEqual(["e:omp:probe"]);
  expect(second.frames[0]).toMatchObject({
    kind: "message",
    message: {
      backgroundJobs: [job],
      parts: [
        {
          text: expect.stringMatching(/^Oh My Pi (?!plug-in or hook context)/),
          type: "text",
        },
        { text: notice, type: "text" },
      ],
    },
  });
  expect(bodyReads).toEqual(["probe", "probe", "old"]);
  expect(detailReads).toEqual(["probe"]);
  expect(await page(first.earlier)).toEqual(second);
  expect(bodyReads).toEqual(["probe", "probe", "old", "probe", "old"]);
  expect(detailReads).toEqual(["probe"]);
  const third = await page(second.earlier);
  expect(third.earlier).toBeUndefined();
  expect(messageIds([...third.frames, ...second.frames, ...first.frames])).toEqual([
    "e:omp:old",
    "e:omp:probe",
    "e:filler",
  ]);
  expect(third.frames[0]).toMatchObject({
    kind: "message",
    message: {
      backgroundJobs: [{ ...job, jobId: "bg_41" }],
      parts: [
        { text: expect.stringMatching(/^Oh My Pi\b/), type: "text" },
        { text: earlierNotice, type: "text" },
      ],
    },
  });
  const earlierFrame = third.frames[0];
  if (earlierFrame?.kind !== "message") throw new Error("Expected the older native result");
  const { backgroundJobs: _jobs, ...untypedOlder } = earlierFrame.message;
  expect(wireBytes([{ ...earlierFrame, message: untypedOlder }, ...second.frames])).toBeGreaterThan(
    historyBytes
  );
  expect(bodyReads).toEqual(["probe", "probe", "old", "probe", "old", "old"]);
  expect(detailReads).toEqual(["probe", "old"]);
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
    transcriptSources: () => ({ kind: "none" }),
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

test("a runtime notice says it is a notice and a compaction says it is one, live, in a replay and on an earlier page, while words a person or a peer sent carry no kind", async () => {
  const stamp = (index: number) => new Date(Date.UTC(2026, 11, 30, 8, 0, index)).toISOString();
  const custom = (id: string, customType: string, index: number) => ({
    content: `Words of ${id}.`,
    customType,
    details: customType === "irc:incoming" ? { from: "Peer", message: `Words of ${id}.` } : {},
    display: true,
    id,
    timestamp: stamp(index),
    type: "custom_message",
  });
  const message = (id: string, body: Record<string, unknown>, index: number) => ({
    id,
    message: { ...body, timestamp: Date.parse(stamp(index)) },
    timestamp: stamp(index),
    type: "message",
  });
  const branch = [
    message("hook", { content: "Hook words.", role: "hookMessage" }, 1),
    message("developer", { content: "Developer words.", role: "developer" }, 2),
    custom("reminder", "eval-state-context", 3),
    custom("plugin", "some-plugin-context", 4),
    {
      id: "dated",
      data: { reminder: "Today." },
      customType: "date-cwd-reminder",
      timestamp: stamp(5),
      type: "custom",
    },
    { id: "branch", summary: "The branch left.", timestamp: stamp(6), type: "branch_summary" },
    { id: "cut", summary: "What came before.", timestamp: stamp(7), type: "compaction" },
    custom("peer", "irc:incoming", 8),
    custom("collab", "collab-prompt", 9),
    custom("delegated", "live-delegation", 10),
    custom("background", "async-result", 11),
    custom("advisor", "advisor", 12),
    message("generated", { attribution: "agent", content: "Generated words.", role: "user" }, 13),
    message("shell", { command: "ls", output: "a.ts", role: "bashExecution" }, 14),
    message("typed", { content: "A person's words.", role: "user" }, 15),
  ];
  const expected = [
    ["e:omp:hook", "notice"],
    ["e:omp:developer", "notice"],
    ["e:omp:reminder", "notice"],
    ["e:omp:plugin", "notice"],
    ["e:omp:dated", "notice"],
    ["e:omp:branch", "notice"],
    ["e:omp:cut", "compaction"],
    ["e:omp:peer", null],
    ["e:omp:collab", null],
    ["e:omp:delegated", null],
    ["e:omp:background", null],
    ["e:omp:advisor", null],
    ["e:omp:generated", null],
    ["e:omp:shell", null],
  ];
  const kinds = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "message" && frame.message.id.startsWith("e:")
        ? [[frame.message.id, frame.message.eventKind ?? null]]
        : []
    );
  const subject = "agentstream.s1.frames";
  const published: AgentStreamFrame[] = [];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => Date.parse(stamp(20)),
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
    transcriptSources: () => ({ kind: "none" }),
  });
  publisher.noteViewer();
  for (const projected of keptBranchProjection(() => undefined).messages(branch, 0, noOrigin)) {
    publisher.record(subject, projected, false, undefined, "journal");
  }
  expect(kinds(published)).toEqual(expected);
  expect(kinds(publisher.replay("s1").frames)).toEqual(expected);

  const restored = new AgentStreamPublisher({
    journalOrder: true,
    now: () => Date.parse(stamp(20)),
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const whole = keptBranchProjection(() => undefined);
  restored.attachHistory(
    "s1",
    {
      read: () => ({
        messages: whole.messages(branch, 0, noOrigin),
        withMessageBodies: (use) => use(async (body) => body),
      }),
    },
    () => true
  );
  restored.restore(transcriptMessages(branch, branch.slice(-1)).messages, undefined, () =>
    whole.read(branch, 0, noOrigin)
  );
  restored.noteViewer();
  await until("the whole journal to arm replay", () => restored.watched);
  const replay = restored.replay("s1");
  if (typeof replay.earlier !== "string") throw new Error("Expected a page of earlier turns");
  const earlier = await restored.history("s1", replay.earlier);
  expect(kinds(earlier?.frames ?? [])).toEqual(expected);
});

const RETRIES_AT = Date.UTC(2026, 11, 30, 9, 0, 0);

function answered(id: string, offset: number, ending: Record<string, unknown> = {}) {
  return {
    id,
    message: {
      content: [],
      model: "a-model",
      provider: "a-provider",
      role: "assistant",
      stopReason: "stop",
      timestamp: RETRIES_AT + offset,
      ...ending,
    },
    timestamp: new Date(RETRIES_AT + offset).toISOString(),
    type: "message",
  };
}

function failed(id: string, offset: number, words: string, ending: Record<string, unknown> = {}) {
  return answered(id, offset, { errorMessage: words, stopReason: "error", ...ending });
}

function retryReplaced(id: string, offset: number, entryId: string, dropped = true) {
  return {
    customType: "retry-replaced-turn",
    data: dropped ? { dropped: true, entryId } : { entryId },
    id,
    timestamp: new Date(RETRIES_AT + offset).toISOString(),
    type: "custom",
  };
}

const asked = (id: string, offset: number) => ({
  id,
  message: { content: "Summarize the log.", role: "user", timestamp: RETRIES_AT + offset },
  timestamp: new Date(RETRIES_AT + offset).toISOString(),
  type: "message",
});

const withdrawn = (branch: readonly unknown[], ...offsets: number[]) =>
  retriedFailedReplies(
    branch,
    offsets.map((offset) => ({
      follows: `m:a${RETRIES_AT + offset}`,
      key: `m:e:omp:failed:a${RETRIES_AT + offset}`,
      timestamp: RETRIES_AT + offset,
    }))
  ).map(({ key }) => key);

const notices = (messages: Iterable<unknown>) =>
  [...messages].flatMap((message) => {
    const { id, role } = message as { readonly id?: string; readonly role?: string };
    return role === "event" && id?.startsWith("omp:failed:") === true ? [message] : [];
  });

test("a reply Oh My Pi failed and did not try again shows one notice after it with Oh My Pi's own error words, while a reply it tried again, a person's stop and a silent abort show none", () => {
  const final = failed("final", 12, '529 {"type":"overloaded_error"}', {
    errorDisplayMessage: "The provider is overloaded. Retry budget exhausted after 3 retries.",
  });
  const branch = [
    asked("u1", 0),
    failed("dropped", 1, "429 Too Many Requests"),
    retryReplaced("r1", 2, "dropped"),
    failed("preserved", 3, "stream stalled", {
      retryRecovery: { kind: "auto-retry", status: "recovered" },
    }),
    answered("recovered", 4),
    asked("u2", 10),
    failed("superseded", 11, "529 overloaded", {
      retryRecovery: { kind: "auto-retry", status: "superseded" },
    }),
    final,
    asked("u3", 20),
    answered("stopped", 21, { errorMessage: "Interrupted by user", stopReason: "aborted" }),
    asked("u4", 30),
    answered("silent", 31, { errorMessage: "__omp.silent_abort__", stopReason: "aborted" }),
    asked("u5", 40),
    failed("wordless", 41, ""),
  ];
  const projected = transcriptMessages(branch, branch).messages;
  expect(notices(projected)).toEqual([
    {
      content: "The provider is overloaded. Retry budget exhausted after 3 retries.",
      eventKind: "notice",
      follows: `m:a${RETRIES_AT + 12}`,
      id: `omp:failed:a${RETRIES_AT + 12}`,
      origin: "Oh My Pi reply failed",
      role: "event",
      timestamp: RETRIES_AT + 12,
    },
    {
      eventKind: "notice",
      follows: `m:a${RETRIES_AT + 41}`,
      id: `omp:failed:a${RETRIES_AT + 41}`,
      origin: "Oh My Pi reply failed",
      role: "event",
      timestamp: RETRIES_AT + 41,
    },
  ]);
  expect(projected[projected.indexOf(final.message) + 1]).toBe(notices(projected)[0]);
});

test("a kept projection that showed a failed reply drops its notice once Oh My Pi replaces that reply to try again", () => {
  const projection = keptBranchProjection(() => undefined);
  const branch = [asked("u1", 0), failed("first", 1, "429 Too Many Requests")];
  expect(notices(projection.messages(branch, 0, noOrigin))).toHaveLength(1);
  const retried = [...branch, retryReplaced("r1", 2, "first"), answered("second", 3)];
  expect(notices(projection.messages(retried, 0, noOrigin))).toEqual([]);
});

test("a failed reply Oh My Pi took out of its context keeps its notice until a later attempt in its turn follows it, and a reply a person's Retry replaced shows none", () => {
  const branch = [
    asked("u1", 0),
    failed("cancelled", 1, "529 overloaded"),
    retryReplaced("r1", 2, "cancelled"),
    asked("u2", 10),
    failed("tried", 11, "429 Too Many Requests"),
    retryReplaced("r2", 12, "tried"),
    answered("answered", 13),
    asked("u3", 20),
    failed("manual", 21, "502 Bad Gateway"),
    retryReplaced("r3", 22, "manual", false),
  ];
  const ids = (messages: Iterable<unknown>) =>
    notices(messages).map((message) => (message as { readonly id: string }).id);
  expect(ids(transcriptMessages(branch, branch).messages)).toEqual([
    `omp:failed:a${RETRIES_AT + 1}`,
  ]);
  const kept = keptBranchProjection(() => undefined);
  expect(ids(kept.messages(branch.slice(0, 6), 3, noOrigin))).toEqual([
    `omp:failed:a${RETRIES_AT + 11}`,
  ]);
  expect(ids(kept.messages(branch.slice(0, 7), 3, noOrigin))).toEqual([]);
  expect(withdrawn(branch.slice(0, 3), 1)).toEqual([]);
  expect(withdrawn(branch.slice(3, 7), 11)).toEqual([`m:e:omp:failed:a${RETRIES_AT + 11}`]);
  expect(withdrawn(branch, 1, 11, 21)).toEqual([
    `m:e:omp:failed:a${RETRIES_AT + 11}`,
    `m:e:omp:failed:a${RETRIES_AT + 21}`,
  ]);
});

test("a failed reply Oh My Pi recovered, or one a person's Retry replaced, is withdrawn though a person wrote after it", () => {
  const branch = [
    asked("u1", 0),
    failed("recovered", 1, "stream stalled", {
      retryRecovery: { kind: "auto-retry", status: "recovered" },
    }),
    asked("u2", 2),
    failed("manual", 3, "502 Bad Gateway"),
    asked("u3", 4),
    retryReplaced("r1", 5, "manual", false),
    answered("answered", 6),
  ];
  expect(withdrawn(branch, 1, 3)).toEqual([
    `m:e:omp:failed:a${RETRIES_AT + 1}`,
    `m:e:omp:failed:a${RETRIES_AT + 3}`,
  ]);
});

test("of two replies that failed at one time, only the one Oh My Pi recovered has its notice withdrawn", () => {
  const first = failed("first", 1, "stream stalled", { streamId: "one" });
  const second = failed("second", 1, "stream stalled", {
    retryRecovery: { kind: "auto-retry", status: "recovered" },
    streamId: "two",
  });
  const held = [first, second].map(({ message }) => ({
    follows: String(agentStreamKey(message)),
    key: `notice of ${String(agentStreamKey(message))}`,
    timestamp: RETRIES_AT + 1,
  }));
  expect(new Set(held.map(({ follows }) => follows)).size).toBe(2);
  expect(retriedFailedReplies([asked("u1", 0), first, second], held)).toEqual(held.slice(1));
});

test("a typed skill starts a turn of its own, so an answer to it does not hide a failed reply whose retry was cancelled", () => {
  const skill = {
    attribution: "user",
    content: "Review the change.",
    customType: "skill-prompt",
    display: true,
    id: "skill",
    timestamp: new Date(RETRIES_AT + 3).toISOString(),
    type: "custom_message",
  };
  const branch = [
    asked("u1", 0),
    failed("cancelled", 1, "529 overloaded"),
    retryReplaced("r1", 2, "cancelled"),
    skill,
    answered("answered", 4),
  ];
  expect(notices(transcriptMessages(branch, branch).messages)).toHaveLength(1);
  expect(withdrawn(branch, 1)).toEqual([]);
  const kept = keptBranchProjection(() => undefined);
  expect(notices(kept.messages(branch.slice(0, 3), 0, noOrigin))).toHaveLength(1);
  expect(notices(kept.messages(branch, 0, noOrigin))).toHaveLength(1);
});

test("a kept projection that showed a failed reply drops its notice once Oh My Pi patches that reply as recovered", () => {
  const projection = keptBranchProjection(() => undefined);
  const stalled = failed("stalled", 1, "stream stalled");
  const branch = [asked("u1", 0), stalled];
  expect(notices(projection.messages(branch, 0, noOrigin))).toHaveLength(1);
  const retryRecovery = { kind: "auto-retry", status: "recovered" };
  Object.assign(stalled.message, { retryRecovery });
  const patched = [
    ...branch,
    {
      customType: "entry_patch",
      data: { patches: [{ entryId: "stalled", message: { retryRecovery } }] },
      id: "p1",
      timestamp: new Date(RETRIES_AT + 2).toISOString(),
      type: "custom",
    },
    answered("second", 3),
  ];
  expect(notices(projection.messages(patched, 0, noOrigin))).toEqual([]);
});

test("a failed reply's notice shows once whether the live run or a restore drew it, in a replay and on an earlier page", async () => {
  const branch = [
    asked("u1", 0),
    failed("final", 1, "500 Internal Server Error"),
    ...Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 2 }, (_, index) =>
      answered(`later-${index}`, 10 + index)
    ),
  ];
  const failure = notices(transcriptMessages(branch, branch).messages);
  expect(failure).toHaveLength(1);
  const subject = "agentstream.s1.frames";
  const published: AgentStreamFrame[] = [];
  const live = new AgentStreamPublisher({
    journalOrder: true,
    now: () => RETRIES_AT + 1_000,
    publish: (_subject, payload) => published.push(JSON.parse(payload)),
    transcriptSources: () => ({ kind: "none" }),
  });
  live.noteViewer();
  live.record(subject, branch[1]?.message, false, undefined, "journal");
  live.record(subject, failure[0], false, undefined, "journal");
  for (const message of transcriptMessages(branch, branch).messages) {
    live.record(subject, message, false, undefined, "journal");
  }
  const failures = (frames: readonly AgentStreamFrame[]): unknown[] =>
    frames.flatMap((frame) =>
      frame.kind === "message" && frame.message.id.startsWith("e:omp:failed:")
        ? [[frame.message.id, frame.message.parts, frame.message.eventKind]]
        : []
    );
  const shownOnce: unknown[] = [
    [
      `e:omp:failed:a${RETRIES_AT + 1}`,
      [
        { text: "Oh My Pi reply failed:", type: "text" },
        { text: "500 Internal Server Error", type: "text" },
      ],
      "notice",
    ],
  ];
  expect(failures(published)).toEqual(shownOnce);

  const restored = new AgentStreamPublisher({
    journalOrder: true,
    now: () => RETRIES_AT + 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  const whole = keptBranchProjection(() => undefined);
  restored.attachHistory(
    "s1",
    {
      read: () => ({
        messages: whole.messages(branch, 0, noOrigin),
        withMessageBodies: (use) => use(async (body) => body),
      }),
    },
    () => true
  );
  restored.restore(transcriptMessages(branch, branch.slice(-1)).messages, undefined, () =>
    whole.read(branch, 0, noOrigin)
  );
  restored.noteViewer();
  await until("the whole journal to arm replay", () => restored.watched);
  const replay = restored.replay("s1");
  if (typeof replay.earlier !== "string") throw new Error("Expected a page of earlier turns");
  const paged: AgentStreamFrame[] = [];
  for (let cursor: string | undefined = replay.earlier; cursor !== undefined; ) {
    const page = await restored.history("s1", cursor);
    paged.push(...(page?.frames ?? []));
    cursor = typeof page?.earlier === "string" ? page.earlier : undefined;
  }
  expect([...failures(paged), ...failures(replay.frames)]).toEqual(shownOnce);
});
