import { join } from "node:path";
import readerTools from "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";
import judgeTools from "../../../skills/owner-proxy/scripts/lib/judge-tools.ts";

export interface RelayedDispatchRequest {
  run: number;
  command: "api" | "comment";
  method: string;
  path: string;
  body?: unknown;
  key?: string;
  keyed: boolean;
}

async function dispatch(args: string[]) {
  const option = (name: string) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  const [command] = args;
  let path: string | undefined;
  let method = "GET";
  let body: unknown;
  if (command === "api") {
    path = option("--path");
    method = option("--method") ?? "GET";
    if (method === "POST" && option("--body-file") === "-")
      body = JSON.parse(await Bun.stdin.text());
  } else if (command === "comment" && option("--body-file") === "-") {
    const issue = /^dispatch:\/\/(FIXTURE-\d+)$/.exec(option("--ref") ?? "")?.[1];
    if (issue) path = `/api/v1/issues/${issue}/comments`;
    method = "POST";
    body = await Bun.stdin.text();
  } else {
    throw new Error(`Unexpected fixture Dispatch command ${args.join(" ")}`);
  }
  const origin = process.env.GITHUB_WIRE_WAKE_ORIGIN ?? "";
  if (!path?.startsWith("/") || !/^http:\/\/127\.0\.0\.1:\d+$/.test(origin)) {
    throw new Error("The Dispatch fixture requires an API path and a loopback origin");
  }
  const relay: RelayedDispatchRequest = {
    run: Number(process.env.GITHUB_WIRE_WAKE_RUN),
    command,
    method,
    path,
    body,
    key: option("--idempotency-key"),
    keyed: args.includes("--keyed-outcome"),
  };
  const result = await fetch(`${origin}/dispatch`, {
    method: "POST",
    redirect: "error",
    body: JSON.stringify(relay),
  });
  console.log(await result.text());
  const cut = new URL(path, origin).searchParams.get("as_of");
  if (cut) console.error(`Left out at ${cut}: fixture reply used the requested cutoff`);
  if (!result.ok) {
    console.error(`dispatch: status: ${result.status}`);
    process.exitCode = 1;
  }
}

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
  if (reader) readerTools(host);
  else if (extension === join(script, "lib", "judge-tools.ts")) judgeTools(host);
  else if (!args.includes("--no-tools")) {
    throw new Error(`Unexpected fixture model extension ${extension}`);
  }
  const responses: unknown[] = JSON.parse(process.env.GITHUB_WIRE_WAKE_MODEL_RESPONSES ?? "[]");
  let turn = 0;
  for await (const line of console) {
    const { id, type } = JSON.parse(line);
    if (type !== "prompt" || typeof id !== "string") throw new Error("Expected a model prompt");
    let reply: unknown = [];
    if (reader) {
      for (const name of ["dispatch-decision-support", "using-dispatch"]) {
        await tools.get("decision_read_skill")?.execute("read-skill", { uri: `skill://${name}` });
      }
    } else if (tools.size) {
      if (turn === 0) {
        for (const name of [
          "owner_proxy_facts",
          "dispatch_decision_support",
          "owner_proxy_instructions",
        ]) {
          const tool = tools.get(name);
          if (!tool) throw new Error(`Fixture model expected ${name}`);
          await tool.execute(name, {});
        }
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

if (import.meta.main) {
  const [entry, ...args] = Bun.argv.slice(2);
  if (entry === "dispatch") await dispatch(args);
  else if (entry === "model") await model(args);
  else throw new Error(`Unexpected fixture executable ${entry}`);
}
