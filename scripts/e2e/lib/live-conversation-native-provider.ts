import { mkdir } from "node:fs/promises";
import { join } from "node:path";
import { AGENT_STREAM_LIMITS } from "../../../packages/contracts/src/agent-stream";
import {
  nativeBash,
  nativeMarkers,
  nativeMemoryFile,
  nativeMemoryQuery,
  nativePrompt,
  nativeReply,
  nativeStartupPrompt,
  nativeStartupReply,
  normalNativeTurns,
  planNativeTurns,
} from "./live-conversation-native-inputs";
import {
  nativeResourceMarker,
  nativeResourcePrompt,
  nativeResourceReply,
} from "./live-conversation-native-terminal";
import { blocks, fields } from "./live-conversation-runtime";

type Tool = { name: string; input: Record<string, unknown> };

function messageStream(model: string, id: string, reply: string, tool?: Tool, toolId?: string) {
  const events = [
    {
      type: "message_start",
      message: {
        id,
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
      content_block: tool
        ? { type: "tool_use", id: toolId, name: tool.name, input: {} }
        : { type: "text", text: "" },
    },
    {
      type: "content_block_delta",
      index: 0,
      delta: tool
        ? { type: "input_json_delta", partial_json: JSON.stringify(tool.input) }
        : { type: "text_delta", text: reply },
    },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: tool ? "tool_use" : "end_turn", stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ];
  return new Response(
    events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } }
  );
}

async function prepareNormal(home: string): Promise<void> {
  const cwd = join(home, "cwd");
  const fit = join(cwd, "fit");
  const long = join(cwd, "long");
  const memory = join(home, "memory");
  const diagnostics = join(home, "diagnostics");
  await Promise.all(
    [fit, long, memory, join(diagnostics, ".claude-plugin")].map((path) =>
      mkdir(path, { recursive: true })
    )
  );

  // The pinned renderer wraps this file with these words. Count the public path placeholder,
  // not the scratch path. The browser independently checks the resulting native rendering.
  const wrapper = "<system-reminder>\nContents of [local path]:\n\n\n</system-reminder>";
  const guidance = "Synthetic bounded guidance. ";
  const fitStart = `Start ${nativeMarkers.fitFirst}. `;
  const fitEnd = `End ${nativeMarkers.fitTail}.\n`;
  const fill = AGENT_STREAM_LIMITS.partChars - wrapper.length - fitStart.length - fitEnd.length;
  const fitWords =
    fitStart + guidance.repeat(Math.ceil(fill / guidance.length)).slice(0, fill) + fitEnd;
  const longWords = `Start ${nativeMarkers.longFirst}. ${guidance.repeat(770)}End ${nativeMarkers.longTail}.\n`;

  // A Bash hook sees Claude's real tool input; its sibling hook ignores the other command.
  const hook = join(import.meta.dir, "live-conversation-native-hook.ts");
  const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
  const hookCommand = `${quote(process.execPath)} ${quote(hook)}`;
  const hooks = {
    PostToolUse: [
      {
        matcher: "Bash",
        hooks: [
          { type: "command", command: `${hookCommand} block` },
          { type: "command", command: `${hookCommand} async`, async: true },
        ],
      },
    ],
  };
  await Promise.all([
    Bun.write(join(fit, "CLAUDE.md"), fitWords),
    Bun.write(join(long, "CLAUDE.md"), longWords),
    ...[cwd, fit, long].map((path) =>
      Bun.write(join(path, "probe.txt"), "Synthetic file for a native read.\n")
    ),
    Bun.write(
      join(memory, "MEMORY.md"),
      `# Project memory\n\n- [Rehearsal color configuration](${nativeMemoryFile}) — use for questions about the synthetic rehearsal color.\n`
    ),
    Bun.write(
      join(memory, nativeMemoryFile),
      `---\nname: rehearsal color configuration\ndescription: Handles questions about the synthetic rehearsal color.\ntype: project\n---\nThe synthetic rehearsal color is ${nativeMarkers.memory}.\n`
    ),
    Bun.write(
      join(home, "config", "settings.json"),
      JSON.stringify({
        autoMemoryEnabled: true,
        autoMemoryDirectory: memory,
        hooks,
        language: "Japanese",
        outputStyle: "Explanatory",
      })
    ),
    Bun.write(
      join(diagnostics, ".claude-plugin", "plugin.json"),
      JSON.stringify({ name: "local-conversation-diagnostic", version: "1.0.0" })
    ),
    Bun.write(
      join(diagnostics, ".lsp.json"),
      JSON.stringify({
        localProbe: {
          command: process.execPath,
          args: [join(import.meta.dir, "live-conversation-native-lsp.ts")],
          extensionToLanguage: { ".convprobe": "convprobe" },
        },
      })
    ),
  ]);
}

