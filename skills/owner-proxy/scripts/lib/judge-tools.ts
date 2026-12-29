import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";

interface ToolResult {
  content: { type: "text"; text: string }[];
  details: unknown;
}

interface JudgeHost {
  registerTool(tool: {
    name: string;
    label: string;
    description: string;
    parameters: { type: "object"; properties: Record<string, never>; additionalProperties: false };
    execute: () => Promise<ToolResult>;
  }): void;
}

export default function judgeTools(host: JudgeHost): void {
  const root = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
  if (!root) throw new Error("The judgement process needs its own directory");
  const seen = new Set<string>();
  function register(name: string, description: string, source: string, after?: string) {
    host.registerTool({
      name,
      label: name,
      description,
      parameters: { type: "object", properties: {}, additionalProperties: false },
      async execute() {
        if (after && !seen.has(after)) throw new Error(`Call ${after} first`);
        const value: unknown = JSON.parse(readFileSync(join(root!, source), "utf8"));
        appendFileSync(join(root!, "reads.jsonl"), `${JSON.stringify({ name, at: new Date().toISOString(), value })}\n`, { mode: 0o600 });
        seen.add(name);
        return { content: [{ type: "text", text: JSON.stringify(value) }], details: value };
      },
    });
  }

  register("owner_proxy_facts", "Read the item's version-bound facts and options.", "facts.json");
  register("dispatch_decision_support", "Read the Dispatch decision support skill and its linked earlier decisions and architecture principles for this item.", "support.json", "owner_proxy_facts");
  register("owner_proxy_instructions", "Read the owner's instructions and configured principles for this project, with the proxy's judgment guidance.", "instructions.json", "dispatch_decision_support");
}
