import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { appendFile, link, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { DISPATCH_FIRST_MARKER } from "@legion/envoy-client/dispatch-first";
import {
  ANSWERS_WAIT_RECORD_FILE,
  isSessionAnswersText,
  renderSessionAnswers,
  SESSION_ANSWERS_DEADLINE_MS,
  SESSION_ANSWERS_MARKER,
  sessionAnswersFailureLine,
} from "@legion/envoy-client/session-answers";
import {
  type Block,
  type Cleanup,
  deliveryFor,
  messageStream,
  ompRoot,
  ownMessages,
  type Request,
  resumeId,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const DISPATCH_TOKEN = fixtureSecret("dsp");

type Route = OneRoute | { readonly kind: "each"; readonly routes: readonly OneRoute[] };

type OneRoute =
  | {
      readonly kind: "list";
      readonly items: readonly SessionAnswer[];
    }
  | { readonly kind: "hang" }
  | { readonly kind: "missing" }
  | { readonly kind: "error"; readonly status: number };

type Step =
  | { readonly prompt: string }
  | { readonly compact: true }
  | { readonly btw: string }
  | { readonly handoff: true }
  | { readonly deliver: string; readonly quiet?: true }
  | { readonly take: { readonly id: string; readonly body: string } }
  | { readonly route: Route }
  | { readonly restart: true };

const DELIVERER = `export default function deliverer(pi) {
  for (const [name, triggerTurn] of [["deliver", true], ["deliver-quiet", false]]) {
    pi.registerCommand(name, {
      description: "Send an envoy-message",
      handler: async (args, context) => {
        const encoded = JSON.stringify(args).slice(1, -1);
        const holding = () =>
          context.sessionManager
            .getBranch()
            .filter((entry) => entry.type === "custom_message" && JSON.stringify(entry).includes(encoded))
            .length;
        const before = holding();
        pi.sendMessage(
          { customType: "envoy-message", content: args, display: true },
          { deliverAs: "steer", triggerTurn }
        );
        while (!triggerTurn && holding() === before) {
          await Bun.sleep(10);
        }
      },
    });
  }
}
`;

const TAKER = `export default function taker(pi) {
  pi.registerCommand("take-send", {
    description: "Take a person's Send as typed input",
    handler: async (args) => {
      const { id, body } = JSON.parse(args);
      setTimeout(() => {
        Promise.resolve(pi.sendUserInput(body, { tag: id })).catch((error) => console.error(error));
      }, 0);
    },
  });
}
`;

interface AnswersWait {
  readonly armedMs: number;
  readonly endedBy: "deadline" | "aborted" | "answered";
}

interface Seen extends Request {
  readonly index: number;
  answeredAfter?: number;
}

const ASSIGNMENT = "SUBAGENT-ASSIGNMENT: report what you were told.";

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

function isSummarization(request: Request): boolean {
  return JSON.stringify(request.body.system ?? null).includes(
    "Summarize user–AI coding-assistant conversations"
  );
}

function isTurn(request: Request): boolean {
  return (
    Array.isArray(request.body.tools) && request.body.tools.length > 0 && !isSummarization(request)
  );
}

function isSubagentTurn(request: Request): boolean {
  const messages = JSON.stringify(request.body.messages);
  return messages.includes(ASSIGNMENT) && !messages.includes("First question.");
}

function isSideTurn(request: Request): boolean {
  return messagesOf(request).some((message) => textOf(message).includes("<btw>"));
}

function isRemoteCompaction(request: Request): boolean {
  return "compaction" in request.body;
}

function isHandoff(request: Request): boolean {
  return messagesOf(request).some((message) =>
    textOf(message).includes("Write a handoff document for another instance of yourself.")
  );
}

function isMainTurn(request: Request): boolean {
  return (
    isTurn(request) && !isSideTurn(request) && !isRemoteCompaction(request) && !isHandoff(request)
  );
}

function messagesOf(request: Request): unknown[] {
  return ownMessages(request.body);
}

function sentMessagesOf(request: Request): unknown[] {
  const { body } = request;
  if (typeof body !== "object" || body === null || !("messages" in body)) return [];
  return Array.isArray(body.messages) ? body.messages : [];
}

function expectRepeats(earlier: readonly unknown[], later: readonly unknown[]): void {
  expect(earlier.length).toBeGreaterThan(0);
  const kept = later.slice(0, earlier.length);
  expect(bare(kept)).toBe(bare(earlier));
  const keptText = JSON.stringify(kept);
  const reminder = /Today: \d{4}-\d{2}-\d{2}/.exec(keptText)?.[0];
  expect(reminder).toBeDefined();
  const changed: unknown[] = JSON.parse(keptText.replace(reminder as string, "Today: 1999-01-01"));
  expect(bare(changed)).not.toBe(bare(earlier));
}

function textOf(message: unknown): string {
  if (typeof message !== "object" || message === null || !("content" in message)) return "";
  const { content } = message;
  if (typeof content === "string") return content;
  return (Array.isArray(content) ? content : [])
    .map((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? block.text
        : ""
    )
    .join("");
}

const REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.\nThis read succeeded; it replaces earlier read-failure lines.";

const NO_ITEM = `${SESSION_ANSWERS_MARKER}\n\nNo item: every item an earlier list showed was withdrawn or is now older than 72 hours.`;

const FAILURE_MARKER = "[Dispatch: people's answers from the last 72 hours could not be read (";

function sentList(list: string | undefined): string {
  if (list === undefined) throw new Error("the list renders nothing");
  return `${list}\n${REPLACES}`;
}

function listOf(request: Request): string {
  const lists = messagesOf(request).filter((message) => isSessionAnswersText(textOf(message)));
  expect(lists).toHaveLength(1);
  const [list] = lists;
  expect(list).toMatchObject({ role: "user" });
  expect(JSON.stringify(list)).not.toContain("cache_control");
  return textOf(list);
}

function lastListOf(request: Request): string {
  expect(isSessionAnswersText(textOf(messagesOf(request).at(-1)))).toBe(true);
  return listOf(request);
}

function listsOf(request: Request): { readonly index: number; readonly text: string }[] {
  return messagesOf(request).flatMap((message, index) =>
    isSessionAnswersText(textOf(message)) ? [{ index, text: textOf(message) }] : []
  );
}

function carriesList(request: Request): boolean {
  return messagesOf(request).some((message) => isSessionAnswersText(textOf(message)));
}

function withoutList(request: Request): unknown[] {
  return messagesOf(request).filter((message) => !isSessionAnswersText(textOf(message)));
}

function bare(messages: readonly unknown[]): string {
  return JSON.stringify(
    messages.map((message) =>
      typeof message === "object" && message !== null && "content" in message
        ? {
            ...message,
            content:
              typeof message.content === "string"
                ? [{ type: "text", text: message.content }]
                : message.content,
          }
        : message
    )
  ).replaceAll(/,?"cache_control":\{[^}]*\}/g, "");
}

function expectPrefixes(requests: readonly Request[]): void {
  for (const [index, next] of requests.entries()) {
    const previous = requests[index - 1];
    if (previous === undefined) continue;
    const before = messagesOf(previous);
    const head = messagesOf(next).slice(0, before.length);
    if (bare(head) !== bare(before)) {
      const at = before.findIndex((message, place) => bare([message]) !== bare([head[place]]));
      console.log(
        `request ${index} does not begin with request ${index - 1}: message ${at} of ` +
          `${before.length} was ${JSON.stringify(before[at])} and is ` +
          `${JSON.stringify(head[at] ?? null)}`
      );
    }
    expect(bare(head)).toBe(bare(before));
  }
}

function cachedOf(text: string): { readonly readAt: string; readonly reason: string } {
  const match = /^As read at (\S+); this read failed: (.+)\.$/m.exec(text);
  if (match?.[1] === undefined || match[2] === undefined) {
    throw new Error(`not a cached list:\n${text}`);
  }
  return { readAt: match[1], reason: match[2] };
}

const MINUTE = 60_000;

function answer(id: string, text: string, minutesAgo: number): SessionAnswer {
  return {
    kind: "answer",
    relation: "answered_your_ask",
    id,
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "alice" },
    text,
    selected: ["The second way"],
    ask: { id, question: "Which way should the fix go?" },
    owner: { issue: { key: "LEGION-1", title: "The work" } },
    ref: `dispatch://LEGION-1/ask/${id}`,
    href: `/issues/LEGION-1#ask-${id}`,
  };
}

function answersBefore(seen: readonly Seen[], request: Seen): Seen {
  const before = seen.filter(
    (other) => other.path.endsWith("/answers") && other.index < request.index
  );
  const last = before.at(-1);
  if (last === undefined) throw new Error("no answers request came before the Messages request");
  return last;
}

function deadlineNamed(text: string): number {
  const named = /Dispatch did not answer within (\d+) ms/.exec(text);
  if (named?.[1] === undefined) throw new Error(`the request names no deadline:\n${text}`);
  return Number(named[1]);
}

async function logged(home: string, phrase: string): Promise<string[]> {
  const logs = path.join(home, ".omp", "logs");
  const files = await Promise.all(
    (await readdir(logs)).map((name) => readFile(path.join(logs, name), "utf8"))
  );
  return files.flatMap((text) => text.split("\n")).filter((line) => line.includes(phrase));
}

async function hiddenFailure(home: string): Promise<string> {
  const warned = await logged(home, "envoy: people's answers could not be read");
  expect(warned).toHaveLength(1);
  return warned[0] as string;
}

async function runSession(
  binary: string,
  steps: readonly Step[],
  options: {
    readonly reply?: (request: Request, setRoute: (route: Route) => void) => readonly Block[];
    readonly config?: readonly string[];
    readonly methodOrder?: string;
    readonly model?: readonly string[];
    readonly twoCopies?: boolean;
    readonly entries?: readonly string[];
    readonly env?: Readonly<Record<string, string>>;
    readonly until?: Promise<unknown>;
    readonly warm?: boolean;
  } = {}
): Promise<{
  readonly home: string;
  readonly sessions: string;
  readonly seen: Seen[];
  readonly turns: Seen[];
  readonly answers: Seen[];
  readonly sentAfter: number[];
  readonly summary: string;
  readonly waits: readonly AnswersWait[];
}> {
  const { home, workspace, sessions, root } = await ompRoot(
    binary,
    "session-answers-omp-",
    cleanup
  );
  const waitRecord = path.join(root, "answers-waits.jsonl");
  const summary = "SUMMARY-OF-THE-EARLIER-TURNS";
  let route: Route = { kind: "list", items: [] };
  const setRoute = (next: Route) => {
    route = next;
  };
  const release = Promise.withResolvers<void>();

  const seen: Seen[] = [];
  let answered = 0;
  let sideTurnServed = Promise.withResolvers<void>();
  const { base } = serveStandin(cleanup, async (url, body) => {
    const request: Seen = { path: url.pathname, body, index: seen.length };
    seen.push(request);
    if (url.pathname === "/anthropic/v1/messages") {
      answered += 1;
      if (isSideTurn(request)) sideTurnServed.resolve();
      const blocks: readonly Block[] = isSummarization(request)
        ? [{ type: "text", text: summary }]
        : !isTurn(request)
          ? [{ type: "text", text: "Label." }]
          : (options.reply?.(request, setRoute) ?? [{ type: "text", text: `Answer ${answered}.` }]);
      return new Response(messageStream(blocks, `msg_${answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const answers = /^\/api\/v1\/agents\/([^/]+)\/answers$/.exec(url.pathname);
    if (answers !== null) {
      const reads = seen.filter((other) => other.path.endsWith("/answers")).length;
      const current =
        route.kind === "each"
          ? (route.routes[Math.min(reads - 1, route.routes.length - 1)] as OneRoute)
          : route;
      if (current.kind === "hang") {
        return release.promise.then(() => {
          request.answeredAfter = seen.length;
          return new Response("released", { status: 503 });
        });
      }
      request.answeredAfter = seen.length;
      if (current.kind === "missing") {
        return Response.json(
          {
            code: "NOT_FOUND",
            error: `no route for GET ${url.pathname}`,
            hint: "GET /api/v1 lists every route",
          },
          { status: 404 }
        );
      }
      if (current.kind === "error") {
        return Response.json(
          { code: "UNAVAILABLE", error: "the database is unavailable" },
          { status: current.status }
        );
      }
      return Response.json({
        session_id: decodeURIComponent(answers[1] ?? ""),
        since: new Date(Date.now() - 72 * 60 * MINUTE).toISOString(),
        total: current.items.length,
        items: current.items,
      });
    }
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "session-answers-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  cleanup.push(async () => release.resolve());
  await writeStandinProfile(home, base, [
    "compaction:",
    "  keepRecentTokens: 1",
    `  methodOrder: ${options.methodOrder ?? "[soft]"}`,
    ...(options.config ?? []),
  ]);
  if (options.model !== undefined) {
    await appendFile(
      path.join(home, ".omp", "agent", "models.yml"),
      options.model.map((line) => `        ${line}\n`).join("")
    );
  }
  if (options.warm === true) {
    const built = Bun.spawn([binary, "models", "refresh"], {
      cwd: workspace,
      env: { ...bunCacheOff, HOME: home, PATH: "/usr/local/bin:/usr/bin:/bin" },
      stdout: "ignore",
      stderr: "pipe",
    });
    if ((await built.exited) !== 0) {
      throw new Error(`omp models refresh failed:\n${await new Response(built.stderr).text()}`);
    }
  }
  const extension = path.join(import.meta.dir, "envoy.ts");
  const extensions = [...(options.entries ?? [extension])];
  if (options.twoCopies === true) {
    const copy = path.join(import.meta.dir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
    await link(extension, copy);
    cleanup.push(() => rm(copy, { force: true }));
    extensions.push(copy);
  }
  if (steps.some((step) => "deliver" in step)) {
    const deliverer = path.join(root, "deliverer.ts");
    await writeFile(deliverer, DELIVERER);
    extensions.push(deliverer);
  }

  if (steps.some((step) => "take" in step)) {
    const taker = path.join(root, "taker.ts");
    await writeFile(taker, TAKER);
    extensions.push(taker);
  }

  let settle: ((frame: object) => boolean) | undefined;
  let stepSettled = Promise.withResolvers<void>();
  const start = (args: readonly string[]) =>
    spawnRpc(
      binary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: {
          ENVOY_URL: base,
          DISPATCH_URL: base,
          DISPATCH_TOKEN,
          [ANSWERS_WAIT_RECORD_FILE]: waitRecord,
          ...options.env,
        },
        args,
        onFrame: (frame) => {
          if (settle?.(frame)) {
            settle = undefined;
            stepSettled.resolve();
          }
        },
      },
      cleanup
    );
  let rpc = start([]);
  const sentAfter: number[] = [];
  for (const step of steps) {
    if ("route" in step) {
      route = step.route;
      continue;
    }
    if ("restart" in step) {
      await rpc.end();
      rpc = start(["--resume", await resumeId(sessions)]);
      continue;
    }
    if ("btw" in step) {
      sideTurnServed = Promise.withResolvers<void>();
      sentAfter.push(seen.length);
      rpc.send({ type: "btw", question: step.btw });
      await settled(
        "the stand-in to serve the side turn",
        Promise.race([sideTurnServed.promise, rpc.closed])
      );
      continue;
    }
    stepSettled = Promise.withResolvers<void>();
    const command =
      "compact" in step
        ? "compact"
        : "handoff" in step
          ? "handoff"
          : "deliver" in step && step.quiet === true
            ? "prompt"
            : undefined;
    let commandError: unknown;
    settle =
      command !== undefined
        ? (frame) => {
            if (!("type" in frame && frame.type === "response")) return false;
            if (!("command" in frame && frame.command === command)) return false;
            if (!("success" in frame && frame.success === true)) {
              commandError = "error" in frame ? frame.error : "no error given";
            }
            return true;
          }
        : (frame) =>
            "type" in frame &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false);
    sentAfter.push(seen.length);
    rpc.send(
      "prompt" in step
        ? { type: "prompt", message: step.prompt }
        : "deliver" in step
          ? {
              type: "prompt",
              message: `/${step.quiet === true ? "deliver-quiet" : "deliver"} ${step.deliver}`,
            }
          : "take" in step
            ? { type: "prompt", message: `/take-send ${JSON.stringify(step.take)}` }
            : { type: command }
    );
    await settled("the step to settle in omp", Promise.race([stepSettled.promise, rpc.closed]));
    if (commandError !== undefined) throw new Error(`omp refused the ${command}: ${commandError}`);
  }
  if (options.until !== undefined) {
    await settled("the case's own condition", Promise.race([options.until, rpc.closed]));
  }
  await rpc.end();

  const recorded = await readFile(waitRecord, "utf8").catch(() => "");
  return {
    home,
    sessions,
    seen,
    turns: seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isMainTurn(request)
    ),
    answers: seen.filter((request) => request.path.endsWith("/answers")),
    sentAfter,
    summary,
    waits: recorded
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as AnswersWait),
  };
}

function delegating(prompt: string, onTask: (setRoute: (route: Route) => void) => void = () => {}) {
  const subagent = Promise.withResolvers<void>();
  let delegated = false;
  const reply = (request: Request, setRoute: (route: Route) => void): readonly Block[] => {
    if (isSubagentTurn(request)) {
      subagent.resolve();
      return [{ type: "text", text: "Done." }];
    }
    if (!delegated && JSON.stringify(messagesOf(request)).includes(prompt)) {
      delegated = true;
      onTask(setRoute);
      return [
        {
          type: "tool_use",
          name: "task",
          input: {
            i: "Delegating the report",
            context: "A one-step check.",
            tasks: [{ name: "Reporter", task: ASSIGNMENT, solutionSpace: "Reply in one line." }],
          },
        },
      ];
    }
    return [{ type: "text", text: "Done." }];
  };
  return { reply, subagent: subagent.promise };
}

const skipped = omp === undefined && !onActions;
const binary = (): string => {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  return omp;
};

test.skipIf(skipped)(
  "(a) a person's answer that appears after turn 1 is in turn 2, word for word",
  async () => {
    const item = answer("ask_a", 'Go the *second* way.\nKeep `retry` at 3, and say "done".', 2);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Second question." },
    ]);

    const [first, second, ...rest] = session.turns;
    expect(rest).toEqual([]);
    expect(carriesList(first as Seen)).toBe(false);
    const list = lastListOf(second as Seen);
    expect(list).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
    expect(list).toContain(item.text);
  }
);

test.skipIf(skipped)(
  "(b) an answer that appears after a manual compaction is in the next turn",
  async () => {
    const item = answer("ask_b", "Compaction or not, ship it.", 1);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { prompt: "Second question." },
      { compact: true },
      { route: { kind: "list", items: [item] } },
      { prompt: "Third question." },
    ]);

    const [first, second, third, ...rest] = session.turns;
    expect(rest).toEqual([]);
    expect(carriesList(first as Seen)).toBe(false);
    expect(carriesList(second as Seen)).toBe(false);
    const third_ = JSON.stringify(messagesOf(third as Seen));
    expect(third_).not.toContain("First question.");
    expect(third_).toContain(session.summary);
    expect(listOf(third as Seen)).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );
  }
);

test.skipIf(skipped)("(c) a task subagent does not receive its parent's answers", async () => {
  const item = answer("ask_c", "The parent alone should hear this.", 1);
  const { reply, subagent } = delegating("Delegate it.");
  const session = await runSession(
    binary(),
    [
      { prompt: "First question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Delegate it." },
    ],
    { reply, until: subagent }
  );

  const parent = session.turns.find((request) => isMainTurn(request) && carriesList(request));
  if (parent === undefined) throw new Error("the parent sent no Messages request");
  expect(listOf(parent)).toContain(item.text);
  const first = session.turns.find(isSubagentTurn);
  if (first === undefined) throw new Error("the subagent sent no Messages request");
  expect(carriesList(first)).toBe(false);
  expect(JSON.stringify(messagesOf(first))).not.toContain(item.text);
});

test.skipIf(skipped)(
  "(d) an answer, a reply to its comment, a comment on its document and a message to it are each in the list word for word",
  async () => {
    const items: SessionAnswer[] = [
      answer("ask_d", "Answer: use the **new** schema.", 1),
      {
        kind: "comment",
        relation: "replied_in_a_comment_thread",
        id: "comment_reply",
        at: new Date(Date.now() - 2 * MINUTE).toISOString(),
        author: { kind: "user", id: "bob" },
        text: "Reply: that paragraph is wrong;\n- fix the date\n- keep the link",
        owner: { issue: { key: "LEGION-1", title: "The work" } },
        ref: "dispatch://LEGION-1/comment/comment_reply",
        href: "/issues/LEGION-1#comment-comment_reply",
      },
      {
        kind: "comment",
        relation: "commented_on_a_document",
        id: "comment_doc",
        at: new Date(Date.now() - 3 * MINUTE).toISOString(),
        author: { kind: "user", id: "carol" },
        text: "Document comment: the table needs a total row.",
        owner: { document: { project: "LEGION", slug: "runbook", name: "Runbook" } },
        ref: "dispatch://LEGION/artifact/runbook/comment/comment_doc",
        href: "/projects/LEGION/documents/runbook#comment-comment_doc",
      },
      {
        kind: "message",
        relation: "sent_you_a_message",
        id: "message_1",
        at: new Date(Date.now() - 4 * MINUTE).toISOString(),
        author: { kind: "user", id: "dave" },
        text: "Message: pause after the migration — I'll check the numbers.",
        owner: null,
        ref: null,
        href: "/agents/session/live",
      },
    ];
    const session = await runSession(binary(), [
      { route: { kind: "list", items } },
      { prompt: "First question." },
    ]);

    const [first, ...rest] = session.turns;
    expect(rest).toEqual([]);
    const list = listOf(first as Seen);
    expect(list).toBe(sentList(renderSessionAnswers(items, { now: Date.now() }).text));
    for (const item of items) expect(list).toContain(item.text);
  }
);

test.skipIf(skipped)(
  "(e) twelve items past 8,000 characters: the newest prefix and the left-out line with its count",
  async () => {
    const items = Array.from({ length: 12 }, (_, index) =>
      answer(
        `ask_e${index}`,
        `Item ${index}: ${"word ".repeat(180)}end of item ${index}.`,
        index + 1
      )
    );
    expect(items.reduce((sum, item) => sum + item.text.length, 0)).toBeGreaterThan(8_000);
    const session = await runSession(binary(), [
      { route: { kind: "list", items } },
      { prompt: "First question." },
    ]);

    const carried = listOf(session.turns[0] as Seen);
    expect(carried.endsWith(`\n${REPLACES}`)).toBe(true);
    const list = carried.slice(0, -`\n${REPLACES}`.length);
    expect(list.length).toBeLessThan(8_000);
    const shown = items.map((item) => list.includes(item.text));
    const count = shown.indexOf(false);
    expect(count).toBeGreaterThan(0);
    expect(shown.slice(count).every((included) => !included)).toBe(true);
    const leftOut = items.length - count;
    expect(
      list.endsWith(
        `\n\n${leftOut} older items left out to stay under 8,000 characters: run \`dispatch answers\` to read every one in full.`
      )
    ).toBe(true);
    expect(carried).toBe(sentList(renderSessionAnswers(items, { now: Date.now() }).text));
  }
);

test.skipIf(skipped)(
  "(f) a stalled answers route holds no top-level request for a second and is not read by a subagent",
  async () => {
    const deadline = `Dispatch did not answer within ${SESSION_ANSWERS_DEADLINE_MS} ms`;
    const heldNoLonger = (
      session: { readonly seen: Seen[]; readonly waits: readonly AnswersWait[] },
      request: Seen,
      record: string
    ): void => {
      expect(answersBefore(session.seen, request).answeredAfter).toBeUndefined();
      expect(deadlineNamed(record)).toBeLessThan(1_000);
      expect(session.waits.filter((wait) => wait.endedBy === "deadline")).toHaveLength(1);
      for (const wait of session.waits) expect(wait.armedMs).toBeLessThan(1_000);
    };

    const cold = await runSession(
      binary(),
      [{ route: { kind: "hang" } }, { prompt: "First question." }],
      { warm: true }
    );
    const [coldFirst] = cold.turns;
    if (coldFirst === undefined) throw new Error("no turn 1");
    expect(listOf(coldFirst)).toBe(sessionAnswersFailureLine(deadline));
    heldNoLonger(cold, coldFirst, listOf(coldFirst));

    const item = answer("ask_f", "Read before Dispatch hung.", 1);
    const cached = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { route: { kind: "hang" } },
        { prompt: "Second question." },
      ],
      { warm: true }
    );
    const [cachedFirst, cachedSecond] = cached.turns;
    if (cachedFirst === undefined || cachedSecond === undefined) throw new Error("no turn 2");
    const placed = listOf(cachedFirst);
    expect(placed).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
    expect(listOf(cachedSecond)).toBe(placed);
    expect(textOf(messagesOf(cachedSecond).at(-1))).toBe("Second question.");
    heldNoLonger(cached, cachedSecond, await hiddenFailure(cached.home));

    const { reply, subagent } = delegating("Delegate it.", (setRoute) =>
      setRoute({ kind: "hang" })
    );
    const sub = await runSession(
      binary(),
      [{ route: { kind: "list", items: [item] } }, { prompt: "Delegate it." }],
      { reply, until: subagent, config: ["async:", "  enabled: false"], warm: true }
    );
    const subFirst = sub.turns.find(isSubagentTurn);
    if (subFirst === undefined) throw new Error("the subagent sent no Messages request");
    const parent = sub.turns.find((request) => !isSubagentTurn(request));
    if (parent === undefined) throw new Error("the parent sent no Messages request");
    expect(
      sub.answers.filter(
        (request) => request.index > parent.index && request.index < subFirst.index
      )
    ).toHaveLength(0);
    expect(carriesList(subFirst)).toBe(false);
  }
);

test.skipIf(skipped)(
  "(g) a Dispatch with no answers route: no line on the request, and no answers request on the next turn",
  async () => {
    const session = await runSession(binary(), [
      { route: { kind: "missing" } },
      { prompt: "First question." },
      { prompt: "Second question." },
    ]);

    const [first, second, ...rest] = session.turns;
    expect(rest).toEqual([]);
    for (const turn of [first as Seen, second as Seen]) {
      expect(carriesList(turn)).toBe(false);
      expect(JSON.stringify(messagesOf(turn))).not.toContain("dispatch answers");
    }
    expect(textOf(messagesOf(first as Seen).at(-1))).toContain("First question.");
    expect(textOf(messagesOf(second as Seen).at(-1))).toContain("Second question.");
    expect(session.answers).toHaveLength(1);
    expect((session.answers[0] as Seen).index).toBeLessThan((first as Seen).index);
  }
);

test.skipIf(skipped)(
  "(h) a change in the list leaves the cached prefix byte for byte, and the list carries no cache anchor",
  async () => {
    const older = answer("ask_h1", "The first answer.", 3);
    const newer = answer("ask_h2", "A second answer, after turn 1.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [older] } },
      { prompt: "First question." },
      { route: { kind: "list", items: [newer, older] } },
      { prompt: "Second question." },
    ]);

    const [n, next, ...rest] = session.turns;
    if (n === undefined || next === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    expectPrefixes([n, next]);
    const [placed] = listsOf(n);
    if (placed === undefined) throw new Error("request N carries no list");
    expect(placed.index).toBe(messagesOf(n).length - 1);
    const lists = listsOf(next);
    expect(lists.map(({ index }) => index)).toEqual([placed.index, messagesOf(next).length - 1]);
    expect(textOf(messagesOf(next)[placed.index - 1])).toBe("First question.");
    for (const { index } of lists) {
      expect(messagesOf(next)[index]).toMatchObject({ role: "user" });
      expect(JSON.stringify(messagesOf(next)[index])).not.toContain("cache_control");
    }
    const olderList = sentList(renderSessionAnswers([older], { now: Date.now() }).text);
    expect(lastListOf(n)).toBe(olderList);
    expect(lists.map(({ text }) => text)).toEqual([
      olderList,
      `${renderSessionAnswers([newer], { now: Date.now() }).text}\n${UPDATE}`,
    ]);
    const messages = messagesOf(n);
    const anchor = messages.findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThanOrEqual(0);
    expect(anchor).toBeLessThan(messages.length - 1);
    const cached = bare(messages.slice(0, anchor + 1));
    const kept = messagesOf(next).slice(0, anchor + 1);
    expect(bare(kept)).toBe(cached);
    const keptText = JSON.stringify(kept);
    expect(keptText).toContain('"First question."');
    const broken: unknown[] = JSON.parse(
      keptText.replace('"First question."', '"First question!"')
    );
    expect(bare(broken)).not.toBe(cached);
    console.log(
      `(h) request N+1's last two messages: ${JSON.stringify(messagesOf(next).slice(-2))}`
    );
  }
);

test.skipIf(skipped)(
  "(o) a list with nothing new stays where it first went: later requests end with their own message and cache through it",
  async () => {
    const item = answer("ask_o", "Ship the first way.", 2);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
    ]);

    const [first, second, third, ...rest] = session.turns;
    if (first === undefined || second === undefined || third === undefined) {
      throw new Error("want three turns");
    }
    expect(rest).toEqual([]);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(lastListOf(first)).toBe(expected);
    const listAt = (request: Request) =>
      messagesOf(request).findIndex((message) => isSessionAnswersText(textOf(message)));
    for (const [request, prompt] of [
      [second, "Second question."],
      [third, "Third question."],
    ] as const) {
      expect(listOf(request)).toBe(expected);
      expect(textOf(messagesOf(request).at(-1))).toBe(prompt);
      expect(textOf(messagesOf(request)[listAt(request) - 1])).toBe("First question.");
    }
    const anchor = messagesOf(second).findLastIndex((message) =>
      JSON.stringify(message).includes("cache_control")
    );
    expect(anchor).toBeGreaterThan(listAt(second));
    expect(bare(messagesOf(third).slice(0, anchor + 1))).toBe(
      bare(messagesOf(second).slice(0, anchor + 1))
    );
  }
);

