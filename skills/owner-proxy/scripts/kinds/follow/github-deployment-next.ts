import { field, stringField } from "../../lib/json.ts";
import { type Environment, runOf } from "../deployments/api.ts";
import { gateProof } from "../deployments/gate.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { authorReply, issueCommentsPath, notifyOnPull } from "./github-message.ts";
import { type GitHubSource, later, login, positiveId } from "./github-source.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

export async function onRelatedPull(
  source: GitHubSource,
  agent: AgentGitHub,
  current: unknown,
  due: FollowDue,
  mark: string,
  cause: FollowInspection["cause"],
  progressOnly = false
): Promise<FollowInspection> {
  const runOwner = login(field(current, "actor"));
  const related = field(current, "pull_requests");
  if (!runOwner || !Array.isArray(related) || related.length !== 1) return { cause };
  const number = positiveId(field(related[0], "number"));
  const repo = URL.parse(stringField(field(field(related[0], "base"), "repo"), "url"));
  if (
    !number ||
    repo?.origin !== "https://api.github.com" ||
    repo.pathname.toLowerCase() !== `/repos/${source.repository}` ||
    repo.search ||
    repo.hash
  )
    return { cause };
  const pr = await source.json(`/pulls/${number}`);
  if (field(pr, "number") !== number || login(field(pr, "user")) !== runOwner) return { cause };
  const root = `https://github.com/${source.repository}/pull/${number}`;
  const comments = await source.pages(`${issueCommentsPath(number)}?per_page=100`);
  const linked = comments.filter((entry) =>
    stringField(entry, "body")
      .split(/[\s<>()[\]"']+/)
      .some((link) => {
        const url = URL.parse(link);
        return (
          url?.origin === "https://github.com" &&
          `https://github.com${url.pathname}` === source.item.root &&
          (!url.hash || url.hash === `#environment-${source.item.environmentId}`)
        );
      })
  );
  if (due.step === "replacement_or_reply") {
    const reply = authorReply(linked, runOwner, root, due.decision.interval?.upper ?? due.since);
    if (reply) return { progress: reply };
    if (due.decision.interval && authorReply(linked, runOwner, root, due.since))
      throw new Error("The deployment owner's reply falls within the decision interval");
  }
  if (progressOnly) return {};
  return notifyOnPull(
    agent,
    comments,
    root,
    number,
    runOwner,
    `Could you share the next step for [this deployment](${source.item.root}#environment-${source.item.environmentId})?`,
    mark,
    due.decision.at,
    cause
  );
}

export async function newerWorkflowRun(
  source: GitHubSource,
  current: unknown,
  environment: Environment,
  jobName: string,
  due: FollowDue
) {
  const run = runOf(current);
  const created = encodeURIComponent(`>=${due.since}`);
  const branch = stringField(current, "head_branch");
  const origin = positiveId(field(field(current, "head_repository"), "id"));
  let overlapping = false;
  const runs = await source.pages(
    `/actions/workflows/${run.workflowId}/runs?created=${created}&per_page=100`,
    "workflow_runs",
    1000
  );
  for (const row of runs.reverse()) {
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
      !later(candidate.created, run.created) ||
      !later(candidate.created, due.since) ||
      candidate.id === run.id
    )
      continue;
    const proven = await gateProof(source, candidate, environment, false);
    if (proven.job?.name === jobName) {
      if (due.decision.interval && !later(candidate.created, due.decision.interval.upper)) {
        overlapping = true;
        continue;
      }
      return {
        at: candidate.created,
        ref: `https://github.com/${source.repository}/actions/runs/${candidate.id}/attempts/${candidate.attempt}`,
      };
    }
  }
  if (overlapping) throw new Error("A replacement deployment falls within the decision interval");
}
