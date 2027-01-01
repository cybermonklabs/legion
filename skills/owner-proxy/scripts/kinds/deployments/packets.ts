import type { ProxyConfig } from "../../lib/config.ts";
import { field } from "../../lib/json.ts";
import type { ArchitectureAtRevision } from "../github/architecture.ts";
import { type PacketReads, withGitHubPacketReads } from "../github/packet-reads.ts";
import { type ArgumentEntry, writeGitHubPackets } from "../github/packets.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { WorkItem } from "../registry.ts";
import { configuredDeployments, DeploymentReads, pendingEnvironments, pendingGate } from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import { readDeploymentComparison } from "./compare.ts";
import { readOrder } from "./order.ts";
import { readDeploymentArchitecture } from "./packet-architecture.ts";
import { boundDeployment, readBoundRun, recheckDeploymentBinding } from "./packet-binding.ts";
import { readPreview } from "./preview.ts";
import type { ReviewEvidence } from "./reviews.ts";
import type { Comparison, DeploymentFacts, Order, Preview } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

export async function prepareDeploymentPackets(
  work: WorkItem,
  config: ProxyConfig,
  read: GitHubRead = readAsGitHubOwner
): Promise<string> {
  return withGitHubPacketReads(work, config, read, (reads) => prepare(work, config, reads));
}

async function prepare(work: WorkItem, config: ProxyConfig, reads: PacketReads) {
  const { read, live, failures, check } = reads;
  const subject = { item: work.item, revision: work.revision };
  const bound = boundDeployment(work);
  const artifact = configuredDeployments(config).get(bound.repository);
  if (artifact === undefined)
    throw new Error(`Deployment reads are not configured for ${bound.repository}`);
  const api = new DeploymentReads(config, bound.repository, read);
  const liveApi = new DeploymentReads(config, bound.repository, live);
  const comparisonOrOrderApi = new DeploymentReads(
    config,
    bound.repository,
    reads.readComparisonOrOrder
  );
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
    const run = await readBoundRun(liveApi, bound);
    const environments = await pendingEnvironments(liveApi, run.id);
    readErrors.push(
      ...environments.failures.map(
        ({ reason }) => `unreadable pending deployments for run ${run.id}: ${reason}`
      )
    );
    const pending = pendingGate(environments, bound.environment);
    if (!pending?.owned)
      throw new Error("the named environment is no longer waiting for this owner");
    await reads.bind();
    pendingVerified = true;
    preview = await readPreview(api, run, artifact, work.item, liveApi, (path, reason) =>
      reads.invalidate(path, reason, true)
    );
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
            true,
            comparisonOrOrderApi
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
          order = await readOrder(
            api,
            run,
            { ...bound.environment, job: gate.job },
            artifact,
            comparisonOrOrderApi
          );
          readErrors.push(...(order.unread ?? []));
          if (order.status !== "newest") {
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
    architecture = await readDeploymentArchitecture(
      read,
      config,
      bound.repository,
      bound.head,
      [run.workflowFile, ...paths],
      architectureErrors
    );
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
  failures.push(...readErrors);
  check();
  if (judgedJob && cannotRead === undefined && config.path && config.ledger) {
    try {
      await recheckDeploymentBinding(liveApi, bound, judgedJob, failures);
    } catch (error) {
      cannotRead = unreadable("deployment binding", error);
      failures.push(cannotRead);
    }
    if (cannotRead === undefined) await reads.recheck();
  }
  check();
  if (
    cannotRead === undefined &&
    judgedJob &&
    preview.status === "readable" &&
    order.status === "newer" &&
    order.replacement.confirmation === "approved"
  )
    reads.confirmApprovedReplacement();
  const deploymentFacts: DeploymentFacts = {
    subject,
    preview,
    comparison,
    order,
    ...(judgedJob && { judgedJob }),
  };
  return (unusedReads: readonly string[]) =>
    writeGitHubPackets(
      work,
      {
        subject: `Review the ${bound.environment.name} deployment in ${bound.repository}`,
        deploymentFacts: { ...deploymentFacts, ...(unusedReads.length && { unusedReads }) },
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
