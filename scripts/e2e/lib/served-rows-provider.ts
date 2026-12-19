// The Anthropic Messages stand-in every served session calls as its ANTHROPIC_BASE_URL. It answers
// each request from the plan a row set for a token in the request's newest user text, and records
// each request on arrival and the moment its answer's bytes enter the response stream (the
// provider's handoff, where the display clock starts). It reads no key and keeps no message text
// beyond the newest user text's first 600 characters.
import { appendFileSync } from "node:fs";
import { field, TOKEN } from "./served-rows-stack";

const MODEL = "claude-sonnet-4-5";

/** What the stand-in answers to the first conversation request that carries a token. */
export type Plan =
  // A text answer, at once: `text`, or "OK <token>".
  | { kind: "text"; text?: string }
  // Nothing until the row releases the token, then the plan `after` (a text answer by default).
  | { kind: "hold"; after?: Plan }
  // A tool call: Bash running `command`, with `description`; the request that carries its result
  // gets `next` where given, else "OK <token>". A `next` that is a tool call or a subagent with a
  // `next` of its own goes on so, one result at a time; a `next` that holds is held under the
  // turn's token, which releases it.
  | { kind: "tool"; command: string; background?: boolean; description?: string; next?: Plan }
  // A subagent: Claude Code's Agent tool (Task where the request names no Agent tool), its child
  // given `prompt`, whose own request is answered from the plan of a token the prompt carries;
  // the request that carries the subagent's result gets `next` where given, else "OK <token>".
  | { kind: "agent"; prompt: string; next?: Plan }
  // A text answer of `bytes` bytes, in deltas of 64 KiB.
  | { kind: "large"; bytes: number }
  // A text answer whose first bytes go at once and whose end waits until the row releases the
  // token, so the model's answer has started and its step has not ended. With `blockEnded` the
  // wait comes once the answer's only content block has ended: Claude Code 2.1.310 and 2.1.311
  // show the answer's first assistant line, and with it the Send's echo, only then.
  | { kind: "stall"; blockEnded?: boolean };

export interface ProviderRequest {
  seq: number;
  at: number;
  path: string;
  stream: boolean;
  // A conversation request carries Claude Code's tools; a side request (a title, a summary) none.
  main: boolean;
  lastUser: string;
  tokens: string[];
  // Every token any user message of the request carries, with how often.
  context: Record<string, number>;
  toolResult: boolean;
  // The newest user message is Claude Code's own notice of a background task it ran
  // (`<task-notification>`): the request of the turn Claude Code starts by itself for that task.
  taskNotice: boolean;
  plan?: Plan["kind"];
  answeredAt?: number;
  endedAt?: number;
  // The answer's body as the stand-in sent it: its length and sha256.
  bodyBytes?: number;
  bodySha256?: string;
  // The answer's text, where it is one, as the stand-in sent it: its length in bytes and its
  // sha256, apart from the envelope, whose message id counts the run's requests.
  textBytes?: number;
  textSha256?: string;
}

function textsOf(content: unknown): string[] {
  if (typeof content === "string") return [content];
  if (!Array.isArray(content)) return [];
  return content.flatMap((block) => {
    if (field(block, "type") === "text") return [String(field(block, "text") ?? "")];
    if (field(block, "type") === "tool_result") return textsOf(field(block, "content"));
    return [];
  });
}

function sseEvent(type: string, value: object): string {
  return `event: ${type}\ndata: ${JSON.stringify({ type, ...value })}\n\n`;
}

export class Provider {
  readonly requests: ProviderRequest[] = [];
  private readonly plans = new Map<string, Plan>();
  private readonly used = new Set<string>();
  // The plan of the answer to a tool call's result, by the tool call's token, until it is used.
  private readonly nexts = new Map<string, Plan>();
  private readonly holds = new Map<string, { promise: Promise<void>; resolve: () => void }>();
  private readonly held = new Set<string>();
  private server: Bun.Server<undefined> | undefined;
  private seq = 0;

  constructor(private readonly log: string) {}

  get url(): string {
    if (!this.server) throw new Error("the Messages stand-in is not serving");
    return `http://127.0.0.1:${this.server.port}`;
  }

