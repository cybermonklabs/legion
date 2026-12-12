import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { copyFileSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft, until } from "@legion/test-fixtures/wait";
import {
  isRequestOf,
  isSelfCheck,
  newestMessage,
  ownMessages,
  type RelayFrame,
  type Request,
  STANDIN_STREAM_ID,
  sendRelayFrame,
  transcriptRecordsIn,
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

/** The repository, and the two directories of prompts a pane's requests carry: the agent
 *  definitions whose bodies Oh My Pi puts in a `task` subagent's system prompt, and the role
 *  prompts the daemon embeds. Both are listed when a row runs, so a row names no prompt. */
const REPOSITORY = path.resolve(import.meta.dir, "..", "..", "..");
const AGENTS = path.join(REPOSITORY, "packages", "pi-legion", "agents");
const ROLES = path.join(REPOSITORY, "packages", "daemon", "internal", "prompts", "roles");

/** Where the matcher rows put the copies of the real agent files, as a run hands the matcher a
 *  copy under its scratch workspace (`scripts/e2e/codegraph-text.ts`). */
const copies = temporaryDirectory("omp-harness-agent-copies");

/** Where the matcher rows write an agent file of their own. */
const made = temporaryDirectory("omp-harness-made-agent");

/** The `*.md` files under `directory`, at any depth, sorted; throws when there are fewer than
 *  `least`, so a row over them cannot pass on a directory that moved or emptied. */
function promptFiles(directory: string, least: number): string[] {
  const files = readdirSync(directory, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(".md"))
    .sort()
    .map((name) => path.join(directory, name));
  if (files.length < least) {
    throw new Error(`${directory} holds ${files.length} *.md files, and the row needs ${least}`);
  }
  return files;
}

/** The text of an agent file below its frontmatter: the system prompt of its subagent. */
function definitionBody(file: string): string {
  const text = readFileSync(file, "utf8");
  const frontmatter = /^---\n[\s\S]*?\n---\n/.exec(text);
  if (frontmatter === null) throw new Error(`${file} has no frontmatter`);
  return text.slice(frontmatter[0].length);
}

/** A Messages request whose system prompt is `text`, in one text block. */
function systemRequest(text: string): Request {
  return { path: "/v1/messages", body: { system: [{ type: "text", text }] } };
}

// A role's turn carries its role prompt and a subagent's request its agent's body, so a line of the
// body that a role prompt or another agent file also holds would take their requests for the
// subagent's.
test("an agent's matcher takes its own subagent's request and no other agent's or role's", () => {
  const agents = promptFiles(AGENTS, 2);
  const roles = promptFiles(ROLES, 1);
  const requests = [
    ...agents.map((file) => ({ file, request: systemRequest(definitionBody(file)) })),
    ...roles.map((file) => ({ file, request: systemRequest(readFileSync(file, "utf8")) })),
  ];
  /** The repository-relative paths of the prompts whose requests `agentFile`'s matcher takes. */
  const takenBy = (agentFile: string) => {
    const matches = isRequestOf(agentFile);
    return requests
      .filter(({ request }) => matches(request))
      .map(({ file }) => path.relative(REPOSITORY, file));
  };

  // One line for each request a matcher takes, of the file itself and of a copy under the same
  // name elsewhere, so a failure names every matcher that takes another's request, and what.
  const taken: string[] = [];
  const own: string[] = [];
  for (const agent of agents) {
    const name = path.relative(REPOSITORY, agent);
    const copy = path.join(copies, path.basename(agent));
    copyFileSync(agent, copy);
    for (const [matcher, file] of [
      [name, agent],
      [`${name}, copied,`, copy],
    ] as const) {
      taken.push(...takenBy(file).map((request) => `${matcher} takes ${request}`));
      own.push(`${matcher} takes ${name}`);
    }
  }
  expect(taken).toEqual(own);
});

test("an agent file whose every line is a heading or a line another prompt holds is refused", () => {
  const [agent] = promptFiles(AGENTS, 2);
  const [role] = promptFiles(ROLES, 1);
  // A heading no prompt holds, then a real agent's body and a whole role prompt, under a name no
  // real agent file has.
  const file = path.join(made, "no-line-of-its-own.md");
  writeFileSync(
    file,
    `---\nname: no-line-of-its-own\n---\n\n# ${randomUUID()}\n\n${definitionBody(agent)}\n${readFileSync(role, "utf8")}`
  );
  expect(() => isRequestOf(file)).toThrow();
});
