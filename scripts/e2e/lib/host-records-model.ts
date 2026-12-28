import { randomUUID } from "node:crypto";
import { envoyCall } from "./host-records-envoy-call";
import { type Json, record, text } from "./host-records-runtime";

export class Model {
  readonly requests: Json[] = [];
  readonly held = new Map<string, ReturnType<typeof Promise.withResolvers<void>>>();
  readonly server;
  readonly url: string;
  private summarized = false;
  constructor(
    readonly evidence: string,
    hostname = "127.0.0.1",
    advertise = hostname
  ) {
    this.server = Bun.serve({
      hostname,
      port: 0,
      idleTimeout: 0,
      fetch: async (request) => {
        if (request.method !== "POST" || !new URL(request.url).pathname.endsWith("/messages"))
          return new Response("Not a Messages request", { status: 404 });
        const body = await request.text();
        const input = JSON.parse(body) as Json;
        const at = Date.now();
        if (this.summarized)
          record(evidence, {
            at,
            messages: input.messages?.length ?? 0,
            bytes: Buffer.byteLength(body),
          });
        else {
          const seen = { at, input };
          this.requests.push(seen);
          record(evidence, seen);
        }
        const messages: Json[] = input.messages ?? [];
        const isToolResult = (message: Json | undefined) =>
          Array.isArray(message?.content) &&
          message.content.some((part: Json) => part.type === "tool_result");
        const last = [...messages].reverse().find((message: Json) => message.role === "user");
        const prompt = [...messages]
          .reverse()
          .find((message: Json) => message.role === "user" && !isToolResult(message));
        const words = text(last?.content);
        const hold = [...this.held].find(([marker]) => words.includes(marker))?.[1];
        const tools: Json[] = input.tools ?? [];
        const setup = /HOST-RECORDS-(FOLLOW|UNFOLLOW|ROLE):(\S+)/.exec(text(prompt?.content));
        const assignment = /HOST-RECORDS-SUBAGENT:(\S+)/.exec(text(prompt?.content))?.[1];
        const agentTool =
          assignment && !isToolResult(last)
            ? tools.find((item: Json) => item.name === "Agent" || item.name === "Task")
            : undefined;
        const { tool: wanted, args } = envoyCall(setup?.[1], setup?.[2] ?? "");
        const isWanted = (name = ""): boolean => name === wanted || name.endsWith(`__${wanted}`);
        const result = isToolResult(last);
        const previousAssistant = result
          ? [...messages].reverse().find((message: Json) => message.role === "assistant")
          : undefined;
        const called =
          Array.isArray(previousAssistant?.content) &&
          previousAssistant.content.some(
            (part: Json) => part.type === "tool_use" && isWanted(part.name)
          );
        const topicTool =
          setup && !called ? tools.find((item: Json) => isWanted(item.name)) : undefined;
        const searchTool =
          setup && !result && !topicTool
            ? tools.find((item: Json) => item.name === "ToolSearch")
            : undefined;
        const tool = agentTool ?? topicTool ?? searchTool;
        const reply = "HOST-RECORDS-MODEL-ACK";
        const toolId = `toolu_${randomUUID()}`;
        const toolInput = agentTool
          ? {
              description: "Report done",
              prompt: `Assignment ${assignment}`,
              subagent_type: "general-purpose",
            }
          : topicTool
          ? args
          : { query: `select:mcp__legion__${wanted},mcp__plugin_claude-envoy_envoy__${wanted}`, max_results: 5 };
        const block = tool
          ? { type: "tool_use", id: toolId, name: tool.name, input: toolInput }
          : { type: "text", text: reply };
        const message = {
          id: `msg_${randomUUID()}`,
          type: "message",
          role: "assistant",
          model: input.model,
          stop_sequence: null,
          usage: { input_tokens: 10, output_tokens: 5 },
        };
        if (input.stream !== true) {
          if (hold) await hold.promise;
          return Response.json({
            ...message,
            content: [block],
            stop_reason: tool ? "tool_use" : "end_turn",
          });
        }
        const encoder = new TextEncoder();
        const stream = new ReadableStream<Uint8Array>({
          start: async (controller) => {
            const emit = (event: Json) =>
              controller.enqueue(
                encoder.encode(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
              );
            try {
              emit({
                type: "message_start",
                message: { ...message, content: [], stop_reason: null },
              });
              emit({
                type: "content_block_start",
                index: 0,
                content_block: tool ? { ...block, input: {} } : { type: "text", text: "" },
              });
              emit({
                type: "content_block_delta",
                index: 0,
                delta: tool
                  ? { type: "input_json_delta", partial_json: JSON.stringify(block.input) }
                  : { type: "text_delta", text: reply },
              });
              if (hold) await hold.promise;
              emit({ type: "content_block_stop", index: 0 });
              emit({
                type: "message_delta",
                delta: { stop_reason: tool ? "tool_use" : "end_turn", stop_sequence: null },
                usage: { output_tokens: 5 },
              });
              emit({ type: "message_stop" });
              controller.close();
            } catch (error) {
              if (!request.signal.aborted) controller.error(error);
            }
          },
        });
        return new Response(stream, { headers: { "content-type": "text/event-stream" } });
      },
    });
    this.url = `http://${advertise}:${this.server.port}`;
  }
  summarize(): () => void {
    this.summarized = true;
    return () => {
      this.summarized = false;
    };
  }
  hold(marker: string): void {
    this.held.set(marker, Promise.withResolvers<void>());
  }
  release(marker: string): void {
    this.held.get(marker)?.resolve();
    this.held.delete(marker);
  }
  stop(): void {
    for (const marker of this.held.keys()) this.release(marker);
    void this.server.stop(true);
  }
}
