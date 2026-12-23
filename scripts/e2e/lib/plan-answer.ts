import { readFile } from "node:fs/promises";

type Content = {
  type?: unknown;
  text?: unknown;
  name?: unknown;
  id?: unknown;
  arguments?: unknown;
};
type Message = { role?: unknown; toolName?: unknown; toolCallId?: unknown; content?: unknown };

export function registerPlanAnswer(transcript: string): string | undefined {
  const calls = new Set<string>();
  let answer: string | undefined;
  for (const line of transcript.split("\n")) {
    let row: unknown;
    try {
      row = JSON.parse(line);
    } catch {
      continue;
    }
    const message = (row as { message?: Message } | null)?.message;
    if (!message || typeof message !== "object" || !Array.isArray(message.content)) continue;
    const content = message.content as Content[];
    if (message.role === "assistant") {
      for (const item of content) {
        const op = (item?.arguments as { op?: unknown } | undefined)?.op;
        if (
          item?.type === "toolCall" &&
          item.name === "legion" &&
          op === "register_plan" &&
          typeof item.id === "string"
        )
          calls.add(item.id);
      }
    } else if (
      message.role === "toolResult" &&
      message.toolName === "legion" &&
      typeof message.toolCallId === "string" &&
      calls.has(message.toolCallId)
    ) {
      answer = content
        .filter((item) => item?.type === "text" && typeof item.text === "string")
        .map((item) => item.text as string)
        .join("\n");
    }
  }
  return answer;
}

if (import.meta.main) {
  const [file, ...rest] = process.argv.slice(2);
  if (!file || rest.length) {
    console.error("usage: plan-answer.ts SESSION_FILE");
    process.exit(2);
  }
  let transcript = "";
  try {
    transcript = await readFile(file, "utf8");
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== "ENOENT") {
      console.error(`plan-answer: ${e instanceof Error ? e.message : String(e)}`);
      process.exit(2);
    }
  }
  const answer = registerPlanAnswer(transcript);
  if (answer === undefined) process.exit(1);
  console.log(answer);
}
