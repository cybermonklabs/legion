import { field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import type { ArgumentEntry } from "../github/packets.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, instant, positiveId, sha } from "./api.ts";
import type { Landing } from "./line-provenance.ts";
import { type Range, readRange, readReviewedFiles } from "./range.ts";
import { pullComments } from "./review-comments.ts";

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
  landings: Landing[];
  evidence: Evidence[];
  ownerWords: Evidence[];
  arguments: ArgumentEntry[];
  readErrors: string[];
}

async function pullRequest(
  api: DeploymentReads,
  number: number,
  defaultBranch: string
): Promise<PullRequest> {
  const endpoint = `/pulls/${number}`;
  const pr = await api.json(endpoint);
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
    throw githubReadError(api.path(endpoint), `pull request ${number} is incomplete`);
  const merged = field(pr, "merged") === true;
  const merge = merged ? sha(field(pr, "merge_commit_sha")) : undefined;
  const mergedAt = merged ? instant(field(pr, "merged_at")) : undefined;
  if (merged && (!merge || !mergedAt))
    throw githubReadError(
      api.path(endpoint),
      `pull request ${number} has no verified merge revision`
    );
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

async function pullReviews(
  api: DeploymentReads,
  pr: PullRequest,
  output: ReviewEvidence,
  collectWords: boolean
) {
  const owner = api.config.owner.github.toLowerCase();
  const reviews = await api.pageRows(`/pulls/${pr.number}/reviews?per_page=100`);
  const latest = new Map<string, { id: number; head: unknown; state: string; time: string }>();
  if (collectWords && pr.body) {
    output.arguments.push({
      source: pr.link,
      id: `pull/${pr.number}`,
      field: "body",
      text: pr.body,
    });
  }
  for (const { row: review, path } of reviews) {
    const id = positiveId(review.id);
    const actor = stringField(review.user, "login").toLowerCase();
    const state = stringField(review, "state");
    if (state === "PENDING") continue;
    const time = instant(review.submitted_at);
    const head = sha(review.commit_id);
    if (
      !id ||
      !actor ||
      !time ||
      (state === "APPROVED" && !head) ||
      !["APPROVED", "CHANGES_REQUESTED", "DISMISSED", "COMMENTED"].includes(state)
    ) {
      throw githubReadError(path, `review metadata is incomplete for pull request ${pr.number}`);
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
      latest.set(actor, { id, state, time, head });
    }
  }
  return [...latest.values()].find(({ state, head }) => state === "APPROVED" && head === pr.head);
}

async function associatedPulls(api: DeploymentReads, commit: string) {
  const linked = await api.pageRows(`/commits/${commit}/pulls?per_page=100`);
  const numbers = new Set<number>();
  for (const { row, path } of linked) {
    const number = positiveId(row.number);
    if (!number || numbers.has(number))
      throw githubReadError(path, "returned an invalid associated pull request list");
    numbers.add(number);
  }
  return numbers;
}

export async function readReviewedChanges(
  api: DeploymentReads,
  head: string,
  branch: { name: string; tip: string },
  collectWords: boolean,
  range?: Range
): Promise<ReviewEvidence> {
  const output: ReviewEvidence = {
    landings: [],
    evidence: [],
    ownerWords: [],
    arguments: [],
    readErrors: [],
  };
  if (!range) {
    if (collectWords) {
      for (const number of await associatedPulls(api, head)) {
        const pr = await pullRequest(api, number, branch.name);
        if (pr.head !== head && pr.merge !== head) continue;
        await pullReviews(api, pr, output, true);
        await pullComments(api, pr, output);
      }
    }
    return output;
  }

  output.evidence.push({
    link: `https://github.com/${api.repository}/tree/${branch.tip}`,
    quote: `Run head ${head} is on ${branch.name}`,
  });
  const { firstParent } = range;
  const landingPositions = new Map(firstParent.map(({ id }, index) => [id, index]));
  const known = new Map<number, PullRequest>();
  const associated = [];
  for (const [index, commit] of firstParent.entries()) {
    const candidates = [];
    for (const number of await associatedPulls(api, commit.id)) {
      let pr = known.get(number);
      if (!pr) {
        pr = await pullRequest(api, number, branch.name);
        known.set(number, pr);
      }
      const landed = pr.merge === undefined ? undefined : landingPositions.get(pr.merge);
      if (pr.defaultBase && landed !== undefined && landed >= index) candidates.push(pr);
    }
    if (candidates.length > 1)
      throw new Error(`GitHub associated several merged pull requests with ${commit.id}`);
    associated.push({ commit, pr: candidates[0] });
  }

  for (let start = 0; start < associated.length; ) {
    const entry = associated[start];
    const before = entry?.commit.parents[0];
    if (!entry || !before) throw new Error("GitHub did not identify the pre-merge commit");
    const { pr } = entry;
    let end = start + 1;
    while (pr && associated[end]?.pr === pr) end++;
    const last = associated[end - 1]?.commit.id;
    if (!last || (pr && last !== pr.merge)) {
      throw new Error(
        "GitHub did not establish a contiguous landing for the reviewed pull request"
      );
    }
    const { files } =
      start === 0 && end === associated.length ? range : await readRange(api, before, last);
    const approval = pr && (await pullReviews(api, pr, output, collectWords));
    const reviewed =
      approval && pr
        ? await readReviewedFiles(api, before, pr, `${pr.link}#pullrequestreview-${approval.id}`)
        : [];
    if (pr) {
      output.evidence.push({
        link: pr.link,
        quote: `Final head ${pr.head} merged to ${branch.name} as ${pr.merge}`,
      });
      if (collectWords) await pullComments(api, pr, output);
    }
    output.landings.push({ files, reviewed });
    start = end;
  }
  return output;
}
