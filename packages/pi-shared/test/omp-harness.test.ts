import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { deliverSubject, RelayHeader } from "@legion/envoy-client/consumer-delivery";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { timeLeft, until } from "@legion/test-fixtures/wait";
import {
  describeDifference,
  firstRequestDifference,
  isSelfCheck,
  messageStream,
  newestMessage,
  ownMessages,
  type RelayFrame,
  STANDIN_STREAM_ID,
  sendRelayFrame,
  transcriptRecordsIn,
  writeStandinProfile,
  writeStandinSkills,
} from "./omp-harness";

// The host's date/cwd reminder as the pinned Oh My Pi sent it in the stall watch's live proof, with
// the pane's local date moved on between two requests (the dump of that run, 2026-11-22).
const REMINDER =
  "<system-reminder>\nToday: 2026-11-23; current working directory: '/scratch/workspace'. Do not repeat this information in your reply.\n</system-reminder>";

const RESTART =
  "Your turn was ended because its `eval` call (toolu_msg_2_0) had been running 13 seconds with no result.";

/** A Messages request whose messages are `messages`. */
function body(...messages: unknown[]): Record<string, unknown> {
  return { messages };
}

test("the reminder sent as a message of its own after the newest message is not the newest message", () => {
  // The restart turn's request in that run: the agent's own message, then the reminder alone.
  const request = body(
    { role: "user", content: [{ type: "tool_result", tool_use_id: "toolu_1", content: "ok" }] },
    { role: "user", content: [{ type: "text", text: RESTART }] },
    {
      role: "user",
      content: [{ type: "text", text: REMINDER, cache_control: { type: "ephemeral" } }],
    }
  );
  expect(newestMessage(request)).toContain("Your turn was ended because");
  expect(ownMessages(request)).toHaveLength(2);
});

test("the reminder ahead of a user turn is taken off, in each form the host sends it", () => {
  // Joined into one text, as the host sends a text-only model a message's blocks.
  expect(
    ownMessages(
      body({ role: "user", content: [{ type: "text", text: `${REMINDER}\nSecond question.` }] })
    )
  ).toEqual([{ role: "user", content: [{ type: "text", text: "Second question." }] }]);
  // A string content, prefixed with a blank line.
  expect(ownMessages(body({ role: "user", content: `${REMINDER}\n\nSecond question.` }))).toEqual([
    { role: "user", content: "Second question." },
  ]);
  // A text block of its own ahead of the turn's blocks.
  expect(
    ownMessages(
      body({
        role: "user",
        content: [
          { type: "text", text: REMINDER },
          { type: "text", text: "Second question." },
        ],
      })
    )
  ).toEqual([{ role: "user", content: [{ type: "text", text: "Second question." }] }]);
});

test("a message that only quotes a reminder, or carries none, is left as it is", () => {
  const quoted = { role: "user", content: [{ type: "text", text: `Look: ${REMINDER}` }] };
  const plain = { role: "assistant", content: [{ type: "text", text: "Done." }] };
  expect(ownMessages(body(quoted, plain))).toEqual([quoted, plain]);
  expect(newestMessage(body())).toBe("null");
});

test("a side question is a side question when the host sends its reminder after it", () => {
  const question = {
    role: "user",
    content: [{ type: "text", text: "<btw>\nWhat is up?\n</btw>" }],
  };
  const reminder = { role: "user", content: [{ type: "text", text: REMINDER }] };
  const turn = { role: "user", content: [{ type: "text", text: "Go on." }] };
  const path = "/anthropic/v1/messages";
  expect(isSelfCheck({ path, body: body(question, reminder) })).toBe(true);
  // A turn after a side question's exchange is no side question.
  expect(isSelfCheck({ path, body: body(question, turn, reminder) })).toBe(false);
});

test("a transcript's entries of one custom type carry the moment the host wrote each", () => {
  const entries = [
    { type: "custom", customType: "probe", timestamp: "2026-11-28T10:00:00.000Z", data: { n: 1 } },
    { type: "message", timestamp: "2026-11-28T10:00:00.500Z" },
    { type: "custom", customType: "other", timestamp: "2026-11-28T10:00:01.000Z", data: 2 },
    { type: "custom", customType: "probe", timestamp: "2026-11-28T10:00:02.250Z" },
  ];
  expect(transcriptRecordsIn(entries, "probe")).toEqual([
    { at: Date.parse("2026-11-28T10:00:00.000Z"), data: { n: 1 } },
    { at: Date.parse("2026-11-28T10:00:02.250Z"), data: undefined },
  ]);
  // An entry of the type with no moment of its own is no record of when the host acted.
  expect(() =>
    transcriptRecordsIn([{ type: "custom", customType: "probe", data: 3 }], "probe")
  ).toThrow("a probe entry carries no timestamp");
});

