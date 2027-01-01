import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { githubAnsweredWithoutFact, githubJson } from "../github/request.ts";
import { type GitHubRead, githubReadError, githubResponsePath } from "../github/transport.ts";
import { type PullTarget, pullPath } from "./review-api.ts";

function diffCount(value: unknown, name: string, path: string): number {
  const count = field(value, name);
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw githubReadError(path, `pull request diff did not report ${name}`);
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
  target: PullTarget,
  base: string,
  head: string,
  pull: unknown
) {
  const { repository } = target;
  const pullRequest = pullPath(target);
  const fileCount = diffCount(pull, "changed_files", pullRequest);
  const expectedAdditions = diffCount(pull, "additions", pullRequest);
  const expectedDeletions = diffCount(pull, "deletions", pullRequest);
  const route = `/repos/${repository}/compare/${base}...${head}?per_page=1`;
  const response = await read(config, repository, route);
  const actual = githubResponsePath(response) ?? route;
  if (!response.ok) throw githubReadError(actual, `comparison returned HTTP ${response.status}`);
  const comparison = await githubJson(response, actual, "comparison reply is not JSON");
  const rows = field(comparison, "files");
  const actualBase = stringField(field(comparison, "base_commit"), "sha");
  if (actualBase && actualBase !== base)
    await githubAnsweredWithoutFact(
      response,
      actual,
      "returned a different base for the pull request diff"
    );
  if (!actualBase || !Array.isArray(rows))
    return githubAnsweredWithoutFact(
      response,
      actual,
      "did not return files for the bound comparison"
    );
  const names = new Set<string>();
  const files = [];
  let additions = 0;
  let deletions = 0;
  for (const row of rows) {
    const filename = stringField(row, "filename");
    const status = stringField(row, "status");
    const previousFilename = stringField(row, "previous_filename");
    const patch = stringField(row, "patch");
    const added = diffCount(row, "additions", actual);
    const removed = diffCount(row, "deletions", actual);
    if (
      !filename ||
      !status ||
      names.has(filename) ||
      (status === "renamed" && !previousFilename) ||
      diffCount(row, "changes", actual) !== added + removed ||
      !completePatch(patch, added, removed)
    ) {
      return githubAnsweredWithoutFact(
        response,
        actual,
        "pull request diff has a missing or incomplete file patch"
      );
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
    await githubAnsweredWithoutFact(
      response,
      actual,
      "pull request diff does not cover all changed files and lines"
    );
  }
  return files;
}
