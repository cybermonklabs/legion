import { beforeAll } from "bun:test";
import { existsSync } from "node:fs";
import { mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";
import { startCodexHost } from "../../../packages/claude-envoy/src/codex/codex-host";
import {
  connectedBeforeTheDeadline,
  toolAnswer,
} from "../../../packages/claude-envoy/tests/mcp-connect";
import { NO_TRANSPILER_CACHE } from "../../../packages/claude-envoy/tests/transpiler-cache";

export const packageRoot = resolve(import.meta.dir, "../../../packages/claude-envoy");
const serverEntry = resolve(import.meta.dir, "../src/dispatch-server.ts");
const dispatchEntry = resolve(packageRoot, "../envoy-client/bin/dispatch.ts");
export const sessionHookEntry = resolve(import.meta.dir, "../src/dispatch-hook.ts");
const bundleDirectory = temporaryDirectory("codex-dispatch-bundle");
export const dispatchBundle = join(bundleDirectory, "dispatch.js");

beforeAll(async () => {
  const built = await settled(
    "the Dispatch bundle's build",
    Bun.build({
      entrypoints: [dispatchEntry],
      minify: false,
      outdir: bundleDirectory,
      target: "bun",
    })
  );
  if (!built.success) throw new AggregateError(built.logs, "Dispatch bundle failed");
}, 150_000);

interface RecordedChildRun {
  readonly args: readonly string[];
  readonly cwd: string;
  readonly env: Readonly<Record<string, string | null>>;
}

export interface RecordedDispatchRequest {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
  readonly sessionFromToken: string | null;
}

export interface RecordedBrokerTrade {
  readonly path: string;
  readonly session: string | null;
}

export interface StoppableServer {
  readonly port: number | undefined;
  stop(closeActive?: boolean): void;
}

export interface StartedCodexServer {
  readonly client: Client;
  stderr(): string;
  close(): Promise<void>;
}

export async function startedCodexServer(options: {
  readonly name: string;
  readonly cwd: string;
  readonly env: Record<string, string>;
}): Promise<StartedCodexServer> {
  const home = options.env["HOME"];
  if (!home) throw new Error("the Codex command fixture needs a home");
  const root = await mkdtemp(join(bundleDirectory, "host-"));
  const owner = await startCodexHost(process.pid, root);
  for (const session of [CALLING_THREAD, OTHER_THREAD, "thread-check-3333"]) {
    owner.register(
      {
        session_id: session,
        cwd: home,
        codex_home: options.env["CODEX_HOME"] ?? join(home, ".codex"),
        transcript_path: join(root, session + ".jsonl"),
      },
      true,
      async () => {}
    );
  }
  const transport = new StdioClientTransport({
    args: ["--no-env-file", "--config=/dev/null", serverEntry],
    command: process.execPath,
    cwd: options.cwd,
    env: { ...options.env, ...NO_TRANSPILER_CACHE, HOST_ABI_SOCKET: owner.server.socketPath },
    stderr: "pipe",
  });
  let stderr = "";
  transport.stderr?.on("data", (chunk: Buffer | string) => {
    stderr += String(chunk);
  });
  const client = new Client({ name: options.name, version: "0.0.1" });
  async function close() {
    try {
      await client.close();
    } finally {
      try {
        await transport.close();
      } finally {
        await owner.stop();
      }
    }
  }
  try {
    await connectedBeforeTheDeadline(client, transport, () => stderr);
  } catch (error) {
    await close().catch(() => undefined);
    throw error;
  }
  return {
    client,
    stderr: () => stderr,
    close,
  };
}

export function readToolResult(raw: unknown): { readonly isError: boolean; readonly text: string } {
  const isError =
    typeof raw === "object" && raw !== null && "isError" in raw && raw.isError === true;
  const items =
    typeof raw === "object" && raw !== null && "content" in raw && Array.isArray(raw.content)
      ? raw.content
      : [];
  let text = "";
  for (const item of items) {
    if (
      typeof item === "object" &&
      item !== null &&
      "text" in item &&
      typeof item.text === "string"
    ) {
      text += item.text;
    }
  }
  return { isError, text };
}

export async function dispatchAnswer(
  client: Client | undefined,
  args: readonly string[],
  options: { readonly threadId?: string; readonly stdin?: string } = {}
): Promise<{ readonly isError: boolean; readonly text: string }> {
  if (client === undefined) throw new Error("MCP client not connected");
  return readToolResult(
    await toolAnswer(client, `the dispatch tool's answer to dispatch ${args.join(" ")}`, {
      _meta: { threadId: options.threadId ?? CALLING_THREAD },
      arguments: {
        args: [...args],
        ...(options.stdin === undefined ? {} : { stdin: options.stdin }),
      },
      name: "dispatch",
    })
  );
}

export async function recordedDispatchBundle(pluginRoot: string, runsFile: string): Promise<void> {
  const wrapper = `import { appendFileSync } from "node:fs";
const vars = ${JSON.stringify([...SESSION_VARIABLES, "DISPATCH_HOST"])};
const env = Object.fromEntries(vars.map((name) => [name, process.env[name] ?? null]));
appendFileSync(${JSON.stringify(runsFile)}, JSON.stringify({ args: Bun.argv.slice(2), cwd: process.cwd(), env }) + "\\n");
// Dynamic import so the log line above flushes before dispatch.ts runs and calls exitProcess.
await import(${JSON.stringify(dispatchBundle)});
`;
  await writeFile(join(pluginRoot, "dist", "dispatch.js"), wrapper);
}

export async function readChildRuns(runsFile: string): Promise<RecordedChildRun[]> {
  if (!existsSync(runsFile)) return [];
  const text = await readFile(runsFile, "utf8");
  return text
    .split("\n")
    .filter((line) => line.length > 0)
    .map((line) => JSON.parse(line) as RecordedChildRun);
}

export function actorIdOf(body: unknown): string | undefined {
  if (typeof body !== "object" || body === null || !("actor" in body)) return undefined;
  const { actor } = body;
  if (typeof actor !== "object" || actor === null || !("id" in actor)) return undefined;
  return typeof actor.id === "string" ? actor.id : undefined;
}

export const CALLING_THREAD = "thread-owner-1111";
export const OTHER_THREAD = "thread-victim-9999";
