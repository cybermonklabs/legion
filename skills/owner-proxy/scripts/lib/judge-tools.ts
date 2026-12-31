import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { decisionContext } from "./judge-context.ts";
import type { JudgedItem } from "./judge-files.ts";
import type { JudgeFacts } from "./judge-packet.ts";
import type { DecisionQualification } from "./learning-decision-evidence.ts";

interface ReaderInput {
  item: JudgedItem;
  owner: string;
  checkout: string;
  model: string;
  deadline: number;
  qualification?: DecisionQualification;
}

interface ToolResult {
  content: { type: "text"; text: string }[];
  details: unknown;
}

interface JudgeHost {
  on(
    event: "tool_call",
    handler: (event: {
      toolName: string;
      input: { path?: string };
    }) => { block: true; reason: string } | undefined
  ): void;
  registerTool(tool: {
    name: string;
    label: string;
    description: string;
    parameters: { type: "object"; properties: Record<string, never>; additionalProperties: false };
    execute: () => Promise<ToolResult>;
  }): void;
}

export default function judgeTools(host: JudgeHost): void {
  const root = process.env.OWNER_PROXY_JUDGE_DIRECTORY ?? "";
  if (!root) throw new Error("The judgement process needs its own directory");
  const seen = new Set<string>();
  const registered = new Set<string>();
  host.on("tool_call", ({ toolName, input }) =>
    registered.has(toolName) ||
    (toolName === "read" &&
      /^artifact:\/\/\d+(?::(?:raw|[\d,+-]+)){0,2}$/.test(input.path ?? "")) ||
    (toolName === "write" && input.path?.startsWith("xd://") && registered.has(input.path.slice(5)))
      ? undefined
      : { block: true, reason: "Use the assigned judgement tools." }
  );
  function register(
    name: string,
    description: string,
    read: () => unknown | Promise<unknown>,
    after?: string
  ) {
    registered.add(name);
    host.registerTool({
      name,
      label: name,
      description,
      parameters: { type: "object", properties: {}, additionalProperties: false },
      async execute() {
        if (after && !seen.has(after)) throw new Error(`Call ${after} first`);
        const value = await read();
        appendFileSync(
          join(root, "reads.jsonl"),
          `${JSON.stringify({ name, at: new Date().toISOString(), value })}\n`,
          { mode: 0o600 }
        );
        seen.add(name);
        let text = JSON.stringify(value, null, 2);
        if (name === "owner_proxy_facts") {
          const { evidence, ...metadata } = value as JudgeFacts;
          text = [
            JSON.stringify(metadata, null, 2),
            ...evidence.map(({ link, text }) => `${link}\n${text}`),
          ].join("\n\n");
        }
        return { content: [{ type: "text", text }], details: value };
      },
    });
  }

  const file = (source: string) => () => JSON.parse(readFileSync(join(root, source), "utf8"));
  register(
    "owner_proxy_facts",
    "Read the item's version-bound facts and options.",
    file("facts.json")
  );
  register(
    "dispatch_decision_support",
    "Start a fresh reader using the installed Dispatch decision support skill, and read its linked decisions and principles.",
    async () => {
      const { item, owner, checkout, model, deadline, qualification }: ReaderInput =
        file("decision-request.json")();
      const timeoutMs = deadline - Date.now() - 1_000;
      if (timeoutMs <= 0) throw new Error("The judge has no time left for decision support");
      const facts: JudgeFacts = file("facts.json")();
      const { principles } = file("instructions.json")();
      const spec =
        typeof principles?.source === "string" && principles.source.startsWith("dispatch://")
          ? principles
          : undefined;
      return decisionContext(item, facts, owner, checkout, {
        directory: root,
        model,
        timeoutMs,
        qualification,
        spec,
      });
    },
    "owner_proxy_facts"
  );
  register(
    "owner_proxy_instructions",
    "Read the owner's instructions and configured principles for this project, with the proxy's judgment guidance.",
    file("instructions.json"),
    "dispatch_decision_support"
  );
}
