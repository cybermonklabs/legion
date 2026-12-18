/** The model each agent runs on unless --model names another. */
export const MODEL = "claude-opus-5-5";

/** The omp profile each agent runs under, in a home of its own, so no agent sees another's state. */
export const PROFILE = "fresh";

/**
 * An error that means the command cannot run. `main` catches this one class and exits 2 with its
 * message; an error of any other class is not expected and is left to throw.
 */
export class CannotRunError extends Error {
  override readonly name: string = "CannotRunError";
}

export function recordOf(value: unknown): Record<string, unknown> | null {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : null;
}

export function stringOf(value: unknown): string | null {
  return typeof value === "string" ? value : null;
}

/**
 * The last text the agent printed and the model that printed it, read from its JSON event
 * stream. A later assistant message with text replaces an earlier one, so what is left is the
 * answer, and the model is that same message's: a message with no text never changes it, so an
 * answer is never read under the model of another message.
 */
export function answerOf(stdout: string): { text: string; model: string | null } {
  let text = "";
  let model: string | null = null;
  for (const line of stdout.split("\n")) {
    if (line.trim() === "") continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      continue;
    }
    const message = recordOf(recordOf(parsed)?.message);
    if (message === null || message.role !== "assistant") continue;
    const said = textOfContent(message.content);
    if (said === "") continue;
    text = said;
    model = stringOf(message.model);
  }
  return { text, model };
}

/** The text blocks of one assistant message, joined as the agent printed them. */
function textOfContent(content: unknown): string {
  const parts: string[] = [];
  for (const value of Array.isArray(content) ? content : []) {
    const block = recordOf(value);
    if (block?.type !== "text") continue;
    const text = stringOf(block.text);
    if (text !== null) parts.push(text);
  }
  return parts.join("\n").trim();
}