test.skipIf(skipped)(
  "(p) after a compaction, a new answer, an edit and two retractions each go after the last message, and every request begins with the one before it",
  async () => {
    const first = answer("ask_p1", "Take the first way.", 3);
    const second = answer("ask_p2", "Keep the old flag too.", 2);
    const edited: SessionAnswer = {
      ...first,
      text: "Take the first way, behind the flag.",
      edited_at: new Date().toISOString(),
    };
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [first] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
      { compact: true },
      { prompt: "Fourth question." },
      { prompt: "Fifth question." },
      { route: { kind: "list", items: [second, first] } },
      { prompt: "Sixth question." },
      { route: { kind: "list", items: [second, edited] } },
      { prompt: "Seventh question." },
      { route: { kind: "list", items: [second] } },
      { prompt: "Eighth question." },
      { route: { kind: "list", items: [] } },
      { prompt: "Ninth question." },
      { prompt: "Tenth question." },
    ]);

    expect(session.turns).toHaveLength(10);
    const turns = session.turns.slice(3);
    const messages = turns.map(messagesOf);
    expect(JSON.stringify(messages[0])).not.toContain("First question.");
    expect(JSON.stringify(messages[0])).toContain(session.summary);
    expectPrefixes(turns);
    const lists = turns.map(listsOf);
    expect(lists.map((sent) => sent.length)).toEqual([1, 1, 2, 3, 4, 5, 5]);
    expect(
      turns.map((request, index) => lists[index]?.at(-1)?.index === messagesOf(request).length - 1)
    ).toEqual([true, false, true, true, true, true, false]);
    expect(textOf(messages[1]?.at(-1))).toBe("Fifth question.");
    expect(lists[6]).toEqual(lists[5]);
    expect(textOf(messages[6]?.at(-1))).toBe("Tenth question.");

    const now = Date.now();
    expect(lists[6]?.map(({ text }) => text)).toEqual([
      sentList(renderSessionAnswers([first], { now }).text),
      `${renderSessionAnswers([second], { now }).text}\n${UPDATE}`,
      `${renderSessionAnswers([edited], { now }).text}\n${UPDATE}`,
      `${SESSION_ANSWERS_MARKER}\n\nNo new or changed items were shown.\n${UPDATE}\nItems no longer in the latest read: dispatch://LEGION-1/ask/ask_p1.`,
      `${NO_ITEM}\n${REPLACES}`,
    ]);
  }
);

