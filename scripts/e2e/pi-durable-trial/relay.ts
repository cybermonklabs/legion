import { readFileSync } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { answerJson, appendLine, argument, type Json, listen, readBody } from "./server.ts";

interface Block {
  type: string;
  text?: string;
  id?: string;
  name?: string;
  input?: unknown;
  partial?: string;
}

interface Reading {
  readonly blocks: Block[];
  readonly usage: { input: number; output: number; cacheRead: number; cacheWrite: number };
  model: string | undefined;
  stop: string | undefined;
  error: string | undefined;
}

interface Control {
  readonly scripts: Map<string, { readonly answers: Json[]; readonly whole: boolean }>;
  hold: boolean;
  held: (() => void) | undefined;
}

const upstream = argument("upstream").replace(/\/$/, "");
const tokenFile = argument("token-file");
const log = argument("log");
const controls = new Map<string, Control>();
let requests = 0;

function controlOf(run: string): Control {
  const found = controls.get(run) ?? { scripts: new Map(), hold: false, held: undefined };
  controls.set(run, found);
  return found;
}

function readEvent(reading: Reading, event: Json): void {
  const count = (fields: Json | undefined) => {
    const largest = (name: string, before: number) => Math.max(before, Number(fields?.[name] ?? 0));
    reading.usage.input = largest("input_tokens", reading.usage.input);
    reading.usage.output = largest("output_tokens", reading.usage.output);
    reading.usage.cacheRead = largest("cache_read_input_tokens", reading.usage.cacheRead);
    reading.usage.cacheWrite = largest("cache_creation_input_tokens", reading.usage.cacheWrite);
  };
  const index = Number(event["index"] ?? 0);
  const delta = event["delta"] as Json | undefined;
  const block = reading.blocks[index];
  switch (event["type"]) {
    case "message_start":
      count((event["message"] as Json)["usage"] as Json);
      reading.model = (event["message"] as Json)["model"] as string | undefined;
      break;
    case "content_block_start":
      reading.blocks[index] = { ...(event["content_block"] as Block) };
      break;
    case "content_block_delta":
      if (block === undefined) break;
      if (delta?.["type"] === "text_delta") block.text = `${block.text ?? ""}${delta["text"]}`;
      if (delta?.["type"] === "input_json_delta") {
        block.partial = `${block.partial ?? ""}${delta["partial_json"]}`;
      }
      break;
    case "content_block_stop":
      if (block?.partial !== undefined) {
        block.input = block.partial === "" ? {} : JSON.parse(block.partial);
        delete block.partial;
      }
      break;
    case "message_delta":
      count(event["usage"] as Json);
      if (typeof delta?.["stop_reason"] === "string") reading.stop = delta["stop_reason"];
      break;
    case "error":
      reading.error = String((event["error"] as Json)["type"]);
      break;
  }
}

function readAnswer(text: string, streamed: boolean): Reading {
  const reading: Reading = {
    blocks: [],
    usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
    model: undefined,
    stop: undefined,
    error: undefined,
  };
  if (streamed) {
    for (const line of text.split("\n")) {
      if (line.startsWith("data:")) readEvent(reading, JSON.parse(line.slice(5)) as Json);
    }
    return reading;
  }
  try {
    const answer = JSON.parse(text) as Json;
    const error = answer["error"] as Json | undefined;
    if (error !== undefined) reading.error = String(error["type"]);
    readEvent(reading, { type: "message_start", message: answer });
    reading.blocks.push(...((answer["content"] ?? []) as Block[]));
    if (typeof answer["stop_reason"] === "string") reading.stop = answer["stop_reason"];
  } catch {
    reading.error = "the answer is no JSON";
  }
  return reading;
}

function scripted(step: Json, id: string): string {
  const block =
    step["tool"] === undefined
      ? { start: { type: "text", text: "" }, delta: { type: "text_delta", text: step["text"] } }
      : {
          start: { type: "tool_use", id: `toolu_script_${id}`, name: step["tool"], input: {} },
          delta: { type: "input_json_delta", partial_json: JSON.stringify(step["input"] ?? {}) },
        };
  const usage = {
    input_tokens: 1,
    output_tokens: 1,
    cache_read_input_tokens: 0,
    cache_creation_input_tokens: 0,
  };
  const events: Json[] = [
    {
      type: "message_start",
      message: {
        id: `msg_script_${id}`,
        type: "message",
        role: "assistant",
        model: "scripted",
        content: [],
        stop_reason: null,
        stop_sequence: null,
        usage,
      },
    },
    { type: "content_block_start", index: 0, content_block: block.start },
    { type: "content_block_delta", index: 0, delta: block.delta },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: {
        stop_reason: step["tool"] === undefined ? "end_turn" : "tool_use",
        stop_sequence: null,
      },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ];
  return events
    .map((event) => `event: ${event["type"]}\ndata: ${JSON.stringify(event)}\n\n`)
    .join("");
}

