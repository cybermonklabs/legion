import { field, stringField } from "../../lib/json.ts";
import type { Evidence } from "../../lib/judge-stages.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, instant, positiveId, type Run, sha } from "./api.ts";
import type { GateJob } from "./gate.ts";

export interface Baseline {
  commit: string;
  evidence: Evidence;
}

interface Success {
  head: string;
  at: number;
  deployment: number;
  job?: { run: number; id: number; link: string };
}

function jobLink(repository: string, value: unknown): Success["job"] {
  if (typeof value !== "string") return undefined;
  const url = URL.parse(value);
  if (url?.origin !== "https://github.com" || url.username || url.password) return undefined;
  const prefix = `/${repository}/actions/runs/`;
  if (!url.pathname.toLowerCase().startsWith(prefix)) return undefined;
  const match = /^(\d+)\/job\/(\d+)$/.exec(url.pathname.slice(prefix.length));
  const run = positiveId(Number(match?.[1]));
  const id = positiveId(Number(match?.[2]));
  if (run && id) return { run, id, link: `${url.origin}${prefix}${run}/job/${id}` };
  return undefined;
}

async function priorSuccesses(api: DeploymentReads, environment: string, cutoff: number) {
  const query = new URLSearchParams({ environment, per_page: "100" });
  const successes: Success[] = [];
  const deployments = new Set<number>();
  for (const { row: entry, path } of await api.pageRows(`/deployments?${query}`)) {
    const deployment = positiveId(entry.id);
    const head = sha(entry.sha);
    const created = instant(entry.created_at);
    if (
      !deployment ||
      !head ||
      !created ||
      deployments.has(deployment) ||
      typeof entry.environment !== "string" ||
      !entry.environment
    ) {
      throw githubReadError(path, "returned incomplete deployment history");
    }
    deployments.add(deployment);
    if (entry.environment !== environment || Date.parse(created) > cutoff) continue;
    for (const { row: status, path } of await api.pageRows(
      `/deployments/${deployment}/statuses?per_page=100`
    )) {
      const state = stringField(status, "state");
      if (!state) throw githubReadError(path, "did not identify a deployment status");
      if (state !== "success") continue;
      const creator = stringField(status.creator, "login");
      const actorType = stringField(status.creator, "type");
      if (!creator || !actorType)
        throw githubReadError(path, "did not identify the author of a successful deployment");
      if (creator !== "github-actions[bot]" || actorType !== "Bot") continue;
      const completed = instant(status.created_at);
      if (!completed || Date.parse(completed) < Date.parse(created)) {
        throw githubReadError(path, "did not date a successful Actions deployment");
      }
      const at = Date.parse(completed);
      if (at > cutoff) continue;
      const targetEnvironment = stringField(status, "environment");
      if (targetEnvironment && targetEnvironment !== environment) continue;
      const log = jobLink(api.repository, status.log_url);
      const target = jobLink(api.repository, status.target_url);
      const job =
        targetEnvironment && (!log || !target || log.link === target.link)
          ? (log ?? target)
          : undefined;
      successes.push({ head, at, job, deployment });
    }
  }
  return successes.sort((a, b) => b.at - a.at);
}

export async function readBaseline(
  api: DeploymentReads,
  run: Run,
  gate: { name: string; job?: GateJob },
  previewCreated?: string
): Promise<Baseline> {
  const missing = "no immutable preview base or confirmed successful deployment";
  if (!gate.job) throw new Error(`${missing}: GitHub did not bind this environment to a job`);
  if (!previewCreated || Date.parse(previewCreated) < Date.parse(run.created))
    throw new Error(`${missing}: GitHub did not date the preview`);
  const cutoff = Date.parse(previewCreated);
  let latest: Success | undefined;
  for (const success of await priorSuccesses(api, gate.name, cutoff)) {
    if (latest && success.at < latest.at) break;
    const link = success.job;
    if (!link) throw new Error(`${missing}: an Actions success lacks a unique job link`);
    const previous = link.run === run.id ? run : await api.run(link.run);
    if (previous.id !== link.run || previous.head !== success.head) {
      throw new Error(`${missing}: deployment and workflow run disagree`);
    }
    if (previous.workflowFile !== run.workflowFile) continue;
    const endpoint = `/actions/jobs/${link.id}`;
    const job = await api.json(endpoint);
    const name = stringField(job, "name");
    const jobAttempt = field(job, "run_attempt");
    const attempt =
      positiveId(jobAttempt) ??
      (jobAttempt === undefined && previous.attempt === 1 ? 1 : undefined);
    if (
      field(job, "id") !== link.id ||
      field(job, "run_id") !== previous.id ||
      field(job, "head_sha") !== success.head ||
      !name ||
      !attempt ||
      attempt > previous.attempt
    ) {
      throw githubReadError(api.path(endpoint), `${missing}: deployment and workflow job disagree`);
    }
    if (name !== gate.job.name || (previous.id === run.id && attempt === run.attempt)) continue;
    const completed = instant(field(job, "completed_at"));
    if (
      field(job, "status") !== "completed" ||
      field(job, "conclusion") !== "success" ||
      !completed ||
      Date.parse(completed) > cutoff ||
      success.at === cutoff
    ) {
      throw githubReadError(
        api.path(endpoint),
        `${missing}: could not order the successful job before the preview`
      );
    }
    if (latest && (latest.deployment !== success.deployment || latest.job?.link !== link.link)) {
      throw new Error(`${missing}: multiple successful deployments have the same time`);
    }
    latest = success;
  }
  if (!latest?.job) throw new Error(missing);
  return {
    commit: latest.head,
    evidence: {
      link: latest.job.link,
      quote: `Last successful deployment of ${gate.job.name} to ${gate.name}: ${latest.head}`,
    },
  };
}
