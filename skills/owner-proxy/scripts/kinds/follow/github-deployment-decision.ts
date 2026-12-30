import { field, stringField } from "../../lib/json.ts";
import { type Environment, pendingEnvironments, pendingGate } from "../deployments/api.ts";
import type { GitHubDecisionCandidate } from "./github.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { deploymentAudit } from "./github-deployment-audit.ts";
import { type GitHubSource, instant, positiveId, rows, sha } from "./github-source.ts";
import type { DeploymentDecisionProbe, DeploymentPending, FollowDecision } from "./types.ts";

export interface DeploymentIdentity {
  run: number;
  attempt: number;
  head: string;
  environment: Environment;
  jobId?: number;
  jobName: string;
}

export function deploymentIdentity(source: GitHubSource, value: unknown): DeploymentIdentity {
  const run = positiveId(field(value, "run_id"));
  const attempt = positiveId(field(value, "run_attempt"));
  const id = positiveId(field(value, "environment_id"));
  const name = stringField(value, "environment");
  const head = sha(field(value, "head"));
  if (
    run !== source.item.number ||
    !attempt ||
    !id ||
    id !== source.item.environmentId ||
    !name ||
    !head
  ) {
    throw new Error(
      "GitHub deployment observation lacks the original run, attempt, head and environment"
    );
  }
  return {
    run,
    attempt,
    head,
    environment: { id, name },
    jobId: positiveId(field(value, "job_id")),
    jobName: stringField(value, "job_name"),
  };
}

interface Review {
  outcome: "approved" | "rejected";
  reviewer: string;
  body?: string;
  environments: { id: number; name: string }[];
  fingerprint: string;
}

function approvalRows(history: Record<string, unknown>[]): Review[] {
  const approvals: Review[] = [];
  for (const row of history) {
    if (row.state !== "approved" && row.state !== "rejected") continue;
    const reviewer = stringField(row.user, "login");
    const environments = rows(row.environments, "reviewed deployment environments").map((env) => {
      const id = positiveId(env.id);
      if (!id) throw new Error("GitHub approval history has a review without an environment ID");
      return { id, name: stringField(env, "name") };
    });
    if (!reviewer || !environments.length) {
      throw new Error("GitHub approval history does not identify a review's actor or environment");
    }
    const body = typeof row.comment === "string" ? row.comment : undefined;
    const ids = environments.map(({ id }) => id).sort((a, b) => a - b);
    const key = JSON.stringify([row.state, reviewer.toLowerCase(), body, ids]);
    const fingerprint = new Bun.CryptoHasher("sha256").update(key).digest("hex");
    approvals.push({ outcome: row.state, reviewer, body, environments, fingerprint });
  }
  return approvals;
}

function addedReviews(previous: string[], history: Review[]): Review[] {
  const counts = new Map<string, number>();
  for (const key of previous) counts.set(key, (counts.get(key) ?? 0) + 1);
  const added = history.filter(({ fingerprint }) => {
    const count = counts.get(fingerprint);
    if (count === undefined) return true;
    if (count === 1) counts.delete(fingerprint);
    else counts.set(fingerprint, count - 1);
    return false;
  });
  if (counts.size) throw new Error("GitHub approval history lost reviews seen while pending");
  return added;
}

async function verifyRun(source: GitHubSource, identity: DeploymentIdentity) {
  const run = await source.json(source.item.endpoint);
  if (
    field(run, "id") !== identity.run ||
    field(run, "run_attempt") !== identity.attempt ||
    field(run, "head_sha") !== identity.head
  ) {
    throw new Error("GitHub workflow run, attempt or head differs from the deployment observation");
  }
}

export async function deploymentDecision(
  source: GitHubSource,
  agent: AgentGitHub,
  entry: GitHubDecisionCandidate,
  clock: () => Date,
  previous?: DeploymentPending
): Promise<DeploymentDecisionProbe> {
  const identity = deploymentIdentity(source, entry.revision);
  const { attempt, environment, run } = identity;
  await verifyRun(source, identity);
  const historyPath = `${source.item.endpoint}/approvals?per_page=100`;
  const historyRows = await source.pages(historyPath);
  const observedAt = clock().toISOString();
  const pending = await pendingEnvironments(source, run);
  const pendingReadAt = clock().toISOString();
  await verifyRun(source, identity);

  if (
    pending.gates.some(
      (gate) => gate.environment.id === environment.id && gate.environment.name !== environment.name
    )
  ) {
    throw new Error("GitHub returned a conflicting pending deployment environment");
  }
  const history = approvalRows(historyRows);
  if (pendingGate(pending, environment)) {
    return {
      state: "pending",
      observation: {
        at: observedAt,
        read_at: pendingReadAt,
        receipt: `https://api.github.com${source.path(`${source.item.endpoint}/pending_deployments`)}`,
        reviews: history.map((review) => review.fingerprint).sort(),
      },
    };
  }
  if (!previous || !instant(previous.at) || Date.parse(previous.at) > Date.parse(observedAt)) {
    return {
      state: "unknown",
      reason: "No usable pending observation for this deployment attempt",
    };
  }

  const added = addedReviews(previous.reviews, history);
  const matching = added.filter((review) =>
    review.environments.some(({ id }) => id === environment.id)
  );
  const [review] = matching;
  if (
    matching.length !== 1 ||
    !review ||
    !review.environments.some(
      ({ id, name }) => id === environment.id && (!name || name === environment.name)
    )
  ) {
    return {
      state: "unknown",
      reason: "GitHub approval history has no unique new decision for the environment",
    };
  }
  const decision: FollowDecision = {
    kind: "deployments",
    item: entry.item,
    project: entry.project,
    revision: entry.revision,
    at: previous.at,
    outcome: review.outcome,
    receipt: `${source.item.root}/attempts/${attempt}#environment-${environment.id}`,
    reviewer: review.reviewer,
    ...(review.body !== undefined && { body: review.body }),
  };
  const interval = {
    lower: previous.at,
    upper: observedAt,
    ...(previous.read_at && { pending_read_at: previous.read_at }),
    reviewed_read_at: observedAt,
    pending_receipt: previous.receipt,
    reviewed_receipt: `https://api.github.com${source.path(historyPath)}`,
  };
  const competing = added.some(
    (other) =>
      other !== review &&
      other.outcome === review.outcome &&
      other.reviewer.toLowerCase() === review.reviewer.toLowerCase()
  );
  const audit = competing
    ? undefined
    : await deploymentAudit(agent, run, review, interval.lower, interval.upper);
  if (audit && "at" in audit) {
    return {
      state: "decided",
      decision: { ...decision, at: audit.at, audit_receipt: audit.receipt },
    };
  }
  return {
    state: "decided",
    decision: { ...decision, interval },
    ...(audit && { audit: audit.refusal }),
  };
}
