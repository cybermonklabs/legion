const HEREDOC_OPENING = /^(.*?)[ \t]*<<(-?)[ \t]*'([A-Za-z_][A-Za-z0-9_]*)'[ \t]*$/;

const BLANK_LINE = /^[ \t]*$/;

const REFUSED_UNQUOTED = "\n;&|$`<>()#\\";

const REFUSED_DOUBLE_QUOTED = "$`\\";

export function dispatchCommandHead(command: unknown): string | undefined {
  if (typeof command !== "string" || hasControlCharacter(command)) return undefined;
  const all = command.split("\n");
  const first = all.findIndex((line) => !BLANK_LINE.test(line));
  if (first === -1) return undefined;
  const last = all.findLastIndex((line) => !BLANK_LINE.test(line));
  const lines = all.slice(first, last + 1);
  let head = withoutComment(lines[0] ?? "");
  if (lines.length > 1) {
    const opening = HEREDOC_OPENING.exec(head);
    if (opening === null) return undefined;
    const stripTabs = opening[2] === "-";
    const delimiter = opening[3];
    const end = lines.findIndex(
      (line, index) => index > 0 && (stripTabs ? line.replace(/^\t+/, "") : line) === delimiter
    );
    if (end !== lines.length - 1) return undefined;
    head = opening[1] ?? "";
  }
  head = head.replace(/^[ \t]+|[ \t]+$/g, "");
  return firstWord(head) === "dispatch" && headScan(head) ? head : undefined;
}

function firstWord(head: string): string {
  return head.split(/[ \t]/, 1)[0] ?? "";
}

function withoutComment(line: string): string {
  let quote: '"' | "'" | undefined;
  for (let index = 0; index < line.length; index += 1) {
    const char = line[index];
    if (quote !== undefined) {
      if (char === quote) quote = undefined;
      else if (char === "\\" && quote === '"') return line;
      continue;
    }
    if (char === "\\") return line;
    if (char === "'" || char === '"') quote = char;
    else if (char === "#" && (index === 0 || line[index - 1] === " " || line[index - 1] === "\t"))
      return line.slice(0, index);
  }
  return line;
}

function hasControlCharacter(text: string): boolean {
  for (let index = 0; index < text.length; index += 1) {
    const code = text.charCodeAt(index);
    if ((code < 0x20 && code !== 0x0a && code !== 0x09) || code === 0x7f) return true;
  }
  return false;
}

function headScan(head: string): boolean {
  let quote: '"' | "'" | undefined;
  for (const char of head) {
    if (quote === "'") {
      if (char === "'") quote = undefined;
      continue;
    }
    if (quote === '"') {
      if (char === '"') quote = undefined;
      else if (REFUSED_DOUBLE_QUOTED.includes(char)) return false;
      continue;
    }
    if (char === "'" || char === '"') quote = char;
    else if (REFUSED_UNQUOTED.includes(char)) return false;
  }
  return quote === undefined;
}
