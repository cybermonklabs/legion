// Reads an Oh My Pi session file and prints the answer the legion tool gave to the architect's last
// register_plan call: the text of the tool result whose toolCallId is that call's id. Both launchers
// that drive a real architect read the answer here, single-node-acceptance.sh and the production
// rehearsal's prod_run_live_test.go, and each judges the text itself. docs/lib/plan-answer.md says
// what it prints and how it exits.
import { readFile } from "node:fs/promises";

type Content = {
  type?: unknown;
  text?: unknown;
  name?: unknown;
  id?: unknown;
  arguments?: unknown;
};
type Message = { role?: unknown; toolName?: unknown; toolCallId?: unknown; content?: unknown };

// registerPlanAnswer answers the text of the legion tool's result to the last register_plan call the
// transcript holds, or undefined while it holds none. A legion result to any other call, whatever
// its text, is no answer.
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
