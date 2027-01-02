import { expect } from "bun:test";
import { writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { SessionAnswer } from "@legion/contracts";
import { runDispatchCli } from "@legion/envoy-client/dispatch-cli";
import { isSessionAnswersText } from "@legion/envoy-client/session-answers";
import {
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

const ENVOY_EXTENSION = path.join(import.meta.dir, "../extensions/envoy.ts");
const DISPATCH_TOKEN = fixtureSecret("dsp");
export const MINUTE = 60_000;

export function createSessionAnswersFixture() {
  const omp = process.env.LEGION_TEST_OMP;
  const skipped = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
  const binary = (): string => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    return omp;
  };
  const cleanup: Cleanup = [];
  const dispose = async (): Promise<void> => {
    const failures: unknown[] = [];
    for (const step of cleanup.splice(0).reverse()) {
      try {
        await step();
      } catch (error) {
        failures.push(error);
      }
    }
    if (failures.length === 1) throw failures[0];
    if (failures.length > 1) {
      throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
        cause: failures[0],
      });
    }
  };
  return { binary, dispose, runSession: runSession.bind(undefined, cleanup), skipped };
}

type Step =
  | { readonly prompt: string }
  | { readonly deliver: string; readonly quiet?: true }
  | { readonly answers: readonly SessionAnswer[] }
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

export function carriesList(request: Request): boolean {
  return messagesOf(request).some((message) => isSessionAnswersText(textOf(message)));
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

export function expectPrefix(before: Request, after: Request): void {
  const earlier = messagesOf(before);
  expect(bare(messagesOf(after).slice(0, earlier.length))).toBe(bare(earlier));
}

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

async function runSession(
  cleanup: Cleanup,
  binary: string,
  steps: readonly Step[],
  options: { readonly beforeResume?: (sessions: string) => Promise<void> } = {}
) {
  const { home, workspace, sessions, root } = await ompRoot(
    binary,
    "session-answers-omp-",
    cleanup
  );
  let items: readonly SessionAnswer[] = [];
  const turns: Request[] = [];
  const answerReads: string[] = [];
  let replied = 0;
  const { base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname === "/anthropic/v1/messages") {
      if (Array.isArray(body.tools) && body.tools.length > 0)
        turns.push({ path: url.pathname, body });
      replied += 1;
      return new Response(
        messageStream([{ type: "text", text: `Answer ${replied}.` }], `msg_${replied}`),
        {
          headers: { "content-type": "text/event-stream" },
        }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const session = /^\/api\/v2\/agents\/([^/]+)\/answers$/.exec(url.pathname)?.[1];
    if (session !== undefined) {
      answerReads.push(decodeURIComponent(session));
      return Response.json({
        session_id: decodeURIComponent(session),
        from: new Date(Date.now() - 72 * 60 * MINUTE).toISOString(),
        to: null,
        items,
        total: items.length,
        limit: 200,
        offset: 0,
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
  await writeStandinProfile(home, base);
  const extensions = [ENVOY_EXTENSION];
  if (steps.some((step) => "deliver" in step)) {
    const deliverer = path.join(root, "deliverer.ts");
    await writeFile(deliverer, DELIVERER);
    extensions.push(deliverer);
  }
  let onStep: ((frame: object) => void) | undefined;
  const start = async (args: readonly string[]): Promise<Rpc> => {
    const catalog = Promise.withResolvers<object>();
    const id = "answers-model-catalog";
    const rpc = spawnRpc(
      binary,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: { ENVOY_URL: base, DISPATCH_URL: base, DISPATCH_TOKEN },
        args,
        onFrame(frame) {
          if ("type" in frame && frame.type === "response" && "id" in frame && frame.id === id) {
            catalog.resolve(frame);
          } else onStep?.(frame);
        },
      },
      cleanup
    );
    rpc.send({ id, type: "get_available_models" });
    const response = await settled(
      "omp's model catalog",
      Promise.race([catalog.promise, rpc.closed])
    );
    if (!("success" in response && response.success === true)) {
      throw new Error(`omp refused the model catalog request: ${JSON.stringify(response)}`);
    }
    return rpc;
  };
  let rpc = await start([]);
  for (const step of steps) {
    if ("answers" in step) {
      items = step.answers;
      continue;
    }
    if ("restart" in step) {
      await rpc.end();
      await options.beforeResume?.(sessions);
      rpc = await start(["--resume", await resumeId(sessions)]);
      continue;
    }
    const done = Promise.withResolvers<void>();
    const quiet = "deliver" in step && step.quiet === true;
    onStep = (frame) => {
      if (!("type" in frame)) return;
      if (quiet && frame.type === "response" && "command" in frame && frame.command === "prompt") {
        if ("success" in frame && frame.success === true) done.resolve();
        else done.reject(new Error(`omp refused the quiet delivery: ${JSON.stringify(frame)}`));
      } else if (
        !quiet &&
        frame.type === "agent_end" &&
        !("isTerminal" in frame && frame.isTerminal === false)
      ) {
        done.resolve();
      }
    };
    rpc.send({
      type: "prompt",
      message:
        "prompt" in step ? step.prompt : `/${quiet ? "deliver-quiet" : "deliver"} ${step.deliver}`,
    });
    await settled("the step to settle in omp", Promise.race([done.promise, rpc.closed]));
    onStep = undefined;
  }
  await rpc.end();
  return {
    turns,
    answerReads,
    async readAnswers() {
      const session = await resumeId(sessions);
      let output = "";
      const code = await runDispatchCli(
        ["answers"],
        {
          HOME: home,
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: session,
          DISPATCH_URL: base,
          DISPATCH_TOKEN,
        },
        {
          cwd: workspace,
          stdout: (text) => {
            output += text;
          },
          stderr: (text) => {
            output += text;
          },
          readText: () => "",
        }
      );
      expect(answerReads).toEqual([session]);
      return { code, output };
    },
  };
}
