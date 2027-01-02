#!/usr/bin/env bun
import { appendFileSync, mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import type { Subprocess } from "bun";
import {
  MOD_INSTANCE_HEADER,
  MOD_MIN_CLAUDE_VERSION,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_STATUS_UNNAMED,
  MOD_URL_BASE,
  type ModEvent,
  type ModRequest,
  type ModRequestsBody,
  type ModResult,
  modSocketPath,
} from "../../../claude-envoy/hooks/mod-protocol";

interface Options {
  readonly server: string;
  readonly session: string;
  readonly stateDirectory: string;
  readonly configDirectory: string;
  readonly heartbeatMs: string;
  readonly stderr: string | undefined;
  readonly envFile: string | undefined;
  readonly mod: boolean;
  readonly withholdModAnswers: boolean;
  readonly startupStage: "identity-ready" | "transport-initialized";
}

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly name?: string;
  readonly args?: Record<string, unknown>;
  readonly session?: string;
  readonly everyMs?: number;
}

interface Repeat {
  stop: boolean;
  calls: number;
  failure: unknown;
  readonly loop: Promise<void>;
}
let repeating: Repeat | undefined;

interface ChannelResponse {
  readonly jsonrpc?: string;
  readonly id?: number;
  readonly error?: { readonly code: number; readonly message: string; readonly data?: unknown };
  readonly result?: { readonly isError?: boolean; readonly [key: string]: unknown };
}

class ChannelResponseError extends Error {
  constructor(
    method: string,
    readonly response: ChannelResponse,
    problem = "refused"
  ) {
    super(`the channel server ${problem} ${method}: ${JSON.stringify(response)}`);
  }
}

function parseOptions(argv: readonly string[]): Options {
  const values = new Map<string, string>();
  for (let index = 0; index < argv.length; index += 2) {
    const name = argv[index];
    const value = argv[index + 1];
    if (name === undefined || !name.startsWith("--") || value === undefined) {
      throw new Error(`claude-client: expected --name value pairs, got ${argv.join(" ")}`);
    }
    values.set(name.slice(2), value);
  }
  const server = values.get("server");
  const session = values.get("session");
  const stateDirectory = values.get("state-dir");
  const configDirectory = values.get("config-dir");
  const heartbeatMs = values.get("heartbeat-ms");
  if (server === undefined) throw new Error("claude-client: --server is required");
  if (session === undefined) throw new Error("claude-client: --session is required");
  if (stateDirectory === undefined) throw new Error("claude-client: --state-dir is required");
  if (configDirectory === undefined) throw new Error("claude-client: --config-dir is required");
  if (heartbeatMs === undefined) throw new Error("claude-client: --heartbeat-ms is required");
  const startupStage = values.get("startup-stage") ?? "identity-ready";
  if (startupStage !== "identity-ready" && startupStage !== "transport-initialized") {
    throw new Error(
      "claude-client: --startup-stage must be identity-ready or transport-initialized"
    );
  }
  return {
    server,
    session,
    stateDirectory,
    configDirectory,
    heartbeatMs,
    stderr: values.get("stderr"),
    envFile: values.get("env-file"),
    mod: values.get("mod") === "true",
    withholdModAnswers: values.get("withhold-mod-answers") === "true",
    startupStage,
  };
}

function readEnvFile(file: string | undefined): Record<string, string> {
  if (file === undefined) return {};
  const variables: Record<string, string> = {};
  for (const line of readFileSync(file, "utf8").split("\n")) {
    const text = line.trim();
    if (text === "" || text.startsWith("#")) continue;
    const equals = text.indexOf("=");
    if (equals <= 0) throw new Error(`claude-client: ${file} holds a line with no NAME=: ${text}`);
    variables[text.slice(0, equals)] = text.slice(equals + 1);
  }
  return variables;
}

const delivered: string[] = [];

function writeConversationRow(text: string): void {
  const project = join(options.configDirectory, "projects", "stand-in");
  mkdirSync(project, { recursive: true });
  const row = {
    type: "user",
    sessionId: conversation,
    uuid: crypto.randomUUID(),
    timestamp: new Date().toISOString(),
    origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
    message: { role: "user", content: text },
    pluginPrompt: { text },
  };
  appendFileSync(join(project, `${conversation}.jsonl`), `${JSON.stringify(row)}\n`);
}

function answerMod(request: ModRequest): ModResult | undefined {
  const { id } = request;
  if (request.call === "session.recorded") return { id, ok: true, value: {} };
  if (request.call !== "session.message") {
    return { id, ok: false, error: `the stand-in for Claude Code has no ${request.call}` };
  }
  const { text } = request.args.message;
  delivered.push(text);
  if (options.withholdModAnswers) return undefined;
  writeConversationRow(text);
  return { id, ok: true, value: { as: "prompt" } };
}