test.skipIf(skipped)(
  "(q) after a compaction, a 503, a recovery to an empty window and a list: the failure line once, nothing for the recovery, the list after the last message",
  async () => {
    const item = answer("ask_q", "Read it once Dispatch is back.", 1);
    const session = await runSession(binary(), [
      { prompt: "First question." },
      { prompt: "Second question." },
      { compact: true },
      { prompt: "Third question." },
      { prompt: "Fourth question." },
      { route: { kind: "error", status: 503 } },
      { prompt: "Fifth question." },
      { prompt: "Sixth question." },
      { route: { kind: "list", items: [] } },
      { prompt: "Seventh question." },
      { route: { kind: "list", items: [item] } },
      { prompt: "Eighth question." },
    ]);

    expect(session.turns).toHaveLength(8);
    const turns = session.turns.slice(2);
    const messages = turns.map(messagesOf);
    expect(JSON.stringify(messages[0])).not.toContain("First question.");
    expect(JSON.stringify(messages[0])).toContain(session.summary);
    expectPrefixes(turns);
    const lists = turns.map(listsOf);
    expect(lists.map((sent) => sent.length)).toEqual([0, 0, 1, 1, 1, 2]);
    const [failure] = lists[2] ?? [];
    if (failure === undefined) throw new Error("the first failed read's request carries nothing");
    expect(failure.index).toBe((messages[2]?.length ?? 0) - 1);
    expect(lists[3]).toEqual([failure]);
    expect(lists[4]).toEqual([failure]);
    expect(textOf(messages[3]?.at(-1))).toBe("Sixth question.");
    expect(textOf(messages[4]?.at(-1))).toBe("Seventh question.");
    expect(lists[5]?.[0]).toEqual(failure);
    expect(lists[5]?.[1]?.index).toBe((messages[5]?.length ?? 0) - 1);

    console.log(`(q) the failure line: ${failure.text}`);
    expect(failure.text).toStartWith(FAILURE_MARKER);
    expect(failure.text).toEndWith("); run `dispatch answers`.]");
    expect(lists[5]?.[1]?.text).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );

    const cached = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { route: { kind: "hang" } },
      { prompt: "Second question." },
    ]);
    const [read, held, ...rest] = cached.turns;
    if (read === undefined || held === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    expectPrefixes([read, held]);
    expect(listsOf(read)).toHaveLength(1);
    expect(listsOf(held)).toEqual(listsOf(read));
    expect(textOf(messagesOf(held).at(-1))).toBe("Second question.");
    expect(listsOf(read)[0]?.text).toBe(
      sentList(renderSessionAnswers([item], { now: Date.now() }).text)
    );
  }
);

