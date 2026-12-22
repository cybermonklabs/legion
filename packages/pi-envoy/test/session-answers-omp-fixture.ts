import { expect } from "bun:test";
import { appendFile, link, readdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import {
  ANSWERS_WAIT_RECORD_FILE,
  isSessionAnswersText,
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
import { settled } from "@legion/test-fixtures/wait";

// The real Oh My Pi does not keep the messages a context handler returns. The cases can only
// see the answers lists, their placement and the host's cache anchors in the requests it sends.
// One stand-in serves the model gateway, the Envoy listener and Dispatch's answers route.
const extensionDir = path.join(import.meta.dir, "../extensions");
export const envoyExtension = path.join(extensionDir, "envoy.ts");

/** The Dispatch token the session is handed. */
const DISPATCH_TOKEN = fixtureSecret("dsp");

/** Each test file owns its cleanup stack and registers its own `afterEach` hook. */
export function createSessionAnswersFixture() {
  const omp = process.env.LEGION_TEST_OMP;
  const onActions = process.env.GITHUB_ACTIONS === "true";
  const skipped = omp === undefined && !onActions;
  const binary = (): string => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    return omp;
  };
  const cleanup: Cleanup = [];
  const dispose = async (): Promise<void> => {
    for (const step of cleanup.splice(0).reverse()) await step();
  };
  return { binary, dispose, runSession: runSession.bind(undefined, cleanup), skipped };
}

/** What the stand-in's answers route does: list `items` at once, accept and never answer, answer
 *  as a Dispatch build older than the route does, or answer `status` with Dispatch's JSON error
 *  body; or, `each`, answer the session's n-th read as `routes[n]` does, and every read after the
 *  last as the last does. */
export type Route = OneRoute | { readonly kind: "each"; readonly routes: readonly OneRoute[] };

type OneRoute =
  | {
      readonly kind: "list";
      readonly items: readonly SessionAnswer[];
    }
  | { readonly kind: "hang" }
  | { readonly kind: "missing" }
  | { readonly kind: "error"; readonly status: number };

/** One thing the session is told over RPC, in order, or a change in the answers route before the
 *  next one: a prompt, a manual compaction, a `/btw` side question, a handoff, an Envoy delivery
 *  (`DELIVERER`) that starts a turn or, quiet, only joins the conversation, or a person's Send
 *  the session takes (`TAKER`). A restart ends omp and starts it again over the same session
 *  (`--resume`), as a pod's next life resumes the session its idle release left. */
export type Step =
  | { readonly prompt: string }
  | { readonly compact: true }
  | { readonly btw: string }
  | { readonly handoff: true }
  | { readonly deliver: string; readonly quiet?: true }
  | { readonly take: { readonly id: string; readonly body: string } }
  | { readonly route: Route }
  | { readonly restart: true };

/**
 * An extension standing in for an Envoy delivery, which the stand-in's Envoy listener cannot
 * send (pi-envoy reads deliveries off NATS): `/deliver <text>` sends an `envoy-message` as
 * `extensions/envoy.ts` sends a delivery, `deliverAs: "steer"` and `triggerTurn: true`, and
 * `/deliver-quiet <text>` the same with no turn. The host queues a send and `sendMessage`
 * returns nothing to await, so the quiet command polls for the condition itself: it returns once
 * the branch holds one more entry with the text than before it sent, the text as an entry's JSON
 * holds it (a newline escaped), so a text of several lines and one the branch holds already are
 * waited for too.
 */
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

/**
 * An extension standing in for pi-envoy's take of a person's Send, which the stand-in cannot relay
 * (pi-envoy reads Sends off NATS): `/take-send {"id","body"}` hands the Send's words to the host's
 * typed input with its Dispatch id as the tag, once the command has returned, as pi-envoy hands
 * an accepted Send to it (`runTypedInput`, `pi.sendUserInput`). The host writes that turn with
 * the tag, which is the take both builds of the plugin read, and the turn is a run of its own.
 */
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

/** One wait the session gave a request's answers read, as its own record names it: the delay it
 *  armed and which side ended the wait. */
export interface AnswersWait {
  readonly armedMs: number;
  readonly endedBy: "deadline" | "aborted" | "answered";
}

/** A request the stand-in served, with its place in the order the requests arrived in (`index`),
 *  and, for an answers request, how many requests had arrived when the stand-in answered it
 *  (`answeredAfter`): undefined while the stand-in still holds it. The cases read the order of
 *  these events, never a clock. */
export interface Seen extends Request {
  readonly index: number;
  answeredAfter?: number;
}

/** The assignment a case's `task` call hands its subagent, which tells its requests apart. */
const ASSIGNMENT = "SUBAGENT-ASSIGNMENT: report what you were told.";

/** Whether a Messages request is one of a compaction's summary calls, sent under their own system prompt. */
function isSummarization(request: Request): boolean {
  return JSON.stringify(request.body.system ?? null).includes(
    "Summarize user–AI coding-assistant conversations"
  );
}

/** Whether a Messages request is a turn of a conversation, the parent's or a subagent's: one that
 *  offers the agent's tools. The binary's side calls (a compaction summary, a subagent's label, a
 *  skill's routing hint) offer none. */
function isTurn(request: Request): boolean {
  return (
    Array.isArray(request.body.tools) && request.body.tools.length > 0 && !isSummarization(request)
  );
}

/** Whether a turn is the subagent's: it carries the assignment and none of the parent's conversation. */
export function isSubagentTurn(request: Request): boolean {
  const messages = JSON.stringify(request.body.messages);
  return messages.includes(ASSIGNMENT) && !messages.includes("First question.");
}

/** Whether a Messages request is a `/btw` side turn: one of its messages is the /btw prompt, which
 *  never enters the conversation. Not only the last, so a list put after it fails the case's
 *  assertions rather than its wait for the side turn. */
export function isSideTurn(request: Request): boolean {
  return messagesOf(request).some((message) => textOf(message).includes("<btw>"));
}

/** Whether a Messages request is Anthropic remote compaction's: it carries `compaction`. */
export function isRemoteCompaction(request: Request): boolean {
  return "compaction" in request.body;
}

/** Whether a Messages request is the handoff's: one of its messages is the host's handoff prompt,
 *  which never enters the conversation. */
export function isHandoff(request: Request): boolean {
  return messagesOf(request).some((message) =>
    textOf(message).includes("Write a handoff document for another instance of yourself.")
  );
}

/** Whether a Messages request is a turn of the main loop: a turn that is none of the above. */
export function isMainTurn(request: Request): boolean {
  return (
    isTurn(request) && !isSideTurn(request) && !isRemoteCompaction(request) && !isHandoff(request)
  );
}

/** A request's own messages: what the session sent, without the host's date/cwd reminders, which
 *  it sends as messages of their own once the local date has changed (`ownMessages`). */
export function messagesOf(request: Request): unknown[] {
  return ownMessages(request.body);
}

/** The text of a message as the binary sent it: string content, or its text blocks joined. */
export function textOf(message: unknown): string {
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

// Keep the expected text as literals, not exports of the extension. Against older builds that
// do not export them, the cases must compare what the model receives, not fail on import.

/** The sentence each list a request appends carries after the list, as its second text block. */
export const REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
export const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.\nThis read succeeded; it replaces earlier read-failure lines.";

/** How the failure line, which stands in for a list that could not be read, begins. */
export const FAILURE_MARKER =
  "[Dispatch: people's answers from the last 72 hours could not be read (";

/** A list's text as a request carries it: the stand-in model takes text only (`input: [text]`),
 *  and the binary sends such a model a message's text blocks joined with a newline in one text,
 *  so the list arrives as `list`, a newline and the sentence. */
export function sentList(list: string | undefined): string {
  if (list === undefined) throw new Error("the list renders nothing");
  return `${list}\n${REPLACES}`;
}

/** The request's one answers message, a list (`sentList`) or the failure line, a user message of
 *  its own with no cache anchor, and its text as the request carries it. */
export function listOf(request: Request): string {
  const lists = messagesOf(request).filter((message) => isSessionAnswersText(textOf(message)));
  expect(lists).toHaveLength(1);
  const [list] = lists;
  expect(list).toMatchObject({ role: "user" });
  expect(JSON.stringify(list)).not.toContain("cache_control");
  return textOf(list);
}

/** The request's list, which must be its last message: where a list that shows something new goes. */
export function lastListOf(request: Request): string {
  expect(isSessionAnswersText(textOf(messagesOf(request).at(-1)))).toBe(true);
  return listOf(request);
}

/** Every answers message of the request, a list or the failure line, in order: its index among the
 *  request's messages and its text. */
export function listsOf(request: Request): { readonly index: number; readonly text: string }[] {
  return messagesOf(request).flatMap((message, index) =>
    isSessionAnswersText(textOf(message)) ? [{ index, text: textOf(message) }] : []
  );
}

/** Whether any message of the request is a list or the failure line. */
export function carriesList(request: Request): boolean {
  return messagesOf(request).some((message) => isSessionAnswersText(textOf(message)));
}

/** The request's messages without its answers messages. */
export function withoutList(request: Request): unknown[] {
  return messagesOf(request).filter((message) => !isSessionAnswersText(textOf(message)));
}

/** Messages as JSON with their cache anchors set aside: the binary sends an anchored text message
 *  as a block with `cache_control` and an unanchored one as a plain string, which the Messages API
 *  reads as that one text block, so both are written as blocks and the anchors dropped. */
export function bare(messages: readonly unknown[]): string {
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

/**
 * Checks that each of `requests` begins with every message of the one before it, the same content
 * once the cache anchors are set aside (`bare`): the prefix the next request reads from the prompt
 * cache. When a pair differs, the first message that differs is printed from both before the check
 * fails, so a failure names the message that changed.
 */
export function expectPrefixes(requests: readonly Request[]): void {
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

export const MINUTE = 60_000;

/** A person's answer to the session's ask, written `minutesAgo` minutes ago. */
export function answer(id: string, text: string, minutesAgo: number): SessionAnswer {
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

/** The lines of Oh My Pi's own log under the session's `home` that hold `phrase`, in order: a
 *  warning the extension logs reaches it as it is written. */
export async function logged(home: string, phrase: string): Promise<string[]> {
  const logs = path.join(home, ".omp", "logs");
  const files = await Promise.all(
    (await readdir(logs)).map((name) => readFile(path.join(logs, name), "utf8"))
  );
  return files.flatMap((text) => text.split("\n")).filter((line) => line.includes(phrase));
}

/**
 * Runs an ordinary session (the Envoy extension from this checkout, Dispatch configured, no Legion
 * environment) through `steps` on the real Oh My Pi. Each turn is answered by `reply`, or `Answer
 * N.`; each compaction summary call with a fixed summary; every other side call with a label.
 * `reply` may change the answers route as the stand-in answers a turn. `methodOrder` is the
 * compaction's (`[soft]` by default) and `model` lines go on the stand-in model's entry in
 * models.yml. With `twoCopies`, omp loads the extension twice: from this checkout and through a
 * hard link to it beside it, which both omp and Bun take for another file (omp loads a symlink and
 * its target once). `entries` names the extension files omp loads in place of this checkout's
 * extension, in the order given, which is the order the host runs their handlers in: two builds of
 * the plugin, each from a checkout of its own with its own installed modules, and any test-only
 * extension between them. `env` goes into omp's environment beside the plugin's own variables.
 * With `warm`, the profile's model catalog is built before the session starts.
 * Once the steps have settled, `until` is awaited before omp's stdin closes. Returns every request
 * the stand-in served, in order of arrival, the main loop's turns among them, how many requests
 * had arrived when each step was sent (`sentAfter`, route changes and restarts left out), and the
 * directory the session's transcripts are in.
 */
async function runSession(
  cleanup: Cleanup,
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
  /** Each wait a request's answers read was given, from the session's own record
   *  (`ANSWERS_WAIT_RECORD_FILE`, packages/envoy-client/src/session-answers.ts), in order. */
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
  // A route that never answers holds its request until the case ends, and lets go of it before
  // the stand-in stops (cleanup runs last first), which waits on every open request.
  const release = Promise.withResolvers<void>();

  const seen: Seen[] = [];
  let answered = 0;
  // A /btw step has settled once the stand-in serves its side turn: omp answers the RPC command
  // before it sends the side turn's request.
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
    // An unavailable open-asks read arms no run-end self-check, so every Messages request is a
    // turn of the conversation or one of the binary's side calls.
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
        // What a Dispatch build without the route answers (routes/router.go's fallback).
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
        // What Dispatch answers a read it cannot serve: its JSON error body, with the status.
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
    // The Envoy listener: registration and any read answer with an interest, and a registration
    // is answered the consumer the listener gave the session (`deliveryFor`), as every stand-in
    // listener of this repository answers one: the client refuses a registration answered no
    // delivery, which would leave this session's Envoy inbound unavailable.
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
    // Keep only the newest turn, so a short conversation still has something to summarize.
    "  keepRecentTokens: 1",
    `  methodOrder: ${options.methodOrder ?? "[soft]"}`,
    ...(options.config ?? []),
  ]);
  if (options.model !== undefined) {
    // The stand-in model is the last entry models.yml lists.
    await appendFile(
      path.join(home, ".omp", "agent", "models.yml"),
      options.model.map((line) => `        ${line}\n`).join("")
    );
  }
  if (options.warm === true) {
    // A fresh profile has no model catalog, so the binary builds one beside its first turn, and
    // that work holds its event loop for one to two seconds (measured with --cpu-prof: the model
    // registry's refresh), whatever any extension does: an answers read in flight then meets its
    // own deadline timer and Dispatch's answer at once, and either may win. A pane's profile has
    // the catalog already. Building it first keeps that host cost out of a case whose read is
    // decided by its own deadline.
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
  const extensions = [...(options.entries ?? [envoyExtension])];
  if (options.twoCopies === true) {
    // Beside the original, so its relative imports resolve to the same modules a symlink's did.
    const copy = path.join(extensionDir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
    await link(envoyExtension, copy);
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

  // A prompt, a delivery and a take have settled at their terminal agent_end; a compaction, a
  // handoff and a quiet delivery (an RPC prompt that runs a command) at their RPC response; a /btw
  // once its side turn was served.
  let settle: ((frame: object) => boolean) | undefined;
  let stepSettled = Promise.withResolvers<void>();
  /** omp over the session, with `args` after the harness's flags; its cleanup goes on `cleanup`
   *  after the stand-in's, so it is killed before the stand-in stops. Every life of the session
   *  appends to the one wait record. */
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
      // omp exits once its stdin closes, as a pod's process ends at its idle release, and the
      // next process resumes the session from its transcript, as the pod's next life does.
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

/** A reply that answers the turn after `prompt` with a `task` call handing `ASSIGNMENT` to one
 *  subagent, calling `onTask` as it does; resolves `subagent` when the subagent's first turn
 *  arrives. Every other turn is answered `Done.`. */
export function delegating(
  prompt: string,
  onTask: (setRoute: (route: Route) => void) => void = () => {}
) {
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