// The parts of the Messages requests below, each with its serialization's length in UTF-8 bytes.
// 77: {"name":"read","description":"Read a file.","input_schema":{"type":"object"}}
const TOOL = { name: "read", description: "Read a file.", input_schema: { type: "object" } };
// 63: {"type":"text","text":"You are a stand-in — answer briefly."}, whose dash is 3 bytes and one
// UTF-16 unit.
const PERSONA = { type: "text", text: "You are a stand-in — answer briefly." };
// 45: {"type":"text","text":"Today is 2026-11-29."}
const DATE = { type: "text", text: "Today is 2026-11-29." };

/** A prompt-cache breakpoint, which a block carries beside its other keys and which no length above
 * counts. */
const MARK = { cache_control: { type: "ephemeral" } };

function userMessage(text: string, marked = false): Record<string, unknown> {
  return { role: "user", content: [{ type: "text", text, ...(marked ? MARK : {}) }] };
}

function assistantMessage(text: string): Record<string, unknown> {
  return { role: "assistant", content: [{ type: "text", text }] };
}

/** A Messages request with `TOOL` as its one tool and `system` and `messages` as given. */
function request(system: unknown[], messages: unknown[]): Record<string, unknown> {
  return { model: "standin-model", max_tokens: 8000, tools: [TOOL], system, messages };
}

/** `firstRequestDifference(previous, next)` as a failing row prints it, or undefined. */
function difference(
  previous: Record<string, unknown>,
  next: Record<string, unknown>
): string | undefined {
  const found = firstRequestDifference(previous, next);
  return found === undefined ? undefined : describeDifference(found);
}

test("a request that repeats the one before and appends messages to it repeats it", () => {
  const system = [{ ...PERSONA, ...MARK }, DATE];
  const previous = request(system, [userMessage("First question.", true)]);
  const next = request(system, [
    userMessage("First question.", true),
    assistantMessage("An answer."),
    userMessage("Next."),
  ]);
  expect(difference(previous, next)).toBeUndefined();
  // A string `system` is one block, and a request can repeat itself whole.
  const plain = { system: "You are a stand-in.", messages: [userMessage("First question.")] };
  expect(difference(plain, plain)).toBeUndefined();
});

test("a changed first message differs at its first changed byte, counted in UTF-8 bytes", () => {
  const system = [{ ...PERSONA, ...MARK }, DATE];
  const previous = request(system, [userMessage("First question.")]);
  const next = request(system, [userMessage("Fresh question."), userMessage("Next.")]);
  // 77 + 63 + 45 bytes of the tool and the system blocks, then the 50 bytes the two messages
  // share: {"role":"user","content":[{"type":"text","text":"F
  expect(firstRequestDifference(previous, next)).toEqual({
    offset: 235,
    part: "messages",
    block: 0,
  });
  expect(difference(previous, next)).toBe("first difference at byte 235 in messages block 0");
});

test("a changed system block differs, though every message after it is the same", () => {
  const messages = [userMessage("First question.")];
  const previous = request([{ ...PERSONA, ...MARK }, DATE], messages);
  const next = request(
    [
      { ...PERSONA, ...MARK },
      { ...DATE, text: "Today is 2026-11-30." },
    ],
    messages
  );
  // 77 + 63 bytes of the tool and the first system block, then the 40 bytes the two dates share:
  // {"type":"text","text":"Today is 2026-11-
  expect(firstRequestDifference(previous, next)).toEqual({ offset: 180, part: "system", block: 1 });
});

test("a cache_control marker that moved to another block is no difference", () => {
  const previous = request(
    [{ ...PERSONA, ...MARK }, DATE],
    [userMessage("First question.", true), assistantMessage("An answer."), userMessage("Next.")]
  );
  const next = request(
    [PERSONA, { ...DATE, ...MARK }],
    [userMessage("First question."), assistantMessage("An answer."), userMessage("Next.", true)]
  );
  expect(difference(previous, next)).toBeUndefined();
});

test("a message's string content is the one text block it stands for", () => {
  const system = [{ ...PERSONA, ...MARK }, DATE];
  // The host sends a user message as a text block while it carries the breakpoint, and as a string
  // once the breakpoint has moved on.
  const previous = request(system, [userMessage("First question.", true)]);
  const next = request(system, [
    { role: "user", content: "First question." },
    assistantMessage("An answer."),
    userMessage("Next.", true),
  ]);
  expect(difference(previous, next)).toBeUndefined();
  // Another text still differs at its first changed byte, counted in the text block it stands
  // for: 77 + 63 + 45 bytes, then the 50 the two messages share:
  // {"role":"user","content":[{"type":"text","text":"F
  const fresh = request(system, [{ role: "user", content: "Fresh question." }]);
  expect(firstRequestDifference(previous, fresh)).toEqual({
    offset: 235,
    part: "messages",
    block: 0,
  });
});

