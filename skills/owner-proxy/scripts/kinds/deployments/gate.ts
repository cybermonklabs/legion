import { field, stringField } from "../../lib/json.ts";
import {
  type DeploymentReads,
  type Environment,
  instant,
  positiveId,
  type Run,
  rows,
} from "./api.ts";

export interface GateJob {
  id: number;
  name: string;
}

export interface GateProof {
  arrived?: string;
  job?: GateJob;
}

export type GateProofProgress = {
  deploymentPage: number | null;
  deployments: number[];
  seenDeployments: number[];
  statusPage: number;
  links: Record<number, string | null>;
  jobPage: number | null;
  jobTotal: number | null;
  jobsListed: number;
  matches: { id: number; name: string; arrived?: string }[];
};

export function gateProofProgress(): GateProofProgress {
  return {
    deploymentPage: 1,
    deployments: [],
    seenDeployments: [],
    statusPage: 1,
    links: {},
    jobPage: 1,
    jobTotal: null,
    jobsListed: 0,
    matches: [],
  };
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
  waiting = true,
  progress = gateProofProgress()
): Promise<GateProof> {
  const query = new URLSearchParams({
    sha: run.head,
    environment: environment.name,
    per_page: "100",
  });
  while (progress.deployments.length || progress.deploymentPage !== null) {
    if (!progress.deployments.length && progress.deploymentPage !== null) {
      const { body, next } = await api.page(`/deployments?${query}`, progress.deploymentPage);
      for (const deployment of rows(body, "deployments")) {
        const id = positiveId(deployment.id);
        if (
          !id ||
          deployment.sha !== run.head ||
          deployment.environment !== environment.name ||
          progress.seenDeployments.includes(id)
        ) {
          throw new Error(
            "GitHub returned an invalid or repeated deployment for the commit and environment"
          );
        }
        progress.seenDeployments.push(id);
        progress.deployments.push(id);
      }
      progress.deploymentPage = next;
    }
    const [id] = progress.deployments;
    if (id === undefined) continue;
    const { body, next } = await api.page(
      `/deployments/${id}/statuses?per_page=100`,
      progress.statusPage
    );
    for (const status of rows(body, "deployment statuses")) {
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
        const previous = progress.links[job];
        const pending = (status.state === "waiting" || status.state === "pending") && at;
        progress.links[job] =
          pending && (!previous || Date.parse(pending) < Date.parse(previous))
            ? pending
            : (previous ?? null);
      }
    }
    progress.statusPage = next ?? 1;
    if (next === null) progress.deployments.shift();
  }
  if (!Object.keys(progress.links).length) return {};
  const endpoint = `/actions/runs/${run.id}/attempts/${run.attempt}/jobs?per_page=100`;
  while (progress.jobPage !== null) {
    const { body, next } = await api.page(endpoint, progress.jobPage);
    const total = field(body, "total_count");
    if (
      typeof total !== "number" ||
      !Number.isSafeInteger(total) ||
      total < 0 ||
      (progress.jobTotal !== null && progress.jobTotal !== total)
    ) {
      throw new Error("GitHub did not enumerate all jobs");
    }
    progress.jobTotal = total;
    const jobs = rows(field(body, "jobs"), "jobs");
    progress.jobsListed += jobs.length;
    for (const job of jobs) {
      const id = positiveId(job.id);
      const name = stringField(job, "name");
      if (
        !id ||
        progress.links[id] === undefined ||
        job.run_id !== run.id ||
        job.head_sha !== run.head ||
        !name ||
        (waiting && job.status !== "waiting") ||
        (job.run_attempt !== undefined && job.run_attempt !== run.attempt)
      )
        continue;
      const arrived = job.status === "waiting" ? (progress.links[id] ?? undefined) : undefined;
      if (progress.matches.length < 2) progress.matches.push({ id, name, arrived });
    }
    progress.jobPage = next;
  }
  if (progress.jobsListed !== progress.jobTotal) {
    throw new Error(`GitHub returned ${progress.jobsListed} of ${progress.jobTotal} jobs`);
  }
  const [job] = progress.matches;
  if (progress.matches.length !== 1 || !job) return {};
  return { job: { id: job.id, name: job.name }, arrived: job.arrived };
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
