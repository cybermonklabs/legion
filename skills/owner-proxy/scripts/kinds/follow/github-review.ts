import { field, stringField } from "../../lib/json.ts";
import type { GitHubDecisionCandidate } from "./github.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { authorReply, issueCommentsPath, notifyOnPull } from "./github-message.ts";
import {
  actor,
  type GitHubSource,
  instant,
  later,
  login,
  positiveId,
  rows,
  sha,
} from "./github-source.ts";
import type { FollowDecision, FollowDue, FollowInspection } from "./types.ts";

async function teamReviewer(source: GitHubSource, reviewer: string, at: string): Promise<boolean> {
  const organization = source.repository.split("/")[0];
  const teams = source.config.github.teams.map((team) => team.toLowerCase());
  if (!organization || !teams.some((team) => team.startsWith(`${organization}/`))) return false;
  const timeline = await source.pages(`/issues/${source.item.number}/events?per_page=100`);
  const requested = new Set<string>();
  for (const event of timeline) {
    const team = stringField(event.requested_team, "slug").toLowerCase();
    if (!teams.includes(`${organization}/${team}`)) continue;
    const date = instant(event.created_at);
    if (!date || later(date, at)) continue;
    if (event.event === "review_requested") requested.add(team);
    if (event.event === "review_request_removed") requested.delete(team);
  }
  for (const team of requested) {
    const response = await source.read(
      source.config,
      source.repository,
      `/orgs/${organization}/teams/${encodeURIComponent(team)}/memberships/${encodeURIComponent(reviewer)}`
    );
    if (response.status === 404) continue;
    if (!response.ok)
      throw new Error(`GitHub could not establish reviewer membership in ${organization}/${team}`);
    if (field(await response.json(), "state") === "active") return true;
  }
  return false;
}

export async function reviewDecision(
  source: GitHubSource,
  entry: GitHubDecisionCandidate
): Promise<FollowDecision | undefined> {
  if (!sha(entry.revision) || !instant(entry.arrived))
    throw new Error("GitHub review observation needs a head SHA and arrival time");
  const reviews = await source.pages(`${source.item.endpoint}/reviews?per_page=100`);
  for (const review of reviews.reverse()) {
    if (review.commit_id !== entry.revision) continue;
    const outcome =
      review.state === "APPROVED"
        ? "approved"
        : review.state === "CHANGES_REQUESTED"
          ? "changes_requested"
          : undefined;
    if (!outcome) continue;
    const at = instant(review.submitted_at);
    const reviewer = actor(review);
    const id = positiveId(review.id);
    if (!at || !reviewer || !id)
      throw new Error("GitHub review did not include a decision time, actor and ID");
    if (later(entry.arrived, at)) continue;
    if (
      reviewer !== source.config.owner.github.toLowerCase() &&
      !(await teamReviewer(source, reviewer, at))
    )
      continue;
    return {
      kind: "code_owner_reviews",
      item: entry.item,
      project: entry.project,
      revision: entry.revision,
      at,
      outcome,
      receipt: `${source.item.root}#pullrequestreview-${id}`,
    };
  }
}

async function enqueueWitness(agent: AgentGitHub, number: number, since: string, pull: string) {
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    const data = await agent.query(
      `query($owner:String!,$name:String!,$number:Int!,$after:String){
      repository(owner:$owner,name:$name){pullRequest(number:$number){
        timelineItems(first:100,after:$after,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT]){
          nodes{... on AddedToMergeQueueEvent{id createdAt}} pageInfo{hasNextPage endCursor}
        }
      }}
    }`,
      ["-F", `number=${number}`, ...(cursor ? ["-f", `after=${cursor}`] : [])]
    );
    const timeline = field(field(field(data, "repository"), "pullRequest"), "timelineItems");
    for (const event of rows(field(timeline, "nodes"), "merge queue events")) {
      const at = instant(event.createdAt);
      if (!at || !stringField(event, "id"))
        throw new Error("GitHub merge queue event lacks a time or ID");
      if (later(at, since))
        return {
          at,
          ref: `${pull}#event-${encodeURIComponent(String(event.id))}`,
          next: "merge" as const,
        };
    }
    const page = field(timeline, "pageInfo");
    const more = field(page, "hasNextPage");
    if (more === false) return;
    cursor = stringField(page, "endCursor");
    if (more !== true || !cursor || seen.has(cursor))
      throw new Error("GitHub merge queue history did not enumerate all pages");
    seen.add(cursor);
  } while (cursor);
}

export async function inspectPullRequest(
  source: GitHubSource,
  agent: AgentGitHub,
  due: FollowDue,
  mark: string
): Promise<FollowInspection> {
  const { number, root, endpoint } = source.item;
  const pr = await source.json(endpoint);
  const author = login(field(pr, "user"));
  const head = sha(field(field(pr, "head"), "sha"));
  if (field(pr, "number") !== number || !author || !head || !sha(due.decision.revision)) {
    throw new Error("GitHub did not return the requested pull request with its author and head");
  }
  const merged = instant(field(pr, "merged_at"));
  if (merged && later(merged, due.since)) return { progress: { at: merged, ref: root } };
  const closed = instant(field(pr, "closed_at"));
  if (due.step === "review_changes" && closed && later(closed, due.since))
    return { progress: { at: closed, ref: root } };
  if (due.step === "merge_or_queue") {
    const enqueued = await enqueueWitness(agent, number, due.since, root);
    if (enqueued) return { progress: enqueued };
  }
  const cause = { reason: "unresolved" as const, evidence: root };
  if (closed) return { cause };

  const comments = await source.pages(`${issueCommentsPath(number)}?per_page=100`);
  if (due.step === "review_changes") {
    const reply = authorReply(comments, author, root, due.since);
    if (reply) return { progress: reply };
    const inline = await source.pages(`${endpoint}/comments?per_page=100`);
    const inlineReply = authorReply(inline, author, root, due.since, true);
    if (inlineReply) return { progress: inlineReply };
    const events = await source.pages(`/issues/${number}/events?per_page=100`);
    for (const event of events) {
      if (event.event !== "closed") continue;
      const at = instant(event.created_at);
      const id = positiveId(event.id);
      if (!at || !id) throw new Error("GitHub pull request close event lacks a time or ID");
      if (later(at, due.since)) return { progress: { at, ref: `${root}#event-${id}` } };
    }
    if (head !== due.decision.revision) {
      const commit = await source.json(`/commits/${head}`);
      const at = instant(field(field(field(commit, "commit"), "committer"), "date"));
      if (field(commit, "sha") !== head || !at || !later(at, due.since)) {
        throw new Error(
          `GitHub pull request head moved but the new commit time could not be established for ${root}`
        );
      }
      return { progress: { at, ref: `${root}/commits/${head}` } };
    }
  }
  const receipt = URL.parse(due.decision.receipt);
  const review =
    receipt?.href.startsWith(`${root}#pullrequestreview-`) &&
    /^#pullrequestreview-[1-9]\d*$/.test(receipt.hash)
      ? receipt.href
      : root;
  const request =
    due.step === "review_changes"
      ? `Could you reply with your next step on the [requested changes](${review})?`
      : `Could you share the next step toward merging this pull request after the [approval](${review})?`;
  return notifyOnPull(agent, comments, root, number, author, request, mark, due.decision.at, cause);
}
