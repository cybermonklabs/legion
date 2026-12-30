import { heapStats } from "bun:jsc";
import { describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { setImmediate } from "node:timers/promises";
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  readAgentStreamImagePiece,
} from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { materializedHistory, SESSION } from "../test/history-pages";
import { AgentStreamPublisher } from "./agent-stream";

const SUBJECT = `agentstream.${SESSION}.frames`;
const { historyBytes, historyMessages, partChars, toolChars } = AGENT_STREAM_LIMITS;
const SUFFIX = AGENT_STREAM_TRUNCATION_SUFFIX.length;
const RING_BYTES = 16 * historyBytes;
const HEAP_SLACK = 2 * 1024 * 1024;

const picture = (bytes: number): string => randomBytes(bytes).toString("base64");

const result = (
  timestamp: number,
  of: number,
  output: readonly string[],
  data?: string,
  more: readonly unknown[] = []
) => ({
  content: [
    ...output.map((text) => ({ text, type: "text" })),
    ...(data === undefined ? [] : [{ data, mimeType: "image/png", type: "image" }]),
    ...more,
  ],
  isError: false,
  role: "toolResult",
  timestamp,
  toolCallId: `call-${of}`,
  toolName: "bash",
});

function clobberedStack(depth: number): number {
  const slots = [depth, depth + 1, depth + 2, depth + 3];
  return depth === 0 ? 0 : (slots[depth % 4] ?? 0) + clobberedStack(depth - 1);
}

async function heapBytes(): Promise<number> {
  let least = Number.POSITIVE_INFINITY;
  for (let attempt = 0; attempt < 3; attempt += 1) {
    await setImmediate();
    clobberedStack(512);
    Bun.gc(true);
    least = Math.min(least, heapStats().heapSize);
  }
  return least;
}

function journaled(stream: AgentStreamPublisher, rows: number, row: (index: number) => unknown) {
  let recorded = 0;
  for (let index = 0; index < rows; index += 1) {
    if (stream.record(SUBJECT, row(index), false, undefined, "journal")) recorded += 1;
  }
  return recorded;
}

const unique = (index: number, chars: number) => `${index} `.padEnd(chars, "x");
const hex = (chars: number) => randomBytes(chars / 2).toString("hex");
const assistant = (timestamp: number, content: unknown) => ({
  content,
  role: "assistant",
  timestamp,
});
const pictures = (count: number, data: () => string) =>
  Array.from({ length: count }, () => ({ data: data(), mimeType: "image/png", type: "image" }));

const SHAPES: readonly (readonly [string, number, (index: number) => unknown])[] = [
  [
    "thirty-two full parts",
    historyMessages,
    (index) =>
      assistant(
        index,
        Array.from({ length: 32 }, (_, part) => ({
          text: unique(index * 32 + part, partChars),
          type: "text",
        }))
      ),
  ],
  [
    "twenty thousand empty parts",
    20,
    (index) =>
      assistant(
        index,
        Array.from({ length: 20_000 }, () => ({ text: "", type: "text" }))
      ),
  ],
  [
    "a hundred thousand pictures it does not list",
    20,
    (index) =>
      result(
        index,
        index,
        ["many"],
        undefined,
        pictures(100_000, () => "AQID")
      ),
  ],
  [
    "large pictures",
    20,
    (index) =>
      result(
        index,
        index,
        ["shot"],
        undefined,
        pictures(4, () => picture(192 * 1024))
      ),
  ],
  [
    "twenty thousand empty notes",
    20,
    (index) => ({
      content: "Envoy message",
      delivered: { body: "short", notes: Array.from({ length: 20_000 }, () => ""), sender: "A" },
      role: "user",
      timestamp: index,
    }),
  ],
  [
    "long tool ids and names",
    historyMessages,
    (index) => ({
      ...result(index, index, ["short"]),
      toolCallId: hex(200_000),
      toolName: hex(1_000),
    }),
  ],
  [
    "short slices of large strings",
    20,
    (index) => assistant(index, [{ text: hex(2_000_000).slice(0, 1_024), type: "text" }]),
  ],
  [
    "long tool titles and ids in a call",
    20,
    (index) =>
      assistant(index, [
        {
          arguments: { title: hex(2_000_000) },
          id: hex(1_000_000),
          name: "read",
          type: "toolCall",
        },
      ]),
  ],
];