const profiles = temporaryDirectories("omp-harness-profile-");

test("a reasoning stand-in's models.yml row reasons with explicit adaptive thinking", async () => {
  const home = profiles();
  mkdirSync(join(home, ".omp", "agent"), { recursive: true });
  await writeStandinProfile(home, "http://127.0.0.1:1", [], {
    providers: [
      { provider: "standin", models: ["claude-opus-5-5"], reasoning: true },
      { provider: "plain", models: ["plain-model"] },
    ],
  });
  const models = Bun.YAML.parse(
    readFileSync(join(home, ".omp", "agent", "models.yml"), "utf8")
  ) as {
    providers: Record<string, { models: Record<string, unknown>[] }>;
  };
  const [bound] = models.providers.standin?.models ?? [];
  expect(bound).toMatchObject({ id: "claude-opus-5-5", reasoning: true });
  expect(bound?.thinking).toEqual({
    mode: "anthropic-adaptive",
    efforts: ["low", "medium", "high"],
  });
  // A provider that does not ask keeps the row every other case runs on.
  const [plain] = models.providers.plain?.models ?? [];
  expect(plain).toMatchObject({ id: "plain-model", reasoning: false });
  expect(plain).not.toHaveProperty("thinking");
});

/** The usage `message_start` and `message_delta` report in a stream `messageStream` wrote. */
function streamUsage(stream: string): {
  readonly start: Record<string, unknown>;
  readonly delta: Record<string, unknown>;
} {
  const events = stream
    .split("\n\n")
    .filter((event) => event !== "")
    .map((event) => {
      const match = /^event: (.+)\ndata: (.+)$/.exec(event);
      if (match?.[1] === undefined || match[2] === undefined) {
        throw new Error(`not one SSE event: ${event}`);
      }
      return { name: match[1], data: JSON.parse(match[2]) as Record<string, unknown> };
    });
  const start = events.find(({ name }) => name === "message_start")?.data.message as
    | { readonly usage?: Record<string, unknown> }
    | undefined;
  const delta = events.find(({ name }) => name === "message_delta")?.data as
    | { readonly usage?: Record<string, unknown> }
    | undefined;
  return { start: start?.usage ?? {}, delta: delta?.usage ?? {} };
}

test("a reply reports prompt-cache usage only when given it, its write as the five-minute split", () => {
  const blocks = [{ type: "text", text: "Done." }] as const;
  const cached = streamUsage(messageStream(blocks, "msg_1", 7, { cache: { read: 40, write: 12 } }));
  expect(cached.start).toEqual({
    input_tokens: 7,
    output_tokens: 1,
    cache_read_input_tokens: 40,
    cache_creation_input_tokens: 12,
    cache_creation: { ephemeral_5m_input_tokens: 12, ephemeral_1h_input_tokens: 0 },
  });
  // The provider takes a count the delta gives over the start's, so the delta gives none.
  expect(cached.delta).toEqual({ output_tokens: 1 });

  const plain = streamUsage(messageStream(blocks, "msg_1"));
  expect(plain.start).toEqual({ input_tokens: 5, output_tokens: 1 });
  expect(plain.delta).toEqual({ output_tokens: 1 });
});

/** The frontmatter and body of `name`'s SKILL.md under `home`'s profile, split where Oh My Pi's
 *  `parseFrontmatter` splits them. */
function skillFile(home: string, name: string): { frontmatter: unknown; body: string } {
  const text = readFileSync(join(home, ".omp", "agent", "skills", name, "SKILL.md"), "utf8");
  const match = /^---\n([\s\S]*?)\n---\n([\s\S]*)$/.exec(text);
  if (match?.[1] === undefined || match[2] === undefined) {
    throw new Error(`no frontmatter in ${name}'s SKILL.md:\n${text}`);
  }
  return { frontmatter: Bun.YAML.parse(match[1]), body: match[2].trim() };
}

test("the profile's skills are the list the newest call names, each with its name and description", () => {
  const home = profiles();
  const colon = "Use for alpha: a description with a colon.";
  writeStandinSkills(home, [
    { name: "alpha", description: colon, body: "Alpha's steps." },
    { name: "beta", description: "Use for beta." },
  ]);
  expect(skillFile(home, "alpha")).toEqual({
    frontmatter: { name: "alpha", description: colon },
    body: "Alpha's steps.",
  });
  expect(skillFile(home, "beta")).toEqual({
    frontmatter: { name: "beta", description: "Use for beta." },
    body: "",
  });

  // A later life of the session that names another list sees only that list.
  writeStandinSkills(home, [{ name: "beta", description: "Use for beta." }]);
  expect(readdirSync(join(home, ".omp", "agent", "skills"))).toEqual(["beta"]);
});

