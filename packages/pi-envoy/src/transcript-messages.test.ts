import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS, type AgentStreamFrame } from "@legion/contracts";
import {
  type AgentStreamEvent,
  AgentStreamPublisher,
  failedReplyEvent,
} from "@legion/pi-shared/agent-stream";
import { until } from "@legion/test-fixtures/wait";
import { RECOVERED, SUPERSEDED } from "../test/cold-session";
import { ReplyIndex } from "./omp-call-records";
import { retriedReplyEvents } from "./retried-replies";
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

const NO_RING = () => undefined;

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

test("hidden goal steering reports activity without publishing the model instructions", () => {
  const steer = "<!-- Hidden continuation steer. role=user, suppressed from visible transcript. -->";
  const timestamp = new Date().toISOString();
  for (const [customType, content] of [
    ["goal-continuation", `${steer}\n\nContinue active goal.\nPrivate steering`],
    ["goal-mode-context", "<goal_context>\nPrivate steering\n</goal_context>"],
  ] as const) {
    const hidden = { attribution: "agent", content, customType, display: false };
    const record = { id: "task", timestamp };
    for (const entry of [
      { ...record, ...hidden, type: "custom_message" },
      {
        ...record,
        type: "message",
        message: { ...hidden, role: "custom", content: [{ type: "text", text: content }] },
      },
    ]) {
      const event = transcriptMessage(entry) as Projected;
      expect(event?.origin).toBe("Oh My Pi goal mode");
      expect(event?.content).toBeTruthy();
      expect(JSON.stringify(event)).not.toContain("Private steering");
      expect(JSON.stringify(event)).not.toContain(steer);
    }
    const visible = transcriptMessage({
      ...record,
      ...hidden,
      type: "custom_message",
      display: true,
    }) as Projected;
    expect(visible?.content).toBe(content);
    const pasted = transcriptMessage({
      ...record,
      type: "message",
      message: { role: "user", content, timestamp: Date.now() },
    }) as Projected;
    expect(pasted?.content).toBe(content);
  }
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
  });
  publisher.noteViewer();
  const launch = [calls, ...starts];
  const branch = [...launch, native, noDetails, pasted];
  const projection = keptBranchProjection(publisher.keepHeardStop, NO_RING);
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
    });
    const recent = retainResult ? [native, noDetails, pasted] : [pasted];
    const whole = keptBranchProjection(restored.keepHeardStop, NO_RING);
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
    restored.restore(
      transcriptMessages(branch, recent, restored.keepHeardStop).messages,
      undefined,
      () => whole.read(branch, 0, () => undefined)
    );
    restored.noteViewer();
    await until("the whole journal to arm replay", () => restored.watched);
    const replay = restored.replay("s1");
    expect(replay.frames).toEqual(retainResult ? expected : [expected[2]]);
    expect(toolResults(replay.frames)).toEqual([]);
    if (typeof replay.earlier !== "string") throw new Error("Expected a page of earlier turns");
    const earlier = await restored.history("s1", replay.earlier);
    if (earlier === undefined) throw new Error("Expected earlier transcript frames");
    expect(shellDetailReads).toEqual([]);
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
    const publisher = new AgentStreamPublisher({ now: () => 10, publish: () => undefined });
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
                return {
                  id: event.id,
                  origin: event.origin,
                  role: event.role,
                  timestamp: event.timestamp,
                  get content() {
                    return event.content;
                  },
                };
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
  const { messages } = transcriptMessages(branch, branch, NO_RING, (entry) =>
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

test("a compaction's summary reaches the live view as a compaction, a branch summary as a notice", () => {
  const branch = [
    {
      id: "c1",
      parentId: null,
      summary: "The work so far.",
      timestamp: "1970-01-01T00:00:00.100Z",
      type: "compaction",
    },
    {
      id: "b1",
      parentId: "c1",
      summary: "The branch left behind.",
      timestamp: "1970-01-01T00:00:00.200Z",
      type: "branch_summary",
    },
  ];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  publisher.restore(transcriptMessages(branch, branch, publisher.keepHeardStop).messages);
  publisher.noteViewer();

  const shown = publisher
    .replay("s1")
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));
  expect(shown.map(({ eventKind, id }) => [id, eventKind])).toEqual([
    ["e:omp:c1", "compaction"],
    ["e:omp:b1", undefined],
  ]);
});

