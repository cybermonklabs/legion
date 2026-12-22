#!/usr/bin/env bun
/**
 * claude-client.ts — the `claude` process of one Claude Code session, for
 * `scripts/smoke-role-takeover.sh` and `scripts/e2e/nats-callout-sessions.sh`.
 *
 * It spawns the real channel server (`packages/claude-envoy/bin/envoy-channel.ts`) as its child,
 * exactly as Claude Code spawns its stdio MCP server, and speaks MCP to it over that pipe. Being
 * the server's parent is the point: the server watches
 * `${CLAUDE_PLUGIN_DATA}/sessions/<its parent's pid>/session-id` for the id Claude Code mints on
 * `/clear` (`sessionHandoffFile`), and this process is that parent, so `{"op":"clear"}` writes
 * that file the way the SessionStart hook does and the server adopts the handoff on its own.
 *
 * Nothing of the server is faked: it registers, heartbeats, claims and deregisters over HTTP to
 * the smoke's recording proxy, and over NATS to the smoke's natsd. One process is one client
 * instance, which is what the listener's rule turns on (R5, R6 of dispatch://INFRA-404/spec).
 *
 * Usage:
 *   bun claude-client.ts --server <bin/envoy-channel.ts> --session <id> --state-dir <dir>
 *                        --config-dir <dir> --heartbeat-ms <n> [--stderr <file>]
 *                        [--env-file <file>] [--inbox <socket path>] [--withhold-inbox-answers true]
 *                        [--startup-stage identity-ready|transport-initialized]
 *
 * `--env-file` names a file of NAME=VALUE lines added to the server's environment, which is
 * otherwise only the variables below: a session that trades for a broker token is given the
 * variables the trade reads that way (AGENT_SECRETS_URL, the machine identity, NATS_AUTH), and
 * nothing of this process's own environment reaches the server. `--inbox` plays the inbox of
 * `legion claude-bridge` (LEGION_CLAUDE_INBOX): this process serves that unix socket, takes each
 * delivery the server writes there (`{id, content}`) and answers it taken (`{id, ok: true}`), as
 * the bridge does once Claude Code took it, so the server writes every delivery there.
 * `--withhold-inbox-answers true` takes each delivery and never answers it, so the server never
 * tells the listener the delivery was taken and the listener acks nothing.
 *
 * Startup defaults to identity-ready. The seedless negative control requests transport-initialized instead,
 * so its local commands and inbox remain available when the server cannot obtain an admitted identity.
 *
 * When input ends, the driver closes the channel server's stdin and allows 10 s for deregistration and exit.
 * After that allowance, it kills the server before exiting.
 *
 * Protocol: one JSON object per line on stdin, one answer per line on stdout, matched by `id`.
 * Startup emits `{"ready":true,"pid":...,"serverPid":...,"session":...}` only after a successful identity probe.
 * Transport-only startup emits `{"transportInitialized":true,"pid":...,"serverPid":...,"session":...}` after the MCP handshake.
 * That signal does not assert identity readiness and never includes `ready:true`.
 * A server response succeeds only with `"jsonrpc":"2.0"` and a result object, never by its id alone.
 * Startup failure emits `{"ready":false,"ok":false,"error":...,"result":...}` to stdout and stderr, then exits 1.
 * Commands emit `{"id":...,"ok":true,...}` on success or `{"id":...,"ok":false,"error":...,"result":...}` on failure.
 * Tool answers retain the full JSON-RPC response in `result`, including JSON-RPC errors, MCP `isError` results
 * and responses without a JSON-RPC 2.0 result object.
 * Other failures omit `result`.
 *
 *   {"id":"1","op":"tool","name":"envoy_role_set","args":{"role":"reviewer"}}
 *   {"id":"2","op":"clear","session":"<the id Claude Code minted>"}
 *   {"id":"3","op":"kill"}          a crash: the registration outlives the process
 *   {"id":"4","op":"deliveries"}    every delivery the inbox took, its content, in order
 *   {"id":"5","op":"repeat","name":"envoy_subscribe","args":{...},"everyMs":250}
 *   {"id":"6","op":"repeat-stop"}
 *   {"id":"7","op":"repeat-wait"}
 *
 * `repeat` calls one tool again and again, each call after the last has been answered and
 * `everyMs` later, on this process's own timers, and is answered at once. `repeat-stop` says no
 * call is to follow the one in flight, and is answered at once. `repeat-wait` waits for the
 * repeat to end, after the call in flight, and answers `{"calls":N}`, the calls that succeeded. A
 * repeated call that fails ends the repeat there, and `repeat-wait` answers `ok: false` with that
 * failure and the calls before it. A row uses it to have a channel server answer for its claim
 * through a span the row's own script cannot time: its renewals go on while that script stalls.
 */
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import type { Subprocess } from "bun";