test.skipIf(skipped)(
  "(r) a list placed, then a restart: the resumed process's first request carries it at its old place with its bytes",
  async () => {
    const item = answer("ask_r", "Pick it up where you left it.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { prompt: "Second question." },
      { prompt: "Third question." },
      { restart: true },
      { prompt: "Fourth question." },
    ]);

    const [, , before, resumed, ...rest] = session.turns;
    if (before === undefined || resumed === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    expectPrefixes([before, resumed]);
    const [placed] = listsOf(before);
    if (placed === undefined) throw new Error("the request before the restart carries no list");
    expect(listsOf(resumed)).toEqual([placed]);
    expect(textOf(messagesOf(before)[placed.index - 1])).toBe("First question.");
    expect(textOf(messagesOf(resumed)[placed.index - 1])).toBe("First question.");
    expect(textOf(messagesOf(resumed).at(-1))).toBe("Fourth question.");

    expect(placed.text).toBe(sentList(renderSessionAnswers([item], { now: Date.now() }).text));
  }
);

test.skipIf(skipped)(
  "(s) an Envoy card keeps its delivered line after a resume, also when the resumed process writes it again before its first request",
  async () => {
    const card = [
      "envoy:",
      "  id: evt-s-card",
      "  from: rec-peer",
      "  topic: agent.rec",
      `  at: ${new Date(Date.now() - 3 * MINUTE).toISOString()}`,
      "  message: Card delivered before the restart",
    ].join("\n");
    const session = await runSession(binary(), [
      { deliver: card },
      { prompt: "First question." },
      { restart: true },
      { deliver: card, quiet: true },
      { prompt: "Second question." },
    ]);

    const [a, b, c, ...rest] = session.turns;
    if (a === undefined || b === undefined || c === undefined) throw new Error("want three turns");
    expect(rest).toEqual([]);
    const cardsOf = (request: Request): string[] =>
      messagesOf(request)
        .map(textOf)
        .filter((text) => text.includes("\n  id: evt-s-card\n"));
    const oldCard = (request: Request): string => {
      const [found] = cardsOf(request);
      if (found === undefined) throw new Error("the request carries no card");
      return found;
    };
    const lines = [a, b, c].map(
      (request) => /^ {2}delivered: .*$/m.exec(oldCard(request))?.[0] ?? "(no delivered line)"
    );
    console.log(
      `(s) the old card's delivered line in requests A, B and C: ${JSON.stringify(lines)}; ` +
        `the card went to the resumed process again once ${session.sentAfter[2]} requests had ` +
        `arrived, request A being request ${a.index}`
    );

    expectPrefixes([b, c]);
    const sent = oldCard(a);
    for (const request of [b, c]) expect(oldCard(request)).toBe(sent);
    expect(sent).toMatch(/^ {2}delivered: /m);
    expect(cardsOf(c)).toHaveLength(2);
  }
);

