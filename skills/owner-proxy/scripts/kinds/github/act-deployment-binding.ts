import { actText } from "../../lib/act-state.ts";
import type { ActContext, ActReceipt, ActWrite } from "../../lib/act-types.ts";
import { field, stringField } from "../../lib/json.ts";
import { repositoryName } from "../code-owner-reviews/review-api.ts";
import {
  configuredDeployments,
  DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  type Environment,
  instant,
  pendingEnvironmentsForAct,
  positiveId,
  type Run,
  runOf,
  sha,
} from "../deployments/api.ts";
import type { GateJob } from "../deployments/gate.ts";
import type { GitHubRead } from "./transport.ts";

export interface BoundDeployment {
  repository: string;
  path: string;
  id: number;
  attempt: number;
  head: string;
  workflow: string;
  environment: Environment;
  job: GateJob;
  state: "approved" | "rejected";
}

function bindDeployment({ entry }: ActContext): BoundDeployment {
  const item = entry.item ?? "";
  const repository = deploymentRepository(item);
  const id = positiveId(field(entry.revision, "run_id"));
  const attempt = positiveId(field(entry.revision, "run_attempt"));
  const head = sha(field(entry.revision, "head"));
  const environmentId = positiveId(field(entry.revision, "environment_id"));
  const name = stringField(entry.revision, "environment");
  const job = field(entry, "judged_job") ?? entry.revision;
  const workflow = stringField(job, "workflow_file");
  const jobId = positiveId(field(job, "job_id"));
  const jobName = stringField(job, "job_name");
  if (
    !repository ||
    !repositoryName.test(repository) ||
    !id ||
    !attempt ||
    !head ||
    !environmentId ||
    !name ||
    item !== deploymentUrl(repository, id, environmentId)
  ) {
    throw new Error("The entry does not bind a deployment run, attempt, head and environment.");
  }
  if (!workflow || !jobId || !jobName) {
    throw new Error("The judged deployment revision has no exact job binding.");
  }
  if (entry.action !== "approve" && entry.action !== "reject") {
    throw new Error("The entry does not name a deployment approval or rejection.");
  }
  return {
    repository,
    path: `/actions/runs/${id}`,
    id,
    attempt,
    head,
    workflow,
    environment: { id: environmentId, name },
    job: { id: jobId, name: jobName },
    state: entry.action === "approve" ? "approved" : "rejected",
  };
}

export function deploymentAct(ctx: ActContext, read: GitHubRead) {
  const bound = bindDeployment(ctx);
  if (!configuredDeployments(ctx.config).has(bound.repository)) {
    throw new Error("The deployment repository is no longer configured.");
  }
  return { bound, api: new DeploymentReads(ctx.config, bound.repository, read) };
}

export async function currentRun(api: DeploymentReads, id: number): Promise<Run> {
  const run = runOf(await api.json(`/actions/runs/${id}`));
  if (run.id !== id) throw new Error("GitHub returned a different workflow run.");
  return run;
}

export function changedDeploymentIdentity(run: Run, bound: BoundDeployment): string | undefined {
  if (run.head !== bound.head || run.workflowFile !== bound.workflow) {
    return "The deployment run's head or workflow file changed.";
  }
}

export function deploymentWriteSourceId(ctx: ActContext): string {
  const bound = bindDeployment(ctx);
  const expected = actText(ctx.entry);
  if (ctx.text !== expected)
    throw new Error("The deployment write does not carry the original judge's act text.");
  return `${bound.id}/${bound.environment.id}:${expected.slice(expected.lastIndexOf("\n") + 1)}`;
}

export function matchesDeploymentJob(bound: BoundDeployment, run: Run, job?: GateJob): boolean {
  return job?.name === bound.job.name && (run.attempt !== bound.attempt || job.id === bound.job.id);
}

export function deploymentReceipt(
  bound: BoundDeployment,
  sourceId: string,
  tokenId: string,
  review: Record<string, unknown>,
  run: Run,
  job?: GateJob
): ActReceipt {
  const gateLink = deploymentUrl(bound.repository, bound.id, bound.environment.id);
  return {
    source_id: sourceId,
    source_id_kind: "intent_marker",
    token_id: tokenId,
    link: gateLink,
    read_back: {
      review,
      run,
      ...(job && { job }),
      environment: bound.environment,
      judged_attempt: bound.attempt,
      ...(job
        ? { [bound.state === "approved" ? "approved_attempt" : "rejected_attempt"]: run.attempt }
        : { attempt_attribution: "unknown" }),
      write_binding: "run_and_environment",
      attempt_condition: "unsupported",
    },
  };
}

export async function pendingGate(api: DeploymentReads, id: number, gate: Environment) {
  const pending = (await pendingEnvironmentsForAct(api, id)).filter(
    ({ environment }) => environment.id === gate.id
  );
  if (pending.length > 1) throw new Error("GitHub repeated the deployment environment.");
  return pending[0];
}

export async function ownerPendingGate(api: DeploymentReads, bound: BoundDeployment) {
  const gate = await pendingGate(api, bound.id, bound.environment);
  return Boolean(gate?.owned && gate.eligible && gate.environment.name === bound.environment.name);
}

export function deploymentWrite(
  api: DeploymentReads,
  bound: BoundDeployment,
  state: BoundDeployment["state"],
  comment: string
): ActWrite {
  return {
    path: api.path(`${bound.path}/pending_deployments`),
    method: "POST",
    body: { state, environment_ids: [bound.environment.id], comment },
  };
}

export async function releasedJob(
  api: DeploymentReads,
  bound: BoundDeployment,
  attempt = bound.attempt,
  expectedJob = bound.job
) {
  const job = await api.json(`/actions/jobs/${expectedJob.id}`);
  if (
    field(job, "id") !== expectedJob.id ||
    field(job, "run_id") !== bound.id ||
    field(job, "head_sha") !== bound.head ||
    field(job, "name") !== expectedJob.name ||
    (field(job, "run_attempt") !== undefined && field(job, "run_attempt") !== attempt)
  )
    return;
  const status = stringField(job, "status");
  const conclusion = stringField(job, "conclusion");
  if (
    status === "in_progress" ||
    (status === "completed" &&
      conclusion &&
      !["cancelled", "skipped"].includes(conclusion) &&
      instant(field(job, "started_at")))
  ) {
    return { status, conclusion };
  }
}