function cardText(body: string): string {
  return renderInbound(
    JSON.stringify({
      dedupe_key: "dispatch-1",
      event_id: "dispatch-1",
      issued_at: 1,
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: "CORE-1",
          payload: {
            author: { id: "alice", kind: "user" },
            body,
            created_at: "2026-09-12T00:00:00Z",
            deliveries: [],
            id: "44444444-4444-4444-8444-444444444444",
            in_reply_to: null,
            issue_key: "CORE-1",
            target: `session:${SESSION}`,
          },
          type: "message.created",
        },
        delivery: { attempt: 1, mode: "steer" },
      }),
      payload_summary: body,
      source: "dispatch",
      source_event_id: "1",
      topic: `notifications.agent.${SESSION}`,
      trace_id: "dispatch-1",
    }),
    SESSION
  ).content;
}

function conversation(): unknown[] {
  const long = (seed: string, chars: number) => `${seed} `.repeat(chars / (seed.length + 1) + 1);
  const small = picture(300);
  return [
    { content: "Plain words.", role: "user", timestamp: 1 },
    {
      content: [
        { text: "Here is the screen.", type: "text" },
        { data: small, mimeType: "image/png", type: "image" },
      ],
      role: "user",
      timestamp: 2,
    },
    {
      content: [
        { thinking: "Read it first.", type: "thinking" },
        { text: "Reading.", type: "text" },
        { arguments: { path: "/srv/a.png" }, id: "read-3", name: "read", type: "toolCall" },
      ],
      model: "a-model",
      provider: "a-provider",
      role: "assistant",
      timestamp: 3,
    },
    result(4, 3, ["Read image file [image/png]"], small),
    {
      content: [
        { thinking: long("ponder", partChars * 2), type: "thinking" },
        { text: long("answer", partChars + SUFFIX), type: "text" },
        { text: `${"a".repeat(partChars - 1)}😀${"b".repeat(SUFFIX)}`, type: "text" },
        {
          arguments: { command: long("echo", toolChars * 3), env: { MODE: long("x", toolChars) } },
          id: "bash-5",
          name: "bash",
          type: "toolCall",
        },
      ],
      role: "assistant",
      timestamp: 5,
    },
    result(6, 5, [long("first", toolChars / 2), long("second", toolChars), "third"], small),
    result(7, 7, [`${"c".repeat(toolChars)}${AGENT_STREAM_TRUNCATION_SUFFIX}`]),
    {
      content: [{ text: cardText("Ship the fix.\n\nThen tell me."), type: "text" }],
      customType: "envoy-message",
      details: {
        dispatchMessageId: "44444444-4444-4444-8444-444444444444",
        event_id: "dispatch-1",
      },
      display: true,
      role: "custom",
      timestamp: 8,
    },
    {
      content: "Envoy message",
      delivered: { body: long("body", 4_000), notes: ["note: kept"], sender: "Architect" },
      role: "user",
      timestamp: 9,
    },
    ...Array.from({ length: 40 }, (_, index) => ({
      content: [
        { text: long(`filler ${index}`, partChars), type: "text" },
        { text: long(`more ${index}`, partChars), type: "text" },
      ],
      role: "assistant",
      timestamp: 10 + index,
    })),
  ];
}

interface Viewed {
  readonly published: AgentStreamFrame[];
  readonly stream: AgentStreamPublisher;
}

function viewed(
  messages: readonly unknown[],
  secret: Uint8Array,
  record: (stream: AgentStreamPublisher, message: unknown) => void
): Viewed {
  const published: AgentStreamFrame[] = [];
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: (_subject, payload) => {
      const { transcriptSources: _sources, ...frame } = JSON.parse(payload);
      published.push(frame);
    },
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(SESSION, { read: () => materializedHistory(messages) }, () => false, secret);
  stream.noteViewer();
  for (const message of messages) record(stream, message);
  return { published, stream };
}

function cursors(frames: readonly AgentStreamFrame[]): string[] {
  return frames.flatMap((frame) => {
    const images =
      frame.kind === "message"
        ? frame.message.images
        : frame.kind === "tool-result"
          ? frame.result.images
          : undefined;
    return (images ?? []).map(({ cursor }) => cursor);
  });
}

