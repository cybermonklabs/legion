import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffFile,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
} from "@legion/contracts";

/** One file's change, as text before and after: `before` undefined for a file the change creates,
 *  `after` undefined for one it deletes. */
export interface FileChange {
  readonly path: string;
  readonly before: string | undefined;
  readonly after: string | undefined;
}

interface NumberedLine extends AgentStreamDiffLine {
  /** Old lines before this one. */
  readonly oldBefore: number;
  /** New lines before this one. */
  readonly newBefore: number;
}

const CONTEXT_LINES = 3;

/** The most cells the exact middle diff may fill; a larger middle is shown removed then added,
 *  which is a correct diff, only not the shortest. */
const MAX_TABLE_CELLS = 250_000;

/** The lines of `text`, the empty one a final newline leaves after it not among them. */
function lines(text: string | undefined): string[] {
  if (text === undefined || text === "") return [];
  const split = text.split("\n");
  if (split.at(-1) === "") split.pop();
  return split;
}

/** The changed middle of `before` and `after` as removed, added and kept lines, shortest by
 *  common subsequence where its table is small enough. */
function middle(before: readonly string[], after: readonly string[]): AgentStreamDiffLine[] {
  const rows = before.length;
  const columns = after.length;
  if (rows === 0 || columns === 0 || rows * columns > MAX_TABLE_CELLS) {
    return [
      ...before.map((text) => ({ kind: "removed" as const, text })),
      ...after.map((text) => ({ kind: "added" as const, text })),
    ];
  }
  // common[i * (columns + 1) + j]: the longest common subsequence of before[i..] and after[j..].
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

/** Every line of the change, numbered. */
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

/** The hunks of one change, each with up to three lines of context on either side, numbered as a
 *  unified diff numbers them: a hunk with no old lines starts at the old line before it. */
function hunks(change: FileChange): AgentStreamDiffHunk[] {
  const all = numbered(change);
  const out: AgentStreamDiffHunk[] = [];
  let index = 0;
  while (index < all.length) {
    while (index < all.length && all[index]?.kind === "context") index += 1;
    if (index === all.length) break;
    const start = Math.max(0, index - CONTEXT_LINES);
    let end = index;
    // A run of context longer than both sides' context ends the hunk.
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

/** The changes as the contract's diff: each file's hunks while their lines fit `diffLines` and
 *  `diffChars` across every file, the lines past either counted as left out. Undefined where no
 *  file changed. */
export function agentStreamDiff(changes: readonly FileChange[]): AgentStreamDiff | undefined {
  const files: AgentStreamDiffFile[] = [];
  let lineRoom: number = AGENT_STREAM_TOOL_LIMITS.diffLines;
  let charRoom: number = AGENT_STREAM_TOOL_LIMITS.diffChars;
  let omitted = 0;
  for (const change of changes) {
    const kept: AgentStreamDiffHunk[] = [];
    for (const hunk of hunks(change)) {
      const fits: AgentStreamDiffLine[] = [];
      for (const line of hunk.lines) {
        if (lineRoom > 0 && line.text.length <= charRoom) {
          fits.push(line);
          lineRoom -= 1;
          charRoom -= line.text.length;
        } else {
          // Once one line does not fit, no later one is kept, so the kept lines stay contiguous.
          lineRoom = 0;
          omitted += 1;
        }
      }
      if (fits.length > 0) kept.push({ ...hunk, lines: fits });
    }
    if (kept.length > 0) files.push({ hunks: kept, path: change.path });
  }
  if (files.length === 0) return undefined;
  return omitted === 0 ? { files } : { files, omitted };
}