function shapeOf(messages: readonly unknown[]): [unknown, string][] {
  return messages.map((message) => [
    typeof message === "object" && message !== null && "role" in message ? message.role : null,
    textOf(message),
  ]);
}

test.skipIf(skipped)(
  "(i) a /btw side turn keeps its prompt last, carries the list the turn before it sent where it went, and starts no read; the turns around it carry the list",
  async () => {
    const item = answer("ask_i", "Side turns stay as they were.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { route: { kind: "hang" } },
        { btw: "What is up?" },
        { route: { kind: "list", items: [item] } },
        { prompt: "Second question." },
      ],
      { warm: true }
    );

    const sides = session.seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isSideTurn(request)
    );
    expect(sides).toHaveLength(1);
    const side = sides[0] as Seen;
    const messages = messagesOf(side);
    expect(textOf(messages.at(-1))).toContain("Question:\nWhat is up?\n</btw>");
    expect(textOf(messages.at(-2))).toContain("Ephemeral side-channel turn");
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(side)).toBe(expected);
    const [first, second, ...rest] = session.turns;
    expectRepeats(sentMessagesOf(first as Seen), sentMessagesOf(side));
    expect(JSON.stringify(messages)).toContain(DISPATCH_FIRST_MARKER);
    const btwSent = session.sentAfter[1] as number;
    expect(
      session.answers.filter((read) => read.index >= btwSent && read.index < side.index)
    ).toEqual([]);

    expect(rest).toEqual([]);
    expect(listOf(first as Seen)).toBe(expected);
    expect(listOf(second as Seen)).toBe(expected);
    expect(session.waits.map((wait) => wait.endedBy)).toEqual(["answered", "answered"]);
  }
);