const [, , profile, home] = process.argv;
if ((profile !== "plan" && profile !== "normal") || !home) {
  throw new Error("Usage: live-conversation-native-provider.ts plan|normal SESSION_DIR");
}
if (profile === "normal") await prepareNormal(home);

const cwd = join(home, "cwd");
const tools: Partial<Record<string, Tool>> = {
  "write-todo": {
    name: "TodoWrite",
    input: {
      todos: [
        {
          content: nativeMarkers.todo,
          status: "in_progress",
          activeForm: "Checking synthetic todo",
        },
      ],
    },
  },
  "read-fit": { name: "Read", input: { file_path: join(cwd, "fit", "probe.txt") } },
  "read-long": { name: "Read", input: { file_path: join(cwd, "long", "probe.txt") } },
  block: {
    name: "Bash",
    input: { command: nativeBash.block, description: "Print a synthetic marker" },
  },
  async: {
    name: "Bash",
    input: { command: nativeBash.async, description: "Print a synthetic marker" },
  },
  "write-diagnostic": {
    name: "Write",
    input: { file_path: join(cwd, "probe.convprobe"), content: "synthetic\n" },
  },
  "recall-memory": { name: "Read", input: { file_path: join(cwd, "probe.txt") } },
};
const turns = new Map(
  (profile === "plan" ? planNativeTurns : normalNativeTurns).map((turn) => [
    nativePrompt(turn),
    turn,
  ])
);
turns.set(nativeStartupPrompt, "startup");
if (profile === "normal") turns.set(nativeResourcePrompt, "terminal-resource");
let serial = 0;
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  async fetch(request) {
    if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/messages") {
      return new Response("Not a fixture model request", { status: 404 });
    }
    const data = fields(await request.json());
    const messages = blocks(data.messages);
    if (typeof data.model !== "string") return new Response("No model", { status: 400 });
    const id = `msg_conversation_${++serial}`;

    // The real memory selector is a non-streaming request with its own instructions and candidates.
    if (profile === "normal" && data.stream !== true) {
      const selector = JSON.stringify([data.system, data.messages]);
      if (selector.includes("Select memories relevant to:")) {
        const selected =
          selector.includes(nativeMemoryQuery) && selector.includes(nativeMemoryFile);
        const reply = { selected_memories: selected ? [nativeMemoryFile] : [] };
        console.log(`memory selector: ${selected ? nativeMemoryFile : "no match"}`);
        return Response.json({
          id,
          type: "message",
          role: "assistant",
          model: data.model,
          content: [{ type: "text", text: JSON.stringify(reply) }],
          stop_reason: "end_turn",
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 5 },
        });
      }
    }

    // After a tool call, Claude sends another request for the same person prompt. Read the
    // latest known prompt rather than counting requests or treating a tool result as a prompt.
    let turn: string | undefined;
    for (let index = messages.length - 1; index >= 0 && turn === undefined; index--) {
      const message = messages[index];
      if (message?.role !== "user") continue;
      const { content } = message;
      if (typeof content === "string") {
        turn = turns.get(content);
      } else {
        const part = blocks(content).findLast(
          (item) => item.type === "text" && typeof item.text === "string" && turns.has(item.text)
        );
        if (typeof part?.text === "string") turn = turns.get(part.text);
      }
    }
    if (!turn || data.stream !== true) {
      return new Response("No scripted fixture turn", { status: 400 });
    }
    if (turn === "terminal-resource") {
      if (!JSON.stringify(messages).includes(nativeResourceMarker)) {
        return new Response("The terminal request did not include the resource", { status: 400 });
      }
      return messageStream(data.model, id, nativeResourceReply);
    }
    const toolId = `toolu_conversation_${turn.replaceAll("-", "_")}`;
    const used = messages.some(({ content }) =>
      blocks(content).some((part) => part.type === "tool_result" && part.tool_use_id === toolId)
    );
    const tool = used ? undefined : tools[turn];
    if (tool && !blocks(data.tools).some(({ name }) => name === tool.name)) {
      console.error(`${turn}: Claude did not offer ${tool.name}`);
      return new Response("Expected native tool not offered", { status: 400 });
    }
    console.log(`${turn}: ${tool?.name ?? "reply"}`);
    return messageStream(
      data.model,
      id,
      turn === "startup" ? nativeStartupReply : nativeReply(turn),
      tool,
      toolId
    );
  },
});
console.log(`native attachment model listening on 127.0.0.1:${server.port}`);
