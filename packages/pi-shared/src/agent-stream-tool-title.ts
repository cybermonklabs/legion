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
const WHITESPACE = /\s/;

function titleLine(value: string): string {
  let line = "";
  let space = false;
  const scanLimit = Math.min(
    value.length,
    AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_LIMITS.toolTitleChars
  );
  for (
    let index = 0;
    index < scanLimit && line.length <= AGENT_STREAM_LIMITS.toolTitleChars;
    index += 1
  ) {
    const char = value.charAt(index);
    if (WHITESPACE.test(char)) {
      space = line !== "";
      continue;
    }
    if (space) line += " ";
    space = false;
    line += char;
  }
  return line;
}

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
    const line = titleLine(value);
    if (line !== "") return capped(line);
  }
  return undefined;
}
