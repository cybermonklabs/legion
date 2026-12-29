import { AGENT_STREAM_LIMITS } from "@legion/contracts";

const TITLE_KEYS = [
  "i",
  "title",
  "subject",
  "description",
  "summary",
  "command",
  "cmd",
  "pattern",
  "path",
  "file_path",
  "notebook_path",
  "query",
  "url",
  "name",
  "skill",
  "to",
  "prompt",
] as const;

const ELLIPSIS = "…";

function capped(line: string): string {
  const cap = AGENT_STREAM_LIMITS.toolTitleChars;
  if (line.length <= cap) return line;
  let end = cap - ELLIPSIS.length;
  const last = line.charCodeAt(end - 1);
  if (last >= 0xd800 && last <= 0xdbff) end -= 1;
  return `${line.slice(0, end)}${ELLIPSIS}`;
}

export function toolCallTitle(args: unknown): string | undefined {
  if (typeof args !== "object" || args === null) return undefined;
  for (const key of TITLE_KEYS) {
    if (!Object.hasOwn(args, key)) continue;
    const value: unknown = Reflect.get(args, key);
    if (typeof value !== "string") continue;
    const line = value.replace(/\s+/gu, " ").trim();
    if (line !== "") return capped(line);
  }
  return undefined;
}
