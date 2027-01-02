import { randomUUID } from "node:crypto";
import type { Model } from "./host-records-model";
import { saysItMayBeARepeat } from "./host-records-pi-rows";
import { type Json, record, text } from "./host-records-runtime";

const COUNTED = /HOST-RECORDS-COUNT:([0-9a-f-]{36})/;

interface AskedCall {
  readonly tool: string;
  readonly json: string;
  readonly words: string;
}

export class PiModelDoor {
  readonly url: string;
  /** The tool calls that this door has answered a prompt with. */
  readonly calls: Json[] = [];
  constructor(
    readonly model: Model,
    readonly evidence: string,
    hostname: string
  ) {
    const server = Bun.serve({
      hostname,
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.answer(request),
    });
    server.unref();
    this.url = `http://${hostname}:${server.port}`;
  }
  command(mark: string, then = ""): string {
    return `!${this.model.command(mark)}${then}`;
  }
  /** Words that make the agent run a command which leaves `mark`, unless they come with the line that they may be a repeat. */
  counted(mark: string): string {
    return `HOST-RECORDS-COUNT:${mark}`;
  }
  ran(mark: string): number {
    return this.model.ran(mark);
  }
  requests(marker: string): Json[] {
    return this.model.requests.filter((request) =>
      JSON.stringify(request.input.messages).includes(marker)
    );
  }
  private async answer(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    if (request.method !== "POST") return new Response("Not a Messages request", { status: 404 });
    const body = await request.text();
    if (pathname.endsWith("/messages")) {
      const input = JSON.parse(body) as Json;
      const called = await this.toolCall(input);
      if (called) return called;
    }
    // Bun ends a silent answer after five minutes, and the model can hold a turn for longer.
    const asks: RequestInit & { readonly timeout: false } = {
      method: "POST",
      headers: { "content-type": "application/json" },
      body,
      signal: request.signal,
      timeout: false,
    };
    return fetch(`${this.model.url}${pathname}${search}`, asks);
  }
  private asked(messages: readonly Json[]): AskedCall | undefined {
    const last = messages.findLast(({ role }) => role === "user");
    const prompt = text(last?.content);
    const [, tool, json] = /HOST-RECORDS-TOOL:(\w+):(\{.*\})/.exec(prompt) ?? [];
    if (tool !== undefined && json !== undefined) {
      const isAnswered =
        Array.isArray(last?.content) &&
        last.content.some((part: Json) => part.type === "tool_result");
      return isAnswered ? undefined : { tool, json, words: prompt };
    }
    const unread = messages.slice(messages.findLastIndex(({ role }) => role === "assistant") + 1);
    for (const message of unread) {
      const words = text(message.content);
      const mark = COUNTED.exec(words)?.[1];
      if (mark !== undefined && !saysItMayBeARepeat(words))
        return { tool: "bash", json: JSON.stringify({ command: this.model.command(mark) }), words };
    }
    return undefined;
  }
  private async toolCall(input: Json): Promise<Response | undefined> {
    const asked = this.asked(input.messages ?? []);
    if (asked === undefined) return undefined;
    const tool = (input.tools ?? []).find((item: Json) => item.name === asked.tool);
    record(this.evidence, {
      kind: "tool-call",
      at: Date.now(),
      tool: asked.tool,
      offered: tool !== undefined,
      input: asked.json,
    });
    if (!tool) return undefined;
    this.calls.push({ at: Date.now(), tool: asked.tool, input: asked.json, words: asked.words });
    for (const [marker, held] of this.model.held)
      if (asked.words.includes(marker)) await held.promise;
    const events: Json[] = [
      {
        type: "message_start",
        message: {
          id: `msg_${randomUUID()}`,
          type: "message",
          role: "assistant",
          model: input.model,
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 10, output_tokens: 5 },
        },
      },
      {
        type: "content_block_start",
        index: 0,
        content_block: {
          type: "tool_use",
          id: `toolu_${randomUUID()}`,
          name: tool.name,
          input: {},
        },
      },
      {
        type: "content_block_delta",
        index: 0,
        delta: { type: "input_json_delta", partial_json: asked.json },
      },
      { type: "content_block_stop", index: 0 },
      {
        type: "message_delta",
        delta: { stop_reason: "tool_use", stop_sequence: null },
        usage: { output_tokens: 5 },
      },
      { type: "message_stop" },
    ];
    return new Response(
      events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "content-type": "text/event-stream" } }
    );
  }
}

/** An HTTP route of one host to the listener or to Dispatch, which can keep a request back. */
export class PiHttpGate {
  readonly url: string;
  readonly calls: Json[] = [];
  private held?: {
    path: string | RegExp;
    released: ReturnType<typeof Promise.withResolvers<void>>;
    keepsAnswer: boolean;
    isDropped?: boolean;
  };
  constructor(
    readonly target: string,
    readonly evidence: string
  ) {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.pass(request),
    });
    server.unref();
    this.url = `http://127.0.0.1:${server.port}`;
  }
  hold(path: string | RegExp): void {
    this.held = { path, released: Promise.withResolvers<void>(), keepsAnswer: false };
  }
  /** Lets each request to `path` through, and keeps its answer back until `release`. */
  holdAnswer(path: string | RegExp): void {
    this.held = { path, released: Promise.withResolvers<void>(), keepsAnswer: true };
  }
  release(): void {
    this.held?.released.resolve();
    this.held = undefined;
  }
  /** Ends each request that is held, and gives none of them to the target: the process that sent it is dead. */
  drop(): void {
    if (this.held !== undefined) this.held.isDropped = true;
    this.release();
  }
  private async pass(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    const call: Json = { at: Date.now(), method: request.method, path: pathname };
    this.calls.push(call);
    const body = request.method === "GET" ? undefined : await request.text();
    const held = this.held;
    const { path, released, keepsAnswer } = held ?? {};
    const isHeld = typeof path === "string" ? pathname.startsWith(path) : path?.test(pathname) === true;
    if (pathname === "/v1/roles/set" && body !== undefined) call.role = (JSON.parse(body) as Json).role;
    if (pathname === "/v1/interests/unsubscribe" && body !== undefined) call.topics = (JSON.parse(body) as Json).topics;
    if (isHeld && keepsAnswer !== true) {
      call.held = true;
      await released?.promise;
    }
    if (request.signal.aborted || (call.held === true && held?.isDropped === true)) {
      call.abandoned = true;
      record(this.evidence, call);
      return new Response(null, { status: 499 });
    }
    const headers = new Headers(request.headers);
    for (const name of ["host", "content-length"]) headers.delete(name);
    headers.set("accept-encoding", "identity");
    const answer = await fetch(`${this.target}${pathname}${search}`, {
      method: request.method,
      headers,
      body,
    });
    call.status = answer.status;
    call.answeredAt = Date.now();
    if (isHeld && keepsAnswer === true) {
      call.answerHeld = true;
      request.signal.addEventListener("abort", () => (call.abortedAt = Date.now()), { once: true });
      await released?.promise;
    }
    record(this.evidence, call);
    const given = new Headers(answer.headers);
    for (const name of ["content-length", "transfer-encoding"]) given.delete(name);
    return new Response(answer.status === 204 ? null : await answer.arrayBuffer(), {
      status: answer.status,
      headers: given,
    });
  }
}
