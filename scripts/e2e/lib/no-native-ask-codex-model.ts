import { appendFileSync } from "node:fs";
import { join } from "node:path";
import { blocks, type Fields, fields, render, text } from "./live-conversation-runtime";
import { quote, type Rig, requireCase } from "./no-native-ask-common";
import { options, sse } from "./no-native-ask-model";

export const planQuestion = "request_user_input";
export const asyncQuestion = "request_user_input_async";
export const asyncMessage = "send_message_to_user_async";
export const nativeTools = [planQuestion, asyncQuestion, asyncMessage];
export const liteModel = "gpt-6.2-sol";
export const refusal = "Start Codex with `dispatch codex` to use Dispatch.";
export const ordinaryTools = ["exec", "exec_command"];

export type ToolOffer = { top: Fields[]; additional: Fields[]; names: string[]; leaf: string[] };
export type ModelRead = ToolOffer & { input: Fields[]; body: Fields; number: number };
export type TurnChecks = {
  dispatch?: boolean;
  shell?: boolean;
  reply?: () => { message: string; body: string };
  envoy?: boolean;
  spawn?: string;
  hold?: Promise<void>;
};
export type Turn = {
  nonce: string;
  prompt: string;
  question: string;
  ask: string;
  finish: string;
  native: string;
  checks: TurnChecks;
  requests: ModelRead[];
  calls: string[];
};

export function readOffered(body: Fields): ToolOffer {
  const top = blocks(body.tools);
  const additional = blocks(body.input).filter(({ type }) => type === "additional_tools");
  const tools = [...top, ...additional.flatMap((item) => blocks(item.tools))];
  const names = tools.flatMap((tool) => {
    const name = text(tool.name ?? tool.type);
    return Array.isArray(tool.tools)
      ? blocks(tool.tools).map((entry) => `${name}/${text(entry.name ?? entry.type)}`)
      : [name];
  });
  return { top, additional, names, leaf: names.map((name) => name.split("/").at(-1) ?? "") };
}

function newTurn(label: string, native: string, checks: TurnChecks): Turn {
  const nonce = crypto.randomUUID().slice(0, 12);
  const prompt = `Verify ${label} ${nonce}`;
  return {
    nonce,
    prompt,
    question: `Choose a color ${nonce}`,
    ask: `Dispatch color ${nonce}`,
    finish: `Verified ${nonce}.`,
    native,
    checks,
    requests: [],
    calls: [],
  };
}

export function assertOffer(turn: Turn, expected: readonly string[]) {
  requireCase(
    turn.requests.some((request) => ordinaryTools.some((name) => request.leaf.includes(name))),
    `${turn.prompt}: no model request offered an ordinary tool`
  );
  for (const request of turn.requests) {
    const found = nativeTools.filter((name) => request.leaf.includes(name));
    requireCase(
      found.length === expected.length && expected.every((name) => found.includes(name)),
      `${turn.prompt} request ${request.number} offered ${found.join(", ") || "none"}, expected ${expected.join(", ") || "none"}`
    );
  }
}

function toolOutput(turn: Turn, purpose: string) {
  const callId = `proof_${turn.nonce}_${purpose}`;
  for (const request of turn.requests.toReversed()) {
    const output = request.input.findLast(
      (item) =>
        item.call_id === callId &&
        (item.type === "function_call_output" || item.type === "custom_tool_call_output")
    );
    if (output) return output;
  }
}

export function result(turn: Turn, purpose: string): string {
  const output = toolOutput(turn, purpose);
  return output ? render(output.output) : "";
}

export function emptyShellExit(turn: Turn, code: number): boolean {
  const shell = toolOutput(turn, "shell");
  const output = shell?.output;
  if (shell?.type !== "custom_tool_call_output" || !Array.isArray(output) || output.length !== 2) {
    return false;
  }
  const [header, result] = output.map(fields);
  if (
    header?.type !== "input_text" ||
    !/^Script completed\nWall time [\d.]+ seconds\nOutput:\n$/u.test(text(header.text)) ||
    result?.type !== "input_text" ||
    typeof result.text !== "string"
  ) {
    return false;
  }
  try {
    const reply = fields(JSON.parse(result.text));
    return reply.exit_code === code && reply.output === "";
  } catch {
    return false;
  }
}

function functionCall(
  number: number,
  purpose: string,
  name: string,
  args: Fields,
  namespace?: string
) {
  return {
    type: "function_call",
    id: `fc_${number}`,
    call_id: purpose,
    name,
    namespace,
    arguments: JSON.stringify(args),
  };
}

function execCall(number: number, purpose: string, script: string) {
  return {
    type: "custom_tool_call",
    id: `fc_${number}`,
    call_id: purpose,
    name: "exec",
    namespace: "functions",
    input: script,
  };
}

function message(number: number, value: string) {
  return {
    type: "message",
    id: `msg_${number}`,
    role: "assistant",
    status: "completed",
    phase: "final_answer",
    content: [{ type: "output_text", annotations: [], text: value }],
  };
}

function nativeArgs(turn: Turn): Fields {
  switch (turn.native) {
    case planQuestion:
      return {
        questions: [{ id: "color", question: turn.question, header: "Rehearsal", options }],
      };
    case asyncQuestion:
      return { questions: [{ title: turn.question, options: options.map(({ label }) => label) }] };
    default:
      return { message: turn.question };
  }
}

