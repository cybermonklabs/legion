import { spawn } from "node:child_process";
import { resolve } from "node:path";
import { createInterface } from "node:readline";
import { setTimeout as delay } from "node:timers/promises";
import { type ReviewToolCall, serveReviewer } from "./direct-review-session";

type JsonObject = Record<string, unknown>;
type ToolAnswer = { present: boolean; text: string; error: boolean };

type Reply = {
  id: number;
  error?: { message: string };
  result?: {
    tools?: Array<{ name: string }>;
    content?: Array<{ type: string; text?: string }>;
    isError?: boolean;
  };
};

const paneStarting =
  "this session has no Legion claim yet: the pane registers with the daemon once its first turn starts";

function object(value: unknown, label: string): JsonObject {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new Error(`${label} must be a JSON object`);
  }
  return value as JsonObject;
}

function toolArguments(input: string): JsonObject {
  const args = object(JSON.parse(input), "tool arguments");
  if (
    args.op === "submit_review" &&
    args.pull_request === undefined &&
    (args.repo !== undefined || args.number !== undefined)
  ) {
    const { repo, number, ...rest } = args;
    return { ...rest, pull_request: { repo, number } };
  }
  return args;
}

async function callReleasedTool(
  packageDir: string,
  env: Record<string, string>,
  args: JsonObject | string
): Promise<ToolAnswer> {
  const child = spawn(
    "/bin/sh",
    [
      "-c",
      `exec 3<&0
"$@" <&3 3<&- &
server=$!
trap 'kill -KILL "$server" 2>/dev/null; wait "$server" 2>/dev/null; exit 1' TERM
wait "$server"`,
      "claude-review-mcp-parent",
      process.execPath,
      resolve(packageDir, "dist/envoy-channel.js"),
    ],
    { cwd: env.CLAUDE_PROJECT_DIR, env, stdio: ["pipe", "pipe", "pipe"] }
  );
  const output = createInterface({ input: child.stdout, crlfDelay: Infinity });
  const lines = output[Symbol.asyncIterator]();
  let diagnostics = "";
  child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    diagnostics = (diagnostics + chunk).slice(-8192);
  });
  child.on("error", (error) => {
    diagnostics += `${error.message}\n`;
  });
  child.stdin.on("error", (error) => {
    diagnostics += `${error.message}\n`;
  });
  const { promise: closed, resolve: finish } = Promise.withResolvers<void>();
  child.once("close", () => finish());
  const limit =
    typeof args === "string" ? new AbortController().signal : AbortSignal.timeout(30_000);
  let nextId = 0;

  function send(frame: JsonObject): void {
    limit.throwIfAborted();
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...frame })}\n`);
  }

  async function request(method: string, params?: JsonObject): Promise<Reply> {
    const id = ++nextId;
    send({ id, method, params });
    for (;;) {
      const line = await lines.next();
      if (line.done) throw new Error(`Claude Envoy closed stdio during ${method}`);
      const reply = JSON.parse(line.value) as Reply;
      if (reply.id === id) return reply;
    }
  }

  async function connect(): Promise<ReviewToolCall> {
    const greeting = await request("initialize", {
      protocolVersion: "2024-11-05",
      capabilities: {},
      clientInfo: { name: "direct-review-qualification", version: "1" },
    });
    if (!greeting.result) {
      throw new Error(greeting.error?.message ?? "MCP initialization returned no result");
    }
    send({ method: "notifications/initialized" });
    const listed = await request("tools/list");
    if (!listed.result?.tools) {
      throw new Error(listed.error?.message ?? "MCP returned no tool list");
    }
    if (!listed.result.tools.some((tool) => tool.name === "legion")) {
      return async () => ({
        present: false,
        text: "Claude Envoy did not list the legion tool",
        error: false,
      });
    }
    return async (input) => {
      for (;;) {
        const reply = await request("tools/call", { name: "legion", arguments: input });
        if (reply.error?.message === paneStarting) {
          await delay(50, undefined, { signal: limit });
          continue;
        }
        if (reply.error) return { present: true, text: reply.error.message, error: true };
        if (!reply.result?.content) throw new Error("MCP returned no tool content");
        const text = reply.result.content
          .filter((block) => block.type === "text")
          .map((block) => block.text ?? "")
          .join("\n");
        return { present: true, text, error: reply.result.isError === true };
      }
    };
  }

  let result: ToolAnswer;
  try {
    const { promise: timedOut, reject } = Promise.withResolvers<never>();
    limit.addEventListener("abort", () => reject(new Error("Claude Envoy MCP timed out")), {
      once: true,
    });
    result = await Promise.race([
      connect().then(async (call) => {
        if (typeof args !== "string") return await call(args);
        await serveReviewer(args, async () => call);
        return { present: true, text: "", error: false };
      }),
      timedOut,
    ]);
  } catch (error) {
    process.exitCode = 1;
    result = { present: false, text: String(error), error: true };
  } finally {
    child.stdin.end();
    await Promise.race([closed, delay(2000, undefined, { ref: false })]);
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGTERM");
    await closed;
    output.close();
  }
  if (process.exitCode === 1 && diagnostics.trim()) result.text += `\n${diagnostics.trim()}`;
  return result;
}

try {
  const [packageDir, fixtureFile, input] = process.argv.slice(2);
  if (!packageDir || !fixtureFile || !input) {
    throw new Error(
      "usage: bun direct-review-claude-client.ts PACKAGE_DIR FIXTURE_ENV_FILE TOOL_ARGUMENTS_JSON"
    );
  }
  const fixture = object(await Bun.file(fixtureFile).json(), "fixture environment");
  const serving = input === "--serve";
  const env: Record<string, string> = { PATH: process.env.PATH ?? "" };
  if (serving) {
    for (const [key, value] of Object.entries(process.env)) {
      if (value !== undefined) env[key] = value;
    }
  }
  for (const [key, value] of Object.entries(fixture)) {
    if (typeof value !== "string") {
      throw new Error(`fixture environment value ${key} must be a string`);
    }
    env[key] = value;
  }
  const answer = await callReleasedTool(
    packageDir,
    env,
    serving ? env.DIRECT_REVIEW_CONTROL_DIR : toolArguments(input)
  );
  if (!serving) console.log(JSON.stringify(answer));
  else if (answer.error) {
    await Bun.write(`${env.DIRECT_REVIEW_CONTROL_DIR}/driver-error`, answer.text);
    process.stderr.write(`${answer.text}\n`);
  }
} catch (error) {
  console.log(JSON.stringify({ present: false, text: String(error), error: true }));
  process.exitCode = 1;
}
