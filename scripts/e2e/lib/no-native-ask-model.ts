import { appendFileSync } from "node:fs";
import { blocks, type Fields, fields, render, text } from "./live-conversation-runtime";

export const question = "Which rehearsal color should we use?";
export const finished = "The rehearsal turn finished.";
export const nativeCall = "call_native_question";
export const dispatchCall = "call_dispatch_question";
export const options = [
  { label: "Blue", description: "Use the blue rehearsal card." },
  { label: "Green", description: "Use the green rehearsal card." },
];

export type Fixture = {
  prompt: string;
  command: string;
  tool: string;
  input: Fields;
  log: string;
};

export type ModelRead = {
  offered: string[];
  nativeResult: string;
  dispatchResult: string;
};

export function sse(events: Fields[]): Response {
  return new Response(
    events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    {
      headers: { "content-type": "text/event-stream" },
    }
  );
}

function anthropic(model: string, serial: number, reply: Fields): Response {
  const tool = reply.type === "tool_use";
  return sse([
    {
      type: "message_start",
      message: {
        id: `msg_fixture_${serial}`,
        type: "message",
        role: "assistant",
        model,
        content: [],
        stop_reason: null,
        stop_sequence: null,
        usage: { input_tokens: 5, output_tokens: 1 },
      },
    },
    {
      type: "content_block_start",
      index: 0,
      content_block: tool ? { ...reply, input: {} } : { type: "text", text: "" },
    },
    {
      type: "content_block_delta",
      index: 0,
      delta: tool
        ? { type: "input_json_delta", partial_json: JSON.stringify(reply.input) }
        : { type: "text_delta", text: reply.text },
    },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: tool ? "tool_use" : "end_turn", stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ]);
}

export function anthropicFixture(fixture: Fixture, shell: "bash" | "Bash") {
  const requests: ModelRead[] = [];
  let serial = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/messages") {
        return new Response("No fixture for this route", { status: 404 });
      }
      const body = fields(await request.json());
      const messages = blocks(body.messages);
      const parts = messages.flatMap(({ role, content }) =>
        role !== "user"
          ? []
          : typeof content === "string"
            ? [{ type: "text", text: content }]
            : blocks(content)
      );
      const model = text(body.model);
      if (!parts.some((part) => part.type === "text" && part.text === fixture.prompt)) {
        return anthropic(model, ++serial, { type: "text", text: "Local test session" });
      }
      const result = (id: string) => {
        const part = parts.findLast(
          (entry) => entry.type === "tool_result" && entry.tool_use_id === id
        );
        return part ? render(part.content) : "";
      };
      const read = {
        offered: blocks(body.tools).map(({ name }) => text(name)),
        nativeResult: result(nativeCall),
        dispatchResult: result(dispatchCall),
      };
      requests.push(read);
      appendFileSync(fixture.log, `${JSON.stringify(read)}\n`);
      const reply = read.dispatchResult
        ? { type: "text", text: finished }
        : read.nativeResult
          ? { type: "tool_use", id: dispatchCall, name: shell, input: { command: fixture.command } }
          : { type: "tool_use", id: nativeCall, name: fixture.tool, input: fixture.input };
      return anthropic(model, ++serial, reply);
    },
  });
  return { requests, url: server.url.origin, close: () => server.stop(true) };
}
