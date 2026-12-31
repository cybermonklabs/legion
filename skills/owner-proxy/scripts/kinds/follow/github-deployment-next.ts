import { field, stringField } from "../../lib/json.ts";
import {
  type Environment,
  type Run,
  runOf,
  workflowCursor,
  workflowPage,
} from "../deployments/api.ts";
import { gateProof } from "../deployments/gate.ts";
import type { AgentGitHub } from "./github-agent.ts";
import {
  authorReply,
  type CommentThread,
  issueCommentsPath,
  notifyOnThread,
  type ObservedCommentThread,
} from "./github-message.ts";
import { type GitHubSource, later, login, positiveId, sha } from "./github-source.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

function relatedPulls(source: GitHubSource, related: readonly unknown[]) {
  const pulls = new Map<number, CommentThread>();
  for (const row of related) {
    const number = positiveId(field(row, "number"));
    const repo = URL.parse(stringField(field(field(row, "base"), "repo"), "url"));
    if (
      !number ||
      repo?.origin !== "https://api.github.com" ||
      repo.pathname.toLowerCase() !== `/repos/${source.repository}` ||
      repo.search ||
      repo.hash
    )
      continue;
    pulls.set(number, {
      root: `https://github.com/${source.repository}/pull/${number}`,
      path: issueCommentsPath(number),
    });
  }
  return [...pulls.values()];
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
  const linked = field(current, "pull_requests");
  const related = Array.isArray(linked) ? linked : [];
  const pulls = relatedPulls(source, related);
  const commit = sha(field(current, "head_sha"));
  if (!commit) throw new Error("GitHub did not identify the deployment commit");
  const commitThread: CommentThread = {
    root: `https://github.com/${source.repository}/commit/${commit}`,
    path: `/commits/${commit}/comments`,
    commit,
  };
  const thread = (related.length === 1 ? pulls[0] : undefined) ?? commitThread;
  const observations = await Promise.allSettled(
    [commitThread, ...pulls].map(async (destination) => {
      const comments = await source.pages(`${destination.path}?per_page=100`);
      if (
        destination.commit &&
        comments.some((comment) => comment.commit_id !== destination.commit)
      )
        throw new Error("GitHub returned comments for a different deployment commit");
      return { ...destination, comments };
    })
  );
  const evidence: ObservedCommentThread[] = [];
  const request = `Could you share the next step for [this deployment](${source.item.root}#environment-${source.item.environmentId})?`;
  const upper = due.decision.interval?.upper ?? due.since;
  let progress: FollowInspection["progress"];
  let replyOverlaps = false;
  let readFailure: { error: unknown } | undefined;
  for (const observation of observations) {
    if (observation.status === "rejected") {
      readFailure ??= { error: observation.reason };
      continue;
    }
    const observed = observation.value;
    evidence.push(observed);
    if (!rejected) continue;
    const replies = observed.comments.filter((entry) => {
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
    const anchor = observed.commit ? "commitcomment-" : "issuecomment-";
    try {
      const reply = authorReply(replies, runOwner, observed.root, upper, anchor);
      if (reply && (!progress || later(progress.at, reply.at))) progress = reply;
      replyOverlaps ||=
        !!due.decision.interval &&
        !!authorReply(replies, runOwner, observed.root, due.since, anchor);
    } catch (error) {
      readFailure ??= { error };
    }
  }
  return {
    progress,
    replyOverlaps: !progress && replyOverlaps,
    notify: (cause: FollowInspection["cause"]) =>
      notifyOnThread(
        agent,
        evidence,
        thread,
        runOwner,
        request,
        mark,
        due.decision.at,
        cause,
        readFailure
      ),
    readFailure,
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
  const endpoint = `/actions/workflows/${run.workflowId}/runs?created=${created}&per_page=100`;
  const cursor = workflowCursor();
  const runs: { row: unknown; run: Run }[] = [];
  const rejectedBy = due.decision.interval?.upper ?? due.since;
  let readFailure: { error: unknown } | undefined;
  while (cursor.page !== null) {
    try {
      const { entries, failures } = await workflowPage(source, endpoint, cursor);
      const problem = failures[0];
      if (problem) readFailure ??= { error: new Error(problem) };
      for (const row of entries) {
        try {
          runs.push({ row, run: runOf(row) });
        } catch (error) {
          readFailure ??= { error };
        }
      }
    } catch (error) {
      readFailure ??= { error };
      break;
    }
  }
  for (const { row, run: candidate } of runs.reverse()) {
    if (!later(candidate.created, run.created) || !later(candidate.created, rejectedBy)) continue;
    try {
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
          at: candidate.created,
          ref: `https://github.com/${source.repository}/actions/runs/${candidate.id}/attempts/${candidate.attempt}`,
        };
      }
    } catch (error) {
      readFailure ??= { error };
    }
  }
  if (readFailure) throw readFailure.error;
}