  start(): void {
    this.server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      idleTimeout: 0,
      fetch: (request) => this.answer(request),
    });
  }

  stop(): void {
    for (const hold of this.holds.values()) hold.resolve();
    this.server?.stop(true);
  }

  /** Sets what the first conversation request carrying `token` in its newest user text gets. */
  plan(token: string, plan: Plan): void {
    this.plans.set(token, plan);
  }

  /** Lets a held answer go on to its plan's `after`. */
  release(token: string): void {
    this.holds.get(token)?.resolve();
  }

  /** Whether the stand-in holds the answer to a request carrying `token` now. */
  holding(token: string): boolean {
    return this.held.has(token);
  }

  /** The conversation requests whose newest user text carries `token`. */
  carrying(token: string): ProviderRequest[] {
    return this.requests.filter((request) => request.main && request.tokens.includes(token));
  }

  /** The conversation requests any of whose user messages carries `token`. */
  reaching(token: string): ProviderRequest[] {
    return this.requests.filter((request) => request.main && (request.context[token] ?? 0) > 0);
  }

  /** The conversation requests of the turns Claude Code started by itself for a background task
   *  that finished. */
  taskNotices(): ProviderRequest[] {
    return this.requests.filter((request) => request.main && request.taskNotice);
  }

  private write(event: object): void {
    appendFileSync(this.log, `${JSON.stringify({ at: Date.now(), ...event })}\n`);
  }

  private async answer(request: Request): Promise<Response> {
    const url = new URL(request.url);
    if (request.method === "HEAD") return new Response(null, { status: 200 });
    if (request.method === "GET")
      return Response.json({
        data: [
          { id: MODEL, type: "model", display_name: MODEL, created_at: "2025-09-29T00:00:00Z" },
        ],
        has_more: false,
        first_id: MODEL,
        last_id: MODEL,
      });
    let body: unknown = {};
    try {
      body = await request.json();
    } catch {
      body = {};
    }
    if (url.pathname.endsWith("/count_tokens")) return Response.json({ input_tokens: 10 });
    if (!url.pathname.endsWith("/messages")) {
      this.write({ kind: "unknown", method: request.method, path: url.pathname });
      return new Response("not found", { status: 404 });
    }
    const listed = field(body, "messages");
    const messages: unknown[] = Array.isArray(listed) ? listed : [];
    const users = messages.filter((message) => field(message, "role") === "user");
    const last = users.at(-1);
    const lastContent = field(last, "content");
    const lastUser = textsOf(lastContent).join("\n");
    const toolResult =
      Array.isArray(lastContent) &&
      lastContent.some((block) => field(block, "type") === "tool_result");
    const context: Record<string, number> = {};
    for (const message of users)
      for (const found of textsOf(field(message, "content")).join("\n").match(TOKEN) ?? [])
        context[found] = (context[found] ?? 0) + 1;
    const tools = field(body, "tools");
    const record: ProviderRequest = {
      seq: ++this.seq,
      at: Date.now(),
      path: url.pathname,
      stream: field(body, "stream") === true,
      main: Array.isArray(tools) && tools.length > 0,
      lastUser: lastUser.slice(0, 600),
      tokens: [...new Set(lastUser.match(TOKEN) ?? [])],
      context,
      toolResult,
      taskNotice: lastUser.includes("<task-notification>"),
    };
    this.requests.push(record);
    this.write({ kind: "request", ...record });
    const planned =
      record.main && !toolResult
        ? record.tokens.find((t) => this.plans.has(t) && !this.used.has(t))
        : undefined;
    let plan: Plan = { kind: "text" };
    if (planned !== undefined) {
      this.used.add(planned);
      plan = this.plans.get(planned) as Plan;
      if ((plan.kind === "tool" || plan.kind === "agent") && plan.next)
        this.nexts.set(planned, plan.next);
    }
    const next =
      record.main && toolResult
        ? [...this.nexts.keys()].find((t) => (record.context[t] ?? 0) > 0)
        : undefined;
    if (next !== undefined) {
      plan = this.nexts.get(next) as Plan;
      this.nexts.delete(next);
      if ((plan.kind === "tool" || plan.kind === "agent") && plan.next)
        this.nexts.set(next, plan.next);
    }
    record.plan = plan.kind;
    const holder = planned ?? next;
    if (plan.kind === "hold" && holder !== undefined) {
      const hold = Promise.withResolvers<void>();
      this.holds.set(holder, hold);
      this.held.add(holder);
      this.write({ kind: "held", seq: record.seq, token: holder });
      await hold.promise;
      this.held.delete(holder);
      this.write({ kind: "released", seq: record.seq, token: holder });
      plan = plan.after ?? { kind: "text" };
    }
    // A stalled answer starts at once and finishes when the row releases its token.
    let stalled: Promise<void> | undefined;
    if (plan.kind === "stall" && planned !== undefined) {
      const hold = Promise.withResolvers<void>();
      this.holds.set(planned, hold);
      this.held.add(planned);
      this.write({ kind: "stalled", seq: record.seq, token: planned });
      stalled = hold.promise.then(() => {
        this.held.delete(planned);
        this.write({ kind: "released", seq: record.seq, token: planned });
      });
    }
    const toolNames = Array.isArray(tools) ? tools.map((tool) => String(field(tool, "name"))) : [];
    return this.respond(record, plan, field(body, "model"), toolNames, stalled);
  }

  private respond(
    record: ProviderRequest,
    plan: Plan,
    model: unknown,
    toolNames: string[],
    stalled?: Promise<void>
  ): Response {
    const id = `msg_sr_${record.seq}`;
    // A tool result's request carries no token of its own; its answer names the newest planned
    // token of the conversation, the turn's, so the page draws it under that token.
    const planned = [...this.used].filter((t) => (record.context[t] ?? 0) > 0).slice(-1);
    const named = (record.tokens.length > 0 ? record.tokens : planned).join(" ") || "ok";
    const blocks: { start: object; deltas: object[] }[] = [];
    let stopReason = "end_turn";
    let text: string | undefined;
    if (plan.kind === "tool") {
      stopReason = "tool_use";
      const input = JSON.stringify({
        command: plan.command,
        description: plan.description ?? "served rows tool call",
        ...(plan.background ? { run_in_background: true } : {}),
      });
      blocks.push({
        start: { type: "tool_use", id: `toolu_sr_${record.seq}`, name: "Bash", input: {} },
        deltas: [{ type: "input_json_delta", partial_json: input }],
      });
    } else if (plan.kind === "agent") {
      stopReason = "tool_use";
      const input = JSON.stringify({
        description: "served rows subagent",
        prompt: plan.prompt,
        subagent_type: "general-purpose",
      });
      blocks.push({
        start: {
          type: "tool_use",
          id: `toolu_sr_${record.seq}`,
          name: toolNames.includes("Agent") ? "Agent" : "Task",
          input: {},
        },
        deltas: [{ type: "input_json_delta", partial_json: input }],
      });
    } else {
      text =
        plan.kind === "large"
          ? `OK ${named} ${"x".repeat(Math.max(0, plan.bytes - named.length - 4))}`
          : plan.kind === "text" && plan.text !== undefined
            ? plan.text
            : `OK ${named}`;
      const deltas: object[] = [];
      for (let at = 0; at < text.length; at += 65536)
        deltas.push({ type: "text_delta", text: text.slice(at, at + 65536) });
      blocks.push({ start: { type: "text", text: "" }, deltas });
    }
    // Hashed once the answer's bytes are out, so the hash holds back none of them.
    const recordText = () => {
      if (text === undefined) return;
      record.textBytes = Buffer.byteLength(text);
      record.textSha256 = new Bun.CryptoHasher("sha256").update(text).digest("hex");
    };
    const usage = { input_tokens: 10, output_tokens: 5 };
    if (!record.stream) {
      record.answeredAt = record.endedAt = Date.now();
      this.write({ kind: "answered", seq: record.seq, answeredAt: record.answeredAt });
      const content = blocks.map(({ start, deltas }) =>
        field(start, "type") === "text"
          ? { type: "text", text: deltas.map((delta) => String(field(delta, "text"))).join("") }
          : { ...start, input: JSON.parse(String(field(deltas[0], "partial_json"))) }
      );
      const body = JSON.stringify({
        id,
        type: "message",
        role: "assistant",
        model,
        content,
        stop_reason: stopReason,
        stop_sequence: null,
        usage,
      });
      record.bodyBytes = Buffer.byteLength(body);
      record.bodySha256 = new Bun.CryptoHasher("sha256").update(body).digest("hex");
      recordText();
      return new Response(body, { headers: { "content-type": "application/json" } });
    }
    const blockEnded = plan.kind === "stall" && plan.blockEnded === true;
    const encoder = new TextEncoder();
    const write = this.write.bind(this);
    const hasher = new Bun.CryptoHasher("sha256");
    let bodyBytes = 0;
    const stream = new ReadableStream<Uint8Array>({
      async start(controller) {
        const send = (type: string, value: object) => {
          const bytes = encoder.encode(sseEvent(type, value));
          hasher.update(bytes);
          bodyBytes += bytes.length;
          controller.enqueue(bytes);
        };
        send("message_start", {
          message: {
            id,
            type: "message",
            role: "assistant",
            model,
            content: [],
            stop_reason: null,
            stop_sequence: null,
            usage: { input_tokens: 10, output_tokens: 0 },
          },
        });
        for (const [index, { start, deltas }] of blocks.entries()) {
          send("content_block_start", { index, content_block: start });
          for (const [at, delta] of deltas.entries()) {
            send("content_block_delta", { index, delta });
            if (index === 0 && at === 0) {
              record.answeredAt = Date.now();
              write({ kind: "answered", seq: record.seq, answeredAt: record.answeredAt });
              if (stalled && !blockEnded) await stalled;
            }
          }
          send("content_block_stop", { index });
          if (index === 0 && stalled && blockEnded) await stalled;
        }
        send("message_delta", {
          delta: { stop_reason: stopReason, stop_sequence: null },
          usage: { output_tokens: 5 },
        });
        send("message_stop", {});
        record.endedAt = Date.now();
        record.bodyBytes = bodyBytes;
        record.bodySha256 = hasher.digest("hex");
        write({ kind: "ended", seq: record.seq, endedAt: record.endedAt, bytes: bodyBytes });
        controller.close();
        recordText();
      },
    });
    return new Response(stream, { headers: { "content-type": "text/event-stream" } });
  }
}
