import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { readStandinBody } from "@legion/test-fixtures/standin-body";
import {
  type Block,
  messageStream,
  ownMessages,
} from "../../../packages/pi-shared/test/omp-harness";

export interface Call {
  readonly tool: string;
  readonly args: Readonly<Record<string, unknown>>;
}

type Body = Readonly<Record<string, unknown>>;

interface ToolUse {
  readonly name: string;
  readonly input: Readonly<Record<string, unknown>>;
}

type Step = { readonly text: string } | ToolUse;

interface Wire {
  newest(body: Body): string[];
  use(body: Body, call: Call): ToolUse | undefined;
  readonly wait: ToolUse;
  callID(turn: string): string;
  result(body: Body, callID: string): string | undefined;
  answer(body: Body, step: Step, turn: string): Response;
}

function list(value: unknown): readonly Body[] {
  return Array.isArray(value) ? value : [];
}

function texts(content: unknown): string[] {
  if (typeof content === "string") return [content];
  return list(content).flatMap((block) => (typeof block.text === "string" ? [block.text] : []));
}

function newestUserTexts(messages: unknown): string[] {
  const newest = list(messages).at(-1);
  return newest?.role === "user" ? texts(newest.content) : [];
}

const messagesWire: Wire = {
  newest: (body) => newestUserTexts(ownMessages(body)),
  use(body, { tool, args }) {
    const names = list(body.tools).map(({ name }) => String(name));
    const listed = names.find((name) => name === tool || name.endsWith(`__${tool}`));
    if (listed !== undefined) return { name: listed, input: args };
    if (!names.includes("write")) return undefined;
    return { name: "write", input: { path: `xd://${tool}`, content: JSON.stringify(args) } };
  },
  wait: { name: "Bash", input: { command: "sleep 0.2", description: "Wait for the tools" } },
  callID: (turn) => `toolu_${turn}_0`,
  result(body, callID) {
    const found = list(body.messages)
      .flatMap(({ content }) => list(content))
      .find((block) => block.type === "tool_result" && block.tool_use_id === callID);
    return found === undefined ? undefined : texts(found.content).join("\n");
  },
  answer(body, step, turn) {
    const block: Block = "text" in step ? { type: "text", ...step } : { type: "tool_use", ...step };
    if (body.stream === true) {
      return new Response(messageStream([block], turn), {
        headers: { "content-type": "text/event-stream" },
      });
    }
    return Response.json({
      id: turn,
      type: "message",
      role: "assistant",
      model: body.model,
      content: [block.type === "text" ? block : { ...block, id: this.callID(turn) }],
      stop_reason: block.type === "text" ? "end_turn" : "tool_use",
      stop_sequence: null,
      usage: { input_tokens: 5, output_tokens: 1 },
    });
  },
};

const ENVOY_NAMESPACE = "mcp__envoy";

const responsesWire: Wire = {
  newest: (body) => newestUserTexts(body.input),
  use(body, { tool, args }) {
    const envoy = list(body.tools).find(({ name }) => name === ENVOY_NAMESPACE);
    const listed = list(envoy?.tools).some(({ name }) => name === tool);
    return listed ? { name: tool, input: args } : undefined;
  },
  wait: { name: "exec_command", input: { cmd: "sleep 0.2" } },
  callID: (turn) => `call_${turn}`,
  result(body, callID) {
    const found = list(body.input).find(
      (item) => item.type === "function_call_output" && item.call_id === callID
    );
    return found === undefined ? undefined : JSON.stringify(found.output);
  },
  answer(_body, step, turn) {
    const item =
      "text" in step
        ? {
            content: [{ annotations: [], text: step.text, type: "output_text" }],
            id: `msg_${turn}`,
            role: "assistant",
            status: "completed",
            type: "message",
          }
        : {
            arguments: JSON.stringify(step.input),
            call_id: this.callID(turn),
            id: `fc_${turn}`,
            name: step.name,
            ...(step === this.wait ? {} : { namespace: ENVOY_NAMESPACE }),
            type: "function_call",
          };
    const events = [
      { response: { id: turn }, type: "response.created" },
      { item, type: "response.output_item.done" },
      {
        response: {
          id: turn,
          usage: {
            input_tokens: 1,
            input_tokens_details: { cached_tokens: 0 },
            output_tokens: 1,
            output_tokens_details: { reasoning_tokens: 0 },
            total_tokens: 2,
          },
        },
        type: "response.completed",
      },
    ];
    return new Response(
      events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
      { headers: { "content-type": "text/event-stream" } }
    );
  },
};

const NOT_READY = "Envoy is not ready";
const NOT_READY_MS = 200;

export class Model {
  readonly sideQuestions: string[] = [];
  readonly results: string[] = [];
  ready = false;
  turns = 0;
  #calls: Call[] = [];
  #sent: string | undefined;
  readonly #bodies: string[] = [];
  readonly #server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    idleTimeout: 0,
    fetch: (request) => this.#serve(request),
  });

  get base(): string {
    return this.#server.url.origin;
  }

  begin(calls: readonly Call[]): void {
    this.#calls = [...calls];
    this.#sent = undefined;
    this.results.length = 0;
    this.ready = false;
  }

  refuse(body: string): void {
    this.#bodies.push(body);
  }

  async close(): Promise<void> {
    await this.#server.stop(true);
  }

  async #serve(request: Request): Promise<Response> {
    const { pathname } = new URL(request.url);
    const wire = pathname.endsWith("/messages")
      ? messagesWire
      : pathname.endsWith("/responses")
        ? responsesWire
        : undefined;
    if (wire === undefined) {
      return pathname.startsWith("/anthropic/")
        ? Response.json({ data: [] })
        : new Response("not found", { status: 404 });
    }
    const { body, refusal } = await readStandinBody(request);
    if (refusal !== undefined) return refusal;
    const asked = wire.newest(body).find((text) => this.#isSideQuestion(text));
    if (asked !== undefined) {
      this.sideQuestions.push(asked);
      const message = "the stand-in model answers a side question with an error";
      return Response.json(
        { type: "error", error: { type: "invalid_request_error", message } },
        { status: 400 }
      );
    }
    this.turns += 1;
    const turn = `turn_${this.turns}`;
    return wire.answer(body, await this.#next(wire, body, turn), turn);
  }

  #isSideQuestion(text: string): boolean {
    return this.#bodies.some(
      (body) => text.trim() === body || (text.includes("<btw>") && text.includes(body))
    );
  }

  async #next(wire: Wire, body: Body, turn: string): Promise<Step> {
    if (list(body.tools).length === 0) return { text: "Noted." };
    if (this.#sent !== undefined) {
      const result = wire.result(body, this.#sent);
      if (result === undefined) return { text: "Noted." };
      if (result.includes(NOT_READY)) {
        await Bun.sleep(NOT_READY_MS);
      } else {
        this.results.push(result);
        this.#calls.shift();
      }
      this.#sent = undefined;
    }
    const call = this.#calls[0];
    if (call === undefined) {
      this.ready = true;
      return { text: "Ready." };
    }
    const use = wire.use(body, call);
    if (use === undefined) return wire.wait;
    this.#sent = wire.callID(turn);
    return use;
  }
}
