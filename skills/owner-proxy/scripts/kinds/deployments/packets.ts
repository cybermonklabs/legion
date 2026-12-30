import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { type ArchitectureAtRevision, readGitHubArchitecture } from "../github/architecture.ts";
import { type ArgumentEntry, writeGitHubPackets } from "../github/packets.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { WorkItem } from "../registry.ts";
import {
  configuredDeployments,
  DeploymentReads,
  deploymentRepository,
  deploymentUrl,
  pendingEnvironments,
  pendingGate,
  positiveId,
  runOf,
  sha,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import { readDeploymentComparison } from "./compare.ts";
import { readOrder } from "./order.ts";
import { readPreview } from "./preview.ts";
import type { ReviewEvidence } from "./reviews.ts";
import type { Comparison, DeploymentFacts, Order, Preview } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

function readArchitectureDocuments(read: GitHubRead, failures: string[]): GitHubRead {
  return async (...args) => {
    const [, , path, accept] = args;
    if (accept !== "application/vnd.github.raw+json") return read(...args);
    try {
      const response = await read(...args);
      if (response.status === 404) return response;
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const text = new TextDecoder("utf-8", { fatal: true }).decode(await response.arrayBuffer());
      return new Response(text);
    } catch (error) {
      failures.push(unreadable(path, error));
      return new Response(null, { status: 404 });
    }
  };
}

function boundDeployment(work: WorkItem) {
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

export async function prepareDeploymentPackets(
  work: WorkItem,
  config: ProxyConfig,
  read: GitHubRead = readAsGitHubOwner
): Promise<string> {
  const subject = { item: work.item, revision: work.revision };
  const bound = boundDeployment(work);
  const artifact = configuredDeployments(config).get(bound.repository);
  if (artifact === undefined)
    throw new Error(`Deployment reads are not configured for ${bound.repository}`);
  const api = new DeploymentReads(config, bound.repository, read);
  const args: ArgumentEntry[] = [];
  const readErrors: string[] = [];
  let architecture: ArchitectureAtRevision[] = [];
  let cannotRead: string | undefined;
  let review: ReviewEvidence | undefined;
  let judgedJob: DeploymentFacts["judgedJob"];
  let pendingVerified = false;
  let preview: Preview;
  let order: Order = { status: "unknown", reason: "unreadable gate evidence" };
  let comparison: Comparison;
  try {
    const run = runOf(await api.json(`/actions/runs/${bound.runId}`));
    if (
      run.id !== bound.runId ||
      run.attempt !== bound.attempt ||
      run.head !== bound.head ||
      run.status !== "waiting"
    ) {
      throw new Error("the waiting run no longer matches the bound revision");
    }
    const environments = await pendingEnvironments(api, run.id);
    readErrors.push(
      ...environments.failures.map(
        ({ reason }) => `unreadable pending deployments for run ${run.id}: ${reason}`
      )
    );
    const pending = pendingGate(environments, bound.environment);
    if (!pending?.owned)
      throw new Error("the named environment is no longer waiting for this owner");
    pendingVerified = true;
    preview = await readPreview(api, run, artifact, work.item);
    if (preview.status === "unreadable") readErrors.push(preview.reason);
    comparison = {
      status: "incomplete",
      reason: preview.status === "unreadable" ? preview.reason : "unreadable gate evidence",
      evidence: [],
    };
    let paths: string[] = [];
    try {
      if (!pending.eligible)
        throw new Error("GitHub did not authorize the owner to review this pending environment");
      const gate = await packetGateJob(api, run, bound.environment, true);
      const jobId = field(work.revision, "job_id");
      if (
        jobId !== undefined &&
        (gate.sourceJob?.id !== jobId ||
          gate.sourceJob?.name !== field(work.revision, "job_name") ||
          run.workflowFile !== field(work.revision, "workflow_file"))
      )
        throw new Error("the named job no longer matches the bound revision");
      if (!gate.job) throw new Error("GitHub did not bind this environment to a job");
      judgedJob = {
        workflow_file: run.workflowFile,
        environment_id: bound.environment.id,
        environment: bound.environment.name,
        job_name: gate.job.name,
        job_id: gate.job.id,
      };
      if (preview.status === "readable") {
        try {
          const result = await readDeploymentComparison(
            api,
            run,
            { ...bound.environment, job: gate.job },
            preview,
            true
          );
          review = result.review;
          args.push(...review.arguments);
          readErrors.push(...review.readErrors);
          comparison = result.comparison;
          paths = result.paths;
        } catch (error) {
          const reason = `unreadable merged review evidence: ${error instanceof Error ? error.message : String(error)}`;
          readErrors.push(reason);
          comparison = { status: "incomplete", reason, evidence: [] };
        }
        if (comparison.status !== "unreviewed") {
          order = await readOrder(api, run, { ...bound.environment, job: gate.job }, artifact);
          if (order.status !== "newest") {
            readErrors.push(...(order.unread ?? []));
            for (const candidate of order.candidates ?? []) {
              if (candidate.reason) readErrors.push(`${candidate.item}: ${candidate.reason}`);
            }
          }
        }
      }
    } catch (error) {
      const reason = `unreadable gate evidence: ${error instanceof Error ? error.message : String(error)}`;
      readErrors.push(reason);
      comparison = { status: "incomplete", reason, evidence: comparison.evidence };
    }
    const architectureErrors: string[] = [];
    try {
      architecture = await readGitHubArchitecture(
        readArchitectureDocuments(read, architectureErrors),
        config,
        bound.repository,
        bound.head,
        [run.workflowFile, ...paths]
      );
    } catch (error) {
      architectureErrors.push(unreadable("architecture revision", error));
    }
    if (architectureErrors.length) {
      readErrors.push(...architectureErrors);
      cannotRead = `Could not read the repository principles: ${architectureErrors.join("\n")}`;
    }
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    readErrors.push(reason);
    preview = { status: "unreadable", artifact, link: work.item, reason };
    comparison = { status: "incomplete", reason, evidence: [] };
  }
  const deploymentFacts: DeploymentFacts = {
    subject,
    preview,
    comparison,
    order,
    ...(judgedJob && { judgedJob }),
  };
  return writeGitHubPackets(
    work,
    {
      subject: `Review the ${bound.environment.name} deployment in ${bound.repository}`,
      deploymentFacts,
      architecture,
      cannotRead,
      preview: preview.status === "readable" ? preview.text : null,
      readErrors,
      evidence: [
        {
          link: work.item,
          text: `${pendingVerified ? "Pending approval" : "Requested review"} for ${bound.environment.name}, run attempt ${bound.attempt}, head ${bound.head}`,
        },
        {
          link: preview.link,
          text: preview.status === "readable" ? `Artifact ${artifact}` : preview.reason,
        },
        ...[...comparison.evidence, ...(review?.ownerWords ?? [])].map(({ link, quote }) => ({
          link,
          text: quote,
        })),
      ],
    },
    args
  );
}
