import { stringField } from "../../lib/json.ts";
import type { DeploymentReads } from "./api.ts";
import { type ChangedLine, reviewPatch } from "./patch.ts";

export interface ReviewedLine {
  change: ChangedLine;
  link: string;
}

export async function reviewedFiles(
  api: DeploymentReads,
  pr: { number: number; changedFiles: number | undefined },
  review: string
): Promise<ReviewedLine[]> {
  const files = await api.pages(`/pulls/${pr.number}/files?per_page=100`);
  const names = new Set(files.map((file) => file.filename));
  if (
    pr.changedFiles === undefined ||
    pr.changedFiles > 3000 ||
    files.length !== pr.changedFiles ||
    names.size !== files.length
  )
    throw new Error(`GitHub did not return the complete file list for pull request ${pr.number}`);
  const lines: ReviewedLine[] = [];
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
    const changes = reviewPatch(
      file.patch,
      status === "added" ? "/dev/null" : previous || path,
      status === "removed" ? "/dev/null" : path
    );
    const additions = changes.filter(({ side }) => side === "+").length;
    if (additions !== file.additions || changes.length - additions !== file.deletions) {
      throw new Error(`GitHub file patch is truncated for ${path}`);
    }
    for (const change of changes) lines.push({ change, link: review });
  }
  return lines;
}