const SUBJECT = "agentstream.s1.frames";

function ompPublisher() {
  const published: AgentStreamFrame[] = [];
  const publisher = new AgentStreamPublisher({
    failedReply: failedReplyEvent,
    journalOrder: true,
    now: () => 1_000,
    publish: (_subject, payload) => {
      published.push(JSON.parse(payload) as AgentStreamFrame);
    },
  });
  publisher.noteViewer();
  return { published, publisher };
}

test("an async-result names the children whose end it reports, by the ids the subagents frame gives them, live and in a replay", () => {
  const recorded = readFileSync(
    join(import.meta.dir, "../test/fixtures/omp-subagents/session.jsonl"),
    "utf8"
  )
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>)
    .find((entry) => entry.customType === "async-result");
  if (recorded === undefined) throw new Error("the fixture holds no async-result");
  const { jobs } = recorded.details as { readonly jobs: readonly unknown[] };
  const delivered = {
    ...recorded,
    details: { jobs: [...jobs, { jobId: "bg_1", status: "completed", type: "bash" }] },
  };
  const live = ompPublisher();
  live.publisher.record(SUBJECT, transcriptMessage(delivered), false);
  const sent = live.published.findLast((frame) => frame.kind === "message");
  expect(sent?.kind === "message" && sent.message.subagentIds).toEqual(["ChronicPerch"]);

  const read = ompPublisher();
  read.publisher.restore(
    transcriptMessages([delivered], [delivered], read.publisher.keepHeardStop).messages
  );
  const replayed = read.publisher.replay("s1").frames.find((frame) => frame.kind === "message");
  expect(replayed?.kind === "message" && replayed.message.subagentIds).toEqual(["ChronicPerch"]);
});

interface Row {
  readonly at: number;
  readonly id: string;
  readonly model: string | undefined;
  readonly parts: readonly object[];
}

function rows(frames: readonly AgentStreamFrame[]): Row[] {
  const held = new Map<string, Extract<AgentStreamFrame, { kind: "message" }>["message"]>();
  for (const frame of frames) {
    if (frame.kind === "conversation-cleared") held.clear();
    else if (frame.kind === "message") held.set(frame.message.id, frame.message);
  }
  return [...held.values()]
    .sort((left, right) => left.at - right.at)
    .map(({ at, id, model, parts }) => ({ at, id, model, parts }));
}

function replayedRows(branch: readonly unknown[], entryOf: (id: string) => unknown) {
  const resumed = ompPublisher();
  resumed.publisher.restore(
    transcriptMessages(branch, branch, resumed.publisher.keepHeardStop, undefined, entryOf).messages
  );
  return rows(resumed.publisher.replay("s1").frames);
}

function liveSession(entryOf: (id: string) => unknown) {
  const { published, publisher } = ompPublisher();
  return {
    ended: (message: unknown) => publisher.record(SUBJECT, message, false),
    keepHeardStop: publisher.keepHeardStop,
    journal: (entry: unknown) => {
      for (const { event, id } of retriedReplyEvents(entry, entryOf)) {
        publisher.reviseEvent(SUBJECT, id, event);
      }
      const message = transcriptMessage(entry, undefined, entryOf);
      if (message !== undefined) publisher.record(SUBJECT, message, false, undefined, "journal");
    },
    published,
  };
}

function entries(...list: readonly Record<string, unknown>[]): (id: string) => unknown {
  const byId = new Map(list.map((entry) => [entry.id, entry]));
  return (id) => byId.get(id);
}

function messageEntry(id: string, parentId: string | null, message: Record<string, unknown>) {
  return {
    id,
    message,
    parentId,
    timestamp: new Date(Number(message.timestamp)).toISOString(),
    type: "message",
  };
}

const PROMPT = { content: "Fix the build.", role: "user", timestamp: 100 };
const DONE = {
  content: [{ text: "Fixed.", type: "text" }],
  model: "claude-opus-5",
  provider: "anthropic",
  role: "assistant",
  stopReason: "stop",
  timestamp: 300,
};
function failed(errorMessage: string, more: Record<string, unknown> = {}) {
  return {
    content: [],
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    stopReason: "error",
    timestamp: 200,
    errorMessage,
    ...more,
  };
}

