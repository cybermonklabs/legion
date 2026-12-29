import { field, stringField } from "../../lib/json.ts";
import { type DeploymentReads, type Environment, instant, positiveId, type Run } from "./api.ts";

export interface GateJob {
  id: number;
  name: string;
}

export interface GateProof {
  arrived?: string;
  job?: GateJob;
}

function jobLink(repository: string, run: number, value: unknown): number | undefined {
  if (typeof value !== "string") return undefined;
  const url = URL.parse(value);
  if (url?.origin !== "https://github.com" || url.username || url.password) return undefined;
  const runPath = `/${repository}/actions/runs/${run}/job/`;
  if (!url.pathname.toLowerCase().startsWith(runPath)) return undefined;
  const job = url.pathname.slice(runPath.length);
  return /^\d+$/.test(job) ? positiveId(Number(job)) : undefined;
}

export async function gateProof(
  api: DeploymentReads,
  run: Run,
  environment: Environment,
  waiting = true
): Promise<GateProof> {
  const query = new URLSearchParams({
    sha: run.head,
    environment: environment.name,
    per_page: "100",
  });
  const deployments = await api.pages(`/deployments?${query}`);
  const links = new Map<number, string | undefined>();
  for (const deployment of deployments) {
    const id = positiveId(deployment.id);
    if (!id || deployment.sha !== run.head || deployment.environment !== environment.name) {
      throw new Error("GitHub returned a deployment outside the requested commit and environment");
    }
    for (const status of await api.pages(`/deployments/${id}/statuses?per_page=100`)) {
      if (
        status.environment !== environment.name ||
        stringField(status.creator, "login") !== "github-actions[bot]" ||
        field(status.creator, "type") !== "Bot"
      )
        continue;
      const at = instant(status.created_at);
      for (const url of [status.log_url, status.target_url]) {
        const job = jobLink(api.repository, run.id, url);
        if (!job) continue;
        const previous = links.get(job);
        const waiting = (status.state === "waiting" || status.state === "pending") && at;
        links.set(
          job,
          waiting && (!previous || Date.parse(waiting) < Date.parse(previous)) ? waiting : previous
        );
      }
    }
  }
  if (links.size === 0) return {};
  const jobs = await api.pages(
    `/actions/runs/${run.id}/attempts/${run.attempt}/jobs?per_page=100`,
    "jobs"
  );
  const matching = jobs.flatMap((job) => {
    const id = positiveId(job.id);
    const name = stringField(job, "name");
    if (
      !id ||
      !links.has(id) ||
      job.run_id !== run.id ||
      job.head_sha !== run.head ||
      !name ||
      (waiting && job.status !== "waiting") ||
      (field(job, "run_attempt") !== undefined && job.run_attempt !== run.attempt)
    )
      return [];
    return [{ id, name, status: job.status }];
  });
  const [job] = matching;
  if (matching.length !== 1 || !job) return {};
  const arrived = job.status === "waiting" ? links.get(job.id) : undefined;
  return { job: { id: job.id, name: job.name }, arrived };
}

export type DeploymentRevision = {
  run_id: number;
  run_attempt: number;
  environment_id: number;
  environment: string;
  head: string;
  workflow_file?: string;
  job_id?: number;
  job_name?: string;
};

export function deploymentRevision(
  run: Run,
  environment: Environment,
  job?: GateJob
): DeploymentRevision {
  return {
    run_id: run.id,
    run_attempt: run.attempt,
    environment_id: environment.id,
    environment: environment.name,
    head: run.head,
    ...(job && { workflow_file: run.workflowFile, job_id: job.id, job_name: job.name }),
  };
}
