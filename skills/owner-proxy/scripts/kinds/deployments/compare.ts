import type { Evidence } from "../../lib/judge-stages.ts";
import { type DeploymentReads, type Run, sha } from "./api.ts";
import { readBaseline } from "./baseline.ts";
import type { GateJob } from "./gate.ts";
import { type DeployedLine, lineMatcher, traceNetChanges } from "./line-provenance.ts";
import { type ChangedLine, lineQuote, previewPatch } from "./patch.ts";
import { onDefaultBranch, readDefaultBranch, readRange } from "./range.ts";
import { readReviewedChanges } from "./reviews.ts";
import type { Comparison, Preview } from "./rule.ts";

function compareLines(
  preview: Extract<Preview, { status: "readable" }>,
  changes: ChangedLine[],
  deployed: DeployedLine[],
  evidence: Evidence[]
): Comparison {
  const match = lineMatcher(deployed, (entry) => entry.change);
  const covered = new Map<string, Evidence>();
  let ambiguous: ChangedLine | undefined;
  for (const change of changes) {
    const line = match(change);
    const quote = lineQuote(change);
    const review = line === "ambiguous" ? line : line?.review;
    if (review === undefined) {
      return { status: "unreviewed", evidence: [{ link: preview.link, quote }, ...evidence] };
    }
    if (review === "ambiguous") {
      ambiguous ??= change;
      continue;
    }
    const path = change.side === "+" ? change.after : change.before;
    const key = JSON.stringify([path, review.link]);
    if (!covered.has(key)) covered.set(key, { link: review.link, quote });
  }
  if (ambiguous) {
    return {
      status: "incomplete",
      reason: `unreadable file and line evidence: could not place ${lineQuote(ambiguous)} in the reviewed diff`,
      evidence,
    };
  }
  return { status: "covered", evidence: [...evidence, ...covered.values()] };
}

export async function readDeploymentComparison(
  api: DeploymentReads,
  run: Run,
  gate: { name: string; job?: GateJob },
  preview: Extract<Preview, { status: "readable" }>,
  collectWords: boolean,
  rangeApi = api
) {
  const branch = await readDefaultBranch(api);
  if (!(await onDefaultBranch(api, run.head, branch.tip))) {
    const review = await readReviewedChanges(api, run.head, branch, collectWords);
    const [reason] = review.readErrors;
    const comparison: Comparison = reason
      ? { status: "incomplete", reason, evidence: review.evidence }
      : { status: "not_merged", evidence: review.evidence };
    return { comparison, review, paths: [] };
  }

  const firstLine = preview.text.split("\n", 1)[0]?.replace(/\r$/, "") ?? "";
  const hasBase = firstLine.startsWith("base-commit:");
  const commit = hasBase ? sha(firstLine.slice("base-commit: ".length)) : undefined;
  if (hasBase && (!commit || firstLine !== `base-commit: ${commit}`)) {
    throw new Error("the preview base must be a full lowercase commit SHA");
  }
  const patch = hasBase ? preview.text.slice(preview.text.indexOf("\n") + 1) : preview.text;
  const changes = previewPatch(patch);
  const baseline = commit
    ? { commit, evidence: { link: preview.link, quote: `Explicit preview base ${commit}` } }
    : await readBaseline(api, run, gate, preview.created);
  const range = await readRange(rangeApi, baseline.commit, run.head);
  const review = await readReviewedChanges(api, run.head, branch, collectWords, range);
  const deployed = traceNetChanges(range.files, review.landings);
  const evidence = [baseline.evidence, ...review.evidence];
  const [reason] = review.readErrors;
  const comparison: Comparison = reason
    ? { status: "incomplete", reason, evidence }
    : compareLines(preview, changes, deployed, evidence);
  const paths = [...changes, ...deployed.map(({ change }) => change)]
    .flatMap(({ before, after }) => [before, after])
    .filter((path) => path !== "/dev/null");
  return { comparison, review, paths: [...new Set(paths)] };
}