async function joined(stream: AgentStreamPublisher, cursor: string): Promise<string> {
  const pieces: AgentStreamHistoryPage[] = [];
  let next: string | undefined = cursor;
  while (next !== undefined) {
    const piece = readAgentStreamImagePiece(await stream.history(SESSION, next), SESSION);
    if (piece === undefined) throw new Error(`no piece answers ${next}`);
    pieces.push(piece);
    next = piece.image.next;
  }
  return pieces.map((piece) => piece.image?.data ?? "").join("");
}

const FILLER = assistant(1_000, [{ text: "filler", type: "text" }]);

function published(raw: unknown, source?: "journal", secret?: Uint8Array): Viewed {
  const shown = viewed([FILLER], secret ?? randomBytes(32), () => undefined);
  shown.published.length = 0;
  shown.stream.record(SUBJECT, raw, false, undefined, source);
  return shown;
}

function ignoredFieldCard(padding: number): string {
  return [
    "envoy:",
    "  id: id",
    "  from: Dispatch",
    "  dispatch:",
    "    type: message.created",
    "    actor:",
    "      id: alice",
    "      kind: user",
    "    payload:",
    "      body: A short message.",
    `      ignored: "padding\\n${"x".repeat(padding)}"`,
  ].join("\n");
}

describe("a message the live view holds once Oh My Pi has written it", () => {
  for (const [shape, rows, row] of SHAPES) {
    test(`the ring holds no more than a fixed budget of messages with ${shape}`, async () => {
      const stream = new AgentStreamPublisher({
        journalOrder: true,
        now: () => 1_000,
        publish: () => undefined,
        transcriptSources: () => ({ kind: "none" }),
      });
      const before = await heapBytes();
      const recorded = journaled(stream, rows, row);
      const held = (await heapBytes()) - before;

      expect(recorded).toBe(rows);
      expect(held).toBeLessThan(RING_BYTES + HEAP_SLACK);
      stream.noteViewer();
      expect(stream.replay(SESSION).frames.length).toBeGreaterThan(0);
    });
  }

  test("a card shows its message whatever the size of its body or of a field it does not show", () => {
    const large = cardText(`Visible start\n${"x".repeat(historyBytes + 128)}\nVisible end`);
    for (const content of [large, ignoredFieldCard(historyBytes + 32)]) {
      const card = {
        content,
        customType: "envoy-message",
        details: { dispatchMessageId: "dm", event_id: "ID" },
        display: true,
        role: "custom",
        timestamp: 1,
      };
      const secret = randomBytes(32);
      const raw = published(card, undefined, secret).published;
      const written = published(card, "journal", secret).published;

      expect(raw).toHaveLength(1);
      const [frame] = raw;
      expect(frame?.kind === "message" && frame.message.sender).toBeString();
      expect(written).toEqual(raw);
    }
  });

  test("a reply longer than a frame shows the parts that fit and the truncation marker", async () => {
    const reply = assistant(1, [
      ...Array.from({ length: 40 }, (_, index) => ({
        text: unique(index, partChars),
        type: "text",
      })),
      { text: "tail", type: "text" },
    ]);
    const anchor = assistant(2, [{ text: "anchor", type: "text" }]);
    const secret = randomBytes(32);
    const live = viewed([reply, anchor], secret, (stream, message) =>
      stream.record(SUBJECT, message, false)
    );
    const written = viewed([reply, anchor], secret, (stream, message) =>
      stream.record(SUBJECT, message, false, undefined, "journal")
    );

    const [frame] = written.published;
    if (frame?.kind !== "message") throw new Error("Expected the reply's frame");
    expect(frame.message.parts.length).toBeLessThanOrEqual(41);
    expect(frame.message.parts.at(-1)).toEqual({
      text: AGENT_STREAM_TRUNCATION_SUFFIX,
      type: "text",
    });
    expect(JSON.stringify(frame).length).toBeLessThanOrEqual(historyBytes);
    const replyFrame = (frames: readonly AgentStreamFrame[] = []) =>
      frames.find((each) => each.kind === "message" && each.message.id === frame.message.id);
    const liveReplay = live.stream.replay(SESSION);
    expect(liveReplay.earlier).toBeString();
    const paged = replyFrame(
      (await live.stream.history(SESSION, liveReplay.earlier ?? ""))?.frames
    );
    expect(paged).toBeDefined();
    const replay = written.stream.replay(SESSION);
    const shown =
      replyFrame(replay.frames) ??
      replyFrame((await written.stream.history(SESSION, replay.earlier ?? ""))?.frames);
    expect(shown).toEqual(paged);
  });

  test("a picture of a written message answers before the transcript holds its row", async () => {
    const data = picture(600_000);
    const shown = { data, mimeType: "image/png", type: "image" };
    for (const message of [
      { content: [{ text: "before", type: "text" }, shown], role: "user", timestamp: 1 },
      result(1, 1, ["before"], data),
    ]) {
      const { published: frames, stream } = published(message, "journal");
      const listed = cursors(frames);

      expect(listed).toHaveLength(1);
      expect(await joined(stream, listed[0] ?? "")).toBe(data);
    }
  });

  for (const commit of ["record", "restore"] as const) {
    test(`written rows keep no live message when a ${commit} commits them`, async () => {
      const stream = new AgentStreamPublisher({
        journalOrder: true,
        now: () => 1_000,
        publish: () => undefined,
        transcriptSources: () => ({ kind: "none" }),
      });
      const reads = { count: 0 };
      const rows = historyMessages;
      const chars = 200_000;
      const before = await heapBytes();
      for (let at = 1; at <= rows; at += 1) {
        const body = [{ text: hex(chars), type: "text" }];
        const live = {
          get content() {
            reads.count += 1;
            return body;
          },
          role: "assistant",
          timestamp: at,
        };
        stream.record(SUBJECT, live, false);
      }
      const written = Array.from({ length: rows }, (_, index) =>
        assistant(index + 1, [{ text: "written words", type: "text" }])
      );
      if (commit === "restore") stream.restore(written);
      else
        for (const journal of written) stream.record(SUBJECT, journal, false, undefined, "journal");
      const committed = reads.count;
      const held = (await heapBytes()) - before;

      expect(rows * chars).toBeGreaterThan(2 * (RING_BYTES + HEAP_SLACK));
      expect(held).toBeLessThan(RING_BYTES + HEAP_SLACK);
      stream.noteViewer();
      expect(stream.replay(SESSION).frames.at(-1)).toMatchObject({ message: { id: `a${rows}` } });
      expect(reads.count).toBe(committed);
    });
  }

  test("a viewer gets the same frames, pages and pictures from it as from the message itself", async () => {
    const messages = conversation();
    const secret = randomBytes(32);
    const live = viewed(messages, secret, (stream, message) =>
      stream.record(SUBJECT, message, false)
    );
    const written = viewed(messages, secret, (stream, message) =>
      stream.record(SUBJECT, message, false, undefined, "journal")
    );

    expect(live.published).toHaveLength(messages.length);
    expect(written.published).toEqual(live.published);
    const replay = written.stream.replay(SESSION);
    expect(replay.frames.length).toBeGreaterThan(0);
    expect(replay).toEqual(live.stream.replay(SESSION));
    expect(replay.earlier).toBeString();
    const page = await written.stream.history(SESSION, replay.earlier ?? "");
    expect(page?.frames.length).toBeGreaterThan(0);
    expect(page).toEqual(await live.stream.history(SESSION, replay.earlier ?? ""));
    const listed = cursors(written.published);
    expect(listed).toHaveLength(3);
    for (const cursor of listed) {
      expect(await joined(written.stream, cursor)).toBe(await joined(live.stream, cursor));
    }
  });

  test("it is restored with the same frames as the message itself", () => {
    const messages = conversation();
    const secret = randomBytes(32);
    const live = viewed(messages, secret, (stream, message) =>
      stream.record(SUBJECT, message, false)
    );
    const restored = viewed([], secret, () => undefined);
    restored.stream.restore(messages);

    const unsequenced = (frames: readonly AgentStreamFrame[]) =>
      frames.map(({ seq: _seq, ...frame }) => frame);
    const shown = unsequenced(live.stream.replay(SESSION).frames);
    expect(shown.length).toBeGreaterThan(1);
    expect(unsequenced(restored.stream.replay(SESSION).frames)).toEqual(shown);
  });
});