const ERROR_NOTICE = (words: string) => ({
  at: 201,
  id: "e:omp:failed:a200",
  model: undefined,
  parts: [
    { text: "Oh My Pi:", type: "text" },
    { text: words, type: "text" },
  ],
});

test("a failed reply's error replays in the place and under the id it had live", () => {
  const words = "429 Too Many Requests";
  const branch = [
    messageEntry("u1", null, PROMPT),
    messageEntry("f1", "u1", failed(words, { errorStatus: 429 })),
    messageEntry("a2", "f1", DONE),
  ];
  const entryOf = entries(...branch);
  const live = liveSession(entryOf);
  for (const entry of branch) {
    live.ended(entry.message);
    live.journal(entry);
  }

  const shown = rows(live.published);
  expect(shown).toEqual([
    { at: 100, id: "u100", model: undefined, parts: [{ text: "Fix the build.", type: "text" }] },
    { at: 200, id: "a200", model: undefined, parts: [] },
    ERROR_NOTICE(`Error: ${words}`),
    {
      at: 300,
      id: "a300",
      model: "anthropic/claude-opus-5",
      parts: [{ text: "Fixed.", type: "text" }],
    },
  ]);
  expect(replayedRows(branch, entryOf)).toEqual(shown);
});

test("a held reply the release dropped on its retry replays as it was shown live", () => {
  const words =
    "The route is cooling; no request goes to anthropic/claude-opus-5 until 2026-12-20T15:04:00.000Z (rate limited).";
  const held = messageEntry("h1", "u1", failed(words, { heldByModelCallGuard: true }));
  const marker = {
    details: { discardedEntryId: "h1", kind: "discarded-entry-branch" },
    fromId: "u1",
    id: "b1",
    parentId: "u1",
    summary: "",
    timestamp: "1970-01-01T00:00:00.250Z",
    type: "branch_summary",
  };
  const branch = [messageEntry("u1", null, PROMPT), marker, messageEntry("a2", "b1", DONE)];
  const entryOf = entries(...branch, held);
  const live = liveSession(entryOf);
  live.ended(PROMPT);
  live.journal(branch[0]);
  live.ended(held.message);
  live.ended(DONE);
  live.journal(marker);
  live.journal(branch[2]);

  const shown = rows(live.published);
  expect(shown).toEqual([
    { at: 100, id: "u100", model: undefined, parts: [{ text: "Fix the build.", type: "text" }] },
    { at: 200, id: "a200", model: undefined, parts: [] },
    ERROR_NOTICE(`Error: ${words}`),
    {
      at: 300,
      id: "a300",
      model: "anthropic/claude-opus-5",
      parts: [{ text: "Fixed.", type: "text" }],
    },
  ]);
  expect(replayedRows(branch, entryOf)).toEqual(shown);
});

test("an aborted reply whose errorId the release rewrites after its message_end draws its appended line live, in a walk of its entry before the journal reads it and after a reload", () => {
  const appended = {
    content: [{ text: "Reading the", type: "text" }],
    errorMessage: "The operation was aborted",
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    stopReason: "aborted",
    timestamp: 200,
  };
  const aborted = messageEntry("f1", "u1", structuredClone(appended));
  const branch = [messageEntry("u1", null, PROMPT), aborted];
  const entryOf = entries(...branch);
  const live = liveSession(entryOf);
  live.ended(PROMPT);
  live.journal(branch[0]);
  live.ended(structuredClone(appended));
  Object.assign(aborted.message, { errorId: 0x0800_0000 });
  expect(
    transcriptMessages(branch, branch, live.keepHeardStop, undefined, entryOf).messages
  ).toContainEqual({
    content: "The operation was aborted",
    id: "omp:failed:a200",
    origin: "Oh My Pi",
    role: "event",
    timestamp: 200,
  });
  live.journal(aborted);

  const shown = rows(live.published);
  expect(shown).toContainEqual(ERROR_NOTICE("The operation was aborted"));
  expect(replayedRows(branch, entryOf)).toEqual(shown);
  const stored = [structuredClone(branch[0]), messageEntry("f1", "u1", structuredClone(appended))];
  expect(replayedRows(stored, entries(...stored))).toEqual(shown);
});

