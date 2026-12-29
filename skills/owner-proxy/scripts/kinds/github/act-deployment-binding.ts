import type { ActCheck, ActContext, ActReceipt, ActWrite } from "../../lib/act-types.ts";
import { field, stringField } from "../../lib/json.ts";
import { repositoryName } from "../code-owner-reviews/review-api.ts";
import {
  configuredDeployments,
  DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  type Environment,
  instant,
  pendingEnvironments,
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

export function changedRun(run: Run, bound: BoundDeployment): string | undefined {
  if (run.attempt !== bound.attempt) {
    return `GitHub shows attempt ${run.attempt}. The judgement was for attempt ${bound.attempt}.`;
  }
  if (run.head !== bound.head || run.workflowFile !== bound.workflow) {
    return "The deployment run's head or workflow file changed.";
  }
}

export function deploymentReceipt(
  bound: BoundDeployment,
  review: Record<string, unknown>,
  run: Run,
  job?: GateJob
): ActReceipt {
  const id = positiveId(review.id);
  const reviewAttempt = positiveId(review.run_attempt);
  const actedAt = instant(review.submitted_at) ?? instant(review.created_at);
  const gateLink = deploymentUrl(bound.repository, bound.id, bound.environment.id);
  const sourceUrl = URL.parse(stringField(review, "html_url"));
  const link =
    sourceUrl?.origin === "https://github.com" &&
    !sourceUrl.username &&
    !sourceUrl.password &&
    sourceUrl.pathname.toLowerCase() === `/${bound.repository}${bound.path}`
      ? stringField(review, "html_url")
      : gateLink;
  return {
    source_id: id
      ? String(id)
      : `${bound.id}/${reviewAttempt ?? bound.attempt}/${bound.environment.id}:${stringField(review, "comment").split("\n").at(-1)}`,
    source_id_kind: id ? "native" : "intent_marker",
    ...(actedAt && { acted_at: actedAt }),
    link,
    read_back: {
      review,
      run,
      ...(job && { job }),
      environment: bound.environment,
      judged_attempt: bound.attempt,
      write_binding: "run_and_environment",
    },
  };
}

export function changedDeploymentReceipt(
  bound: BoundDeployment,
  run: Run,
  matches: readonly Record<string, unknown>[],
  reason: string
): ActCheck {
  const review = matches.length === 1 ? matches[0] : undefined;
  const attempt = positiveId(review?.run_attempt);
  if (review && attempt !== undefined && attempt !== bound.attempt)
    return {
      status: "stale",
      receipt: deploymentReceipt(bound, review, run),
      reason: `${reason} GitHub recorded the decision on attempt ${attempt}. No reversal was sent to the replacement attempt.`,
    };
  if (review && attempt === bound.attempt && run.attempt !== bound.attempt)
    return { status: "confirmed", receipt: deploymentReceipt(bound, review, run) };
  return {
    status: "unknown",
    reason: `${reason} GitHub did not prove which attempt received the run-level decision.`,
    read_back: {
      run,
      judged_attempt: bound.attempt,
      environment: bound.environment,
      write_binding: "run_and_environment",
      ...(review ? { review } : { matching_reviews: matches }),
    },
  };
}

export async function pendingGate(api: DeploymentReads, id: number, gate: Environment) {
  const pending = (await pendingEnvironments(api, id)).filter(
    ({ environment }) => environment.id === gate.id
  );
  if (pending.length > 1) throw new Error("GitHub repeated the deployment environment.");
  return pending[0];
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

export async function releasedJob(api: DeploymentReads, bound: BoundDeployment) {
  const job = await api.json(`/actions/jobs/${bound.job.id}`);
  if (
    field(job, "id") !== bound.job.id ||
    field(job, "run_id") !== bound.id ||
    field(job, "head_sha") !== bound.head ||
    field(job, "name") !== bound.job.name ||
    (field(job, "run_attempt") !== undefined && field(job, "run_attempt") !== bound.attempt)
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
