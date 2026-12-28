import assert from "node:assert/strict";
import { appendFileSync } from "node:fs";
import { join } from "node:path";
import { blocks, type Fields, fields, render, text } from "./live-conversation-runtime";
import type { Call, Fixture } from "./live-requests-fixtures";
import { readOffered } from "./no-native-ask-codex-model";
import { sse } from "./no-native-ask-model";

export interface Script {
  url: string;
  issued: string[];
  results: Map<string, Fields>;
  finished: boolean;
  requests: number;
  error?: unknown;
  releaseRepeat(): void;
  close(): Promise<void>;
}

function anthropic(model: string, id: string, reply: Fields) {
  const tool = reply.type === "tool_use";
  return sse([
    { type: "message_start", message: {
      id, type: "message", role: "assistant", model, content: [], stop_reason: null, stop_sequence: null,
      usage: { input_tokens: 10, output_tokens: 1 },
    } },
    { type: "content_block_start", index: 0, content_block: tool ? { ...reply, input: {} } : { type: "text", text: "" } },
    { type: "content_block_delta", index: 0, delta: tool
      ? { type: "input_json_delta", partial_json: JSON.stringify(reply.input) }
      : { type: "text_delta", text: reply.text } },
    { type: "content_block_stop", index: 0 },
    { type: "message_delta", delta: { stop_reason: tool ? "tool_use" : "end_turn", stop_sequence: null }, usage: { output_tokens: 10 } },
    { type: "message_stop" },
  ]);
}

function responses(id: string, item: Fields) {
  return sse([
    { type: "response.created", response: { id } },
    { type: "response.output_item.done", item },
    { type: "response.completed", response: {
      id, usage: { input_tokens: 10, input_tokens_details: { cached_tokens: 0 }, output_tokens: 10,
        output_tokens_details: { reasoning_tokens: 0 }, total_tokens: 20 },
    } },
  ]);
}

function codexCall(call: Call, input: Fields[], body: Fields): Fields {
  const tools = readOffered(body);
  let name = call.name;
  let namespace: string | undefined;
  if (call.family === "mcp" && !tools.names.includes(name)) {
    const found = input.find((part) => part.type === "tool_search_output" && part.call_id === `find_${call.id}`);
    const group = [...tools.top, ...blocks(found?.tools)].find((tool) =>
      text(tool.name).startsWith("mcp__files") && blocks(tool.tools).some((entry) => entry.name === "save")
    );
    if (!group) {
      assert(!found && tools.leaf.includes("tool_search"), "files.save was not available to Codex");
      return { type: "tool_search_call", call_id: `find_${call.id}`, execution: "client", arguments: { query: "files save fixture value", limit: 8 } };
    }
    namespace = text(group.name);
    name = "save";
  } else assert(tools.leaf.includes(name), `${name} not offered by Codex: ${tools.names}`);
  const base = { id: `fc_${call.id}`, call_id: call.id, name, namespace };
  if (typeof call.input === "string") return { ...base, type: "custom_tool_call", input: call.input };
  return { ...base, type: "function_call", arguments: JSON.stringify(call.input) };
}

// Count all local generations, including auxiliary requests and failed cases.
let generations = 0;

