import { field, stringField } from "../../lib/json.ts";
import { type Environment, runOf } from "../deployments/api.ts";
import { gateProof } from "../deployments/gate.ts";
import type { AgentGitHub } from "./github-agent.ts";
import {
  authorReply,
  type CommentThread,
  issueCommentsPath,
  notifyOnThread,
} from "./github-message.ts";
import { type GitHubSource, instant, later, login, positiveId } from "./github-source.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

async function relatedPull(
  source: GitHubSource,
  current: unknown,
  runOwner: string
): Promise<CommentThread | undefined> {
  const related = field(current, "pull_requests");
  if (!Array.isArray(related) || related.length !== 1) return;
  const number = positiveId(field(related[0], "number"));
  const repo = URL.parse(stringField(field(field(related[0], "base"), "repo"), "url"));
  if (
    !number ||
    repo?.origin !== "https://api.github.com" ||
    repo.pathname.toLowerCase() !== `/repos/${source.repository}` ||
    repo.search ||
    repo.hash
  )
    return;
  const pr = await source.json(`/pulls/${number}`);
  if (field(pr, "number") !== number || login(field(pr, "user")) !== runOwner) return;
  return {
    root: `https://github.com/${source.repository}/pull/${number}`,
    path: issueCommentsPath(number),
  };
}

export async function deploymentHandoff(
  source: GitHubSource,
  agent: AgentGitHub,
  current: unknown,
  due: FollowDue,
  mark: string
) {
  const runOwner = login(field(current, "actor"));
  if (!/^[a-z\d](?:[a-z\d-]*[a-z\d])?$/i.test(runOwner)) return;
  const rejected = due.step === "replacement_or_reply";
  let thread = await relatedPull(source, current, runOwner);
  if (!thread && rejected) {
    const commit = runOf(current).head;
    thread = {
      root: `https://github.com/${source.repository}/commit/${commit}`,
      path: `/commits/${commit}/comments`,
      commit,
    };
  }
  if (!thread) return;
  const { root, path, commit } = thread;
  const comments = await source.pages(`${path}?per_page=100`);
  if (commit && comments.some((comment) => comment.commit_id !== commit))
    throw new Error("GitHub returned comments for a different deployment commit");
  const request = `Could you share the next step for [this deployment](${source.item.root}#environment-${source.item.environmentId})?`;
  const linked = comments.filter((entry) => {
    const body = stringField(entry, "body");
    const reminder = /^@[a-z\d-]+ (.+)\r?\n\r?\n<!-- [\w-]+ -->$/i.exec(body.trimEnd());
    if (reminder?.[1] === request) return false;
    return body.split(/[\s<>()[\]"']+/).some((link) => {
      const url = URL.parse(link);
      return (
        url?.origin === "https://github.com" &&
        `https://github.com${url.pathname}` === source.item.root &&
        url.hash === `#environment-${source.item.environmentId}`
      );
    });
  });
  const upper = due.decision.interval?.upper ?? due.since;
  const anchor = commit ? "commitcomment-" : "issuecomment-";
  const progress = rejected ? authorReply(linked, runOwner, root, upper, anchor) : undefined;
  return {
    progress,
    replyOverlaps:
      rejected &&
      !progress &&
      !!due.decision.interval &&
      !!authorReply(linked, runOwner, root, due.since, anchor),
    notify: (cause: FollowInspection["cause"]) =>
      notifyOnThread(
        agent,
        comments,
        { root, path, commit },
        runOwner,
        request,
        mark,
        due.decision.at,
        cause
      ),
  };
}

export async function newerWorkflowRun(
  source: GitHubSource,
  current: unknown,
  environment: Environment,
  getJobName: () => Promise<string | undefined>,
  due: FollowDue
) {
  const run = runOf(current);
  const created = encodeURIComponent(`>=${due.since}`);
  const branch = stringField(current, "head_branch");
  const origin = positiveId(field(field(current, "head_repository"), "id"));
  const runs = await source.pages(
    `/actions/workflows/${run.workflowId}/runs?created=${created}&per_page=100`,
    "workflow_runs",
    1000
  );
  const rejectedBy = due.decision.interval?.upper ?? due.since;
  let readFailure: { error: unknown } | undefined;
  for (const row of runs.reverse()) {
    const createdAt = instant(row.created_at);
    if (!createdAt || !later(createdAt, run.created) || !later(createdAt, rejectedBy)) continue;
    try {
      const candidate = runOf(row);
      const related =
        branch && origin
          ? stringField(row, "head_branch") === branch &&
            positiveId(field(field(row, "head_repository"), "id")) === origin
          : candidate.head === run.head;
      if (
        !related ||
        candidate.workflowFile !== run.workflowFile ||
        candidate.workflowId !== run.workflowId ||
        candidate.id === run.id
      )
        continue;
      const jobName = await getJobName();
      if (!jobName) break;
      const proven = await gateProof(source, candidate, environment, false);
      if (proven.job?.name === jobName) {
        return {
          at: createdAt,
          ref: `https://github.com/${source.repository}/actions/runs/${candidate.id}/attempts/${candidate.attempt}`,
        };
      }
    } catch (error) {
      readFailure ??= { error };
    }
  }
  if (readFailure) throw readFailure.error;
}
