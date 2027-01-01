import { join } from "node:path";

interface Tool {
  name: string;
  execute(id: string, args: Record<string, string>): Promise<unknown>;
}

async function model(
  args: string[],
  input: AsyncIterable<string>,
  write: (line: string) => void,
  env: NodeJS.ProcessEnv
) {
  const root = env.OWNER_PROXY_JUDGE_DIRECTORY;
  const script = env.GITHUB_WIRE_WAKE_SCRIPT_ROOT;
  if (!root || !script) throw new Error("Missing isolated model directory");
  const extension = args.includes("--extension")
    ? args[args.indexOf("--extension") + 1]
    : undefined;
  const reader = extension === join(script, "lib", "judge-reader-tools.ts");
  const tools = new Map<string, Tool>();
  const host = { on() {}, registerTool: (tool: Tool) => tools.set(tool.name, tool) };
  if (reader || extension === join(script, "lib", "judge-tools.ts")) {
    const { default: loadTools } = await import(extension);
    // The real extensions capture these variables when they register their tools.
    const keys = Object.keys(env).filter(
      (name) => name === "OWNER_PROXY_JUDGE_DIRECTORY" || name.startsWith("OWNER_PROXY_READER_")
    );
    const previous = keys.map((name) => process.env[name]);
    try {
      for (const name of keys) {
        const value = env[name];
        if (value === undefined) delete process.env[name];
        else process.env[name] = value;
      }
      loadTools(host);
    } finally {
      for (const [index, name] of keys.entries()) {
        const value = previous[index];
        if (value === undefined) delete process.env[name];
        else process.env[name] = value;
      }
    }
  } else if (!args.includes("--no-tools")) {
    throw new Error(`Unexpected fixture model extension ${extension}`);
  }
  const responses: unknown[] = JSON.parse(env.GITHUB_WIRE_WAKE_MODEL_RESPONSES ?? "[]");
  let turn = 0;
  for await (const line of input) {
    if (line.trim() === "") continue;
    const { id, type, message } = JSON.parse(line);
    if (type !== "prompt" || typeof id !== "string") throw new Error("Expected a model prompt");
    let reply: unknown = [];
    if (reader) {
      for (const name of ["dispatch-decision-support", "using-dispatch"]) {
        await tools.get("decision_read_skill")?.execute("read-skill", { uri: `skill://${name}` });
      }
    } else if (tools.size) {
      const reads =
        turn === 0 || message.includes("owner_proxy_facts")
          ? [
              "owner_proxy_facts",
              "owner_proxy_instructions",
              "dispatch_decision_support",
              "owner_proxy_thread",
            ]
          : message.includes("dispatch_decision_support")
            ? ["dispatch_decision_support"]
            : [];
      for (const name of reads) {
        const tool = tools.get(name);
        if (!tool) throw new Error(`Fixture model expected ${name}`);
        await tool.execute(name, {});
      }
      const { item } = await Bun.file(join(root, "decision-request.json")).json();
      const facts = await Bun.file(join(root, "facts.json")).json();
      const evidence = facts.evidence
        .slice(0, 1)
        .map(({ link, text }: { link: string; text: string }) => ({ link, quote: text }));
      const defaultReply =
        item.kind === "deployments"
          ? { verdict: "cannot_judge", cannot_judge_reason: "apply deployment rule", evidence: [] }
          : {
              verdict: "act",
              action: "approve",
              act_text: "The fixture model approved this review.",
              evidence,
            };
      reply = responses[Math.min(turn++, responses.length - 1)] ?? defaultReply;
    }
    write(
      JSON.stringify({
        type: "message_end",
        message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(reply) }] },
      })
    );
    write(JSON.stringify({ type: "prompt_result", id, status: "completed" }));
  }
}

export function fixtureModelProcess(args: string[], env: NodeJS.ProcessEnv, timeoutMs: number) {
  if (!Number.isFinite(timeoutMs) || timeoutMs <= 0) {
    throw new Error("Invalid fixture model deadline");
  }
  let inputClosed = false;
  let input!: ReadableStreamDefaultController<string>;
  let output!: ReadableStreamDefaultController<Uint8Array>;
  const prompts = new ReadableStream<string>({
    start: (controller) => {
      input = controller;
    },
    cancel: () => {
      inputClosed = true;
    },
  });
  const stdout = new ReadableStream<Uint8Array>({
    start: (controller) => {
      output = controller;
    },
  });
  const { promise: exited, resolve } = Promise.withResolvers<number>();
  const encoder = new TextEncoder();
  let finished = false;
  function end() {
    if (inputClosed) return;
    inputClosed = true;
    input.close();
  }
  function finish(status: number) {
    if (finished) return;
    finished = true;
    clearTimeout(timer);
    end();
    output.close();
    resolve(status);
  }
  const timer = setTimeout(() => finish(124), timeoutMs);
  void model(
    args,
    prompts,
    (line) => {
      if (!finished) output.enqueue(encoder.encode(`${line}\n`));
    },
    env
  ).then(
    () => finish(0),
    (error: unknown) => {
      process.stderr.write(`${String(error)}\n`);
      finish(1);
    }
  );
  return {
    pid: process.pid,
    exited,
    stdout,
    stdin: {
      write(text: string) {
        if (!inputClosed) input.enqueue(text);
      },
      flush() {},
      end,
    },
    kill: () => finish(143),
  };
}

if (import.meta.main) await model(Bun.argv.slice(2), console, console.log, process.env);
