import { describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import * as path from "node:path";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { RelayHeader } from "@legion/envoy-client/relay-frame";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { timeLeft, until } from "@legion/test-fixtures/wait";
import { errors } from "@nats-io/nats-core";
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

// People's answers as pi-envoy appends them: the failure line a read that missed its 800 ms
// appends, as the pr-10206 merge group's request carried it, and a list from its marker to its
// closing sentence (session-answers.ts, session-answers-context.ts).
const FAILURE_LINE =
  "[Dispatch: people's answers from the last 72 hours could not be read (Dispatch did not answer within 800 ms); run `dispatch answers`.]";
const LIST_MARKER =
  "[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]";
const LIST_END =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const LIST_TEXT = `${LIST_MARKER}\n\n2026-12-18T18:05:20.181Z · user alice · answered your ask\nA second answer.`;
// An update of earlier lists (session-answers-delta.ts): the new items, then a notice whose first
// line says they add to earlier lists, its read's status, and the items gone from the read.
const UPDATE_NOTICE = [
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.",
  "This read succeeded; it replaces earlier read-failure lines.",
  "Items no longer in the latest read: message 3f1c.",
].join("\n");

test("people's answers after the newest message are not the newest message, in each form pi-envoy appends them", () => {
  const turn = { role: "user", content: [{ type: "text", text: "Settle now." }] };
  const forms = [
    { role: "user", content: FAILURE_LINE },
    { role: "user", content: [{ type: "text", text: FAILURE_LINE }] },
    // A list's two blocks, and the same list as one string, as the host joins them.
    {
      role: "user",
      content: [
        { type: "text", text: LIST_TEXT },
        { type: "text", text: LIST_END, cache_control: { type: "ephemeral" } },
      ],
    },
    { role: "user", content: `${LIST_TEXT}\n${LIST_END}` },
    // An update's two blocks, and the same update as one string.
    {
      role: "user",
      content: [
        { type: "text", text: LIST_TEXT },
        { type: "text", text: UPDATE_NOTICE },
      ],
    },
    { role: "user", content: `${LIST_TEXT}\n${UPDATE_NOTICE}` },
  ];
  for (const answers of forms) {
    expect(newestMessage(body(turn, answers))).toBe(JSON.stringify(turn));
    expect(ownMessages(body(turn, answers))).toHaveLength(2);
  }
  expect(newestMessage(body({ role: "user", content: FAILURE_LINE }))).toBe("null");
});

test("a message that only begins like people's answers is the newest message", () => {
  const turn = { role: "user", content: [{ type: "text", text: "Settle now." }] };
  const kept = [
    // The failure line cut short, and the failure line with a request after it in one message.
    { role: "user", content: FAILURE_LINE.slice(0, -2) },
    { role: "user", content: `${FAILURE_LINE}\nSettle now.` },
    // The failure line's block beside a block of the turn's own.
    {
      role: "user",
      content: [
        { type: "text", text: FAILURE_LINE },
        { type: "text", text: "Settle now." },
      ],
    },
    // A list's marker with no closing sentence, and one with words after the sentence.
    { role: "user", content: `${LIST_MARKER} and then a request.` },
    { role: "user", content: `${LIST_TEXT}\n${LIST_END}\nSettle now.` },
    // An update with words after its notice, and one whose notice has no status line.
    { role: "user", content: `${LIST_TEXT}\n${UPDATE_NOTICE}\nSettle now.` },
    { role: "user", content: `${LIST_TEXT}\n${UPDATE_NOTICE.split("\n")[0]}` },
    // The failure line as the assistant's words.
    { role: "assistant", content: [{ type: "text", text: FAILURE_LINE }] },
    // A message quoting the line.
    { role: "user", content: `Read this: ${FAILURE_LINE}` },
  ];
  for (const message of kept) {
    expect(newestMessage(body(turn, message))).toBe(JSON.stringify(message));
  }
  // A side question before a request that only begins like the failure line is not the newest.
  const question = {
    role: "user",
    content: [{ type: "text", text: "<btw>\nWhat is up?\n</btw>" }],
  };
  const request: Request = {
    path: "/anthropic/v1/messages",
    body: body(question, { role: "user", content: `${FAILURE_LINE}\nSettle now.` }),
  };
  expect(isSelfCheck(request)).toBe(false);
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
 * from 1, recording each request's subject and timeout, what the row had left (`timeLeft()`) at
 * the ask that sent it (`before`) and when the request was made (`left`), and the header set it
 * was sent with. `asks` counts the reads of `stopped.error`: at this head the send's wait reads it
 * once at each ask while the run goes on, just before the ask sends, so two reads after the ask
 * that sent are two asks after it. `end` makes the run's end what the next read finds. A row that
 * proves a frame is not sent again counts the requests the rig was sent (`sent`), which a resend
 * fails; `asks` only says when that count is read.
 */
function relayRig(answer: (attempt: number) => Promise<{ readonly data: Uint8Array }>) {
  const sent: {
    readonly subject: string;
    readonly timeout: number | undefined;
    readonly before: number;
    readonly left: number;
  }[] = [];
  const headerSets: Map<string, string>[] = [];
  let asks = 0;
  // What the row had left at the latest ask, which the next request uses up: a request with no
  // ask of its own before it compares against nothing (NaN), and fails the row that checks it.
  let leftAtAsk = Number.NaN;
  let ended: unknown;
  const frame: RelayFrame = {
    connection: {
      request: (subject, _payload, options) => {
        sent.push({ subject, timeout: options?.timeout, before: leftAtAsk, left: timeLeft() });
        leftAtAsk = Number.NaN;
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
        leftAtAsk = timeLeft();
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

/** nats.js's answer to a request no one has subscribed for: its `RequestError` holding the
 *  no-responders error of the server's 503 status as its cause. */
function noResponders(): Promise<never> {
  const subject = deliverSubject("ses_relay");
  return Promise.reject(
    new errors.RequestError(`no responders: '${subject}'`, {
      cause: new errors.NoRespondersError(subject),
    })
  );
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
  // 1 ms nats.js accepts: its timeout is the floor of what the row had left when the send made it.
  // The rig reads what the row had left at the ask that sent and again when the request is made,
  // and the time left never rises between two readings (`timeLeft`), so the send's reading lies
  // between the two however long the machine takes between them.
  for (const { timeout, before, left } of rig.sent) {
    expect(Number.isInteger(timeout) && (timeout ?? 0) >= 1, `timeout ${timeout}`).toBe(true);
    expect(timeout ?? 0, `timeout ${timeout}, left at the ask ${before}`).toBeLessThanOrEqual(
      Math.floor(before)
    );
    expect(timeout ?? 0, `timeout ${timeout}, left at the request ${left}`).toBeGreaterThanOrEqual(
      Math.floor(left)
    );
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

// Each request waits as long as the row has left, so nats.js ending one at its own timeout (its
// `TimeoutError`) is the row's deadline arriving, and the frame is not sent again.
test("a request that ended at its own timeout is not sent again", async () => {
  const rig = relayRig(() => Promise.reject(new errors.TimeoutError()));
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

const made = temporaryDirectory("omp-harness-made-agent");

/** The `*.md` files under `directory`, at any depth, sorted; throws when there are fewer than
 *  `least`, so a row over them cannot pass on a directory that moved or emptied. */
function promptFiles(directory: string, least: number): string[] {
  const files = readdirSync(directory, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(".md"))
    .sort()
    .map((name) => path.join(directory, name))
    .filter((file) => statSync(file).isFile());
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

function systemRequest(text: string): Request {
  return { path: "/v1/messages", body: { system: [{ type: "text", text }] } };
}

describe("the mark of an agent's requests", () => {
  /** A non-heading line chosen from a real prompt, without depending on its words. */
  function firstNonHeadingLine(text: string): string {
    const line = text
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "" && !line.startsWith("#"));
    if (line === undefined) throw new Error("The real prompt needs a non-heading line");
    return line;
  }

  function agentWithBody(...lines: string[]): string {
    const name = `made-agent-${randomUUID()}`;
    const file = path.join(made, `${name}.md`);
    if (promptFiles(AGENTS, 2).some((agent) => path.basename(agent) === path.basename(file))) {
      throw new Error(`${file} must not share a real agent's name`);
    }
    writeFileSync(file, `---\nname: ${name}\n---\n${lines.join("\n")}`);
    return file;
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
    const file = path.join(made, "no-line-of-its-own.md");
    writeFileSync(
      file,
      `---\nname: no-line-of-its-own\n---\n\n# ${randomUUID()}\n\n${definitionBody(agent)}\n${readFileSync(role, "utf8")}`
    );
    expect(() => isRequestOf(file)).toThrow(file);
  });

  test("a missing agent file preserves the read's ENOENT error", () => {
    const file = path.join(made, `missing-agent-${randomUUID()}.md`);
    let failure: unknown;
    try {
      isRequestOf(file);
    } catch (error) {
      failure = error;
    }
    expect(failure).toHaveProperty("code", "ENOENT");
  });

  test("an unreadable agent file preserves the read's error", () => {
    const root = process.getuid?.() === 0;
    // Root can read a 000 file; a directory still makes the file read fail.
    const file = root
      ? path.join(made, `unreadable-agent-${randomUUID()}.md`)
      : agentWithBody(`a line of its own ${randomUUID()}`);
    if (root) mkdirSync(file);
    else chmodSync(file, 0o000);
    try {
      let failure: unknown;
      try {
        isRequestOf(file);
      } catch (error) {
        failure = error;
      }
      expect(failure).toHaveProperty("code", root ? "EISDIR" : "EACCES");
    } finally {
      if (!root) chmodSync(file, 0o600);
    }
  });

  test("an agent file without frontmatter is refused", () => {
    const file = path.join(made, `no-frontmatter-${randomUUID()}.md`);
    writeFileSync(file, `a line of its own ${randomUUID()}`);
    expect(() => isRequestOf(file)).toThrow();
  });

  test("an empty body below the frontmatter is refused", () => {
    const file = agentWithBody();
    expect(() => isRequestOf(file)).toThrow();
  });

  test("a body of only blank lines is refused", () => {
    const file = agentWithBody("", "  ", "\t", "");
    expect(() => isRequestOf(file)).toThrow();
  });

  test("a body of only unique headings is refused", () => {
    const file = agentWithBody(`# ${randomUUID()}`, `## ${randomUUID()}`);
    expect(() => isRequestOf(file)).toThrow();
  });

  // These generated names have no real agent counterpart, so both rows compare their lines
  // against every real agent file as well as every role prompt.
  test("a line held by another agent is skipped for the next unique line", () => {
    const shared = firstNonHeadingLine(definitionBody(promptFiles(AGENTS, 2)[0]));
    const unique = `a line of its own ${randomUUID()}`;
    const matches = isRequestOf(agentWithBody(shared, unique));
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest(shared))).toBe(false);
  });

  test("a line held by a role prompt is skipped for the next unique line", () => {
    const shared = firstNonHeadingLine(readFileSync(promptFiles(ROLES, 1)[0], "utf8"));
    const unique = `a line of its own ${randomUUID()}`;
    const matches = isRequestOf(agentWithBody(shared, unique));
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest(shared))).toBe(false);
  });

  test("the last body line is the mark when all earlier lines are shared or headings", () => {
    const earlier = [
      firstNonHeadingLine(definitionBody(promptFiles(AGENTS, 2)[0])),
      firstNonHeadingLine(readFileSync(promptFiles(ROLES, 1)[0], "utf8")),
      `# ${randomUUID()}`,
    ];
    const unique = `a line of its own ${randomUUID()}`;
    const matches = isRequestOf(agentWithBody(...earlier, unique));
    expect(matches(systemRequest(unique))).toBe(true);
    for (const line of earlier) expect(matches(systemRequest(line))).toBe(false);
  });

  test("the first unique non-heading line wins over every later body line", () => {
    const unique = `a line of its own ${randomUUID()}`;
    const leading = ["", "  ", `# ${randomUUID()}`];
    const otherLines = [
      firstNonHeadingLine(definitionBody(promptFiles(AGENTS, 2)[0])),
      firstNonHeadingLine(readFileSync(promptFiles(ROLES, 1)[0], "utf8")),
      `# ${randomUUID()}`,
      `another line of its own ${randomUUID()}`,
    ];
    const matches = isRequestOf(agentWithBody(...leading, ` \t${unique}\t `, ...otherLines));
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest([...leading, ...otherLines].join("\n")))).toBe(false);
  });

  // The prompt directories are generated, so the row rests on no real prompt's wording. The shared
  // line is only in a role prompt one directory down, and each directory also holds a top-level
  // file, so a listing that did not recurse still finds prompts and makes the shared line the mark.
  test("a line held only by a role prompt in a subdirectory is skipped", () => {
    const root = path.join(made, `prompt-directories-${randomUUID()}`);
    const agents = path.join(root, "agents");
    const roles = path.join(root, "roles");
    mkdirSync(agents, { recursive: true });
    mkdirSync(path.join(roles, "core"), { recursive: true });
    const shared = `a line of a nested role ${randomUUID()}`;
    writeFileSync(
      path.join(agents, "other-agent.md"),
      `---\nname: other-agent\n---\nanother agent's line ${randomUUID()}\n`
    );
    writeFileSync(path.join(roles, "top-level.md"), `a top-level role's line ${randomUUID()}\n`);
    writeFileSync(path.join(roles, "core", "nested.md"), `${shared}\n`);
    const unique = `a line of its own ${randomUUID()}`;
    const matches = isRequestOf(agentWithBody(shared, unique), { agents, roles });
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest(shared))).toBe(false);
  });

  // A recursive listing names directories too, so a directory named *.md among the prompt files is
  // left out rather than read, while a file under such a directory is still a prompt: the shared
  // line is only in `core.md/nested.md`, so the matcher skips it only when that file is read.
  test("a directory named *.md is no prompt, and a file inside it is one", () => {
    const root = path.join(made, `prompt-directories-${randomUUID()}`);
    const agents = path.join(root, "agents");
    const roles = path.join(root, "roles");
    mkdirSync(agents, { recursive: true });
    mkdirSync(path.join(roles, "not-a-file.md"), { recursive: true });
    mkdirSync(path.join(roles, "core.md"));
    const shared = `a line of a role under a directory ${randomUUID()}`;
    writeFileSync(
      path.join(agents, "other-agent.md"),
      `---\nname: other-agent\n---\nanother agent's line ${randomUUID()}\n`
    );
    writeFileSync(path.join(roles, "top-level.md"), `a top-level role's line ${randomUUID()}\n`);
    writeFileSync(path.join(roles, "core.md", "nested.md"), `${shared}\n`);
    const unique = `a line of its own ${randomUUID()}`;
    const file = agentWithBody(shared, unique);
    const matches = isRequestOf(file, { agents, roles });
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest(shared))).toBe(false);
  });

  // A runfiles tree, as Bazel builds one, holds each file as a symlink to it, so a symlink to a *.md
  // file is a prompt: the shared line is only in a file outside both prompt directories, and the
  // one entry of `roles/` is a symlink to that file.
  test("a symlink to a *.md file is a prompt", () => {
    const root = path.join(made, `prompt-directories-${randomUUID()}`);
    const agents = path.join(root, "agents");
    const roles = path.join(root, "roles");
    const elsewhere = path.join(root, "elsewhere");
    mkdirSync(agents, { recursive: true });
    mkdirSync(roles);
    mkdirSync(elsewhere);
    const shared = `a line of a linked role ${randomUUID()}`;
    writeFileSync(
      path.join(agents, "other-agent.md"),
      `---\nname: other-agent\n---\nanother agent's line ${randomUUID()}\n`
    );
    writeFileSync(path.join(elsewhere, "target.md"), `${shared}\n`);
    symlinkSync(path.join(elsewhere, "target.md"), path.join(roles, "linked.md"));
    const unique = `a line of its own ${randomUUID()}`;
    const matches = isRequestOf(agentWithBody(shared, unique), { agents, roles });
    expect(matches(systemRequest(unique))).toBe(true);
    expect(matches(systemRequest(shared))).toBe(false);
  });

  for (const directory of ["agents", "roles"] as const) {
    for (const contents of ["missing", "holding only a non-Markdown file"] as const) {
      test(`the ${
        contents === "missing"
          ? `missing ${directory} directory`
          : `${directory} directory ${contents}`
      } is refused by name`, () => {
        const root = path.join(made, `prompt-directories-${randomUUID()}`);
        const agents = path.join(root, "agents");
        const roles = path.join(root, "roles");
        const invalid = directory === "agents" ? agents : roles;
        const valid = directory === "agents" ? roles : agents;
        mkdirSync(valid, { recursive: true });
        copyFileSync(
          promptFiles(directory === "agents" ? ROLES : AGENTS, 1)[0],
          path.join(valid, "prompt.md")
        );
        if (contents !== "missing") {
          mkdirSync(invalid);
          writeFileSync(path.join(invalid, "not-markdown.txt"), randomUUID());
        }
        const file = agentWithBody(`a line of its own ${randomUUID()}`);
        expect(() => isRequestOf(file, { agents, roles })).toThrow(invalid);
      });
    }
  }

  for (const directory of ["agents", "roles"] as const) {
    test(`the ${directory} directory whose only *.md entry is a directory is refused by name`, () => {
      const root = path.join(made, `prompt-directories-${randomUUID()}`);
      const agents = path.join(root, "agents");
      const roles = path.join(root, "roles");
      const invalid = directory === "agents" ? agents : roles;
      const valid = directory === "agents" ? roles : agents;
      mkdirSync(path.join(invalid, "only-a-directory.md"), { recursive: true });
      mkdirSync(valid);
      writeFileSync(path.join(valid, "prompt.md"), `a prompt's line ${randomUUID()}\n`);
      const file = agentWithBody(`a line of its own ${randomUUID()}`);
      expect(() => isRequestOf(file, { agents, roles })).toThrow(invalid);
    });
  }
});