interface Options {
  readonly server: string;
  readonly session: string;
  readonly stateDirectory: string;
  readonly configDirectory: string;
  readonly heartbeatMs: string;
  readonly stderr: string | undefined;
  readonly envFile: string | undefined;
  readonly inbox: string | undefined;
  readonly withholdInboxAnswers: boolean;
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

/** The repeat `repeat` started, which `repeat-stop` stops and `repeat-wait` waits for: whether
 *  it is to stop, the calls that succeeded, the failure that ended it, and the loop itself. */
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
    inbox: values.get("inbox"),
    withholdInboxAnswers: values.get("withhold-inbox-answers") === "true",
    startupStage,
  };
}

/** The NAME=VALUE lines of `file`, blank lines and `#` comments skipped. */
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

/** Every delivery the inbox took, its content, in the order the server wrote them. */
const delivered: string[] = [];

/**
 * Serves `path` as the bridge's inbox does: one JSON line `{id, content}` per delivery, each
 * answered `{id, ok: true}` on the connection it came on.
 */
function serveInbox(path: string): Promise<void> {
  const inbox = createServer((connection) => {
    let buffered = "";
    connection.on("data", (chunk) => {
      buffered += chunk.toString("utf8");
      for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, newline)) as {
          readonly id: string;
          readonly content: string;
        };
        buffered = buffered.slice(newline + 1);
        delivered.push(line.content);
        // Withheld, the server is never told the delivery was taken: it sends no `done`, and
        // the listener acks nothing (nats-callout-sessions.sh's withhold-ack control).
        if (!options.withholdInboxAnswers) {
          connection.write(`${JSON.stringify({ id: line.id, ok: true })}\n`);
        }
      }
    });
  });
  const listening = Promise.withResolvers<void>();
  inbox.once("error", listening.reject);
  inbox.listen(path, listening.resolve);
  return listening.promise;
}

const options = parseOptions(process.argv.slice(2));
const { PATH } = process.env;
if (options.inbox !== undefined) await serveInbox(options.inbox);

const child: Subprocess<"pipe", "pipe", "pipe"> = Bun.spawn([process.execPath, options.server], {
  cwd: options.stateDirectory,
  env: {
    ...bunCacheOff,
    ...readEnvFile(options.envFile),
    PATH: PATH ?? "",
    HOME: options.stateDirectory,
    CLAUDE_CONFIG_DIR: options.configDirectory,
    CLAUDE_CODE_SESSION_ID: options.session,
    CLAUDE_PLUGIN_DATA: options.stateDirectory,
    ENVOY_HEARTBEAT_MS: options.heartbeatMs,
    ...(options.inbox === undefined ? {} : { LEGION_CLAUDE_INBOX: options.inbox }),
  },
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

/** Sends one MCP request and resolves with the server's answer to it. */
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
    // A matching id alone is no success: initialize and tools/call answer a result object.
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

/** The handoff file Claude Code's SessionStart hook writes for this process's children. */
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
      return { handoff: writeHandoff(command.session) };
    }
    case "kill": {
      // A crash: SIGKILL leaves the server no chance to deregister, so its registration outlives
      // the process it was made by.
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
  if (options.startupStage === "transport-initialized") return;
  for (;;) {
    try {
      await run({ op: "tool", name: "envoy_whoami", args: {} });
      return;
    } catch (error) {
      // Only this probe's explicit protocol refusal means that initialization is not finished.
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

// The shell gives startup 120 s, including initialization and all readiness probes.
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
