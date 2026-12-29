import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import type { GitHubRead } from "../github/transport.ts";

function diffCount(value: unknown, name: string): number {
  const count = field(value, name);
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw new Error(`GitHub pull request diff did not report ${name}`);
  }
  return count;
}

function completePatch(patch: string, additions: number, deletions: number): boolean {
  let oldRemaining = 0;
  let newRemaining = 0;
  let added = 0;
  let removed = 0;
  let inHunk = false;
  for (const line of patch.replace(/\n$/, "").split("\n")) {
    const hunk = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(?: |$)/.exec(line);
    if (hunk) {
      if (oldRemaining || newRemaining) return false;
      inHunk = true;
      oldRemaining = Number(hunk[2] ?? 1);
      newRemaining = Number(hunk[4] ?? 1);
    } else if (inHunk && line.startsWith("+")) {
      added++;
      newRemaining--;
    } else if (inHunk && line.startsWith("-")) {
      removed++;
      oldRemaining--;
    } else if (inHunk && line.startsWith(" ")) {
      oldRemaining--;
      newRemaining--;
    } else if (!inHunk || line !== "\\ No newline at end of file") {
      return false;
    }
    if (oldRemaining < 0 || newRemaining < 0) return false;
  }
  return (
    inHunk &&
    oldRemaining === 0 &&
    newRemaining === 0 &&
    added === additions &&
    removed === deletions
  );
}

export async function readFullDiff(
  read: GitHubRead,
  config: ProxyConfig,
  repository: string,
  base: string,
  head: string,
  pull: unknown
) {
  const fileCount = diffCount(pull, "changed_files");
  const expectedAdditions = diffCount(pull, "additions");
  const expectedDeletions = diffCount(pull, "deletions");
  const response = await read(
    config,
    repository,
    `/repos/${repository}/compare/${base}...${head}?per_page=1`
  );
  if (!response.ok) throw new Error(`GitHub comparison returned HTTP ${response.status}`);
  const comparison: unknown = await response.json();
  const rows = field(comparison, "files");
  if (stringField(field(comparison, "base_commit"), "sha") !== base || !Array.isArray(rows)) {
    throw new Error("GitHub did not return files for the bound comparison");
  }
  const names = new Set<string>();
  const files = [];
  let additions = 0;
  let deletions = 0;
  for (const row of rows) {
    const filename = stringField(row, "filename");
    const status = stringField(row, "status");
    const previousFilename = stringField(row, "previous_filename");
    const patch = stringField(row, "patch");
    const added = diffCount(row, "additions");
    const removed = diffCount(row, "deletions");
    if (
      !filename ||
      !status ||
      names.has(filename) ||
      (status === "renamed" && !previousFilename) ||
      diffCount(row, "changes") !== added + removed ||
      !completePatch(patch, added, removed)
    ) {
      throw new Error("GitHub pull request diff has a missing or incomplete file patch");
    }
    names.add(filename);
    files.push({ filename, status, ...(previousFilename && { previousFilename }), patch });
    additions += added;
    deletions += removed;
  }
  if (
    files.length !== fileCount ||
    additions !== expectedAdditions ||
    deletions !== expectedDeletions
  ) {
    throw new Error("GitHub pull request diff does not cover all changed files and lines");
  }
  return files;
}
