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
  type Rpc,
  resumeId,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import { createRowStandin, type StartRowStandin } from "./row-standin";

const extensionDir = path.join(import.meta.dir, "../extensions");
export const envoyExtension = path.join(extensionDir, "envoy.ts");

const DISPATCH_TOKEN = fixtureSecret("dsp");

interface AnswersRoot {
  readonly home: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly root: string;
}

interface SharedAnswersHost {
  readonly deliverer: boolean;
  paths?: AnswersRoot;
  rpc?: Rpc;
  onFrame?: (frame: object) => void;
}

export function createSessionAnswersFixture(reuse?: "standin" | "host" | "host-with-deliverer") {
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
  const serve: StartRowStandin = reuse
    ? createRowStandin()
    : (answer) => serveStandin(cleanup, answer);
  const shared: SharedAnswersHost | undefined =
    reuse === "host" || reuse === "host-with-deliverer"
      ? { deliverer: reuse === "host-with-deliverer" }
      : undefined;
  return {
    binary,
    dispose,
    runSession: runSession.bind(undefined, cleanup, serve, shared),
    skipped,
  };
}

export type Route = OneRoute | { readonly kind: "each"; readonly routes: readonly OneRoute[] };

type OneRoute =
  | {
      readonly kind: "list";
      readonly items: readonly SessionAnswer[];
    }
  | { readonly kind: "hang" }
  | { readonly kind: "missing" }
  | { readonly kind: "error"; readonly status: number };

export type Step =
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

export interface AnswersWait {
  readonly armedMs: number;
  readonly endedBy: "deadline" | "aborted" | "answered";
}

export interface Seen extends Request {
  readonly index: number;
  answeredAfter?: number;
}

const ASSIGNMENT = "SUBAGENT-ASSIGNMENT: report what you were told.";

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

export function isSubagentTurn(request: Request): boolean {
  const messages = JSON.stringify(request.body.messages);
  return messages.includes(ASSIGNMENT) && !messages.includes("First question.");
}

export function isSideTurn(request: Request): boolean {
  return messagesOf(request).some((message) => textOf(message).includes("<btw>"));
}

export function isRemoteCompaction(request: Request): boolean {
  return "compaction" in request.body;
}

export function isHandoff(request: Request): boolean {
  return messagesOf(request).some((message) =>
    textOf(message).includes("Write a handoff document for another instance of yourself.")
  );
}

export function isMainTurn(request: Request): boolean {
  return (
    isTurn(request) && !isSideTurn(request) && !isRemoteCompaction(request) && !isHandoff(request)
  );
}

export function messagesOf(request: Request): unknown[] {
  return ownMessages(request.body);
}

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

export const REPLACES =
  "This list replaces every earlier list of people's answers in this conversation, and every earlier line saying the list could not be read: read only the newest one as current.";
export const UPDATE =
  "These items add to or update earlier lists. For each item, its latest version is current; other earlier items remain current unless withdrawn.\nThis read succeeded; it replaces earlier read-failure lines.";

export const FAILURE_MARKER =
  "[Dispatch: people's answers from the last 72 hours could not be read (";

export function sentList(list: string | undefined): string {
  if (list === undefined) throw new Error("the list renders nothing");
  return `${list}\n${REPLACES}`;
}

export function listOf(request: Request): string {
  const lists = messagesOf(request).filter((message) => isSessionAnswersText(textOf(message)));
  expect(lists).toHaveLength(1);
  const [list] = lists;
  expect(list).toMatchObject({ role: "user" });
  expect(JSON.stringify(list)).not.toContain("cache_control");
  return textOf(list);
}

export function lastListOf(request: Request): string {
  expect(isSessionAnswersText(textOf(messagesOf(request).at(-1)))).toBe(true);
  return listOf(request);
}

export function listsOf(request: Request): { readonly index: number; readonly text: string }[] {
  return messagesOf(request).flatMap((message, index) =>
    isSessionAnswersText(textOf(message)) ? [{ index, text: textOf(message) }] : []
  );
}

export function carriesList(request: Request): boolean {
  return messagesOf(request).some((message) => isSessionAnswersText(textOf(message)));
}

export function withoutList(request: Request): unknown[] {
  return messagesOf(request).filter((message) => !isSessionAnswersText(textOf(message)));
}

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

