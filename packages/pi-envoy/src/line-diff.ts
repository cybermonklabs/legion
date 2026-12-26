import {
  type AgentStreamDiff,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  capAgentStreamDiff,
} from "@legion/contracts";

export interface FileChange {
  readonly path: string;
  readonly before: string | undefined;
  readonly after: string | undefined;
}

interface NumberedLine extends AgentStreamDiffLine {
  readonly oldBefore: number;
  readonly newBefore: number;
}

const CONTEXT_LINES = 3;

const MAX_TABLE_CELLS = 250_000;

function lines(text: string | undefined): string[] {
  if (text === undefined || text === "") return [];
  const split = text.split("\n");
  if (split.at(-1) === "") split.pop();
  return split;
}

function middle(before: readonly string[], after: readonly string[]): AgentStreamDiffLine[] {
  const rows = before.length;
  const columns = after.length;
  if (rows === 0 || columns === 0 || rows * columns > MAX_TABLE_CELLS) {
    return [
      ...before.map((text) => ({ kind: "removed" as const, text })),
      ...after.map((text) => ({ kind: "added" as const, text })),
    ];
  }
  const width = columns + 1;
  const common = new Uint32Array((rows + 1) * width);
  for (let i = rows - 1; i >= 0; i -= 1) {
    for (let j = columns - 1; j >= 0; j -= 1) {
      common[i * width + j] =
        before[i] === after[j]
          ? (common[(i + 1) * width + j + 1] ?? 0) + 1
          : Math.max(common[(i + 1) * width + j] ?? 0, common[i * width + j + 1] ?? 0);
    }
  }
  const out: AgentStreamDiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < rows && j < columns) {
    const left = before[i] ?? "";
    if (left === after[j]) {
      out.push({ kind: "context", text: left });
      i += 1;
      j += 1;
    } else if ((common[(i + 1) * width + j] ?? 0) >= (common[i * width + j + 1] ?? 0)) {
      out.push({ kind: "removed", text: left });
      i += 1;
    } else {
      out.push({ kind: "added", text: after[j] ?? "" });
      j += 1;
    }
  }
  for (; i < rows; i += 1) out.push({ kind: "removed", text: before[i] ?? "" });
  for (; j < columns; j += 1) out.push({ kind: "added", text: after[j] ?? "" });
  return out;
}

function numbered(change: FileChange): NumberedLine[] {
  const before = lines(change.before);
  const after = lines(change.after);
  let prefix = 0;
  while (prefix < before.length && prefix < after.length && before[prefix] === after[prefix]) {
    prefix += 1;
  }
  let suffix = 0;
  while (
    suffix < before.length - prefix &&
    suffix < after.length - prefix &&
    before[before.length - 1 - suffix] === after[after.length - 1 - suffix]
  ) {
    suffix += 1;
  }
  const all: AgentStreamDiffLine[] = [
    ...before.slice(0, prefix).map((text) => ({ kind: "context" as const, text })),
    ...middle(
      before.slice(prefix, before.length - suffix),
      after.slice(prefix, after.length - suffix)
    ),
    ...before.slice(before.length - suffix).map((text) => ({ kind: "context" as const, text })),
  ];
  let oldBefore = 0;
  let newBefore = 0;
  return all.map((line) => {
    const placed = { ...line, newBefore, oldBefore };
    if (line.kind !== "added") oldBefore += 1;
    if (line.kind !== "removed") newBefore += 1;
    return placed;
  });
}

function hunks(change: FileChange): AgentStreamDiffHunk[] {
  const all = numbered(change);
  const out: AgentStreamDiffHunk[] = [];
  let index = 0;
  while (index < all.length) {
    while (index < all.length && all[index]?.kind === "context") index += 1;
    if (index === all.length) break;
    const start = Math.max(0, index - CONTEXT_LINES);
    let end = index;
    for (let quiet = 0; end < all.length && quiet <= 2 * CONTEXT_LINES; end += 1) {
      quiet = all[end]?.kind === "context" ? quiet + 1 : 0;
    }
    while (end > index && all[end - 1]?.kind === "context") end -= 1;
    end = Math.min(all.length, end + CONTEXT_LINES);
    const body = all.slice(start, end);
    const first = body[0];
    if (first === undefined) break;
    const oldLines = body.filter((line) => line.kind !== "added").length;
    const newLines = body.filter((line) => line.kind !== "removed").length;
    out.push({
      lines: body.map(({ kind, text }) => ({ kind, text })),
      newStart: newLines === 0 ? first.newBefore : first.newBefore + 1,
      oldStart: oldLines === 0 ? first.oldBefore : first.oldBefore + 1,
    });
    index = end;
  }
  return out;
}

export function agentStreamDiff(changes: readonly FileChange[]): AgentStreamDiff | undefined {
  return capAgentStreamDiff(changes.map((change) => ({ hunks: hunks(change), path: change.path })));
}
