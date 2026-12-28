import { writeFileSync } from "node:fs";

const output = process.argv[2];
if (!output) throw new Error("Choose a file for the loopback endpoint");

interface Block {
  type?: string;
  text?: string;
}

interface Input {
  model: string;
  messages: { role: string; content: string | Block[] }[];
  tools?: { name: string }[];
}

function event(type: string, fields: object = {}): string {
  return `event: ${type}\ndata: ${JSON.stringify({ type, ...fields })}\n\n`;
}

const app = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    const path = new URL(request.url).pathname;
    if (request.method !== "POST") return new Response(null, { status: 405 });
    if (path === "/v1/messages/count_tokens") return Response.json({ input_tokens: 100 });
    if (path !== "/v1/messages") return new Response(null, { status: 404 });
    const body = (await request.json()) as Input;
    const last = body.messages.findLast(({ role }) => role === "user")?.content;
    const parts = typeof last === "string" ? [{ type: "text", text: last }] : (last ?? []);
    const latest = parts.map(({ text }) => text ?? "").join("\n");
    const context = body.messages.filter(({ role }) => role === "user").flatMap(({ content }) =>
      typeof content === "string" ? [content] : content.map(({ text }) => text ?? ""),
    ).join("\n");
    const command = parts.some(({ type }) => type === "tool_result")
      ? undefined
      : /`(read -r _ < \.\/local-order-case2; printf CONVERSATION-(?:PI|CC)-ORDER-CASE2-HELD)`/.exec(latest)?.[1];
    const name = command === undefined ? undefined : body.tools?.find((tool) => /^bash$/i.test(tool.name))?.name;
    if (command !== undefined && name === undefined) {
      return Response.json({ type: "error", error: { type: "invalid_request_error", message: "The fixture's Bash tool was missing" } }, { status: 400 });
    }
    const reply = [...(latest || context).matchAll(/\bCONVERSATION-(?:CLAUDE-READY|(?:PI|CC)-ORDER-CASE2-(?:HELD-)?ACK)\b/g)].at(-1)?.[0] ?? "ok";
    const id = `msg_${crypto.randomUUID()}`;
    const usedTool = command !== undefined && name !== undefined;
    const start = event("message_start", { message: { id, type: "message", role: "assistant", model: body.model, content: [], stop_reason: null, stop_sequence: null, usage: { input_tokens: 100, output_tokens: 1 } } });
    const block = usedTool
      ? event("content_block_start", { index: 0, content_block: { type: "tool_use", id: `toolu_${crypto.randomUUID()}`, name, input: {} } }) +
        event("content_block_delta", { index: 0, delta: { type: "input_json_delta", partial_json: JSON.stringify(name === "Bash" ? { command, run_in_background: false } : { command }) } })
      : event("content_block_start", { index: 0, content_block: { type: "text", text: "" } }) +
        event("content_block_delta", { index: 0, delta: { type: "text_delta", text: reply } });
    console.log(JSON.stringify({ id, ...(usedTool ? { name, command } : { reply }) }));
    return new Response(start + block + event("content_block_stop", { index: 0 }) +
      event("message_delta", { delta: { stop_reason: usedTool ? "tool_use" : "end_turn", stop_sequence: null }, usage: { output_tokens: 12 } }) +
      event("message_stop"), { headers: { "Content-Type": "text/event-stream" } });
  },
});
writeFileSync(output, `${app.url.origin}\n`, { mode: 0o600, flag: "wx" });
