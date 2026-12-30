import { field, stringField } from "../../lib/json.ts";
import type { WorkItem } from "../registry.ts";
import {
  type DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  pendingEnvironments,
  pendingGate,
  positiveId,
  runOf,
  sha,
} from "./api.ts";
import type { JudgedDeploymentJob } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

export function boundDeployment(work: WorkItem) {
  const runId = positiveId(field(work.revision, "run_id"));
  const attempt = positiveId(field(work.revision, "run_attempt"));
  const environmentId = positiveId(field(work.revision, "environment_id"));
  const environment = stringField(work.revision, "environment");
  const head = sha(field(work.revision, "head"));
  const repository = deploymentRepository(work.item);
  if (
    !repository ||
    !runId ||
    !attempt ||
    !environmentId ||
    !environment ||
    !head ||
    work.item !== deploymentUrl(repository, runId, environmentId)
  ) {
    throw new Error("The deployment work item does not bind a GitHub run and environment revision");
  }
  return {
    repository,
    runId,
    attempt,
    environment: { id: environmentId, name: environment },
    head,
  };
}

type DeploymentBinding = ReturnType<typeof boundDeployment>;

export async function readBoundRun(api: DeploymentReads, bound: DeploymentBinding) {
  const run = runOf(await api.json(`/actions/runs/${bound.runId}`));
  if (
    run.id !== bound.runId ||
    run.attempt !== bound.attempt ||
    run.head !== bound.head ||
    run.status !== "waiting"
  ) {
    throw new Error("the waiting run no longer matches the bound revision");
  }
  return run;
}

export async function recheckDeploymentBinding(
  live: DeploymentReads,
  bound: DeploymentBinding,
  judged: JudgedDeploymentJob,
  failures: string[]
) {
  const run = await readBoundRun(live, bound);
  const environments = await pendingEnvironments(live, run.id);
  failures.push(...environments.failures.map(({ reason }) => reason));
  const pending = pendingGate(environments, bound.environment);
  if (!pending?.owned || !pending.eligible)
    throw new Error("the named environment is no longer waiting for the owner to act");
  const { job } = await packetGateJob(live, run, bound.environment, true);
  if (
    job?.id !== judged.job_id ||
    job.name !== judged.job_name ||
    run.workflowFile !== judged.workflow_file
  )
    throw new Error("the deployment job changed while preparing the packet");
}