for (const readFirst of [true, false]) {
  test(`a reply the release takes off the branch at its retry cap draws the error its marker records, live ${readFirst ? "once the journal read the reply" : "where the journal reached the marker first"} and after a reload`, () => {
    const appended = {
      content: [],
      model: "claude-opus-5",
      provider: "anthropic",
      role: "assistant",
      stopReason: "stop",
      timestamp: 200,
    };
    const words =
      "Assistant returned empty stop after retry cap; try switching models or `/shake images` to remove archived frames";
    const reply = messageEntry("e1", "u1", structuredClone(appended));
    const marker = {
      details: { discardedEntryId: "e1", errorMessage: words, kind: "discarded-entry-branch" },
      fromId: "u1",
      id: "b1",
      parentId: "u1",
      summary: "",
      timestamp: "1970-01-01T00:00:00.250Z",
      type: "branch_summary",
    };
    const branch = [messageEntry("u1", null, PROMPT), marker];
    const live = liveSession(entries(...branch, reply));
    live.ended(PROMPT);
    live.journal(branch[0]);
    live.ended(structuredClone(appended));
    if (readFirst) live.journal(reply);
    Object.assign(reply.message, { errorMessage: words });
    live.journal(marker);

    const shown = rows(live.published);
    expect(shown).toContainEqual(ERROR_NOTICE(`Error: ${words}`));
    const stored = structuredClone(branch);
    const file = entries(...stored, messageEntry("e1", "u1", structuredClone(appended)));
    expect(replayedRows(stored, file)).toEqual(shown);
  });
}

function retryStamp(entryId: string, retryRecovery: Record<string, unknown>) {
  return {
    customType: "entry_patch",
    data: { patches: [{ entryId, message: { retryRecovery } }] },
    id: "p1",
    parentId: "a2",
    timestamp: "1970-01-01T00:00:00.400Z",
    type: "custom",
  };
}

for (const status of ["recovered", "superseded"] as const) {
  test(`an attempt a retry ${status} shows the terminal's final form live once the stamp is written, and in a replay of the session or of its file`, () => {
    const asked = messageEntry("u1", null, PROMPT);
    const fixed = messageEntry("a2", "f1", DONE);
    const attempt = messageEntry("f1", "u1", failed("429 Too Many Requests", { errorStatus: 429 }));
    const branch: Record<string, unknown>[] = [asked, attempt, fixed];
    const entryOf = entries(...branch);
    const live = liveSession(entryOf);
    for (const entry of branch) {
      live.ended(entry.message);
      live.journal(entry);
    }
    const retryRecovery = status === "recovered" ? RECOVERED : SUPERSEDED;
    Object.assign(attempt.message, { retryRecovery });
    const stamp = retryStamp("f1", retryRecovery);
    branch.push(stamp);
    live.journal(stamp);

    const shown = rows(live.published);
    const notice: Row[] =
      status === "recovered" ? [ERROR_NOTICE("rate-limited; switched model; retried")] : [];
    expect(shown).toEqual([
      { at: 100, id: "u100", model: undefined, parts: [{ text: "Fix the build.", type: "text" }] },
      { at: 200, id: "a200", model: undefined, parts: [] },
      ...notice,
      {
        at: 300,
        id: "a300",
        model: "anthropic/claude-opus-5",
        parts: [{ text: "Fixed.", type: "text" }],
      },
    ]);
    expect(replayedRows(branch, entries(...branch))).toEqual(shown);
    const stored = [
      asked,
      messageEntry("f1", "u1", failed("429 Too Many Requests", { errorStatus: 429 })),
      fixed,
      stamp,
    ];
    expect(replayedRows(stored, entries(...stored))).toEqual(shown);
  });
}

