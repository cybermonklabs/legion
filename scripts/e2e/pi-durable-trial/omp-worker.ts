import { spawn } from "node:child_process";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createInterface } from "node:readline";
import {
  appendLine,
  argument,
  get,
  type Json,
  optionalArgument,
  post,
  serveJson,
} from "./server.ts";

const log = argument("log");
const caller = argument("caller");
const model = argument("model");
const tools = optionalArgument("tools");
const destination = optionalArgument("destination");
const heedsStop = optionalArgument("heeds-stop") === "true";
const systemPrompt = optionalArgument("system-prompt");
const resume = optionalArgument("resume");
const session = argument("session");
const home = join(process.cwd(), "home");
const agent = join(home, ".omp", "agent");
const work = join(process.cwd(), "work");

mkdirSync(agent, { recursive: true, mode: 0o700 });
mkdirSync(work, { recursive: true });
writeFileSync(
  join(agent, "models.yml"),
  JSON.stringify({
    providers: {
      anthropic: { baseUrl: argument("relay"), api: "anthropic-messages", apiKey: "trial" },
    },
  })
);
writeFileSync(
  join(agent, "config.yml"),
  JSON.stringify({
    modelRoles: { default: model },
    mcp: { enableProjectConfig: false },
    tools: { intentTracing: false },
  })
);
writeFileSync(join(process.cwd(), "dsn"), argument("dsn"), { mode: 0o600 });

const child = spawn(
  argument("omp"),
  [
    ...["--mode", "rpc", "--model", model, "--thinking", argument("thinking")],
    ...(resume === undefined
      ? [`--session-id=${session}`]
      : [`--resume=${resume}`, "--resume-in-cwd"]),
    ...(systemPrompt === undefined
      ? []
      : ["--system-prompt", readFileSync(systemPrompt, "utf8").trimEnd()]),
    ...[
      "--no-tools",
      "--no-skills",
      "--no-rules",
      "--no-context-files",
      "--no-extensions",
      "--no-lsp",
      "--no-title",
    ],
  ],
  {
    cwd: work,
    env: {
      PATH: process.env["PATH"],
      HOME: home,
      PI_CODING_AGENT_DIR: agent,
      AWS_EC2_METADATA_DISABLED: "true",
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: join(process.cwd(), "dsn"),
      ...(resume === undefined ? {} : { OMP_SESSION_EXCLUSIVE: "1" }),
    },
    stdio: ["pipe", "pipe", "pipe"],
  }
);
const waiting = new Map<string, (frame: Json) => void>();
const results = new Map<string, Json>();
let ready = false;
let exited: string | undefined;
let requests = 0;

function send(frame: Json): void {
  appendLine(log, { event: "to omp", frame });
  child.stdin.write(`${JSON.stringify(frame)}\n`);
}

function call(id: string, type: string, fields: Json): Promise<Json> {
  const { promise, resolve } = Promise.withResolvers<Json>();
  waiting.set(id, resolve);
  send({ id, type, ...fields });
  return promise;
}

async function mustCall(type: string, fields: Json): Promise<void> {
  const answer = await call(`setup-${++requests}`, type, fields);
  if (answer["success"] !== true)
    throw new Error(`Oh My Pi refused ${type}: ${String(answer["error"])}`);
}

async function prepare(): Promise<void> {
  await mustCall("negotiate_protocol", { protocolVersion: 2 });
  await mustCall("set_auto_compaction", { enabled: false });
  if (tools !== undefined) {
    const offered = (await get(`${tools}/tools`))["tools"] as Json[];
    const hosted = offered.map((tool) => ({ ...tool, label: tool["name"], loadMode: "essential" }));
    await mustCall("set_host_tools", { tools: hosted });
  }
  ready = true;
}

const running = new Map<string, AbortController>();

async function runTool(frame: Json): Promise<void> {
  const { toolName, toolCallId } = frame;
  const controller = new AbortController();
  const signal = heedsStop ? controller.signal : undefined;
  running.set(String(frame["id"]), controller);
  await get(`${destination}/gate?copy=${caller}`, signal);
  const call = { tool: toolName, arguments: frame["arguments"], callId: toolCallId, caller };
  const result = await post(`${tools}/call`, call, signal);
  running.delete(String(frame["id"]));
  appendLine(log, { event: "tool answered", tool: toolName, callId: toolCallId, ...result });
  send({
    type: "host_tool_result",
    id: frame["id"],
    result: { content: [{ type: "text", text: result["text"] }] },
    isError: result["isError"],
  });
}

function report(what: string): (error: unknown) => void {
  return (error) => appendLine(log, { event: `${what} failed`, error: String(error) });
}

createInterface({ input: child.stdout }).on("line", (line) => {
  const frame = JSON.parse(line) as Json;
  const type = String(frame["type"]);
  if (!type.endsWith("_update")) appendLine(log, { event: "from omp", frame });
  const id = String(frame["id"]);
  if (type === "ready") prepare().catch(report("setup"));
  if (type === "prompt_result") results.set(id, frame);
  if (type === "host_tool_call") runTool(frame).catch(report("tool"));
  if (type === "host_tool_cancel") running.get(String(frame["targetId"]))?.abort();
  if (type === "response") {
    waiting.get(id)?.(frame);
    waiting.delete(id);
  }
});
createInterface({ input: child.stderr }).on("line", (line) => {
  appendLine(log, { event: "omp stderr", line });
});
child.once("exit", (code, signal) => {
  exited = String(code ?? signal);
  appendLine(log, { event: "omp exited", code, signal });
  for (const controller of running.values()) controller.abort();
});

serveJson(async ({ method, path: [root, id], body }) => {
  if (root === "state") return { status: 200, body: { ready, exited: exited ?? null } };
  if (root === "prompts" && id !== undefined) {
    if (method === "POST")
      return { status: 200, body: await call(id, "prompt", { message: body["text"] }) };
    return { status: 200, body: { result: results.get(id) ?? null } };
  }
  return { status: 404, body: { error: "no such path" } };
});
