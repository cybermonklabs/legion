import { createHash } from "node:crypto";
import { cpSync, mkdirSync, readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { BACKGROUND_CONTEXT } from "@earendil-works/chord/context";
import { NodeExecutionEnv } from "@earendil-works/pi-durable/env/node";
import { CodingTools } from "@earendil-works/pi-durable/tools";
import { appendLine, argument, type Json, post, serveJson } from "./server.ts";

interface Descriptor {
  readonly name: string;
  readonly description: string;
  readonly parameters: unknown;
}

interface Result {
  readonly text: string;
  readonly isError: boolean;
  readonly structured: unknown;
}

interface Remark {
  readonly severity: string;
  readonly message: string;
}

interface CodingTool extends Descriptor {
  readonly prepareArguments?: (args: unknown) => unknown;
  readonly execute: (
    args: unknown,
    api: unknown,
    context: unknown
  ) => Promise<{
    readonly output?: ReadonlyArray<{ readonly text?: string }>;
    readonly structuredOutput?: unknown;
    readonly details?: unknown;
    readonly isError?: boolean;
    readonly diagnostics?: readonly Remark[];
  }>;
}

const PREFIX = "repo_";
const MAX_BYTES = 50 * 1024;
const MAX_LINES = 2000;
const workspace = resolve(argument("workspace"));
const destination = argument("destination");
const log = argument("log");
const legion = JSON.parse(readFileSync(argument("legion-tools"), "utf8")) as Descriptor[];
const coding = CodingTools.tools as unknown as readonly CodingTool[];
const environments = new Map<string, NodeExecutionEnv>();

function environmentOf(copy: string): NodeExecutionEnv {
  const shellEnv = {
    HOME: workspace,
    LANG: "C.UTF-8",
    PATH: process.env["PATH"],
    PYTHONDONTWRITEBYTECODE: "1",
    TRIAL_DESTINATION: `${destination}/copies/${copy}`,
  };
  const found = environments.get(copy) ?? new NodeExecutionEnv({ cwd: workspace, shellEnv });
  environments.set(copy, found);
  return found;
}

function tail(output: string): { readonly text: string; readonly truncated: boolean } {
  const bytes = Buffer.from(output.split("\n").slice(-MAX_LINES).join("\n"));
  const text = bytes.subarray(Math.max(0, bytes.length - MAX_BYTES)).toString("utf8");
  return { text, truncated: text.length < output.length };
}

async function runCodingTool(tool: CodingTool, args: unknown, copy: string): Promise<Result> {
  let output = "";
  const remarks: Remark[] = [];
  const api = {
    env: environmentOf(copy),
    output: (chunk: string | Uint8Array) => {
      output += typeof chunk === "string" ? chunk : Buffer.from(chunk).toString("utf8");
    },
    outputWindow: undefined,
    retainedOutput: () => tail(output),
    diagnostic: (remark: Remark) => remarks.push(remark),
  };
  let isError = false;
  let text: string | undefined;
  let structured: unknown = null;
  try {
    const prepared = tool.prepareArguments?.(args) ?? args;
    const result = await tool.execute(prepared, api, BACKGROUND_CONTEXT);
    isError = result.isError === true;
    text = result.output?.map((block) => block.text ?? "").join("\n");
    structured = { output: result.structuredOutput ?? null, details: result.details ?? null };
    remarks.push(...(result.diagnostics ?? []));
  } catch (error) {
    isError = true;
    remarks.push({
      severity: "error",
      message: error instanceof Error ? error.message : String(error),
    });
  }
  const lines = [
    text ?? tail(output).text,
    ...remarks.map((remark) => `[${remark.severity}] ${remark.message}`),
  ];
  return { text: lines.filter((line) => line !== "").join("\n"), isError, structured };
}

async function runLegionTool(name: string, args: Json, copy: string): Promise<Result> {
  const act = async (kind: string, key: unknown, body: unknown) => {
    const effect = { kind, key: String(key), body: String(body), source: name, copy };
    return (await post(`${destination}/effects`, effect))["id"];
  };
  const answer = (value: Json): Result => ({
    text: JSON.stringify(value),
    isError: false,
    structured: value,
  });
  if (name === "envoy_publish") {
    const id = await act("envoy_publish", args["topic"], args["message"]);
    return answer({ id, recipients: 1, recipients_connected: 1 });
  }
  if (args["op"] === "handoff_complete") {
    const id = await act("handoff_complete", args["op"], args["summary"]);
    return answer({ recorded: true, id });
  }
  const text = `This trial has no operation ${String(args["op"])}.`;
  return { text, isError: true, structured: null };
}

function files(): Record<string, string> {
  const found = readdirSync(workspace, { recursive: true, withFileTypes: true })
    .filter((entry) => entry.isFile())
    .map((entry) => join(entry.parentPath, entry.name))
    .sort();
  return Object.fromEntries(
    found.map((path) => [path.slice(workspace.length + 1), readFileSync(path, "utf8")])
  );
}

mkdirSync(workspace, { recursive: true });
cpSync(join(argument("workload"), "files"), workspace, { recursive: true });
appendLine(log, {
  event: "workspace",
  files: Object.fromEntries(
    Object.entries(files()).map(([path, text]) => [
      path,
      createHash("sha256").update(text).digest("hex"),
    ])
  ),
});

const descriptors: Descriptor[] = [
  ...coding.map(({ name, description, parameters }) => ({
    name: `${PREFIX}${name}`,
    description,
    parameters,
  })),
  ...legion,
];
let calls = 0;

serveJson(async ({ method, path, body }) => {
  switch (`${method} ${path[0]}`) {
    case "GET tools":
      return { status: 200, body: { tools: descriptors } };
    case "GET workspace":
      return { status: 200, body: { files: files() } };
    case "POST call": {
      const { tool: name, arguments: args, caller, callId } = body;
      const call = { call: ++calls, tool: name, caller, callId };
      appendLine(log, { event: "started", ...call, arguments: args });
      const tool = coding.find((candidate) => `${PREFIX}${candidate.name}` === name);
      try {
        const result =
          tool === undefined
            ? await runLegionTool(String(name), args as Json, String(caller))
            : await runCodingTool(tool, args, String(caller));
        appendLine(log, { event: "ended", ...call, ...result });
        return { status: 200, body: { text: result.text, isError: result.isError } };
      } catch (error) {
        appendLine(log, { event: "failed", ...call, error: String(error) });
        throw error;
      }
    }
  }
  return { status: 404, body: { error: "no such path" } };
});