export function localModel(fixture: Fixture, evidence: string): Script {
  const codex = fixture.test.host === "codex";
  const file = join(evidence, "provider.jsonl");
  const sent = new Set<string>();
  // Count the first execution before exposing an identical second command,
  // even in the control where the runtime will immediately execute both.
  const repeat = Promise.withResolvers<void>();
  function next(body: Fields, id: string): Fields {
    const input = blocks(codex ? body.input : body.messages);
    const user = input.filter((part) => part.role === "user");
    const words = render(user);
    const message = (value: string) => codex ? {
      type: "message", id: `msg_${id}`, role: "assistant", status: "completed", phase: "final_answer",
      content: [{ type: "output_text", annotations: [], text: value }],
    } : { type: "text", text: value };
    if (fields(fields(body.text).format).type === "json_schema") return message('{"title":"Tool approvals"}');
    const padding = Array.from(words.matchAll(/Earlier-turn proof (\d+)/gu)).at(-1)?.[1];
    if (padding) return message(`Page ${padding}: ${"x".repeat(15_500)}`);
    if (!words.includes(fixture.prompt)) return message("Ready for the isolated case.");
    const outputs = codex ? input : user.flatMap((item) => blocks(item.content));
    for (const call of fixture.calls) {
      const output = outputs.find((part) => codex
        ? part.call_id === call.id && ["function_call_output", "custom_tool_call_output"].includes(text(part.type))
        : part.type === "tool_result" && part.tool_use_id === call.id);
      if (output) {
        assert(sent.has(call.id), "The runtime returned a result for a call that was not sent");
        if (!script.results.has(call.id)) appendFileSync(file, `${JSON.stringify({ output })}\n`);
        script.results.set(call.id, output);
        continue;
      }
      assert(!sent.has(call.id), `Next model step omitted the result for ${call.id}`);
      if (call.family === "stdin") {
        const command = fixture.calls[0];
        assert(command);
        const result = render(script.results.get(command.id)?.output);
        const session = /(?:session ID |session_id["\\]*\s*:\s*)(\d+)/iu.exec(result)?.[1];
        assert(session, `No running terminal in the native response: ${result}`);
        call.input = { ...fields(call.input), session_id: Number(session) };
      }
      if (!codex) assert(blocks(body.tools).some((tool) => tool.name === call.name), `${call.name} was not offered`);
      const item = codex ? codexCall(call, input, body) : {
        type: "tool_use", id: call.id, name: call.name, input: call.input,
      };
      if (item.type !== "tool_search_call") {
        sent.add(call.id);
        script.issued.push(call.id);
      }
      appendFileSync(file, `${JSON.stringify({ item })}\n`);
      return item;
    }
    script.finished = true;
    return message(fixture.done);
  }
  const server = Bun.serve({
    hostname: "127.0.0.1", port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      if (path === "/v1/messages/count_tokens") return Response.json({ input_tokens: 10 });
      if (request.method !== "POST" || path !== (codex ? "/v1/responses" : "/v1/messages")) {
        return new Response(null, { status: 404 });
      }
      try {
        const body = fields(await request.json());
        const id = `req_${++script.requests}`;
        assert(++generations <= 958, "Exceeded the isolated suite's local response allowance");
        // Title and summary requests can repeat the user's text without
        // presenting any tools. They must not advance the tool script.
        if (!codex && blocks(body.tools).length === 0) {
          appendFileSync(file, `${JSON.stringify({ auxiliary: id, stream: body.stream === true })}\n`);
          const reply = { type: "text", text: "Tool approvals" };
          if (body.stream) return anthropic(text(body.model), id, reply);
          return Response.json({
            id, type: "message", role: "assistant", model: body.model, content: [reply],
            stop_reason: "end_turn", stop_sequence: null, usage: { input_tokens: 10, output_tokens: 1 },
          });
        }
        const item = next(body, id);
        if (fixture.test.scenario === "repeat" && (item.call_id ?? item.id) === fixture.calls[1]?.id) {
          await repeat.promise;
        }
        return codex ? responses(id, item) : anthropic(text(body.model), id, item);
      } catch (error) {
        script.error = error;
        appendFileSync(file, `${JSON.stringify({ error: String(error) })}\n`);
        return new Response("Invalid scripted step", { status: 400 });
      }
    },
  });
  const script: Script = {
    url: server.url.origin, issued: [], results: new Map(), requests: 0, finished: false,
    releaseRepeat: repeat.resolve,
    close: async () => {
      repeat.resolve();
      await server.stop(true);
    },
  };
  return script;
}
