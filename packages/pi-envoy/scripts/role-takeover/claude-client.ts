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
 *                        [--skip-startup-wait true]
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
 * Its input ending is Claude Code going away: it closes the channel server's stdin, as Claude Code
 * does, waits up to 10 s for the server to deregister and exit, and exits.
 *
 * Protocol: one JSON object per line on stdin, one answer per line on stdout, matched by `id`.
 * By default, `{"ready":true,...}` follows initialization and a successful `envoy_whoami` call.
 * `--skip-startup-wait true` reports readiness after initialization alone, for the seedless
 * control whose channel never starts tools. Neither mode retries role operations.
 * Tool success is `{"id":"...","ok":true,"result":<complete JSON-RPC response>}`.
 * JSON-RPC errors and MCP `isError:true` yield `{"id":"...","ok":false,"error":"<server text>"}`.
 *
 *   {"id":"1","op":"tool","name":"envoy_role_set","args":{"role":"reviewer"}}
 *   {"id":"2","op":"clear","session":"<the id Claude Code minted>"}
 *   {"id":"3","op":"kill"}          a crash: the registration outlives the process
 *   {"id":"4","op":"deliveries"}    every delivery the inbox took, its content, in order
 */
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import type { Subprocess } from "bun";

const REQUEST_TIMEOUT_MS = 60_000;
const STARTUP_BOUND_MS = 120_000;
const PROBE_PACE_MS = 100;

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
  readonly skipStartupWait: boolean;
}

interface Command {
  readonly id?: string;
  readonly op?: string;
  readonly name?: string;
  readonly args?: Record<string, unknown>;
  readonly session?: string;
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
    skipStartupWait: values.get("skip-startup-wait") === "true",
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

const child: Subprocess<"pipe", "pipe", "pipe"> = Bun.spawn(["bun", options.server], {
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

const answers = new Map<number, unknown>();
const waiters = new Map<number, () => void>();
let serverStderr = "";

void (async () => {
  let buffered = "";
  for await (const chunk of child.stdout.pipeThrough(new TextDecoderStream())) {
    buffered += chunk;
    for (let newline = buffered.indexOf("\n"); newline !== -1; newline = buffered.indexOf("\n")) {
      const message = JSON.parse(buffered.slice(0, newline)) as { readonly id?: unknown };
      buffered = buffered.slice(newline + 1);
      const { id } = message;
      if (typeof id !== "number") continue;
      answers.set(id, message);
      waiters.get(id)?.();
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

interface McpResponse {
  readonly error?: { readonly message: string };
  readonly result?: {
    readonly isError?: boolean;
    readonly content?: readonly { readonly type: string; readonly text?: string }[];
  };
}

/** Only a server's protocol error can report that the channel is still starting. */
class McpProtocolError extends Error {}

/**
 * Resolves with the server's answer, or rejects with McpProtocolError on a JSON-RPC error
 * and Error on a request timeout.
 */
async function request(
  method: string,
  params: unknown,
  timeoutMs = REQUEST_TIMEOUT_MS
): Promise<McpResponse> {
  nextRequestID += 1;
  const id = nextRequestID;
  const settled = Promise.withResolvers<void>();
  waiters.set(id, settled.resolve);
  child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
  child.stdin.flush();
  const deadline = setTimeout(() => {
    settled.reject(
      new Error(
        `the channel server did not answer ${method} within ${timeoutMs / 1000}s: ${serverStderr}`
      )
    );
  }, timeoutMs);
  try {
    await settled.promise;
  } finally {
    clearTimeout(deadline);
    waiters.delete(id);
  }
  const response = answers.get(id) as McpResponse;
  answers.delete(id);
  if (response.error !== undefined) throw new McpProtocolError(response.error.message);
  return response;
}

/**
 * Resolves with the complete JSON-RPC response returned as a tool command's `result`.
 * Throws the server's text when the MCP result has `isError: true`.
 */
async function callTool(
  name: string | undefined,
  args: Record<string, unknown>,
  timeoutMs?: number
): Promise<McpResponse> {
  const response = await request("tools/call", { name, arguments: args }, timeoutMs);
  if (response.result?.isError === true) {
    throw new Error(
      response.result.content
        ?.filter((part) => part.type === "text")
        .map((part) => part.text)
        .join("\n") || JSON.stringify(response.result)
    );
  }
  return response;
}

async function untilStarted(deadline: number): Promise<void> {
  let starting = "";
  for (;;) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) {
      throw new Error(
        `the channel session did not start within ${STARTUP_BOUND_MS / 1000}s: ${starting}; ${serverStderr}`
      );
    }
    try {
      await callTool("envoy_whoami", {}, Math.min(REQUEST_TIMEOUT_MS, remaining));
      return;
    } catch (error) {
      if (
        !(error instanceof McpProtocolError) ||
        !error.message.startsWith("Envoy channel server is still starting: ")
      ) {
        throw error;
      }
      starting = error.message;
    }
    await Bun.sleep(Math.min(PROBE_PACE_MS, Math.max(0, deadline - Date.now())));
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
    case "tool":
      return {
        result: await callTool(command.name, command.args ?? {}),
      };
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
    default:
      throw new Error(`unknown op ${command.op}`);
  }
}

function answer(line: Record<string, unknown>): void {
  process.stdout.write(`${JSON.stringify(line)}\n`);
}

const startupDeadline = Date.now() + STARTUP_BOUND_MS;
await request("initialize", {
  protocolVersion: "2025-06-18",
  capabilities: {},
  clientInfo: { name: "smoke-role-takeover", version: "0" },
});
child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" })}\n`);
child.stdin.flush();
if (!options.skipStartupWait) await untilStarted(startupDeadline);
answer({ ready: true, pid: process.pid, serverPid: child.pid, session: options.session });

for await (const line of console) {
  const text = line.trim();
  if (text === "") continue;
  const command = JSON.parse(text) as Command;
  const id = command.id ?? "";
  try {
    answer({ id, ok: true, ...(await run(command)) });
  } catch (error) {
    answer({ id, ok: false, error: error instanceof Error ? error.message : String(error) });
  }
}
child.stdin.end();
await Promise.race([child.exited, Bun.sleep(10_000)]);
process.exit(0);