test.skipIf(skipped)(
  "(j) the handoff prompt stays last and carries the list the turn before it sent where it went; the turn after the handoff carries it",
  async () => {
    const item = answer("ask_j", "Hand it over as it is.", 1);
    const session = await runSession(binary(), [
      { route: { kind: "list", items: [item] } },
      { prompt: "First question." },
      { handoff: true },
      { prompt: "Second question." },
    ]);

    const handoffs = session.seen.filter(
      (request) => request.path === "/anthropic/v1/messages" && isHandoff(request)
    );
    expect(handoffs).toHaveLength(1);
    const handoff = handoffs[0] as Seen;
    expect(textOf(messagesOf(handoff).at(-1))).toStartWith(
      "<critical>\nWrite a handoff document for another instance of yourself."
    );
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(handoff)).toBe(expected);
    const [first, second, ...rest] = session.turns;
    expectRepeats(sentMessagesOf(first as Seen), sentMessagesOf(handoff));
    const answersBetween = session.answers.filter(
      (read) => read.index >= (session.sentAfter[1] as number) && read.index < handoff.index
    );
    expect(answersBetween).toEqual([]);

    expect(rest).toEqual([]);
    expect(listOf(first as Seen)).toBe(expected);
    expect(listOf(second as Seen)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(k) a remote compaction's request ends at its cut with no list, and the turn after it carries the list",
  async () => {
    const item = answer("ask_k", "Compact it remotely.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { prompt: "Second question." },
        { prompt: "Third question." },
        { compact: true },
        { prompt: "Fourth question." },
      ],
      {
        methodOrder: "[remote, soft]",
        model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
      }
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [, , third, fourth, ...rest] = session.turns;
    if (third === undefined || fourth === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toBe("Third question.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(third)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(third)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(m) a remote compaction cut right after a delivered message ends at it with no list, and keeps no message past it",
  async () => {
    const item = answer("ask_m", "Compact after the delivery.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { prompt: "Second question." },
        { deliver: "ENVOY-DELIVERY: CI finished." },
        { compact: true },
        { prompt: "Fourth question." },
      ],
      {
        methodOrder: "[remote, soft]",
        model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
      }
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [, , delivered, fourth, ...rest] = session.turns;
    if (delivered === undefined || fourth === undefined) throw new Error("want four turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toContain("ENVOY-DELIVERY: CI finished.");
    expect(shapeOf(compacted)).toEqual(shapeOf(withoutList(delivered)));
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(delivered)).toBe(expected);
    expect(listOf(fourth)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(n) a remote compaction that keeps no tail carries no list, and the turn after it carries the list",
  async () => {
    const item = answer("ask_n", "Compact it all.", 1);
    const session = await runSession(
      binary(),
      [
        { route: { kind: "list", items: [item] } },
        { prompt: "First question." },
        { deliver: "QUIET-ONE: a notice.", quiet: true },
        { deliver: "QUIET-TWO: another notice.", quiet: true },
        { compact: true },
        { prompt: "Second question." },
      ],
      {
        methodOrder: "[remote, soft]",
        model: ["compat: {supportsServerCompaction: true, bedrockMessagesApi: true}"],
      }
    );

    const compactions = session.seen.filter(isRemoteCompaction);
    expect(compactions).toHaveLength(1);
    const compaction = compactions[0] as Seen;
    const [first, second, ...rest] = session.turns;
    if (first === undefined || second === undefined) throw new Error("want two turns");
    expect(rest).toEqual([]);
    const compacted = messagesOf(compaction);
    expect(textOf(compacted.at(-1))).toContain("QUIET-TWO: another notice.");
    expect(JSON.stringify(compacted)).toContain("QUIET-ONE: a notice.");
    expect(JSON.stringify(compacted)).toContain("First question.");
    expect(carriesList(compaction)).toBe(false);
    const expected = sentList(renderSessionAnswers([item], { now: Date.now() }).text);
    expect(listOf(first)).toBe(expected);
    expect(listOf(second)).toBe(expected);
  }
);

test.skipIf(skipped)(
  "(l) two copies and an empty list: one answers request, and the request waits on that read alone",
  async () => {
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [] } }, { prompt: "First question." }],
      { twoCopies: true, warm: true }
    );

    const [first, ...rest] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    expect(rest).toEqual([]);
    const openAsks = session.seen.filter((request) => request.path === "/api/v1/asks/open");
    expect(openAsks.filter((request) => request.index < first.index)).toHaveLength(2);
    expect(openAsks.filter((request) => request.index > first.index)).toHaveLength(1);
    expect(session.answers).toHaveLength(1);
    const read = session.answers[0] as Seen;
    expect(read.answeredAfter).toBeDefined();
    expect(first.index).toBeGreaterThanOrEqual(read.answeredAfter as number);
    expect(carriesList(first)).toBe(false);
    expect(session.waits.length).toBeGreaterThan(0);
    expect(session.waits.filter((wait) => wait.endedBy !== "answered")).toEqual([]);
  }
);

const mainEntry = process.env.LEGION_TEST_MAIN_PI_ENVOY_ENTRY;
if (mainEntry === undefined && !skipped) {
  console.log(
    "session-answers-omp.test.ts: LEGION_TEST_MAIN_PI_ENVOY_ENTRY is unset, so the rows of two builds (t1-t5) do not run"
  );
}

const LEGACY_FROM_CACHE =
  "rebuilding an older extension copy's answers list from its exact matching local cache";
const LEGACY_FROM_READ = "no local cache matches the older extension copy's answers list";
const LEGACY_OMITTED = "envoy: an older answers list could not be rebuilt";

const CACHE_FAULT = `import { appendFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";

export default function cacheFault(pi) {
  let injected = false;
  pi.on("context", async (_event, context) => {
    const fault = process.env.CACHE_FAULT;
    if (injected || fault === undefined) return undefined;
    injected = true;
    const session = context.sessionManager.getSessionId();
    const wanted = String(process.env.DISPATCH_URL).replace(/\\/+$/, "");
    const state = globalThis[Symbol.for("legion.pi-envoy.session-answers.v4")];
    let url;
    let entry;
    for (const [key, value] of state?.sessions?.get(session) ?? []) {
      if (key.replace(/\\/+$/, "") === wanted) {
        url = key;
        entry = value;
      }
    }
    const stale =
      fault === "none"
        ? undefined
        : { ...JSON.parse(await Bun.file(fault).text()), dispatch_url: url ?? wanted };
    const found = entry?.cache !== undefined;
    if (entry !== undefined) entry.cache = stale;
    const stateRoot =
      process.env.DISPATCH_STATE_DIR ||
      join(process.env.XDG_STATE_HOME || join(process.env.HOME, ".local", "state"), "dispatch");
    const file = join(stateRoot, "sessions", session, "answers.json");
    if (stale === undefined) await rm(file, { force: true });
    else await writeFile(file, JSON.stringify(stale));
    const fact = { session, url, found, fault: stale === undefined ? "removed" : "replaced", file };
    await appendFile(process.env.CACHE_FAULT_RECORD, JSON.stringify(fact) + "\\n");
    return undefined;
  });
}
`;

function sendTo(
  text: string,
  minutesAgo: number,
  targeted: boolean
): SessionAnswer & { readonly targeted?: true } {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id: randomUUID(),
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "alice" },
    text,
    owner: null,
    ref: null,
    href: "/agents/session-answers-omp/live",
    ...(targeted ? { targeted: true as const } : {}),
  };
}

