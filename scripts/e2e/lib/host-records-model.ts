import { randomUUID } from "node:crypto";
import { dirname, join } from "node:path";
import { envoyCall } from "./host-records-envoy-call";
import { type Json, record, text } from "./host-records-runtime";

/** Words of the request in which Claude Code asks for the summary that a compaction puts in place of the conversation. */
/** The task of an agent that the model starts in the background. */
export const IN_THE_BACKGROUND = "HOST-RECORDS-IN-THE-BACKGROUND-";
export const COMPACTING = "create a detailed summary";
const WINDOW_TOKENS = 180_000;
const MARKED = /HOST-RECORDS-[a-z0-9-]*?[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}/g;

export class Model {
  /** A prompt that names one of these gets an answer whose usage fills the context window. */
  readonly fillsTheWindow = new Set<string>();
  /** Whether the summary of a compaction names each marked text that the conversation held, as a real one would. */
  namesInItsSummary = false;
  /** A prompt that names one of these is refused as longer than the context window. A compaction of it is not. */
  readonly overflows = new Set<string>();
  /** A tool result that names one of these makes one request longer than the context window. */
  readonly overflowsAtResults = new Set<string>();
  /** The size that a request longer than the context window is told. Claude Code drops as much as is over the limit of 200,000. */
  overflowTokens = 210_000;
  /** A request that names a key gets one more shell call, with this mark, whatever its last message is. */
  readonly callsAgain = new Map<string, string>();
  /** When a shell command of this stand-in was cut off, by its mark. */
  readonly cutShells = new Map<string, number>();
  /** Whether a request for the summary of a compaction is refused, while every other request is answered. */
  refusesCompactions: boolean | number = false;
  /** The status that each request gets in place of an answer, as from an overloaded provider. */
  refusal: number | undefined;
  /** Texts whose lines another plugin of the session refuses, and texts whose prompts it keeps. */
  readonly refusesLines = new Set<string>();
  /** Texts of which that plugin refuses the first line alone. */
  readonly refusesOnce = new Set<string>();
  readonly keepsPrompts = new Set<string>();
  readonly keepsLines = new Set<string>();
  /** The places of a turn at which that plugin keeps each turn: `its-start` and `its-first-step`. */
  readonly keepsTurns = new Set<string>();
  /** That plugin asks at each turn's end what stands below each of the last lines. */
  looksAtTurnEnds = false;
  /** The second plugin throws in this many steps of the agent. */
  failsSteps: { readonly name: string; readonly times: number } | null = null;
  /** What that plugin has told of the lines and prompts that passed it. */
  readonly toldByThePlugin: Json[] = [];
  private knownByThePlugin?: string;
  readonly requests: Json[] = [];
  readonly held = new Map<string, ReturnType<typeof Promise.withResolvers<void>>>();
  private readonly silent = new Set<string>();
  private readonly working = new Set<string>();
  private readonly worked = new Set<string>();
  readonly server;
  readonly url: string;
  private summarized = false;
  private readonly runs: string[] = [];
  private readonly questions: string[] = [];
  constructor(
    readonly evidence: string,
    hostname = "127.0.0.1"
  ) {
    this.server = Bun.serve({
      hostname,
      port: 0,
      idleTimeout: 0,
      fetch: async (request) => {
        const { pathname } = new URL(request.url);
        const shell = /^\/shell\/([0-9a-f-]{36})$/.exec(pathname)?.[1];
        if (shell !== undefined) {
          this.runs.push(shell);
          record(evidence, { kind: "shell-run", at: Date.now(), mark: shell });
          request.signal.addEventListener("abort", () => this.cutShells.set(shell, Date.now()));
          await this.held.get(shell)?.promise;
          return new Response(`HOST-RECORDS-SHELL-RAN ${shell}\n`);
        }
        if (pathname === "/second-plugin") {
          const { known, said } = (await request.json()) as Json;
          if (known !== "") this.knownByThePlugin = known;
          for (const each of said as Json[]) {
            const told = { at: Date.now(), ...each };
            this.toldByThePlugin.push(told);
            record(evidence, { ...told, kind: `second-plugin-${each.kind}` });
          }
          return new Response(this.wordForThePlugin());
        }
        if (request.method !== "POST" || !pathname.endsWith("/messages"))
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
          const seen: Json = { at, input };
          request.signal.addEventListener("abort", () => {
            seen.abortedAt = Date.now();
          });
          this.requests.push(seen);
          record(evidence, seen);
        }
        if (this.refusal !== undefined) {
          const type = this.refusal === 529 ? "overloaded_error" : "invalid_request_error";
          return Response.json(
            { type: "error", error: { type, message: "The stand-in refuses this request" } },
            { status: this.refusal }
          );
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
        const asked = text(prompt?.content);
        if (this.refusesCompactions && words.includes(COMPACTING)) {
          if (typeof this.refusesCompactions === "number") this.refusesCompactions -= 1;
          return Response.json(
            {
              type: "error",
              error: { type: "invalid_request_error", message: "The stand-in refuses to summarize" },
            },
            { status: 400 }
          );
        }
        const lastRaw = JSON.stringify(last?.content ?? "");
        const tooLong = [...this.overflowsAtResults].find((each) => lastRaw.includes(each));
        if (tooLong !== undefined) this.overflowsAtResults.delete(tooLong);
        if (
          !words.includes(COMPACTING) &&
          (tooLong !== undefined || [...this.overflows].some((each) => words.includes(each)))
        )
          return Response.json(
            {
              type: "error",
              error: {
                type: "invalid_request_error",
                message: `prompt is too long: ${this.overflowTokens} tokens > 200000 maximum`,
              },
            },
            { status: 400 }
          );
        const [marker = "", hold] =
          [...this.held].find(([each]) =>
            this.shells.has(each)
              ? false
              : this.working.has(each)
                ? isToolResult(last) && asked.includes(each)
                : words.includes(each)
          ) ?? [];
        const isSilent = this.silent.has(marker);
        if (this.working.has(marker)) this.worked.add(marker);
        const tools: Json[] = input.tools ?? [];
        const setup = /HOST-RECORDS-(FOLLOW|UNFOLLOW|ROLE|TELL):(\S+)/.exec(asked);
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
        const [again, markAgain] =
          [...this.callsAgain].find(
            ([each]) => (input.tools ?? []).length > 0 && lastRaw.includes(each)
          ) ?? [];
        if (again !== undefined) this.callsAgain.delete(again);
        const shellCall =
          markAgain ??
          (result ? undefined : /HOST-RECORDS-SHELL:([0-9a-f-]{36})/.exec(asked)?.[1]);
        const [, besideOne, besideTwo] = (result ? null : /HOST-RECORDS-SHELLS:([0-9a-f-]{36}):([0-9a-f-]{36})/.exec(asked)) ?? [];
        const besideTool = besideOne === undefined ? undefined : tools.find((item: Json) => item.name === "Bash");
        const beside: Json[] =
          besideTool === undefined
            ? []
            : [besideOne!, besideTwo!].map((mark) => ({
                type: "tool_use",
                id: `toolu_${randomUUID()}`,
                name: besideTool.name,
                input: { command: this.reads(mark), description: "One of two calls that run side by side", timeout: 600_000 },
              }));
        const shellTool =
          shellCall === undefined ? undefined : tools.find((item: Json) => item.name === "Bash");
        const background = result ? undefined : /HOST-RECORDS-AGENT:([0-9a-f-]{36})/.exec(asked)?.[1];
        const agentTool =
          background === undefined ? undefined : tools.find((item: Json) => item.name === "Agent");
        const tool = agentTool ?? shellTool ?? topicTool ?? searchTool;
        const side = /(?:^|\n)HOST-RECORDS-SIDE:([0-9a-f-]{36})\s*(?:<\/btw>\s*)?$/.exec(
          words
        )?.[1];
        if (side !== undefined) this.questions.push(side);
        const named =
          this.namesInItsSummary && words.includes(COMPACTING)
            ? new Set(JSON.stringify(messages).match(MARKED) ?? [])
            : [];
        const reply =
          side === undefined
            ? ["HOST-RECORDS-MODEL-ACK", ...named].join(" ")
            : `HOST-RECORDS-SIDE-ANSWER-${side}`;
        const toolId = `toolu_${randomUUID()}`;
        const toolInput = agentTool
          ? {
              description: "Works in the background",
              prompt: `${IN_THE_BACKGROUND}${background}`,
              subagent_type: "general-purpose",
            }
          : shellTool
          ? {
              command: this.command(shellCall!),
              description: "The call that runs",
              timeout: 600_000,
            }
          : topicTool
            ? args
            : { query: `select:mcp__legion__${wanted}`, max_results: 5 };
        const blocks: Json[] =
          beside.length > 0
            ? beside
            : [tool ? { type: "tool_use", id: toolId, name: tool.name, input: toolInput } : { type: "text", text: reply }];
        const callsATool = blocks[0]!.type === "tool_use";
        const message = {
          id: `msg_${randomUUID()}`,
          type: "message",
          role: "assistant",
          model: input.model,
          stop_sequence: null,
          usage: {
            input_tokens: [...this.fillsTheWindow].some((each) => words.includes(each))
              ? WINDOW_TOKENS
              : 10,
            output_tokens: 5,
          },
        };
        if (input.stream !== true) {
          if (hold) await hold.promise;
          return Response.json({
            ...message,
            content: blocks,
            stop_reason: callsATool ? "tool_use" : "end_turn",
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
              if (hold && isSilent) await hold.promise;
              emit({
                type: "message_start",
                message: { ...message, content: [], stop_reason: null },
              });
              for (const [index, block] of blocks.entries()) {
                emit({
                  type: "content_block_start",
                  index,
                  content_block: callsATool ? { ...block, input: {} } : { type: "text", text: "" },
                });
                emit({
                  type: "content_block_delta",
                  index,
                  delta: callsATool
                    ? { type: "input_json_delta", partial_json: JSON.stringify(block.input) }
                    : { type: "text_delta", text: reply },
                });
                if (hold && index === 0) await hold.promise;
                emit({ type: "content_block_stop", index });
              }
              emit({
                type: "message_delta",
                delta: { stop_reason: callsATool ? "tool_use" : "end_turn", stop_sequence: null },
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
    this.url = `http://${hostname}:${this.server.port}`;
  }
  summarize(): () => void {
    this.summarized = true;
    return () => {
      this.summarized = false;
    };
  }
  /** A shell command that leaves `mark` here once for each run, and ends only when `mark` is not held. */
  command(mark: string): string {
    return `curl -fsS ${this.url}/shell/${mark}`;
  }
  private readonly writers = new Map<string, { kill(): void }>();
  private pipeOf(mark: string): string {
    return join(dirname(this.evidence), `reads-${mark}.pipe`);
  }
  /** A shell command that only reads, so Claude Code runs two of them side by side. It leaves `mark` here, and ends only when `mark` is not held. */
  private reads(mark: string): string {
    const pipe = this.pipeOf(mark);
    if (!this.writers.has(mark)) {
      const made = Bun.spawnSync(["mkfifo", "-m", "600", pipe]);
      if (made.exitCode !== 0) throw new Error(`No pipe at ${pipe}: ${made.stderr.toString()}`);
      const writer = Bun.spawn(["/bin/sh", "-c", 'exec 3>"$0"; echo opened; read -r line; printf "%s\\n" "$line" >&3', pipe], { stdin: "pipe", stdout: "pipe", stderr: "ignore" });
      this.writers.set(mark, writer);
      void (async () => {
        const first = await writer.stdout.getReader().read();
        if (first.done) return;
        this.runs.push(mark);
        record(this.evidence, { kind: "shell-run", at: Date.now(), mark });
        await this.held.get(mark)?.promise;
        writer.stdin.write(`HOST-RECORDS-SHELL-RAN ${mark}\n`);
        await writer.stdin.end();
      })();
    }
    return `cat ${pipe}`;
  }
  private wordForThePlugin(): string {
    return JSON.stringify({
      refusesOnce: [...this.refusesOnce],
      refusesLines: [...this.refusesLines],
      keepsPrompts: [...this.keepsPrompts],
      keepsLines: [...this.keepsLines],
      keepsTurns: [...this.keepsTurns],
      looksAtTurnEnds: this.looksAtTurnEnds,
      failsSteps: this.failsSteps,
    });
  }
  /** Whether the other plugin runs, and acts on what it refuses and keeps now. */
  isPluginReady(): boolean {
    return this.knownByThePlugin === this.wordForThePlugin();
  }
  ran(mark: string): number {
    return this.runs.filter((run) => run === mark).length;
  }
  /** How often the side question `HOST-RECORDS-SIDE:<mark>` was put to this model. */
  asked(mark: string): number {
    return this.questions.filter((question) => question === mark).length;
  }
  /** Keeps the shell command of `marker` from its end, and holds no request of the model that names it. */
  holdShell(marker: string): void {
    this.shells.add(marker);
    this.hold(marker);
  }
  private readonly shells = new Set<string>();
  hold(marker: string): void {
    this.held.set(marker, Promise.withResolvers<void>());
  }
  /** Holds a matching response before its first event, so that the turn has no answer at all until `release`. */
  holdSilently(marker: string): void {
    this.silent.add(marker);
    this.hold(marker);
  }
  /** Holds a turn whose prompt names `marker` once the model has called a tool in it. */
  holdAfterWork(marker: string): void {
    this.working.add(marker);
    this.hold(marker);
  }
  hasWorked(marker: string): boolean {
    return this.worked.has(marker);
  }
  release(marker: string): void {
    this.held.get(marker)?.resolve();
    this.held.delete(marker);
    this.silent.delete(marker);
    this.working.delete(marker);
  }
  stop(): void {
    for (const marker of this.held.keys()) this.release(marker);
    for (const writer of this.writers.values()) writer.kill();
    void this.server.stop(true);
  }
}
