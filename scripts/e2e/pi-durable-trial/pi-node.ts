import { readFileSync } from "node:fs";
import { createRegistry, defineExtension, section } from "@earendil-works/pi-durable";
import { pi } from "@rivet-dev/pi";
import { setup } from "rivetkit";
import { appendLine, argument, get, type Json, post } from "./server.ts";

interface Descriptor {
  readonly name: string;
  readonly description: string;
  readonly parameters: object;
}

interface Result {
  readonly text: string;
  readonly isError: boolean;
  readonly ends?: boolean;
}

const log = argument("log");
const caller = argument("caller");
const tools = argument("tools");
const destination = argument("destination");
const message = argument("message");
const heedsStop = argument("heeds-stop") === "true";
const model = argument("model");
const separator = model.indexOf("/");
const provider = model.slice(0, separator);
const systemPrompt = readFileSync(argument("system-prompt"), "utf8").trimEnd();
const offered = JSON.parse(readFileSync(argument("descriptors"), "utf8")) as Descriptor[];

const REPLY_KINDS = ["answered", "not_answered", "needs_work"];

function faultOf({ kind, text, needs }: Json): string | undefined {
  if (typeof kind !== "string" || typeof text !== "string")
    return "the reply has no kind or no text";
  if (!REPLY_KINDS.includes(kind)) return `the reply's kind "${kind}" is none of the form's`;
  if (text.trim() === "") return `a ${kind} reply with no text`;
  if (kind !== "answered" && String(needs ?? "").trim() === "")
    return `a ${kind} reply names no needs`;
  return undefined;
}

let firstReply: Promise<string> | undefined;

async function findFirstReply(callId: string): Promise<string> {
  const { effects } = await get(`${destination}/effects?kind=dispatch.reply`);
  const [first] = effects as Json[];
  return first === undefined ? callId : String(first["source"]).split(":").slice(2).join(":");
}

async function reply(args: Json, callId: string, signal: AbortSignal | undefined): Promise<Result> {
  const fault = faultOf(args);
  if (fault !== undefined) {
    const why = `Your reply is not in the reply form, so it reaches no one: ${fault}.`;
    return { text: `${why} Call reply again with kind, text and needs.`, isError: true };
  }
  const taken: Result = { text: "The reply was taken.", isError: false, ends: true };
  const effect = {
    kind: "dispatch.reply",
    key: message,
    body: args["text"],
    source: `reply:${String(args["kind"])}:${callId}`,
    copy: caller,
  };
  try {
    firstReply ??= findFirstReply(callId);
    if ((await firstReply) !== callId) return taken;
    await post(`${destination}/effects`, effect, signal);
  } catch (error) {
    firstReply = undefined;
    throw error;
  }
  return taken;
}

async function call(tool: string, args: Json, callId: string, stop: AbortSignal): Promise<Result> {
  if (caller === "reader") await new Promise(() => undefined);
  const signal = heedsStop ? stop : undefined;
  const told = () => appendLine(log, { event: "tool told to stop", tool, callId });
  stop.addEventListener("abort", told);
  appendLine(log, { event: "tool started", tool, callId, arguments: args });
  await get(`${destination}/gate?copy=${caller}`, signal);
  const result =
    tool === "reply"
      ? await reply(args, callId, signal)
      : ((await post(`${tools}/call`, { tool, arguments: args, callId, caller }, signal)) as Json &
          Result);
  stop.removeEventListener("abort", told);
  const { text, isError } = result;
  appendLine(log, { event: "tool answered", tool, callId, text, isError });
  return result;
}

const registry = createRegistry();
registry.install(
  defineExtension({
    name: "trial",
    sections: [section("mechanics", () => systemPrompt, { tag: false })],
  })
);

const agent = pi({
  registry,
  tools: Object.fromEntries(
    offered.map(({ name, description, parameters }) => [
      name,
      {
        description,
        parameters,
        async execute(
          actor: { readonly abortSignal: AbortSignal },
          args: unknown,
          api: { readonly callId: string },
          context: { readonly abortSignal?: AbortSignal | undefined }
        ) {
          const signals = [
            actor.abortSignal,
            ...(context.abortSignal === undefined ? [] : [context.abortSignal]),
          ];
          const { text, isError, ends } = await call(
            name,
            args as Json,
            api.callId,
            AbortSignal.any(signals)
          );
          return {
            output: [{ type: "text" as const, text }],
            isError,
            ...(ends === true ? { control: { terminate: true } } : {}),
          };
        },
      },
    ])
  ),
  model,
  thinkingLevel: argument("thinking") as "medium",
  providers: {
    [provider]: {
      baseUrl: argument("relay"),
      api: "anthropic-messages",
      apiKey: "trial",
      models: [
        {
          id: model.slice(separator + 1),
          name: model,
          reasoning: true,
          input: ["text"],
          cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
          contextWindow: 1_000_000,
          maxTokens: Number(argument("max-tokens")),
          thinkingLevelMap: { off: null, minimal: null },
          compat: { forceAdaptiveThinking: true, supportsTemperature: false },
        },
      ],
    },
  },
  settings: { compaction: { enabled: false } },
  onAnswer: () => {
    appendLine(log, { event: "answered" });
  },
  onReport: (report) => {
    appendLine(log, { event: "report", kind: report.kind, error: String(report.error) });
  },
  onWake: (actor) => {
    appendLine(log, { event: "actor woke", key: actor.key });
  },
  onSleep: () => {
    appendLine(log, { event: "actor slept" });
  },
});

setup({ use: { agent }, noWelcome: true }).start();
appendLine(log, { event: "node started", pid: process.pid });
