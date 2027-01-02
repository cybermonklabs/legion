#!/usr/bin/env bun
// The model of the held-order runs (scripts/e2e/docs/answer-orders.md). A conversation whose text
// holds a case marker `[answer-orders case ID]` is the engine writer's answer turn for that case:
// the front answers it with one call of the engine's reply tool, whose body names the case, then
// with plain text once the tool's result comes back. While the file `hold-ID` exists in the
// control directory and `release-ID` does not, the front holds that turn's model answer: this is
// how the driver pauses the old model response in the harness-held order. Every other request
// goes to scripts/e2e/lib/scripted-model.ts with the steps file it is given.
import { appendFileSync, existsSync } from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import { askedOfAnthropic, serve } from "../lib/scripted-model";

const usage = `usage: bun scripts/e2e/answer-orders/model-front.ts --listen HOST:PORT --control DIR --steps FILE --log FILE --reply-tool NAME[,NAME...]`;

const marker = /\[answer-orders case ([A-Za-z0-9._-]+)\]/;

/** The body the engine writer posts for a case: distinct from the successor's body. */
export const engineBody = (id: string) => `The engine writer's answer for case ${id}.`;

type Event = Record<string, unknown> & { type: string };
let made = 0;
const unique = () => `${Date.now().toString(36)}${(made++).toString(36)}`;
const usage16 = { input_tokens: 1000, cache_creation_input_tokens: 0, cache_read_input_tokens: 0, output_tokens: 16 };

function events(model: string, answer: { text: string } | { call: { name: string; input: object } }): Event[] {
  const message = {
    id: `msg_${unique()}`,
    type: "message",
    role: "assistant",
    model,
    content: [],
    stop_reason: null,
    stop_sequence: null,
    usage: { ...usage16, output_tokens: 1 },
  };
  const [block, delta] =
    "call" in answer
      ? [
          { type: "tool_use", id: `toolu_${unique()}`, name: answer.call.name, input: {} },
          { type: "input_json_delta", partial_json: JSON.stringify(answer.call.input) },
        ]
      : [
          { type: "text", text: "" },
          { type: "text_delta", text: answer.text },
        ];
  return [
    { type: "message_start", message },
    { type: "content_block_start", index: 0, content_block: block },
    { type: "content_block_delta", index: 0, delta },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: "call" in answer ? "tool_use" : "end_turn", stop_sequence: null },
      usage: usage16,
    },
    { type: "message_stop" },
  ];
}

function streamed(list: Event[]): Response {
  const encoder = new TextEncoder();
  const body = list.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join("");
  return new Response(encoder.encode(body), { headers: { "content-type": "text/event-stream; charset=utf-8" } });
}

export function front(options: {
  listen: { hostname: string; port: number };
  control: string;
  steps: string;
  log: string;
  replyTools: string[];
}) {
  const inner = serve({ hostname: "127.0.0.1", port: 0 }, options.steps, `${options.log}.scripted`);
  const note = (line: Record<string, unknown>) =>
    appendFileSync(options.log, `${JSON.stringify({ at: Date.now() / 1000, ...line })}\n`);
  return Bun.serve({
    ...options.listen,
    idleTimeout: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const body = request.method === "POST" ? await request.text() : "";
      const forward = () =>
        fetch(`http://127.0.0.1:${inner.port}${url.pathname}${url.search}`, {
          method: request.method,
          headers: request.headers,
          body: request.method === "POST" ? body : undefined,
          signal: request.signal,
        });
      if (request.method !== "POST" || !url.pathname.endsWith("/v1/messages")) return forward();
      const asked = askedOfAnthropic(body);
      const words = [asked.system, ...asked.messages.map(({ text, results }) => [text, ...results.map((r) => r.text)].join("\n"))];
      const found = words.map((text) => marker.exec(text)?.[1]).filter(Boolean).at(-1);
      if (!found) return forward();
      const id = found as string;
      const last = asked.messages.at(-1);
      const began = Date.now();
      const hold = join(options.control, `hold-${id}`);
      const release = join(options.control, `release-${id}`);
      let held = false;
      note({ case: id, arrived: last?.results.length ? "result" : "turn", holding: existsSync(hold) && !existsSync(release) });
      while (existsSync(hold) && !existsSync(release) && !request.signal.aborted) {
        held = true;
        await Bun.sleep(20);
      }
      if (last?.results.length) {
        note({ case: id, answer: "text", held, held_ms: Date.now() - began, tools: asked.tools.map((t) => t.name) });
        return streamed(events(asked.model, { text: `Answered case ${id}.` }));
      }
      const tool = asked.tools.find(({ name }) =>
        options.replyTools.some((want) => name === want || name.endsWith(`__${want}`))
      );
      if (!tool) {
        note({ case: id, answer: "none", wrong: "no reply tool offered", tools: asked.tools.map((t) => t.name) });
        return streamed(events(asked.model, { text: `The scripted engine model found no reply tool for case ${id}.` }));
      }
      // The engine's reply tool (packages/daemon/internal/answer/tools.go, "reply") takes
      // {kind, text, needs}; a writer whose tool takes a body gets the same answer as body.
      const input: Record<string, unknown> =
        "text" in tool.properties && "kind" in tool.properties
          ? { kind: "answered", text: engineBody(id), needs: "" }
          : { body: engineBody(id) };
      if ("i" in tool.properties) input.i = `answer case ${id}`;
      note({ case: id, answer: "call", tool: tool.name, held, held_ms: Date.now() - began });
      return streamed(events(asked.model, { call: { name: tool.name, input } }));
    },
  });
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      listen: { type: "string" },
      control: { type: "string" },
      steps: { type: "string" },
      log: { type: "string" },
      "reply-tool": { type: "string" },
    },
  });
  const [, hostname, port] = /^(.+):(\d+)$/.exec(values.listen ?? "") ?? [];
  if (!hostname || !values.control || !values.steps || !values.log || !values["reply-tool"]) {
    console.error(usage);
    process.exit(2);
  }
  const server = front({
    listen: { hostname, port: Number(port) },
    control: values.control,
    steps: values.steps,
    log: values.log,
    replyTools: values["reply-tool"].split(","),
  });
  console.log(`listens on ${server.hostname}:${server.port}`);
}