export async function logged(home: string, phrase: string): Promise<string[]> {
  const logs = path.join(home, ".omp", "logs");
  const files = await Promise.all(
    (await readdir(logs)).map((name) => readFile(path.join(logs, name), "utf8"))
  );
  return files.flatMap((text) => text.split("\n")).filter((line) => line.includes(phrase));
}

async function runSession(
  cleanup: Cleanup,
  serve: StartRowStandin,
  shared: SharedAnswersHost | undefined,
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
  const paths = shared?.paths ?? (await ompRoot(binary, "session-answers-omp-", cleanup));
  if (shared !== undefined) shared.paths = paths;
  const { home, workspace, sessions, root } = paths;
  const waitRecord = path.join(root, "answers-waits.jsonl");
  const priorWaits =
    shared?.rpc === undefined ? "" : await readFile(waitRecord, "utf8").catch(() => "");
  const summary = "SUMMARY-OF-THE-EARLIER-TURNS";
  let route: Route = { kind: "list", items: [] };
  const setRoute = (next: Route) => {
    route = next;
  };
  const release = Promise.withResolvers<void>();

  const seen: Seen[] = [];
  let answered = 0;
  let sideTurnServed = Promise.withResolvers<void>();
  const { base } = serve(async (url, body) => {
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
  const prepareExtensions = async (): Promise<string[]> => {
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
    const extensions = [...(options.entries ?? [envoyExtension])];
    if (options.twoCopies === true) {
      const copy = path.join(extensionDir, `.envoy-copy-${process.pid}-${Date.now()}.ts`);
      await link(envoyExtension, copy);
      cleanup.push(() => rm(copy, { force: true }));
      extensions.push(copy);
    }
    if (shared?.deliverer || steps.some((step) => "deliver" in step)) {
      const deliverer = path.join(root, "deliverer.ts");
      await writeFile(deliverer, DELIVERER);
      extensions.push(deliverer);
    }
    if (steps.some((step) => "take" in step)) {
      const taker = path.join(root, "taker.ts");
      await writeFile(taker, TAKER);
      extensions.push(taker);
    }
    return extensions;
  };

  let extensions: string[] | undefined;
  const launch = async (args: readonly string[]): Promise<Rpc> => {
    extensions ??= await prepareExtensions();

    const catalog = Promise.withResolvers<object>();
    const catalogID = "answers-model-catalog";
    const rpc = spawnRpc(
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
          if (
            "type" in frame &&
            frame.type === "response" &&
            "id" in frame &&
            frame.id === catalogID
          ) {
            catalog.resolve(frame);
            return;
          }
          if (shared === undefined) onFrame(frame);
          else shared.onFrame?.(frame);
        },
      },
      cleanup
    );
    rpc.send({ id: catalogID, type: "get_available_models" });
    const response = await settled(
      "omp's model catalog",
      Promise.race([catalog.promise, rpc.closed])
    );
    if (!("success" in response && response.success === true)) {
      throw new Error(`omp refused the model catalog request: ${JSON.stringify(response)}`);
    }
    return rpc;
  };
  let settle: ((frame: object) => boolean) | undefined;
  let stepSettled = Promise.withResolvers<void>();
  const onFrame = (frame: object) => {
    if (settle?.(frame)) {
      settle = undefined;
      stepSettled.resolve();
    }
  };
  const prior = shared?.rpc;
  if (shared !== undefined) shared.onFrame = onFrame;
  let rpc = prior ?? (await launch([]));
  if (shared !== undefined) shared.rpc = rpc;
  if (prior !== undefined) {
    const opened = Promise.withResolvers<object>();
    const switchID = "answers-new-session";
    settle = (frame) => {
      if (!("type" in frame && frame.type === "response" && "id" in frame && frame.id === switchID))
        return false;
      opened.resolve(frame);
      return true;
    };
    rpc.send({ id: switchID, type: "new_session" });
    const response = await settled(
      "omp to open a new answers session",
      Promise.race([opened.promise, rpc.closed])
    );
    expect(response).toMatchObject({ success: true, data: { cancelled: false } });
    seen.length = 0;
    answered = 0;
  }
  const sentAfter: number[] = [];
  for (const step of steps) {
    if ("route" in step) {
      route = step.route;
      continue;
    }
    if ("restart" in step) {
      await rpc.end();
      rpc = await launch(["--resume", await resumeId(sessions)]);
      if (shared !== undefined) shared.rpc = rpc;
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
  if (shared === undefined) await rpc.end();
  else release.resolve();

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
      .slice(priorWaits.length)
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => JSON.parse(line) as AnswersWait),
  };
}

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