function commentOn(text: string, minutesAgo: number): SessionAnswer {
  const id = randomUUID();
  return {
    kind: "comment",
    relation: "commented_on_an_issue",
    id,
    at: new Date(Date.now() - minutesAgo * MINUTE).toISOString(),
    author: { kind: "user", id: "bob" },
    text,
    owner: { issue: { key: "LEGION-1", title: "The work" } },
    ref: `dispatch://LEGION-1/comment/${id}`,
    href: `/issues/LEGION-1/comments/${id}`,
  };
}

const faultDirectory = temporaryDirectories("session-answers-fault");

async function twoBuilds(
  fault?:
    | "none"
    | { readonly read_at: string; readonly total: number; readonly items: readonly SessionAnswer[] }
): Promise<{
  readonly entries: string[];
  readonly env: Record<string, string>;
  readonly record: string;
}> {
  if (mainEntry === undefined) throw new Error("LEGION_TEST_MAIN_PI_ENVOY_ENTRY is unset");
  const head = path.join(import.meta.dir, "envoy.ts");
  const directory = faultDirectory();
  const record = path.join(directory, "fault.jsonl");
  if (fault === undefined) return { entries: [mainEntry, head], env: {}, record };
  const extension = path.join(directory, "cache-fault.ts");
  await writeFile(extension, CACHE_FAULT);
  let named = "none";
  if (fault !== "none") {
    named = path.join(directory, "stale-cache.json");
    await writeFile(named, JSON.stringify(fault));
  }
  return {
    entries: [mainEntry, extension, head],
    env: { CACHE_FAULT: named, CACHE_FAULT_RECORD: record },
    record,
  };
}

async function faultInjected(record: string): Promise<Record<string, unknown>> {
  const lines = (await readFile(record, "utf8")).split("\n").filter((line) => line !== "");
  expect(lines, "the cache fault's record").toHaveLength(1);
  return JSON.parse(lines[0] as string) as Record<string, unknown>;
}

