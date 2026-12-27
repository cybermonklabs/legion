import { randomUUID } from "node:crypto";
import type { Model } from "./host-records-model";
import { type Json, record, text } from "./host-records-runtime";

const words = /HOST-RECORDS-(?:[A-Za-z0-9]+-)+?[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/g;

/**
 * Stands before the scripted model for Oh My Pi. It notes each message the provider is sent before the
 * session's store holds it, makes the Envoy tool calls a prompt names, and counts the runs of shell commands.
 * Such a message is a fault only under a release that `savesFirst`: an earlier one saves a line beside the request.
 */
export class PiModelDoor {
  readonly url: string;
  readonly unsaved: Json[] = [];
  private readonly runs: string[] = [];
  private readonly saved = new Set<string>();
  constructor(
    readonly model: Model,
    readonly evidence: string,
    hostname: string,
    advertise: string,
    readonly isSaved: (marker: string) => Promise<boolean>,
    readonly savesFirst: () => boolean
  ) {
    const server = Bun.serve({
      hostname,
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.answer(request),
    });
    server.unref();
    this.url = `http://${advertise}:${server.port}`;
  }
  /** A person's `!` command whose every run reaches this door. */
  command(mark: string, then = ""): string {
    return `!curl -fsS ${this.url}/shell/${mark}${then}`;
  }
  ran(mark: string): number {
    return this.runs.filter((run) => run === mark).length;
  }
  requests(marker: string): Json[] {
    return this.model.requests.filter((request) =>
      JSON.stringify(request.input.messages).includes(marker)
    );
  }
  private async answer(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    const shell = /^\/shell\/([0-9a-f-]{36})$/.exec(pathname);
    if (shell) {
      this.runs.push(shell[1]!);
      record(this.evidence, { kind: "shell-run", at: Date.now(), mark: shell[1] });
      await this.model.held.get(shell[1]!)?.promise;
      return new Response("HOST-RECORDS-SHELL-RAN\n");
    }
    if (request.method !== "POST") return new Response("Not a Messages request", { status: 404 });
    const body = await request.text();
    if (pathname.endsWith("/messages")) {
      const input = JSON.parse(body) as Json;
      const sent = new Set(
        JSON.stringify(input.messages)
          .replace(/<btw>.*?<\/btw>/gs, "")
          .match(words) ?? []
      );
      await Promise.all(
        [...sent]
          .filter((marker) => !this.saved.has(marker))
          .map(async (marker) => {
            const at = Date.now();
            if (await this.isSaved(marker)) {
              this.saved.add(marker);
              return;
            }
            const promised = this.savesFirst();
            if (promised) this.unsaved.push({ at, marker });
            record(this.evidence, { kind: "sent-before-saved", at, marker, promised });
          })
      );
      const called = await this.toolCall(input);
      if (called) return called;
    }
    return fetch(`${this.model.url}${pathname}${search}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body,
      signal: request.signal,
    });
  }
  private async toolCall(input: Json): Promise<Response | undefined> {
    const last = [...(input.messages ?? [])]
      .reverse()
      .find((message: Json) => message.role === "user");
    const prompt = text(last?.content);
    const asked = /HOST-RECORDS-TOOL:(\w+):(\{.*\})/.exec(prompt);
    if (
      !asked ||
      (Array.isArray(last?.content) &&
        last.content.some((part: Json) => part.type === "tool_result"))
    )
      return undefined;
    const tool = (input.tools ?? []).find((item: Json) => item.name === asked[1]);
    record(this.evidence, {
      kind: "tool-call",
      at: Date.now(),
      tool: asked[1],
      offered: tool !== undefined,
      input: asked[2],
    });
    if (!tool) return undefined;
    for (const [marker, held] of this.model.held) if (prompt.includes(marker)) await held.promise;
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
        delta: { type: "input_json_delta", partial_json: asked[2] },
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

/** Passes one session's calls to the real listener, and can hold those under one path until it is told to go on. */
export class PiListenerGate {
  readonly url: string;
  readonly calls: Json[] = [];
  private held?: { path: string; released: ReturnType<typeof Promise.withResolvers<void>> };
  constructor(
    readonly listener: string,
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
  hold(path: string): void {
    this.held = { path, released: Promise.withResolvers<void>() };
  }
  release(): void {
    this.held?.released.resolve();
    this.held = undefined;
  }
  private async pass(request: Request): Promise<Response> {
    const { pathname, search } = new URL(request.url);
    const call: Json = { at: Date.now(), method: request.method, path: pathname };
    this.calls.push(call);
    const body = request.method === "GET" ? undefined : await request.text();
    if (this.held && pathname.startsWith(this.held.path)) {
      call.held = true;
      await this.held.released.promise;
    }
    if (request.signal.aborted) {
      call.abandoned = true;
      record(this.evidence, call);
      return new Response(null, { status: 499 });
    }
    const headers = new Headers(request.headers);
    for (const name of ["host", "content-length"]) headers.delete(name);
    headers.set("accept-encoding", "identity");
    const answer = await fetch(`${this.listener}${pathname}${search}`, {
      method: request.method,
      headers,
      body,
    });
    call.status = answer.status;
    call.answeredAt = Date.now();
    record(this.evidence, call);
    const given = new Headers(answer.headers);
    for (const name of ["content-length", "transfer-encoding"]) given.delete(name);
    return new Response(answer.status === 204 ? null : await answer.arrayBuffer(), {
      status: answer.status,
      headers: given,
    });
  }
}