function postFromMod(route: string, body: unknown): Promise<Response> {
  if (modSocket === undefined) throw new Error("no directory is short enough for the mod's socket");
  return fetch(`${MOD_URL_BASE}${route}`, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      [MOD_INSTANCE_HEADER]: `stand-in-${process.pid}`,
    },
    body: JSON.stringify(body),
    unix: modSocket,
  });
}

function isServerRunning(): boolean {
  return child.exitCode === null && child.signalCode === null;
}

async function sendModEvent(event: ModEvent): Promise<void> {
  while (isServerRunning()) {
    const answer = await postFromMod(MOD_ROUTE_EVENTS, { events: [event] }).catch(() => undefined);
    if (answer?.ok) return;
    if (answer !== undefined) {
      throw new Error(`the channel server refused the mod's ${event.kind}: ${answer.status}`);
    }
    await Bun.sleep(10);
  }
}

function sendHello(): Promise<void> {
  return sendModEvent({
    kind: "hello",
    sessionId: conversation,
    claudeVersion: MOD_MIN_CLAUDE_VERSION,
    interactive: true,
  });
}

async function serveMod(): Promise<void> {
  while (isServerRunning()) {
    const answer = await postFromMod(MOD_ROUTE_REQUESTS, {}).catch(() => undefined);
    if (answer === undefined) {
      await Bun.sleep(10);
      continue;
    }
    if (answer.status === MOD_STATUS_UNNAMED) {
      await sendHello();
      continue;
    }
    if (!answer.ok) throw new Error(`the channel server refused the mod's poll: ${answer.status}`);
    const { requests } = (await answer.json()) as ModRequestsBody;
    const results = requests.map(answerMod).filter((result) => result !== undefined);
    if (results.length > 0) await postFromMod(MOD_ROUTE_RESULTS, { results });
  }
}

const options = parseOptions(process.argv.slice(2));
let conversation = options.session;
const { PATH } = process.env;
const environment: Record<string, string> = {
  ...bunCacheOff,
  ...readEnvFile(options.envFile),
  PATH: PATH ?? "",
  HOME: options.stateDirectory,
  CLAUDE_CONFIG_DIR: options.configDirectory,
  CLAUDE_CODE_SESSION_ID: options.session,
  CLAUDE_PLUGIN_DATA: options.stateDirectory,
  ENVOY_HEARTBEAT_MS: options.heartbeatMs,
};
const modSocket = modSocketPath(options.session, environment);

const child: Subprocess<"pipe", "pipe", "pipe"> = Bun.spawn([process.execPath, options.server], {
  cwd: options.stateDirectory,
  env: environment,
  stdin: "pipe",
  stdout: "pipe",
  stderr: "pipe",
});

const waiters = new Map<number, (response: ChannelResponse) => void>();
let serverStderr = "";

void (async () => {
  let buffered = "";
  for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
    buffered += chunk;
    for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
      const message = JSON.parse(buffered.slice(0, newline)) as ChannelResponse;
      buffered = buffered.slice(newline + 1);
      const { id } = message;
      if (typeof id !== "number") continue;
      waiters.get(id)?.(message);
    }
  }
})();

void (async () => {
  for await (const chunk of child.stderr.pipeThrough(new TextDecoderStream())) {
    serverStderr += chunk;
    if (options.stderr !== undefined) await Bun.write(options.stderr, serverStderr);
  }
})();

let nextRequestID = 0;

async function request(method: string, params: unknown): Promise<ChannelResponse> {
  nextRequestID += 1;
  const id = nextRequestID;
  const settled = Promise.withResolvers<ChannelResponse>();
  waiters.set(id, settled.resolve);
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  child.stdin.flush();
  const deadline = setTimeout(() => {
    settled.reject(
      new Error(`the channel server did not answer ${method} within 60s: ${serverStderr}`)
    );
  }, 60_000);
  try {
    const response = await settled.promise;
    if (response.error !== undefined) throw new ChannelResponseError(method, response);
    if (
      response.jsonrpc !== "2.0" ||
      typeof response.result !== "object" ||
      response.result === null ||
      Array.isArray(response.result)
    ) {
      throw new ChannelResponseError(method, response, "sent no JSON-RPC 2.0 result object for");
    }
    return response;
  } finally {
    clearTimeout(deadline);
    waiters.delete(id);
  }
}

function writeHandoff(sessionID: string): string {
  const directory = join(options.stateDirectory, "sessions", String(process.pid));
  mkdirSync(directory, { recursive: true });
  const file = join(directory, "session-id");
  const temporary = `${file}.tmp`;
  writeFileSync(temporary, `${sessionID}\n`);
  renameSync(temporary, file);
  return file;
}

