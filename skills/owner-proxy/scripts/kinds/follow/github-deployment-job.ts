import { stringField } from "../../lib/json.ts";
import type { DeploymentIdentity } from "./github-deployment-decision.ts";
import { type GitHubSource, instant, positiveId } from "./github-source.ts";

export async function attemptJob(
  source: GitHubSource,
  original: DeploymentIdentity,
  attempt: number,
  jobId: number
) {
  const rows = await source.pages(
    `${source.item.endpoint}/attempts/${attempt}/jobs?per_page=100`,
    "jobs"
  );
  const jobs = rows.filter((job) => job.id === jobId);
  if (jobs.length > 1) throw new Error("GitHub returned multiple jobs for the deployment identity");
  const job = jobs[0];
  if (!job) return;
  const id = positiveId(job.id);
  const state = stringField(job, "status");
  if (
    !id ||
    !state ||
    job.run_id !== original.run ||
    job.head_sha !== original.head ||
    (job.run_attempt !== undefined && job.run_attempt !== attempt) ||
    (original.jobName && job.name !== original.jobName)
  ) {
    throw new Error("GitHub did not confirm the deployment job's run, head and attempt");
  }
  return {
    id,
    state,
    conclusion: job.conclusion,
    at: instant(job.completed_at),
    ref: `${source.item.root}/job/${id}`,
  };
}
