export interface ChangedLine {
  before: string;
  after: string;
  side: "+" | "-";
  line: number;
  opposite: number;
  text: string;
  context: string;
  noNewline: boolean;
}

function patchError(): never {
  throw new Error("a file patch is truncated or is outside the supported unified diff format");
}

function hunkNumber(part: string | undefined, fallback?: number): number {
  const number = part === undefined ? fallback : Number(part);
  if (number === undefined || !Number.isSafeInteger(number) || number < 0) patchError();
  return number;
}

function parseHunks(lines: readonly string[], before: string, after: string): ChangedLine[] {
  const changes: ChangedLine[] = [];
  let cursor = 0;
  let oldEnd = 0;
  let newEnd = 0;
  while (cursor < lines.length) {
    const header = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(?: .*)?$/.exec(
      lines[cursor++] ?? ""
    );
    if (!header) patchError();
    let oldLine = hunkNumber(header[1]);
    let newLine = hunkNumber(header[3]);
    let oldRemaining = hunkNumber(header[2], 1);
    let newRemaining = hunkNumber(header[4], 1);
    if (
      oldLine < oldEnd ||
      newLine < newEnd ||
      (oldRemaining > 0 && !oldLine) ||
      (newRemaining > 0 && !newLine) ||
      (!oldRemaining && !newRemaining)
    )
      patchError();
    if (oldRemaining === 0) oldLine++;
    if (newRemaining === 0) newLine++;
    if (oldLine - oldEnd !== newLine - newEnd) patchError();
    const start = cursor;
    const firstChange = changes.length;
    while (oldRemaining || newRemaining) {
      const entry = lines[cursor++];
      const mark = entry?.[0];
      if (entry === undefined || (mark !== " " && mark !== "+" && mark !== "-")) patchError();
      const noNewline = lines[cursor] === "\\ No newline at end of file";
      if (noNewline) cursor++;
      if (mark !== " ") {
        changes.push({
          before,
          after,
          side: mark,
          line: mark === "+" ? newLine : oldLine,
          opposite: mark === "+" ? oldLine : newLine,
          text: entry.slice(1),
          context: "",
          noNewline,
        });
      }
      if (mark !== "+") {
        if (oldRemaining === 0) patchError();
        oldRemaining--;
        oldLine++;
      }
      if (mark !== "-") {
        if (newRemaining === 0) patchError();
        newRemaining--;
        newLine++;
      }
    }
    oldEnd = oldLine;
    newEnd = newLine;
    const hunkLines = lines.slice(start, cursor);
    const hasContext = hunkLines.some((line) => line.startsWith(" "));
    const context = hasContext ? hunkLines.join("\n") : "";
    for (let i = firstChange; i < changes.length; i++) {
      const change = changes[i];
      if (change) change.context = context;
    }
  }
  if (!changes.length) patchError();
  return changes;
}

function patchLines(text: string): string[] {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

export function reviewPatch(text: string, before: string, after: string): ChangedLine[] {
  return parseHunks(patchLines(text), before, after);
}

function fileName(header: string | undefined, prefix: string): string {
  if (header === `${prefix.slice(0, -2)}/dev/null`) return "/dev/null";
  if (!header?.startsWith(prefix)) patchError();
  const path = header.slice(prefix.length);
  if (
    !path ||
    path.includes("\t") ||
    path.includes("\r") ||
    path.includes("\0") ||
    path.split("/").some((part) => !part || part === "." || part === "..")
  ) {
    patchError();
  }
  return path;
}

export function previewPatch(text: string): ChangedLine[] {
  const lines = patchLines(text);
  const files = new Set<string>();
  const changes: ChangedLine[] = [];
  for (let offset = 0; offset < lines.length; ) {
    const header = lines[offset++];
    if (!header?.startsWith("diff --git ")) patchError();
    const modeLine = lines[offset];
    const mode = /^(new file|deleted file) mode 100644$/.exec(modeLine ?? "")?.[1];
    if (mode) offset++;
    if (/^index [a-f0-9]+\.\.[a-f0-9]+(?: 100(?:644|755))?$/.test(lines[offset] ?? "")) offset++;
    const before = fileName(lines[offset++], "--- a/");
    const after = fileName(lines[offset++], "+++ b/");
    const added = before === "/dev/null";
    const deleted = after === "/dev/null";
    if (
      (added === deleted && before !== after) ||
      (added && deleted) ||
      added !== (mode === "new file") ||
      deleted !== (mode === "deleted file")
    )
      patchError();
    const key = added ? after : before;
    if (files.has(key) || header !== `diff --git a/${key} b/${key}`) patchError();
    files.add(key);
    let end = offset;
    while (end < lines.length && !lines[end]?.startsWith("diff --git ")) end++;
    for (const change of parseHunks(lines.slice(offset, end), before, after)) changes.push(change);
    offset = end;
  }
  if (!changes.length) patchError();
  return changes;
}

export function lineKey(change: ChangedLine): string {
  return JSON.stringify([change.before, change.after, change.side, change.text, change.noNewline]);
}

export function lineQuote(change: ChangedLine): string {
  const path = change.side === "+" ? change.after : change.before;
  return `${path}:${change.line} ${change.side}${change.text.slice(0, 360)}${change.text.length > 360 ? "…" : ""}`;
}
