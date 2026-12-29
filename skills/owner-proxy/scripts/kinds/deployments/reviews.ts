import { field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import type { ArgumentEntry } from "../github/packets.ts";
import { type DeploymentReads, instant, positiveId, type Run, sha } from "./api.ts";
import { pullComments } from "./review-comments.ts";
import { type ReviewedLine, reviewedFiles } from "./review-files.ts";

interface PullRequest {
  number: number;
  link: string;
  head: string;
  merge: string | undefined;
  mergedAt: string | undefined;
  defaultBase: boolean;
  body: string;
  author: string;
  changedFiles: number | undefined;
}

export interface ReviewEvidence {
  onDefault: boolean;
  lines: ReviewedLine[];
  evidence: Evidence[];
  ownerWords: Evidence[];
  arguments: ArgumentEntry[];
}

async function pullRequest(
  api: DeploymentReads,
  number: number,
  defaultBranch: string
): Promise<PullRequest> {
  const pr = await api.json(`/pulls/${number}`);
  const head = sha(field(field(pr, "head"), "sha"));
  const base = field(pr, "base");
  const baseRepo = stringField(field(base, "repo"), "full_name").toLowerCase();
  const baseRef = stringField(base, "ref");
  const author = stringField(field(pr, "user"), "login").toLowerCase();
  if (
    !head ||
    !baseRepo ||
    !baseRef ||
    !author ||
    field(pr, "number") !== number ||
    typeof field(pr, "merged") !== "boolean"
  )
    throw new Error(`GitHub pull request ${number} is incomplete`);
  const merged = field(pr, "merged") === true;
  const merge = merged ? sha(field(pr, "merge_commit_sha")) : undefined;
  const mergedAt = merged ? instant(field(pr, "merged_at")) : undefined;
  if (merged && (!merge || !mergedAt))
    throw new Error(`GitHub pull request ${number} has no verified merge revision`);
  return {
    number,
    head,
    author,
    merge,
    mergedAt,
    defaultBase: baseRepo === api.repository && baseRef === defaultBranch,
    link: `https://github.com/${api.repository}/pull/${number}`,
    body: stringField(pr, "body"),
    changedFiles: field(pr, "changed_files") === 0 ? 0 : positiveId(field(pr, "changed_files")),
  };
}

async function ancestor(api: DeploymentReads, commit: string, tip: string): Promise<boolean> {
  if (commit === tip) return true;
  const comparison = await api.json(`/compare/${commit}...${tip}?per_page=1`);
  const status = stringField(comparison, "status");
  const mergeBase = sha(field(field(comparison, "merge_base_commit"), "sha"));
  if (
    !mergeBase ||
    !["ahead", "behind", "diverged"].includes(status) ||
    (status === "ahead") !== (mergeBase === commit)
  ) {
    throw new Error("GitHub did not establish default branch ancestry");
  }
  return status === "ahead";
}

async function pullReviews(
  api: DeploymentReads,
  pr: PullRequest,
  output: ReviewEvidence,
  collectWords: boolean
) {
  const owner = api.config.owner.github.toLowerCase();
  const reviews = await api.pages(`/pulls/${pr.number}/reviews?per_page=100`);
  const latest = new Map<string, { id: number; head: unknown; state: string; time: string }>();
  if (collectWords && pr.body) {
    output.arguments.push({
      source: pr.link,
      id: `pull/${pr.number}`,
      field: "body",
      text: pr.body,
    });
  }
  for (const review of reviews) {
    const id = positiveId(review.id);
    const actor = stringField(review.user, "login").toLowerCase();
    const state = stringField(review, "state");
    if (state === "PENDING") continue;
    const time = instant(review.submitted_at);
    if (
      !id ||
      !actor ||
      !time ||
      !["APPROVED", "CHANGES_REQUESTED", "DISMISSED", "COMMENTED"].includes(state)
    ) {
      throw new Error(`GitHub review metadata is incomplete for pull request ${pr.number}`);
    }
    const link = `${pr.link}#pullrequestreview-${id}`;
    const body = stringField(review, "body");
    if (collectWords && body) {
      if (actor === pr.author)
        output.arguments.push({ source: link, id: `review/${id}`, field: "body", text: body });
      else if (actor === owner) output.ownerWords.push({ link, quote: body });
    }
    if (!pr.mergedAt || Date.parse(time) > Date.parse(pr.mergedAt) || state === "COMMENTED")
      continue;
    const previous = latest.get(actor);
    if (
      !previous ||
      Date.parse(time) > Date.parse(previous.time) ||
      (time === previous.time && id > previous.id)
    ) {
      latest.set(actor, { id, state, time, head: review.commit_id });
    }
  }
  return [...latest.values()].find(({ state, head }) => state === "APPROVED" && head === pr.head);
}

export async function readReviewedChanges(
  api: DeploymentReads,
  run: Run,
  collectWords: boolean
): Promise<ReviewEvidence> {
  const repository = await api.json("");
  const defaultBranch = stringField(repository, "default_branch");
  if (!defaultBranch) throw new Error("GitHub did not identify the repository's default branch");
  const branch = await api.json(`/branches/${encodeURIComponent(defaultBranch)}`);
  const tip = sha(field(field(branch, "commit"), "sha"));
  if (stringField(branch, "name") !== defaultBranch || !tip)
    throw new Error("GitHub did not return the default branch tip");
  const onDefault = await ancestor(api, run.head, tip);
  const output: ReviewEvidence = {
    onDefault,
    lines: [],
    evidence: [],
    ownerWords: [],
    arguments: [],
  };
  const linked = await api.pages(`/commits/${run.head}/pulls?per_page=100`);
  const seen = new Set<number>();
  for (const row of linked) {
    const number = positiveId(row.number);
    if (!number || seen.has(number))
      throw new Error("GitHub returned an invalid associated pull request list");
    seen.add(number);
    const pr = await pullRequest(api, number, defaultBranch);
    if (pr.head !== run.head && pr.merge !== run.head) continue;
    const landed =
      pr.defaultBase &&
      !!pr.merge &&
      (pr.merge === run.head ? onDefault : await ancestor(api, pr.merge, tip));
    if (landed) {
      output.onDefault = true;
      output.evidence.push({
        link: pr.link,
        quote: `Final head ${pr.head} merged to ${defaultBranch} as ${pr.merge}`,
      });
    }
    if (landed || collectWords) {
      const approval = await pullReviews(api, pr, output, collectWords);
      if (landed && approval) {
        for (const line of await reviewedFiles(
          api,
          pr,
          `${pr.link}#pullrequestreview-${approval.id}`
        ))
          output.lines.push(line);
      }
    }
    if (collectWords) await pullComments(api, pr, output);
  }
  if (onDefault)
    output.evidence.push({
      link: `https://github.com/${api.repository}/tree/${tip}`,
      quote: `Run head ${run.head} is on ${defaultBranch}`,
    });
  return output;
}
