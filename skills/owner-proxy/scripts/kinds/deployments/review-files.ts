import { stringField } from "../../lib/json.ts";
import { type ChangedLine, reviewPatch } from "./patch.ts";

export interface ReviewedLine {
  change: ChangedLine;
  link: string;
}

export interface ChangedFile {
  before: string;
  after: string;
  changes: ChangedLine[];
}

export function changedFiles(files: Record<string, unknown>[]): ChangedFile[] {
  const parsed: ChangedFile[] = [];
  const beforePaths = new Set<string>();
  const afterPaths = new Set<string>();
  for (const file of files) {
    const path = stringField(file, "filename");
    const status = stringField(file, "status");
    const previous = stringField(file, "previous_filename");
    if (
      !path ||
      (status === "renamed" && !previous) ||
      !["added", "removed", "modified", "renamed"].includes(status) ||
      typeof file.patch !== "string"
    )
      throw new Error(`GitHub did not return a complete text patch for ${path}`);
    const before = status === "added" ? "/dev/null" : previous || path;
    const after = status === "removed" ? "/dev/null" : path;
    if (beforePaths.has(before) || afterPaths.has(after))
      throw new Error(`GitHub returned duplicate file paths for ${path}`);
    if (before !== "/dev/null") beforePaths.add(before);
    if (after !== "/dev/null") afterPaths.add(after);
    const changes = reviewPatch(file.patch, before, after);
    const additions = changes.filter(({ side }) => side === "+").length;
    if (additions !== file.additions || changes.length - additions !== file.deletions) {
      throw new Error(`GitHub file patch is truncated for ${path}`);
    }
    parsed.push({ before, after, changes });
  }
  return parsed;
}