/**
 * A relay frame over a NATS connection whose `answer` makes the outcome of each request, numbered
 * from 1, recording each request's subject and timeout, what the row had left when the request
 * was made (`timeLeft()`), and the header set it was sent with. `asks` counts the reads of
 * `stopped.error`: at this head the send's wait reads it once at each ask while the run goes on,
 * so two reads after the ask that sent are two asks after it. `end` makes the run's end what the
 * next read finds. A row that proves a frame is not sent again counts the requests the rig was
 * sent (`sent`), which a resend fails; `asks` only says when that count is read.
 */
function relayRig(answer: (attempt: number) => Promise<{ readonly data: Uint8Array }>) {
  const sent: {
    readonly subject: string;
    readonly timeout: number | undefined;
    readonly left: number;
  }[] = [];
  const headerSets: Map<string, string>[] = [];
  let asks = 0;
  let ended: unknown;
  const frame: RelayFrame = {
    connection: {
      request: (subject, _payload, options) => {
        sent.push({ subject, timeout: options?.timeout, left: timeLeft() });
        return answer(sent.length);
      },
    },
    newHeaders: () => {
      const headers = new Map<string, string>();
      headerSets.push(headers);
      return headers;
    },
    sessionID: "ses_relay",
    subject: "notifications.agent.ses_relay",
    payload: new TextEncoder().encode("{}"),
    seq: 7,
    storedAt: "2026-11-28T10:00:00.000000000Z",
    stopped: {
      get error() {
        asks += 1;
        return ended;
      },
    },
  };
  return {
    frame,
    sent,
    headerSets,
    asks: () => asks,
    end: (error: unknown) => {
      ended = error;
    },
  };
}

/** nats.js's answer to a request no one has subscribed for: no responders, its code "503". */
function noResponders(): Promise<never> {
  return Promise.reject(Object.assign(new Error("503"), { code: "503" }));
}

test("a frame goes again, as the one frame it is, until the session has subscribed, and the send answers its take", async () => {
  const rig = relayRig((attempt) =>
    attempt < 3 ? noResponders() : Promise.resolve({ data: new TextEncoder().encode("received") })
  );
  expect(await sendRelayFrame(rig.frame)).toBe("received");

  expect(rig.sent.map(({ subject }) => subject)).toEqual(
    Array(3).fill(deliverSubject("ses_relay"))
  );
  // Each request may wait as long as the row has left, in whole milliseconds and never below the
  // 1 ms nats.js accepts: its timeout is the floor of what the row had left when it was made,
  // which the rig reads a moment after the send read it.
  for (const { timeout, left } of rig.sent) {
    expect(Number.isInteger(timeout) && (timeout ?? 0) >= 1, `timeout ${timeout}`).toBe(true);
    expect(
      Math.abs((timeout ?? 0) - Math.floor(left)),
      `timeout ${timeout}, left ${left}`
    ).toBeLessThanOrEqual(1);
  }
  expect(rig.headerSets.map((headers) => Object.fromEntries(headers))).toEqual(
    Array(3).fill({
      [RelayHeader.subject]: "notifications.agent.ses_relay",
      [RelayHeader.streamSeq]: "7",
      [RelayHeader.streamID]: STANDIN_STREAM_ID,
      [RelayHeader.delivered]: "1",
      [RelayHeader.storedAt]: "2026-11-28T10:00:00.000000000Z",
    })
  );
});

test("a run that ended fails the send at once, while its request still waits", async () => {
  const rig = relayRig(() => new Promise(() => {}));
  const sending = sendRelayFrame(rig.frame);
  await until("the send to make its request", () => rig.sent.length === 1);

  const ended = new Error("omp exited");
  rig.end(ended);
  await expect(sending).rejects.toBe(ended);
  expect(rig.sent).toHaveLength(1);
});

// Each request waits as long as the row has left, so nats.js ending one at its own timeout
// (`code: "TIMEOUT"`) is the row's deadline arriving, and the frame is not sent again.
test("a request that ended at its own timeout is not sent again", async () => {
  const rig = relayRig(() =>
    Promise.reject(Object.assign(new Error("TIMEOUT"), { code: "TIMEOUT" }))
  );
  const sending = sendRelayFrame(rig.frame);
  // The first ask sends; the request's answer settles before the wait's next ask, so the two asks
  // after it each found the timeout and sent nothing.
  await until("the send's wait to ask twice after the ask that sent", () => rig.asks() >= 3);

  const ended = new Error("omp exited");
  rig.end(ended);
  await expect(sending).rejects.toBe(ended);
  expect(rig.sent).toHaveLength(1);
});
