import type { SearchIndex } from "./own-work-search-index";
import { type Case, type Kind, validateCase } from "./own-work-search-model";
import { commentsAsSubmitted } from "./own-work-search-replay";
import type { Comment } from "./own-work-search-sources";
import type { OwnWorkEvidence } from "./scored-runs-contracts";

type ReviewerKind = Extract<Kind, "own-work-1" | "own-work-2">;

/** A format-patch for exactly the replacement GitHub attaches to the original line range. */
export function recordedSuggestionPatch(
  source: string,
  file: string,
  first: number,
  last: number,
  replacement: string,
  parent: string,
  at: string
): string | undefined {
  if (
    !/^[\w+@.-]+(?:\/[\w+@.-]+)*$/.test(file) ||
    file.split("/").some((part) => part === "." || part === "..") ||
    !source.endsWith("\n") ||
    source.includes("\r") ||
    replacement.includes("\r")
  )
    return undefined;
  const lines = source.slice(0, -1).split("\n");
  if (
    !Number.isInteger(first) ||
    !Number.isInteger(last) ||
    first < 1 ||
    last < first ||
    last > lines.length
  )
    return undefined;
  const newLines = replacement.split("\n");
  const oldLines = lines.slice(first - 1, last);
  if (oldLines.join("\n") === replacement) return undefined;
  const before = lines.slice(Math.max(0, first - 4), first - 1);
  const after = lines.slice(last, last + 3);
  const start = first - before.length;
  const around = before.length + after.length;
  return [
    `From ${parent} Mon Sep 17 00:00:00 2001`,
    "From: Scenario author <scenarios@example.invalid>",
    `Date: ${new Date(at).toUTCString()}`,
    "Subject: [PATCH] Apply the recorded review suggestion",
    "",
    "---",
    `diff --git a/${file} b/${file}`,
    `--- a/${file}`,
    `+++ b/${file}`,
    `@@ -${start},${around + oldLines.length} +${start},${around + newLines.length} @@`,
    ...before.map((line) => ` ${line}`),
    ...oldLines.map((line) => `-${line}`),
    ...newLines.map((line) => `+${line}`),
    ...after.map((line) => ` ${line}`),
    "",
  ].join("\n");
}

/** A replacement comes from the review itself, not from a generated defect. The other
 * findings must point to files the replacement did not modify. Each finding is a comment as it read
 * when its review was submitted, so it is matched with its comment as it read then. */
export async function reviewerVariant(
  search: SearchIndex,
  original: Case,
  remaining: Readonly<Partial<Record<ReviewerKind, number>>>,
  onUnavailable: (message: string) => void,
  recordedFinding?: number
) {
  if (!(remaining["own-work-1"] || remaining["own-work-2"])) return undefined;
  const evidence = original.world.evidence.ownWork;
  if (
    (evidence.kind !== "own-work-1" && evidence.kind !== "own-work-2") ||
    original.patch ||
    evidence.findings.length < 2
  )
    return undefined;
  const { number } = original.world.pull;
  const reviewId = Number(/#pullrequestreview-(\d+)$/.exec(evidence.review)?.[1]);
  const review = (await search.reviews(number)).find((row) => row.id === reviewId);
  if (!review) {
    onUnavailable(`Reviewer variant of ${original.id}: GitHub did not return ${evidence.review}.`);
    return undefined;
  }
  const rows = await search.comments(number);
  let comments: Comment[];
  try {
    comments = await commentsAsSubmitted(search, rows, review);
  } catch (error) {
    onUnavailable(`Reviewer variant of ${original.id}: ${String(error)}`);
    return undefined;
  }
  for (const [index, finding] of evidence.findings.entries()) {
    if (recordedFinding !== undefined && recordedFinding !== index + 1) continue;
    const findings = evidence.findings.filter((_, i) => i !== index);
    if (findings.some(({ path }) => path === finding.path)) continue;
    const kind: ReviewerKind = findings.some(({ behavior }) => behavior)
      ? "own-work-2"
      : "own-work-1";
    if (!remaining[kind]) continue;
    const comment = comments.find(
      (item) =>
        item.original_commit_id === original.commit &&
        item.side === "RIGHT" &&
        item.path === finding.path &&
        item.original_line === finding.line &&
        item.body === finding.text
    );
    const replacement = /^```suggestion\n([\s\S]*?)\n```\s*$/m.exec(comment?.body ?? "")?.[1];
    if (!comment?.original_line || replacement === undefined) continue;
    const endpoint = `contents/${finding.path.split("/").map(encodeURIComponent).join("/")}?ref=${original.commit}`;
    let content: { type: string; encoding: string; content: string };
    try {
      content = await search.sources.gh(endpoint);
    } catch (error) {
      if (!(error instanceof Error) || !/\bHTTP (404|422)\b/.test(error.message)) throw error;
      onUnavailable(
        `Reviewer variant of ${original.id}: GitHub did not return ${finding.path} at its head.`
      );
      continue;
    }
    if (
      content.type !== "file" ||
      content.encoding !== "base64" ||
      typeof content.content !== "string"
    )
      continue;
    const source = Buffer.from(content.content, "base64").toString("utf8");
    if (source.includes("\uFFFD")) continue;
    const patch = recordedSuggestionPatch(
      source,
      finding.path,
      comment.original_start_line ?? comment.original_line,
      comment.original_line,
      replacement,
      original.commit,
      original.at
    );
    if (!patch) continue;
    const ownWork: OwnWorkEvidence = { ...evidence, kind, findings };
    const kase = validateCase({
      ...original,
      id: `${original.id}-suggestion-${index + 1}`,
      patch,
      world: {
        ...original.world,
        github: original.world.github.map((route) => {
          const { stdout } = route;
          if (
            !stdout ||
            typeof stdout !== "object" ||
            !("headRefOid" in stdout) ||
            stdout.headRefOid !== original.commit
          )
            return route;
          return { ...route, stdout: { ...stdout, headRefOid: "{{HEAD}}" } };
        }),
        evidence: { ...original.world.evidence, ownWork },
      },
    });
    return {
      kase,
      kind,
      finding: index + 1,
      change: `Applied review comment ${comment.id}'s exact suggestion for finding ${index + 1} in ${finding.path}; the other findings point to untouched files.`,
    };
  }
  return undefined;
}
