import { join } from "node:path";

interface Tool {
  name: string;
  execute(id: string, args: Record<string, string>): Promise<unknown>;
}

async function model(args: string[]) {
  const root = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
  const script = process.env.GITHUB_WIRE_WAKE_SCRIPT_ROOT;
  if (!root || !script) throw new Error("Missing isolated model directory");
  const extension = args.includes("--extension")
    ? args[args.indexOf("--extension") + 1]
    : undefined;
  const reader = extension === join(script, "lib", "judge-reader-tools.ts");
  const tools = new Map<string, Tool>();
  const host = { on() {}, registerTool: (tool: Tool) => tools.set(tool.name, tool) };
  if (reader || extension === join(script, "lib", "judge-tools.ts")) {
    // Load the selected CLI extension without initializing the other model's tools.
    const { default: loadTools } = await import(extension);
    loadTools(host);
  } else if (!args.includes("--no-tools")) {
    throw new Error(`Unexpected fixture model extension ${extension}`);
  }
  const responses: unknown[] = JSON.parse(process.env.GITHUB_WIRE_WAKE_MODEL_RESPONSES ?? "[]");
  let turn = 0;
  for await (const line of console) {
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
    console.log(
      JSON.stringify({
        type: "message_end",
        message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(reply) }] },
      })
    );
    console.log(JSON.stringify({ type: "prompt_result", id, status: "completed" }));
  }
}

if (import.meta.main) await model(Bun.argv.slice(2));
