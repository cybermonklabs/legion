import { expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamPart,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import { type Rendered, type RenderedBody, renderBody } from "./agent-stream-render";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

const subject = agentStreamFramesSubject("session");
const secret = new Uint8Array(32);
const wide = -2.2250738585072014e-308;
const { historyBytes, partChars } = AGENT_STREAM_LIMITS;
const size = (value: unknown) => Buffer.byteLength(JSON.stringify(value));
const describedLimit = historyBytes - 2;
const frameLimit =
  describedLimit - 1 - size({ kind: "conversation-cleared", seq: wide, v: AGENT_STREAM_PROTOCOL });
const marker = { type: "text", text: AGENT_STREAM_TRUNCATION_SUFFIX } as const;

function fixture(describeTools?: AgentStreamToolDescriber) {
  const frames: AgentStreamFrame[] = [];
  const errors: unknown[] = [];
  const stream = new AgentStreamPublisher({
    now: () => 100,
    publish: (_subject, payload) => frames.push(JSON.parse(payload)),
    transcriptSources: () => ({ kind: "none" }),
    failed: (error) => errors.push(error),
    ...(describeTools !== undefined && { describeTools }),
  });
  stream.noteViewer();
  return { errors, frames, stream };
}

function atWidth(limit: number, extra: readonly AgentStreamPart[]) {
  const parts: { text: string; type: "text" }[] = Array.from({ length: 32 }, () => ({
    text: Buffer.alloc(partChars, 97).toString(),
    type: "text",
  }));
  const widest = {
    kind: "message",
    message: {
      at: wide,
      id: "a1",
      historyTie: "A".repeat(43),
      parts: [...extra, ...parts, { text: "", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    conversationSeq: wide,
    seq: wide,
    v: AGENT_STREAM_PROTOCOL,
    publishedAt: wide,
  };
  const end = Buffer.alloc(limit - size(widest), 98).toString();
  parts.push({ text: end, type: "text" });
  widest.message.parts = [...extra, ...parts];
  expect(size(widest)).toBe(limit);
  return parts;
}

test("T3 keeps the exact plain-frame limit and cuts one byte over it", () => {
  for (const extra of [0, 1]) {
    const { stream, frames, errors } = fixture();
    const parts = atWidth(frameLimit + extra, []);
    stream.record(subject, { content: parts, role: "assistant", timestamp: 1 }, false);
    const frame = frames.at(-1);
    expect(errors).toEqual([]);
    expect(frame?.kind === "message" && frame.message.parts).toEqual(
      extra === 0 ? parts : [...parts.slice(0, -1), marker]
    );
  }
});

test("T3 keeps descriptions at their exact limit and strips them one byte over it", () => {
  const view = { command: Buffer.alloc(300, 121).toString(), kind: "execute" } as const;
  const hostCall = { id: "call", name: "bash", type: "toolCall" } as const;
  const widestCall = {
    argsText: "",
    toolCallId: "call",
    toolName: "bash",
    type: "tool-call",
    kind: "execute",
    status: "in_progress",
    startedAt: wide,
    view,
  } as const;
  for (const extra of [0, 1]) {
    const { stream, frames, errors } = fixture({
      call: () => ({ kind: "execute", view }),
      result: () => ({}),
    });
    const parts = atWidth(describedLimit + extra, [widestCall]);
    stream.record(
      subject,
      { content: [hostCall, ...parts], role: "assistant", timestamp: 1 },
      false
    );
    const frame = frames.at(-1);
    expect(errors).toEqual([]);
    expect(frame?.kind === "message" && frame.message.parts.slice(1)).toEqual(parts);
    const call = frame?.kind === "message" ? frame.message.parts[0] : undefined;
    expect(call?.type === "tool-call" && call.view).toEqual(extra === 0 ? view : undefined);
  }
});

test("T11 reads card details once at commit and once for a separate transcript row", async () => {
  const { stream } = fixture();
  const counts = [0, 0];
  const cards = counts.map((_count, index) => ({
    content:
      "envoy:\n  from: dispatch\n  dispatch:\n    type: message.created\n    actor:\n      id: user\n      kind: user\n    payload:\n      body: hello",
    customType: "envoy-message",
    get details() {
      counts[index] = (counts[index] ?? 0) + 1;
      return {
        dispatchMessageId: `message-${index}`,
        envoyCard: `card-${index}`,
        event_id: `event-${index}`,
      };
    },
    display: true,
    role: "custom",
    timestamp: index + 1,
  }));
  stream.attachHistory(
    "session",
    {
      read: async () => ({
        messages: cards.slice(1),
        withMessageBodies: async (read) => read(async (row) => row),
      }),
    },
    () => true,
    secret
  );
  stream.record(subject, cards[0], false, undefined, "journal");
  const page = await stream.history("session", historyCursor(secret, undefined));
  expect(page?.frames.filter((frame) => frame.kind === "message")).toHaveLength(2);
  expect(counts).toEqual([1, 1]);
});

test("T5 rendered plain, picture and overlay bytes each own an exact buffer", () => {
  const raw = {
    role: "assistant",
    timestamp: 1,
    content: [
      { type: "image", data: "AQID", mimeType: "image/png" },
      { type: "toolCall", id: "call", name: "read" },
    ],
  };
  const describer = { call: () => ({ kind: "read" as const }), result: () => ({}) };
  const result = renderBody(
    {
      kind: "message",
      message: {
        delivered: undefined,
        host: raw,
        isError: false,
        model: undefined,
        role: raw.role,
        tag: undefined,
        timestamp: 1,
        toolCallId: undefined,
        toolName: undefined,
      },
    },
    {
      cursorPrefix: "",
      dispatchMessageId: undefined,
      key: "a:1",
      supersedes: [],
      tools: { describer, ended: new Set(), started: new Map() },
    }
  );
  if (result.kind !== "body") throw new Error("Expected a rendered body");
  const { plain, described, pictures } = result.body;
  if (described === undefined || pictures === undefined)
    throw new Error("The buffer probe must enumerate all three fields");
  const arrays = [plain, described, pictures];
  for (const array of arrays) {
    expect(array.byteOffset).toBe(0);
    expect(array.buffer.byteLength).toBe(array.byteLength);
  }
  expect(new Set(arrays.map((array) => array.buffer)).size).toBe(3);
});

const picture = { type: "image", data: "AQID", mimeType: "image/png" } as const;
const readable = (
  host: { readonly role: string } & Record<string, unknown>,
  delivered?: { sender: string; body: string; notes: string[] }
) => ({
  kind: "message" as const,
  message: {
    delivered,
    host,
    isError: false,
    model: undefined,
    role: host.role,
    tag: undefined,
    timestamp: 1,
    toolCallId: undefined,
    toolName: undefined,
  },
});
const rowFacts = (dispatchMessageId?: string) => ({
  cursorPrefix: "",
  dispatchMessageId,
  key: "m:row",
  supersedes: [],
  tools: undefined,
});
const decoded = (bytes: Uint8Array | undefined) =>
  bytes === undefined ? undefined : JSON.parse(new TextDecoder().decode(bytes));

function rendered(result: Rendered): RenderedBody {
  if (result.kind !== "body") throw new Error(`Expected a rendered body, got ${result.kind}`);
  return result.body;
}

function largest(fits: (value: number) => boolean, high: number): number {
  let low = -1;
  while (high - low > 1) {
    const middle = Math.floor((low + high) / 2);
    if (fits(middle)) low = middle;
    else high = middle;
  }
  return low;
}

test("T3 a stored re-cut reclaims the listing of the pictures it removes", () => {
  const words = {
    type: "text",
    text: "kept words, longer than the truncation marker that replaces them",
  };
  const withPicture = rendered(
    renderBody(readable({ role: "assistant", timestamp: 1, content: [words, picture] }), rowFacts())
  );
  const plain = rendered(
    renderBody(readable({ role: "assistant", timestamp: 1, content: [words] }), rowFacts())
  );
  expect(decoded(withPicture.pictures)?.listed).toHaveLength(1);
  const longestId = (body: RenderedBody) =>
    largest(
      (length) =>
        renderBody({ kind: "stored", body }, rowFacts("i".repeat(length))).kind === "body",
      frameLimit
    );
  const longest = longestId(plain);
  expect(longestId(withPicture)).toBe(longest);
  const recut = rendered(
    renderBody({ kind: "stored", body: withPicture }, rowFacts("i".repeat(longest)))
  );
  expect(decoded(recut.plain).parts).toEqual([marker]);
  expect(recut.pictures).toBeUndefined();
});

test("T3 a stored re-encode that grows by one byte keeps its truncation marker", () => {
  const delivered = { sender: "agent", body: "x".repeat(historyBytes), notes: [] };
  const first = rendered(
    renderBody(readable({ role: "custom", timestamp: 1, content: "" }, delivered), rowFacts("a"))
  );
  const firstTexts: string[] = decoded(first.plain).texts;
  expect(firstTexts.at(-1)?.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  const grown = rendered(renderBody({ kind: "stored", body: first }, rowFacts("aa")));
  const texts: string[] = decoded(grown.plain).texts;
  expect(texts.at(-1)?.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(texts.at(-1)?.length).toBe((firstTexts.at(-1)?.length ?? 0) - 1);
  expect(grown.markers).toEqual({ texts: [texts.length - 1] });
});

test("T9 an event lists and holds no picture whose place the text cut removed", () => {
  const picked: unknown[] = [];
  const event = rendered(
    renderBody(
      readable({
        role: "event",
        origin: "Fixture",
        timestamp: 1,
        content: [{ type: "text", text: "x".repeat(historyBytes) }, picture],
      }),
      rowFacts(),
      { picked: (planned) => picked.push(planned) }
    )
  );
  expect(decoded(event.plain).texts.at(-1).endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(event.pictures).toBeUndefined();
  expect(picked).toEqual([]);
});

test.each([
  ["event", { role: "event", origin: "Fixture" }, []],
  ["card", { role: "custom" }, [{ type: "text", text: "card head" }]],
] as const)("T9 the %s path opens no picture part after its text cut", (_kind, host, head) => {
  const reads = { before: 0, after: 0 };
  const counted = (side: keyof typeof reads) => ({
    type: "image",
    mimeType: "image/png",
    get data() {
      reads[side] += 1;
      return picture.data;
    },
  });
  const after = counted("after");
  const body = rendered(
    renderBody(
      readable({
        ...host,
        timestamp: 1,
        content: [
          counted("before"),
          ...head,
          { type: "text", text: "x".repeat(2 * historyBytes) },
          ...Array.from({ length: 10_000 }, () => after),
        ],
      }),
      rowFacts()
    )
  );
  expect(decoded(body.plain).texts.at(-1).endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(decoded(body.pictures)).toEqual({
    listed: [expect.objectContaining({ part: 0 })],
    omitted: 0,
  });
  expect(reads).toEqual({ before: 1, after: 0 });
});

test("T9 a card whose head the text cut removes opens no picture part after it", () => {
  const reads = { before: 0, after: 0 };
  const counted = (side: keyof typeof reads) => ({
    type: "image",
    mimeType: "image/png",
    get data() {
      reads[side] += 1;
      return picture.data;
    },
  });
  const after = counted("after");
  const body = rendered(
    renderBody(
      readable({
        role: "custom",
        timestamp: 1,
        content: [
          counted("before"),
          { type: "text", text: "x".repeat(2 * historyBytes) },
          ...Array.from({ length: 10_000 }, () => after),
        ],
      }),
      rowFacts()
    )
  );
  expect(decoded(body.plain).texts.at(-1).endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(body.pictures).toBeUndefined();
  expect(reads).toEqual({ before: 1, after: 0 });
});

test("T9 a conversation row counts no omitted picture whose place the cut removed", () => {
  const blob = { type: "image", data: "blob:held-elsewhere", mimeType: "image/png" };
  const filler = (length: number) =>
    Array.from({ length: Math.ceil(length / partChars) }, (_part, index) => ({
      type: "text",
      text: "f".repeat(Math.min(partChars, length - index * partChars)),
    }));
  const render = (length: number) =>
    rendered(
      renderBody(
        readable({
          role: "assistant",
          timestamp: 1,
          content: [...filler(length), blob, { type: "text", text: "t".repeat(partChars) }],
        }),
        rowFacts()
      )
    );
  const placeholder = (body: RenderedBody) =>
    decoded(body.plain).parts.some(
      (part: { text?: string }) => part.text?.includes("image") === true
    );
  const kept = largest((length) => placeholder(render(length)), historyBytes);
  expect(decoded(render(kept).pictures)).toEqual({ listed: [], omitted: 1 });
  const dropped = render(kept + 1);
  expect(placeholder(dropped)).toBe(false);
  expect(dropped.pictures).toBeUndefined();
});

test.each([
  ["event", { id: "event", origin: "Fixture", role: "event" }, []],
  [
    "card",
    { customType: "envoy-message", details: { event_id: "card" }, display: true, role: "custom" },
    [{ type: "text", text: "card head" }],
  ],
] as const)(
  "T9 exception 11: the %s text cut holds no room for the pictures after it",
  (_kind, host, head) => {
    const published = (pictures: number) => {
      const { stream, frames, errors } = fixture();
      const content = [
        ...head,
        { type: "text", text: "x".repeat(700_000) },
        ...Array.from({ length: pictures }, () => picture),
      ];
      stream.record(subject, { ...host, content, timestamp: 1 }, false);
      expect(errors).toEqual([]);
      const frame = frames.at(-1);
      if (frame?.kind !== "message") throw new Error("The row was not published");
      return frame;
    };
    const bare = published(0);
    const last = bare.message.parts.at(-1);
    expect(last?.type === "text" && last.text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
    const pictured = published(3);
    expect(pictured.message.parts).toEqual(bare.message.parts);
    expect(pictured).toEqual(bare);
    expect(size(pictured)).toBeLessThanOrEqual(frameLimit);
  }
);

test("T9 the tool-result path opens no picture part after its output's text cut", () => {
  const reads = { before: 0, after: 0 };
  const counted = (side: keyof typeof reads) => ({
    type: "image",
    mimeType: "image/png",
    get data() {
      reads[side] += 1;
      return picture.data;
    },
  });
  const after = counted("after");
  const host = {
    role: "toolResult",
    toolCallId: "call",
    toolName: "bash",
    timestamp: 1,
    content: [
      counted("before"),
      { type: "text", text: "x".repeat(2 * historyBytes) },
      ...Array.from({ length: 10_000 }, () => after),
    ],
  };
  const { message } = readable(host);
  const body = rendered(
    renderBody(
      { kind: "message", message: { ...message, toolCallId: "call", toolName: "bash" } },
      rowFacts()
    )
  );
  expect(decoded(body.plain).output.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
  expect(decoded(body.pictures)).toEqual({
    listed: [expect.objectContaining({ part: 0 })],
    omitted: 0,
  });
  expect(reads).toEqual({ before: 1, after: 0 });
});

test.each([
  ["event", { role: "event", origin: "Fixture" }],
  ["card", { role: "custom" }],
] as const)("T9 the %s path reads each part's text once", (_kind, host) => {
  const reads: number[] = [];
  const content = Array.from({ length: 50 }, (_, index) => ({
    type: "text",
    get text() {
      reads[index] = (reads[index] ?? 0) + 1;
      return `part ${index}`;
    },
  }));
  const body = rendered(renderBody(readable({ ...host, timestamp: 1, content }), rowFacts()));
  expect(decoded(body.plain).texts.at(-1)).toContain("part 49");
  expect(reads).toEqual(Array.from({ length: 50 }, () => 1));
});
