import { type ChangedLine, lineKey, lineQuote } from "./patch.ts";
import type { ChangedFile, ReviewedLine } from "./review-files.ts";

export interface Landing {
  files: ChangedFile[];
  reviewed: ReviewedLine[];
}

export type LineMatch<T> = T | "ambiguous" | undefined;

export function lineMatcher<T>(entries: readonly T[], changeOf: (entry: T) => ChangedLine) {
  const byLine = new Map<string, T[]>();
  for (const entry of entries) {
    const key = lineKey(changeOf(entry));
    const matches = byLine.get(key);
    if (matches) matches.push(entry);
    else byLine.set(key, [entry]);
  }
  const used = new Set<T>();
  return (change: ChangedLine): LineMatch<T> => {
    const known = byLine.get(lineKey(change));
    if (!known) return undefined;
    const exact = known.find((entry) => changeOf(entry).line === change.line);
    const relocated = change.context
      ? known.filter((entry) => changeOf(entry).context === change.context)
      : [];
    const match = exact ?? (relocated.length === 1 ? relocated[0] : undefined);
    if (match === undefined || used.has(match)) return "ambiguous";
    used.add(match);
    return match;
  };
}

export interface DeployedLine {
  change: ChangedLine;
  review: LineMatch<ReviewedLine>;
}

type ReadableLanding = {
  files: Map<string, ChangedFile>;
  match: (change: ChangedLine) => LineMatch<ReviewedLine>;
};

function traceLine(change: ChangedLine, landings: ReadableLanding[]): DeployedLine {
  const side = change.side;
  let path = side === "+" ? change.after : change.before;
  let line = change.line;
  for (const { files, match } of landings) {
    const file = files.get(path);
    if (!file) continue;
    let offset = 0;
    for (const landed of file.changes) {
      if (landed.side === side) {
        if (landed.line === line) {
          if (landed.text !== change.text || landed.noNewline !== change.noNewline) break;
          return { change, review: match(landed) };
        }
        if (landed.line < line) offset--;
      } else if (landed.opposite <= line) offset++;
    }
    const edited = file.changes.some((landed) => landed.side === side && landed.line === line);
    path = side === "+" ? file.before : file.after;
    if (edited || path === "/dev/null") break;
    line += offset;
  }
  throw new Error(`GitHub landing patches do not account for ${lineQuote(change)}`);
}

export function traceNetChanges(files: ChangedFile[], landings: Landing[]): DeployedLine[] {
  const steps = landings.map(({ files, reviewed }) => ({
    before: new Map(files.map((file) => [file.before, file])),
    after: new Map(files.map((file) => [file.after, file])),
    match: lineMatcher(reviewed, (entry) => entry.change),
  }));
  const additions = steps.map(({ after, match }) => ({ files: after, match })).reverse();
  const removals = steps.map(({ before, match }) => ({ files: before, match }));
  return files.flatMap(({ changes }) =>
    changes.map((change) => traceLine(change, change.side === "+" ? additions : removals))
  );
}