async function run(command: Command): Promise<Record<string, unknown>> {
  switch (command.op) {
    case "tool": {
      const response = await request("tools/call", {
        name: command.name,
        arguments: command.args ?? {},
      });
      if (response.result?.isError === true) {
        throw new ChannelResponseError(`tools/call ${command.name}`, response);
      }
      return { result: response };
    }
    case "clear": {
      if (command.session === undefined) throw new Error("clear needs the id Claude Code minted");
      conversation = command.session;
      const handoff = writeHandoff(command.session);
      if (options.mod) await sendModEvent({ kind: "session-id", sessionId: command.session });
      return { handoff };
    }
    case "kill": {
      child.kill("SIGKILL");
      return { exit: await child.exited };
    }
    case "deliveries":
      return { deliveries: [...delivered] };
    case "repeat": {
      if (repeating !== undefined) throw new Error("a repeat is already running");
      const name = command.name;
      if (name === undefined) throw new Error("repeat needs the tool's name");
      const everyMs = command.everyMs ?? 0;
      const repeat: { stop: boolean; calls: number; failure: unknown } = {
        stop: false,
        calls: 0,
        failure: undefined,
      };
      const loop = (async () => {
        while (!repeat.stop) {
          try {
            await run({ op: "tool", name, args: command.args ?? {} });
          } catch (error) {
            repeat.failure = error;
            return;
          }
          repeat.calls += 1;
          if (everyMs > 0 && !repeat.stop) await Bun.sleep(everyMs);
        }
      })();
      repeating = Object.assign(repeat, { loop });
      return {};
    }
    case "repeat-stop": {
      if (repeating === undefined) throw new Error("no repeat is running");
      repeating.stop = true;
      return {};
    }
    case "repeat-wait": {
      const repeat = repeating;
      if (repeat === undefined) throw new Error("no repeat is running");
      if (!repeat.stop) throw new Error("the repeat has not been stopped");
      repeating = undefined;
      await repeat.loop;
      return repeat.failure === undefined
        ? { calls: repeat.calls }
        : { ok: false, calls: repeat.calls, ...failure(repeat.failure) };
    }
    default:
      throw new Error(`unknown op ${command.op}`);
  }
}

function answer(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

function failure(error: unknown): Record<string, unknown> {
  return {
    error: error instanceof Error ? error.message : String(error),
    ...(error instanceof ChannelResponseError ? { result: error.response } : {}),
  };
}

async function start(): Promise<void> {
  await request("initialize", {
    protocolVersion: "2025-06-18",
    capabilities: {},
    clientInfo: { name: "smoke-role-takeover", version: "0" },
  });
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`);
  await child.stdin.flush();
  const mod = options.mod ? sendHello().then(() => void serveMod()) : undefined;
  if (options.startupStage === "transport-initialized") return;
  for (;;) {
    try {
      await run({ op: "tool", name: "envoy_whoami", args: {} });
      await mod;
      return;
    } catch (error) {
      const rpcError = error instanceof ChannelResponseError ? error.response.error : undefined;
      if (
        !(error instanceof ChannelResponseError) ||
        error.response.jsonrpc !== "2.0" ||
        rpcError === undefined ||
        rpcError.code !== -32603 ||
        typeof rpcError.message !== "string" ||
        !rpcError.message.startsWith("Envoy channel server is still starting:")
      ) {
        throw error;
      }
      await Bun.sleep(10);
    }
  }
}

async function stopServer(): Promise<void> {
  const deadline = setTimeout(() => child.kill("SIGKILL"), 10_000);
  try {
    await child.exited;
  } finally {
    clearTimeout(deadline);
  }
}

const startup = Promise.withResolvers<void>();
const startupDeadline = setTimeout(() => {
  startup.reject(new Error(`the channel server did not start within 120s: ${serverStderr}`));
}, 120_000);
try {
  await Promise.race([start(), startup.promise]);
} catch (error) {
  const response = { ready: false, ok: false, ...failure(error) };
  answer(response);
  process.stderr.write(`${JSON.stringify(response)}\n`);
  child.kill();
  await stopServer();
  process.exit(1);
} finally {
  clearTimeout(startupDeadline);
}
answer({
  ...(options.startupStage === "transport-initialized"
    ? { transportInitialized: true }
    : { ready: true }),
  pid: process.pid,
  serverPid: child.pid,
  session: options.session,
});

for await (const line of console) {
  const text = line.trim();
  if (text === "") continue;
  const command = JSON.parse(text) as Command;
  const id = command.id ?? "";
  try {
    answer({ id, ok: true, ...(await run(command)) });
  } catch (error) {
    answer({ id, ok: false, ...failure(error) });
  }
}
child.stdin.end();
await stopServer();
process.exit(0);