function holdsToolResult(request: Json): boolean {
  const messages = (request["messages"] ?? []) as Array<{ readonly content?: unknown }>;
  return messages.some(
    ({ content }) =>
      Array.isArray(content) && content.some((block: Json) => block["type"] === "tool_result")
  );
}

async function answerModelCall(
  request: IncomingMessage,
  response: ServerResponse,
  call: { readonly run: string; readonly copy: string; readonly path: string }
): Promise<void> {
  const text = await readBody(request);
  const parsed = (text === "" ? {} : JSON.parse(text)) as Json;
  const id = `m${++requests}`;
  const started = Date.now();
  const control = controlOf(call.run);
  appendLine(log, { event: "request", id, ...call, request: parsed });
  if (call.copy === "reader") {
    appendLine(log, { event: "a reader's call stays unanswered", id, ...call });
    return;
  }
  const script = control.scripts.get(call.copy);
  const step = script?.answers.shift();
  let status = 200;
  let type = "text/event-stream";
  let body: string;
  if (step !== undefined) {
    body = scripted(step, id);
  } else if (script?.whole === true) {
    status = 400;
    type = "application/json";
    body = JSON.stringify({
      type: "error",
      error: { type: "script_ended", message: "no answer is left" },
    });
  } else {
    const headers: Record<string, string> = {
      authorization: `Bearer ${readFileSync(tokenFile, "utf8").trim()}`,
      "content-type": "application/json",
    };
    for (const name of ["anthropic-version", "anthropic-beta", "accept"]) {
      const value = request.headers[name];
      if (typeof value === "string") headers[name] = value;
    }
    try {
      const answer = await fetch(`${upstream}/${call.path}`, {
        method: "POST",
        headers,
        body: text,
      });
      status = answer.status;
      type = answer.headers.get("content-type") ?? "application/json";
      body = await answer.text();
    } catch (error) {
      status = 502;
      type = "application/json";
      body = JSON.stringify({
        type: "error",
        error: { type: "relay_failed", message: String(error) },
      });
    }
  }
  const reading = readAnswer(body, type.includes("event-stream"));
  if (control.hold && status === 200 && reading.error === undefined && holdsToolResult(parsed)) {
    control.hold = false;
    const { promise, resolve } = Promise.withResolvers<void>();
    control.held = resolve;
    appendLine(log, { event: "held", id, ...call });
    await promise;
    control.held = undefined;
    appendLine(log, { event: "released", id, ...call });
  }
  let delivered = false;
  if (!response.destroyed && !request.socket.destroyed && !request.socket.readableEnded) {
    const { promise, resolve } = Promise.withResolvers<boolean>();
    response.once("finish", () => resolve(true));
    response.once("close", () => resolve(false));
    response.writeHead(status, { "content-type": type });
    response.end(body);
    delivered = await promise;
  }
  appendLine(log, {
    event: "response",
    id,
    ...call,
    status,
    scripted: step !== undefined,
    limited: status === 429 || status === 529 || /rate_limit|overloaded/.test(reading.error ?? ""),
    error: reading.error,
    delivered,
    content: reading.blocks.filter((block) => block.type !== "thinking"),
    model: reading.model,
    usage: reading.usage,
    stop: reading.stop,
    ms: Date.now() - started,
  });
}

async function answerControl(
  request: IncomingMessage,
  response: ServerResponse,
  run: string,
  action: string | undefined
): Promise<void> {
  const control = controlOf(run);
  const text = await readBody(request);
  if (action === "script") {
    const { copy, answers, whole } = JSON.parse(text) as {
      readonly copy: string;
      readonly answers: Json[];
      readonly whole?: boolean;
    };
    control.scripts.set(copy, { answers: [...answers], whole: whole === true });
  }
  if (action === "hold") control.hold = true;
  if (action === "release") {
    control.hold = false;
    control.held?.();
  }
  answerJson(response, {
    status: 200,
    body: { held: control.held !== undefined },
  });
}

listen((request, response, _url, [root, run, third, ...rest]) => {
  const path = rest.join("/");
  let work: Promise<void>;
  if (root === "control" && run !== undefined) {
    work = answerControl(request, response, run, third);
  } else if (
    root === "runs" &&
    run !== undefined &&
    third !== undefined &&
    path === "v1/messages"
  ) {
    work = answerModelCall(request, response, { run, copy: third, path });
  } else {
    answerJson(response, { status: 404, body: { error: "no such path" } });
    return;
  }
  work.catch((error: unknown) => {
    appendLine(log, { event: "relay error", run, error: String(error) });
    if (!response.headersSent)
      answerJson(response, { status: 502, body: { error: String(error) } });
  });
});
