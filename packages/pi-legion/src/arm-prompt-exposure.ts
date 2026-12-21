import { readFileSync } from "node:fs";
import { prompt as ompPrompt } from "@oh-my-pi/pi-utils";

const manifestSuffix = ".arms.json";

export const systemPromptArmsVariable = "LEGION_SYSTEM_PROMPT_ARMS_FILE";

interface PromptArmSpan {
  readonly experiment: string;
  readonly arm: string;
  readonly start: number;
  readonly end: number;
}

interface ArmExposure {
  readonly v: 1;
  readonly live: {
    readonly experiment: string;
    readonly arm: string;
    readonly issueKey: string;
    readonly text: string;
    readonly surface: "system_prompt";
  };
}

export type RecordArmPrompt = (session: string, event: unknown) => void;

function recordOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function containsPrompt(content: unknown, prompt: string): boolean {
  if (typeof content === "string") return content.includes(prompt);
  return (
    Array.isArray(content) &&
    content.some((block) => {
      const text = recordOf(block)?.text;
      return typeof text === "string" && text.includes(prompt);
    })
  );
}

function leadingSystemPrompt(messages: unknown, prompt: string): boolean {
  if (!Array.isArray(messages)) return false;
  for (const message of messages) {
    const item = recordOf(message);
    if (item?.role !== "system" && item?.role !== "developer") return false;
    if (containsPrompt(item.content, prompt)) return true;
  }
  return false;
}

function carriesSystemPrompt(event: unknown, prompt: string): boolean {
  const payload = recordOf(recordOf(event)?.payload);
  if (!payload) return false;
  if (containsPrompt(payload.instructions, prompt) || containsPrompt(payload.system, prompt)) return true;
  if (containsPrompt(recordOf(payload.systemInstruction)?.parts, prompt)) return true;
  // OpenAI can encode system blocks as leading developer items. Do not scan past this
  // prefix: subsequent developer messages can come from a rules refresh.
  return leadingSystemPrompt(payload.input, prompt) || leadingSystemPrompt(payload.messages, prompt);
}

export function armPromptExposure(
  manifestPath: string,
  issueKey: string,
  launchSession: string,
  append: (type: "experiments", data: ArmExposure) => void
): RecordArmPrompt {
  if (!manifestPath.endsWith(manifestSuffix)) throw new Error("invalid system prompt arm manifest path");
  const promptBytes = readFileSync(manifestPath.slice(0, -manifestSuffix.length));
  // Oh My Pi formats the appended file as part of rendering its project prompt.
  let prompt = ompPrompt.format(promptBytes.toString("utf8"), { renderPhase: "post-render" });
  const spans: readonly PromptArmSpan[] = JSON.parse(readFileSync(manifestPath, "utf8"));
  const records: ArmExposure[] = [];
  for (const { experiment, arm, start, end } of spans) {
    if (
      !experiment ||
      !arm ||
      !Number.isSafeInteger(start) ||
      !Number.isSafeInteger(end) ||
      start < 0 ||
      end <= start ||
      end > promptBytes.length
    ) {
      throw new Error("invalid system prompt arm span");
    }
    const text = ompPrompt.format(promptBytes.toString("utf8", start, end), { renderPhase: "post-render" });
    if (text !== "" && prompt.includes(text)) {
      records.push({ v: 1, live: { experiment, arm, issueKey, text, surface: "system_prompt" } });
    }
  }
  return (session, event) => {
    if (session !== launchSession || records.length === 0 || !carriesSystemPrompt(event, prompt)) return;
    for (const record of records) append("experiments", record);
    records.length = 0;
    prompt = "";
  };
}
