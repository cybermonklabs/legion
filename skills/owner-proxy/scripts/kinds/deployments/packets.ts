import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { type ArchitectureAtRevision, readGitHubArchitecture } from "../github/architecture.ts";
import { type ArgumentEntry, writeGitHubPackets } from "../github/packets.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { WorkItem } from "../registry.ts";
import {
  configuredDeployments,
  DeploymentReads,
  deploymentUrl,
  pendingEnvironments,
  positiveId,
  runOf,
  sha,
} from "./api.ts";
import { comparePreview } from "./compare.ts";
import { readOrder } from "./order.ts";
import { readPreview } from "./preview.ts";
import { type ReviewEvidence, readReviewedChanges } from "./reviews.ts";
import type { Comparison, DeploymentFacts, Order, Preview } from "./rule.ts";
import { packetGateJob } from "./workflow-job.ts";

function boundDeployment(work: WorkItem) {
  const link = URL.parse(work.item);
  const parts = link && /^\/([\w.-]+\/[\w.-]+)\/actions\/runs\/(\d+)$/.exec(link.pathname);
  const runId = positiveId(field(work.revision, "run_id"));
  const attempt = positiveId(field(work.revision, "run_attempt"));
  const environmentId = positiveId(field(work.revision, "environment_id"));
  const environment = stringField(work.revision, "environment");
  const head = sha(field(work.revision, "head"));
  const repository = parts?.[1]?.toLowerCase();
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
    const pending = (await pendingEnvironments(api, run.id)).find(
      ({ environment }) =>
        environment.id === bound.environment.id && environment.name === bound.environment.name
    );
    if (!pending?.owned)
      throw new Error("the named environment is no longer waiting for this owner");
    preview = await readPreview(api, run, artifact, work.item);
    try {
      review = await readReviewedChanges(api, run, true);
      args.push(...review.arguments);
      comparison = comparePreview(preview, review);
    } catch (error) {
      const reason = `unreadable merged review evidence: ${error instanceof Error ? error.message : String(error)}`;
      readErrors.push(reason);
      comparison = { status: "incomplete", reason, evidence: [] };
    }
    const paths = review?.lines.flatMap(({ change }) => [change.before, change.after]) ?? [];
    try {
      architecture = await readGitHubArchitecture(read, config, bound.repository, bound.head, [
        run.workflowFile,
        ...paths,
      ]);
    } catch (error) {
      cannotRead = `Could not read the repository principles: ${error instanceof Error ? error.message : String(error)}`;
    }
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
      if (preview.status === "readable" && comparison.status !== "unreviewed") {
        order = await readOrder(api, run, { ...bound.environment, job: gate.job }, artifact);
      }
    } catch (error) {
      const reason = `unreadable gate evidence: ${error instanceof Error ? error.message : String(error)}`;
      readErrors.push(reason);
      comparison = { status: "incomplete", reason, evidence: comparison.evidence };
    }
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error);
    preview = { status: "unreadable", artifact, link: work.item, reason };
    comparison = { status: "incomplete", reason, evidence: [] };
  }
  const deploymentFacts: DeploymentFacts = { subject, preview, comparison, order };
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
          text: `Pending approval for ${bound.environment.name}, run attempt ${bound.attempt}, head ${bound.head}`,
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
