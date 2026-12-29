import type { Evidence } from "../../lib/judge-stages.ts";
import { type ChangedLine, lineKey, lineQuote, previewPatch } from "./patch.ts";
import type { ReviewedLine } from "./review-files.ts";
import type { ReviewEvidence } from "./reviews.ts";
import type { Comparison, Preview } from "./rule.ts";

function index(lines: readonly ReviewedLine[], keyOf: (change: ChangedLine) => string) {
  const result = new Map<string, ReviewedLine[]>();
  for (const entry of lines) {
    const key = keyOf(entry.change);
    const bucket = result.get(key);
    if (bucket) bucket.push(entry);
    else result.set(key, [entry]);
  }
  return result;
}

function position(change: ChangedLine): string {
  return JSON.stringify([lineKey(change), change.line]);
}

function context(change: ChangedLine): string {
  return JSON.stringify([lineKey(change), change.context]);
}

export function comparePreview(preview: Preview, review: ReviewEvidence): Comparison {
  const { evidence } = review;
  if (!review.onDefault) return { status: "not_merged", evidence };
  if (preview.status !== "readable")
    return { status: "incomplete", reason: preview.reason, evidence };
  let changes: ChangedLine[];
  try {
    changes = previewPatch(preview.text);
  } catch (error) {
    return {
      status: "incomplete",
      reason: `unreadable file and line evidence: ${String(error)}`,
      evidence,
    };
  }
  const byPosition = index(review.lines, position);
  const byContext = index(review.lines, context);
  const known = new Set(review.lines.map(({ change }) => lineKey(change)));
  const used = new Set<ReviewedLine>();
  const covered = new Map<string, Evidence>();
  let ambiguous: ChangedLine | undefined;
  for (const change of changes) {
    const exact = byPosition.get(position(change));
    const relocated = change.context ? byContext.get(context(change)) : undefined;
    const match =
      exact?.find((candidate) => !used.has(candidate)) ??
      (relocated?.length === 1 && !used.has(relocated[0] as ReviewedLine)
        ? relocated[0]
        : undefined);
    const quote = lineQuote(change);
    if (!match) {
      if (!known.has(lineKey(change)))
        return { status: "unreviewed", evidence: [{ link: preview.link, quote }, ...evidence] };
      ambiguous ??= change;
      continue;
    }
    used.add(match);
    const path = change.side === "+" ? change.after : change.before;
    if (!covered.has(path)) covered.set(path, { link: match.link, quote });
  }
  if (ambiguous)
    return {
      status: "incomplete",
      reason: `unreadable file and line evidence: could not place ${lineQuote(ambiguous)} in the reviewed diff`,
      evidence,
    };
  return { status: "covered", evidence: [...evidence, ...covered.values()] };
}
