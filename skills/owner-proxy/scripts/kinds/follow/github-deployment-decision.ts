import { field, stringField } from "../../lib/json.ts";
import type { Environment } from "../deployments/api.ts";
import type { GitHubDecisionCandidate } from "./github.ts";
import { actor, type GitHubSource, positiveId, rows, sha } from "./github-source.ts";
import type { FollowDecision } from "./types.ts";

export interface DeploymentIdentity {
  run: number;
  attempt: number;
  head: string;
  environment: Environment;
  jobId?: number;
  jobName: string;
}

export function deploymentIdentity(source: GitHubSource, value: unknown): DeploymentIdentity {
  const run = positiveId(field(value, "run_id"));
  const attempt = positiveId(field(value, "run_attempt"));
  const id = positiveId(field(value, "environment_id"));
  const name = stringField(value, "environment");
  const head = sha(field(value, "head"));
  if (
    run !== source.item.number ||
    !attempt ||
    !id ||
    id !== source.item.environmentId ||
    !name ||
    !head
  ) {
    throw new Error(
      "GitHub deployment observation lacks the original run, attempt, head and environment"
    );
  }
  return {
    run,
    attempt,
    head,
    environment: { id, name },
    jobId: positiveId(field(value, "job_id")),
    jobName: stringField(value, "job_name"),
  };
}

export async function deploymentDecision(
  source: GitHubSource,
  entry: GitHubDecisionCandidate
): Promise<FollowDecision | undefined> {
  const { environment } = deploymentIdentity(source, entry.revision);
  const history = await source.pages(`${source.item.endpoint}/approvals`);
  for (const review of history) {
    if (review.state !== "approved" && review.state !== "rejected") continue;
    const environments = rows(review.environments, "reviewed deployment environments");
    if (
      !environments.some(
        (env) => env.id === environment.id && (!env.name || env.name === environment.name)
      )
    )
      continue;
    if (!actor(review))
      throw new Error(`GitHub approval history for ${entry.item} does not identify its reviewer`);
    throw new Error(
      `GitHub approval history for ${entry.item} does not identify its decision time and run attempt`
    );
  }
  return undefined;
}
