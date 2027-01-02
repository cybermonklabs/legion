import { codeModeItem, heldAnswer, isCodeMode, offeredTools } from "./host-records-codex-code-mode";
import { envoyCall } from "./host-records-envoy-call";
import { type Json, record } from "./host-records-runtime";

export type CodexModelRequest = {
  at: number;
  number: number;
  thread: string | null;
  latest: string;
  whole: string;
  /** The tools that Codex offered, each as `type:name`. */
  offered: string[];
};
type Tool = { name: string; namespace?: string };

function listed(items: unknown, namespace?: string): Tool[] {
  if (!Array.isArray(items)) return [];
  return items.flatMap((item: Json) => {
    if (typeof item?.name !== "string") return [];
    if (item.type === "namespace") return listed(item.tools, item.name);
    const prefix = item.namespace ?? namespace;
    return [{ name: item.name, ...(typeof prefix === "string" ? { namespace: prefix } : {}) }];
  });
}

function plan(latest: string): { tool: string; key: string; args: Json } | undefined {
  const asked = /HOST-RECORDS-(FOLLOW|UNFOLLOW|ROLE|SEND|TELL):([^\s"\\]+)/.exec(latest);
  if (asked) return { key: `${asked[1]}_${asked[2]}`, ...envoyCall(asked[1], asked[2] ?? "") };
  const shell = /HOST-RECORDS-TOOL:([0-9a-f-]{36}):(\d+)/.exec(latest);
  if (shell)
    return {
      tool: "exec_command",
      key: shell[1]!,
      args: { cmd: `sleep ${shell[2]}; echo finished-${shell[1]}` },
    };
  return undefined;
}

export class CodexModel {
  readonly requests: CodexModelRequest[] = [];
  readonly held = new Map<string, ReturnType<typeof Promise.withResolvers<void>>>();
  readonly server;
  readonly url: string;
  constructor(readonly evidence: string) {
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.answer(request),
    });
    this.url = `http://127.0.0.1:${this.server.port}/v1`;
  }
  private async answer(request: Request): Promise<Response> {
    const { pathname } = new URL(request.url);
    if (request.method !== "POST") return Response.json({ data: [] });
    const body = (await request.json()) as Json;
    const number = this.requests.length + 1;
    if (pathname.endsWith("/compact")) {
      return Response.json({
        object: "response.compaction",
        id: `cmp_${number}`,
        created_at: Math.floor(Date.now() / 1000),
        output: [
          {
            type: "compaction",
            id: `comp_${number}`,
            encrypted_content: "host-records-compaction",
          },
        ],
        usage: { input_tokens: 1, output_tokens: 1, total_tokens: 2 },
      });
    }
    if (!pathname.endsWith("/responses"))
      return new Response("Not a Responses request", { status: 404 });
    const input: Json[] = body.input ?? [];
    const latest = JSON.stringify(
      input.filter((item) => item.role === "user").at(-1)?.content ?? ""
    );
    const seen = {
      at: Date.now(),
      number,
      thread: request.headers.get("thread-id"),
      latest,
      whole: JSON.stringify(input),
      offered: [
        ...offeredTools(body.tools),
        ...input.flatMap((item) =>
          item.type === "additional_tools" ? offeredTools(item.tools) : []
        ),
      ],
    };
    this.requests.push(seen);
    const item = this.item(body, input, latest, number, seen.offered);
    record(this.evidence, {
      at: seen.at,
      number,
      thread: seen.thread,
      latest: latest.slice(0, 2_000),
      inputItems: input.length,
      answered: item.type,
      tool: item.name,
      callId: item.call_id,
      offered: seen.offered,
    });
    const kept = heldAnswer(latest, input);
    const hold = [...this.held].find(
      ([marker]) => latest.includes(marker) || marker === kept
    )?.[1];
    const id = `resp_${number}`;
    const encoder = new TextEncoder();
    const stream = new ReadableStream<Uint8Array>({
      start: async (controller) => {
        const emit = (event: Json) =>
          controller.enqueue(
            encoder.encode(`event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`)
          );
        try {
          emit({ type: "response.created", response: { id } });
          if (hold) await hold.promise;
          emit({ type: "response.output_item.done", item });
          emit({
            type: "response.completed",
            response: {
              id,
              usage: {
                input_tokens: 1,
                input_tokens_details: { cached_tokens: 0 },
                output_tokens: 1,
                output_tokens_details: { reasoning_tokens: 0 },
                total_tokens: 2,
              },
            },
          });
          controller.close();
        } catch (error) {
          if (!request.signal.aborted) controller.error(error);
        }
      },
    });
    return new Response(stream, { headers: { "content-type": "text/event-stream" } });
  }
  private item(
    body: Json,
    input: Json[],
    latest: string,
    number: number,
    offered: string[]
  ): Json {
    const say = (text: string): Json => ({
      type: "message",
      role: "assistant",
      id: `msg_${number}`,
      status: "completed",
      content: [{ type: "output_text", annotations: [], text }],
    });
    if (body.text?.format?.type === "json_schema")
      return say(JSON.stringify({ title: "Host records proof" }));
    const side = /HOST-RECORDS-SIDE:([0-9a-f-]{36})/.exec(latest);
    if (side) return say(`HOST-RECORDS-SIDE-ANSWER-${side[1]}-run-${number}`);
    const step = plan(latest);
    if (isCodeMode())
      return (
        codeModeItem({ offered, latest, input, number }, step) ?? say("HOST-RECORDS-MODEL-ACK")
      );
    const called = `call_${step?.key}`,
      searched = `search_${step?.key}`;
    const since = input.slice(input.findLastIndex((item) => item.role === "user") + 1);
    if (step === undefined || since.some((item) => item.call_id === called))
      return say("HOST-RECORDS-MODEL-ACK");
    const tool = [
      ...listed(body.tools),
      ...input.flatMap((item) => (item.type === "tool_search_output" ? listed(item.tools) : [])),
    ].find(({ name }) => name === step.tool || name.endsWith(`__${step.tool}`));
    if (tool)
      return {
        type: "function_call",
        ...tool,
        id: `fc_${number}`,
        call_id: called,
        arguments: JSON.stringify(step.args),
      };
    const searchable =
      Array.isArray(body.tools) && body.tools.some((item: Json) => item.type === "tool_search");
    if (searchable && !since.some((item) => item.call_id === searched)) {
      return {
        type: "tool_search_call",
        id: `ts_${number}`,
        call_id: searched,
        execution: "client",
        status: "completed",
        arguments: { query: `envoy ${step.tool}`, limit: 20 },
      };
    }
    return say(`HOST-RECORDS-TOOL-NOT-OFFERED ${step.tool}`);
  }
  hold(marker: string): void {
    this.held.set(marker, Promise.withResolvers<void>());
  }
  release(marker: string): void {
    this.held.get(marker)?.resolve();
    this.held.delete(marker);
  }
  stop(): void {
    for (const marker of [...this.held.keys()]) this.release(marker);
    void this.server.stop(true);
  }
}