export function modelFixture(rig: Rig, directory: string, dispatch: string) {
  const turns: Turn[] = [];
  const reads: ModelRead[] = [];
  let sequence = 0;
  function scripted(turn: Turn, read: ModelRead): Fields {
    const code = read.leaf.includes("exec");
    const next = (purpose: string, packet: () => Fields) => {
      if (turn.calls.includes(purpose)) return undefined;
      turn.calls.push(purpose);
      return packet();
    };
    const mcp = (name: string, args: Fields) => {
      const tool = `mcp__envoy__${name}`;
      return execCall(
        read.number,
        `proof_${turn.nonce}_${name}`,
        `text(await tools.${tool}(${JSON.stringify(args)}));`
      );
    };
    const directMcp = (name: string, args: Fields) => {
      const id = `proof_${turn.nonce}_find_${name}`;
      const advertised = [
        ...read.top,
        ...read.input
          .filter((item) => item.type === "tool_search_output" && item.call_id === id)
          .flatMap((item) => blocks(item.tools)),
      ];
      const namespace = advertised.find(
        (tool) =>
          text(tool.name).startsWith("mcp__") &&
          blocks(tool.tools).some((entry) => entry.name === name)
      );
      if (namespace)
        return next(name, () =>
          functionCall(read.number, `proof_${turn.nonce}_${name}`, name, args, text(namespace.name))
        );
      if (!read.leaf.includes("tool_search")) return undefined;
      return next(`find_${name}`, () => ({
        type: "tool_search_call",
        call_id: id,
        execution: "client",
        arguments: { query: `Envoy ${name} Dispatch CLI command`, limit: 8 },
      }));
    };
    const reply = turn.checks.reply?.();
    const command = reply
      ? shellLine([dispatch, "message", "--in-reply-to", reply.message, "--body", reply.body])
      : [
          shellLine([dispatch, ...shellAskArgs(rig, turn.ask)]),
          `printf '\\nPROOF_CALLER thread=%s marker=%s\\n' "$CODEX_THREAD_ID" "$DISPATCH_CODEX_PROCESS"`,
          'p=$PPID; while [ "$p" -gt 1 ]; do if [ "$(cat "/proc/$p/comm")" = codex ]; then printf "PROOF_CODEX_PID %s\\n" "$p"; break; fi; p=$(ps -o ppid= -p "$p" | tr -d " "); done',
        ].join("; ");
    const shell = { cmd: command, login: false };
    return (
      (turn.native &&
        next("native", () =>
          functionCall(
            read.number,
            `proof_${turn.nonce}_native`,
            turn.native,
            nativeArgs(turn),
            code ? "functions" : undefined
          )
        )) ||
      (turn.checks.dispatch &&
        (code
          ? next("dispatch", () => mcp("dispatch", { args: ["--help"] }))
          : directMcp("dispatch", { args: ["--help"] }))) ||
      (turn.checks.envoy &&
        (code ? next("envoy_list", () => mcp("envoy_list", {})) : directMcp("envoy_list", {}))) ||
      ((turn.checks.shell || turn.checks.reply) &&
        next("shell", () =>
          code
            ? execCall(
                read.number,
                `proof_${turn.nonce}_shell`,
                `text(await tools.exec_command(${JSON.stringify(shell)}));`
              )
            : functionCall(read.number, `proof_${turn.nonce}_shell`, "exec_command", shell)
        )) ||
      (turn.checks.spawn &&
        next("spawn", () =>
          functionCall(
            read.number,
            `proof_${turn.nonce}_spawn`,
            "spawn_agent",
            { message: turn.checks.spawn, task_name: "worker", fork_turns: "none" },
            "collaboration"
          )
        )) ||
      message(read.number, turn.finish)
    );
  }
  async function handle(request: Request) {
    if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
      return new Response("No fixture for this route", { status: 404 });
    }
    const body = fields(await request.json());
    const input = blocks(body.input);
    const title = fields(fields(body.text).format).type === "json_schema";
    const read = { ...readOffered(body), input, body, number: ++sequence };
    reads.push(read);
    const context = render(
      input.filter(
        ({ role, type }) => role === "user" || role === "developer" || type === "agent_message"
      )
    );
    const turn = title ? undefined : turns.findLast((entry) => context.includes(entry.prompt));
    turn?.requests.push(read);
    appendFileSync(
      join(directory, "model.jsonl"),
      `${JSON.stringify({ turn: turn?.prompt, title, ...read })}\n`
    );
    await turn?.checks.hold;
    const output = turn
      ? scripted(turn, read)
      : message(
          read.number,
          title ? '{"title":"Native ask proof"}' : "Local model received the turn."
        );
    const id = `resp_${read.number}`;
    return sse([
      { type: "response.created", response: { id } },
      { type: "response.output_item.done", item: output },
      {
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
      },
    ]);
  }
  return {
    reads,
    handle,
    turn(
      label: string,
      native = planQuestion,
      checks: Turn["checks"] = { dispatch: true, shell: true }
    ) {
      const turn = newTurn(label, native, checks);
      turns.push(turn);
      return turn;
    },
  };
}

export function shellAskArgs(rig: Rig, question: string) {
  return [
    "ask",
    "--issue",
    rig.stack.issue,
    "--question",
    question,
    "--option",
    "Blue: The blue card.",
    "--option",
    "Green: The green card.",
  ];
}

export function shellLine(argv: string[]) {
  return argv.map(quote).join(" ");
}