test("a retry stamp's patches are read once for the live view and every walk, and of the attempt it stamps only how that attempt ended", () => {
  let patchReads = 0;
  let contentReads = 0;
  const attempt = messageEntry("f1", "u1", failed("429 Too Many Requests"));
  Object.defineProperty(attempt.message, "content", {
    enumerable: true,
    get() {
      contentReads += 1;
      return [];
    },
  });
  const { data, ...record } = retryStamp("f1", RECOVERED);
  const stamp = Object.defineProperty(record, "data", {
    enumerable: true,
    get() {
      patchReads += 1;
      return data;
    },
  });
  const branch = [messageEntry("u1", null, PROMPT), attempt, messageEntry("a2", "f1", DONE), stamp];
  const entryOf = entries(...branch);
  retriedReplyEvents(stamp, entryOf);
  for (let walk = 0; walk < 2; walk++)
    transcriptMessages(branch, branch, NO_RING, undefined, entryOf);
  expect(patchReads).toBe(1);
  expect(contentReads).toBe(0);
});

test("publishes the committed frames of a failed and an interrupted reply", () => {
  const { published, publisher } = ompPublisher();
  const reply = {
    content: [
      { text: "Reading the failing test.", type: "text" },
      { arguments: { path: "src/build.test.ts" }, id: "call-1", name: "read", type: "toolCall" },
    ],
    errorMessage: "Provider stream ended: socket hang up",
    model: "claude-opus-5",
    provider: "anthropic",
    role: "assistant",
    stopReason: "error",
    timestamp: 200,
  };
  for (const message of [
    PROMPT,
    reply,
    {
      content: [
        {
          text: "Tool call was not executed because the provider stream ended with an error before the tool could run.",
          type: "text",
        },
      ],
      isError: true,
      role: "toolResult",
      timestamp: 201,
      toolCallId: "call-1",
      toolName: "read",
    },
    { content: "Try again.", role: "user", timestamp: 300 },
    {
      content: [{ text: "Reading the", type: "text" }],
      errorMessage: "Interrupted by user",
      model: "claude-opus-5",
      provider: "anthropic",
      role: "assistant",
      stopReason: "aborted",
      timestamp: 400,
    },
  ]) {
    publisher.record(SUBJECT, message, false);
  }
  const fixture = join(import.meta.dir, "..", "test", "fixtures", "failed-reply.frames.json");
  expect(published).toEqual(JSON.parse(readFileSync(fixture, "utf8")));
});

test("a branch projected a message at a time reads an entry's message only once its reader reaches it, and gives what the one-call projection gives", () => {
  let reads = 0;
  const replies = Array.from({ length: 50 }, (_, index) => {
    const message = {
      content: [{ text: `Reply ${index}.`, type: "text" }],
      role: "assistant",
      timestamp: 100 + index,
      ...(index === 20 && { errorMessage: "429 Too Many Requests", stopReason: "error" }),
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
  const branch = [
    ...replies,
    { ...retryStamp("e20", RECOVERED), parentId: "e49", timestamp: "1970-01-01T00:00:00.200Z" },
  ];
  const entryOf = entries(...branch);
  const stream = transcriptMessageStream(
    branch,
    branch,
    NO_RING,
    undefined,
    entryOf,
    new ReplyIndex()
  );
  const shown: unknown[] = [];
  let step = stream.next();
  const readsForTheFirst = reads;
  while (step.done !== true) {
    shown.push(step.value);
    step = stream.next();
  }
  expect(readsForTheFirst * replies.length).toBe(reads);
  expect(step.value).toEqual({ hasDispatchFirst: false, placedByWholeBranch: false });
  expect(shown[21]).toEqual({
    content: "rate-limited; switched model; retried",
    id: "omp:failed:a120",
    origin: "Oh My Pi",
    role: "event",
    timestamp: 120,
  });
  expect(shown).toEqual(
    transcriptMessages(branch, branch, NO_RING, undefined, entryOf, new ReplyIndex()).messages
  );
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
  const projection = keptBranchProjection(NO_RING, () => undefined);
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
  const projection = keptBranchProjection(NO_RING, () => undefined);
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
  const projection = keptBranchProjection(NO_RING, () => undefined);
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
  const projection = keptBranchProjection(NO_RING, () => undefined);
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
  const projection = keptBranchProjection(NO_RING, (hasDispatchFirst) =>
    told.push(hasDispatchFirst)
  );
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