async function expectMainListHeld(sessions: string, marker: string): Promise<void> {
  const files = (await readdir(sessions, { recursive: true }))
    .filter((file) => file.endsWith(".jsonl"))
    .map((file) => path.join(sessions, file));
  const entries = (await Promise.all(files.map((file) => readFile(file, "utf8"))))
    .flatMap((text) => text.split("\n"))
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line) as Record<string, unknown>);
  const placed = entries.filter(
    (entry) => entry.type === "custom" && entry.customType === "envoy-answers-sent"
  );
  expect(
    JSON.stringify(placed[0] ?? null).includes(marker),
    "the first list the session recorded placing, the build of main's, holds the Send"
  ).toBe(true);
}

function untilTaken(send: SessionAnswer, route?: Route): Step[] {
  return [
    { prompt: "First question." },
    { prompt: "Second question, the Send still untaken." },
    ...(route === undefined ? [] : [{ route }]),
    { take: { id: send.id, body: send.text } },
    { prompt: "After the take." },
  ];
}

function expectTwoBuildRequests(
  turns: readonly Request[],
  marker: string,
  expected: string[][]
): void {
  expect(turns).toHaveLength(4);
  for (const turn of turns.slice(0, 2)) {
    expect(JSON.stringify(messagesOf(turn))).not.toContain(marker);
  }
  expect(textOf(withoutList(turns[2] as Request).at(-1))).toContain(marker);
  expect(
    turns.map((turn) => listsOf(turn).map(({ text }) => text)),
    "the answers messages of each request, in order"
  ).toEqual(expected);
  expectPrefixes(turns);
}

async function legacyPaths(home: string): Promise<string[]> {
  return (await logged(home, "older extension copy's answers list")).map((line) => {
    if (line.includes(LEGACY_FROM_CACHE)) return "cache";
    if (line.includes(LEGACY_FROM_READ)) return "read";
    throw new Error(`a log line names neither path for an older copy's list: ${line}`);
  });
}

test.skipIf(skipped || mainEntry === undefined)(
  "(t1) two builds: main's list holding an untaken targeted Send is rebuilt from the cache that renders it exactly, the Send left out and every other item kept, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = [answer("ask_t1", "Keep this answer.", 2), commentOn("Keep this comment.", 3)];
    const builds = await twoBuilds();
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [send, ...kept] } }, ...untilTaken(send)],
      { entries: builds.entries }
    );
    await expectMainListHeld(session.sessions, marker);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers(kept, { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [untaken],
      [untaken],
      [untaken],
      [untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["cache", "cache"]);
  }
);

test.skipIf(skipped || mainEntry === undefined)(
  "(t2) two builds: main's list from a cache whose items carry no targeted field keeps main's bytes on every request",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, false);
    const items = [
      send,
      answer("ask_t2", "Keep this answer.", 2),
      commentOn("Keep this comment.", 3),
    ];
    const builds = await twoBuilds();
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items } }, ...untilTaken(send)],
      { entries: builds.entries }
    );
    await expectMainListHeld(session.sessions, marker);
    const list = sentList(renderSessionAnswers(items, { now: Date.now() }).text);
    expect(session.turns).toHaveLength(4);
    expect(textOf(withoutList(session.turns[2] as Request).at(-1))).toContain(marker);
    expect(session.turns.map((turn) => listsOf(turn).map(({ text }) => text))).toEqual([
      [list],
      [list],
      [list],
      [list],
    ]);
    expectPrefixes(session.turns);
    expect(await legacyPaths(session.home)).toEqual(["cache"]);
  }
);

test.skipIf(skipped || mainEntry === undefined)(
  "(t3) two builds, the cache taken away by an injected fault: this build's own read answers, the Send left out and every other item kept, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = [answer("ask_t3", "Keep this answer.", 2), commentOn("Keep this comment.", 3)];
    const builds = await twoBuilds("none");
    const session = await runSession(
      binary(),
      [{ route: { kind: "list", items: [send, ...kept] } }, ...untilTaken(send)],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "removed" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    expect((session.answers[1] as Seen).index).toBeLessThan(first.index);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers(kept, { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [untaken],
      [untaken],
      [untaken],
      [untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache"]);
  }
);

test.skipIf(skipped || mainEntry === undefined)(
  "(t4) two builds, a stale cache put in place by an injected fault and this build's read failing: the rule acts on the stale cache's items by id, the Send left out, on each request until the take",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const answered = answer("ask_t4", "Keep this answer.", 2);
    const current = commentOn("The comment as Dispatch reads it now.", 3);
    const staleComment = commentOn(
      `STALE-${randomUUID().slice(0, 8)}: the comment as read before.`,
      3
    );
    const stale = {
      read_at: new Date(Date.now() - 2 * MINUTE).toISOString(),
      total: 3,
      items: [send, answered, staleComment],
    };
    const builds = await twoBuilds(stale);
    const listed = { kind: "list", items: [send, answered, current] } as const;
    const session = await runSession(
      binary(),
      [
        { route: { kind: "each", routes: [listed, { kind: "error", status: 503 }] } },
        ...untilTaken(send, listed),
      ],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "replaced" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    const cached = cachedOf(listsOf(first)[0]?.text ?? "");
    expect(cached.readAt).toBe(stale.read_at);
    const now = Date.now();
    const staleList = sentList(
      renderSessionAnswers([answered, staleComment], { now, cached }).text
    );
    const untaken = `${renderSessionAnswers([current], { now }).text}\n${UPDATE}\nItems no longer in the latest read: ${staleComment.ref}.`;
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [staleList],
      [staleList],
      [staleList, untaken],
      [staleList, untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache", "cache", "cache"]);
    expect(await logged(session.home, LEGACY_OMITTED)).toEqual([]);
  }
);

test.skipIf(skipped || mainEntry === undefined)(
  "(t5) two builds, the cache taken away by an injected fault and this build's read failing: the request carries the failure line, not main's list, and the session is told once",
  async () => {
    const marker = `FIFTH-${randomUUID().slice(0, 8)}`;
    const send = sendTo(marker, 1, true);
    const kept = answer("ask_t5", "Keep this answer.", 2);
    const listed = { kind: "list", items: [send, kept] } as const;
    const builds = await twoBuilds("none");
    const session = await runSession(
      binary(),
      [
        { route: { kind: "each", routes: [listed, { kind: "error", status: 503 }] } },
        ...untilTaken(send, listed),
      ],
      { entries: builds.entries, env: builds.env }
    );
    await expectMainListHeld(session.sessions, marker);
    expect(await faultInjected(builds.record)).toMatchObject({ found: true, fault: "removed" });
    const [first] = session.turns;
    if (first === undefined) throw new Error("no turn 1");
    const failure = listsOf(first)[0]?.text ?? "";
    expect(failure).toStartWith(FAILURE_MARKER);
    const now = Date.now();
    const untaken = sentList(renderSessionAnswers([kept], { now }).text);
    const taken = `${renderSessionAnswers([send], { now }).text}\n${UPDATE}`;
    expectTwoBuildRequests(session.turns, marker, [
      [failure],
      [failure],
      [failure, untaken],
      [failure, untaken, taken],
    ]);
    expect(await legacyPaths(session.home)).toEqual(["read", "cache", "cache"]);
    expect(await logged(session.home, LEGACY_OMITTED)).toHaveLength(1);
  }
);
