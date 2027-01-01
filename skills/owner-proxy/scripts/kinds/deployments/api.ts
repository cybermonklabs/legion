import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, instant, listEntries, positiveId, rowOf, rows } from "./reads.ts";

export {
  DeploymentReads,
  instant,
  listEntries,
  positiveId,
  type Run,
  rows,
  runOf,
  sha,
} from "./reads.ts";

export function deploymentUrl(repository: string, run: number, environment: number): string {
  return `https://github.com/${repository}/actions/runs/${run}#environment-${environment}`;
}

export function deploymentRepository(item: string): string | undefined {
  const url = URL.parse(item);
  if (url?.origin !== "https://github.com") return undefined;
  return /^\/([\w.-]+\/[\w.-]+)\/actions\/runs\/\d+$/.exec(url.pathname)?.[1]?.toLowerCase();
}

export function configuredDeployments(config: ProxyConfig): Map<string, string> {
  const result = new Map<string, string>();
  for (const entry of config.github.deploy_repositories) {
    const repository = (typeof entry === "string" ? entry : entry.repository).toLowerCase();
    const artifact = (typeof entry === "string" ? undefined : entry.preview_artifact) ?? "preview";
    const previous = result.get(repository);
    if (previous !== undefined && previous !== artifact) {
      throw new Error(`Two deployment preview artifact names are configured for ${repository}`);
    }
    result.set(repository, artifact);
  }
  return result;
}

export type WorkflowCursor = {
  page: number | null;
  total: number | null;
  listed: number;
};

export function workflowCursor(): WorkflowCursor {
  return { page: 1, total: null, listed: 0 };
}

export async function workflowPage(api: DeploymentReads, endpoint: string, cursor: WorkflowCursor) {
  if (cursor.page === null) throw new Error("The workflow search is already complete");
  const path = api.pagePath(endpoint, cursor.page);
  const { body, next } = await api.page(endpoint, cursor.page);
  const failures: string[] = [];
  let entries: unknown[] = [];
  try {
    entries = listEntries(field(body, "workflow_runs"), "workflow_runs");
  } catch (error) {
    failures.push(String(error));
  }
  const total = field(body, "total_count");
  if (
    typeof total !== "number" ||
    !Number.isSafeInteger(total) ||
    total < 0 ||
    total >= 1000 ||
    (cursor.total !== null && cursor.total !== total)
  ) {
    failures.push("GitHub did not enumerate all workflow_runs");
  }
  if (typeof total === "number" && Number.isSafeInteger(total) && total >= 0)
    cursor.total ??= total;
  cursor.listed += entries.length;
  cursor.page = next;
  const countFailure =
    next === null && cursor.total !== null && cursor.listed !== cursor.total
      ? `GitHub returned ${cursor.listed} of ${cursor.total} workflow_runs`
      : undefined;
  if (countFailure) failures.push(countFailure);
  return { entries, failures, countFailure, path, total };
}

export type Environment = {
  id: number;
  name: string;
};

export function environmentOf(value: unknown): Environment {
  const id = positiveId(field(value, "id"));
  const name = stringField(value, "name");
  if (!id || !name) throw new Error("GitHub returned an invalid deployment environment");
  return { id, name };
}

export type PendingGate = {
  environment: Environment;
  owned: boolean;
  eligible: boolean;
  timer?: string;
};

type PendingEnvironments = {
  gates: PendingGate[];
  date: string | null;
  failures: { id?: number; reason: string }[];
};

export function pendingDeploymentEndpoint(run: number): string {
  return `/actions/runs/${run}/pending_deployments`;
}

export async function pendingEnvironments(
  api: DeploymentReads,
  run: number
): Promise<PendingEnvironments> {
  const endpoint = pendingDeploymentEndpoint(run);
  const path = api.path(endpoint);
  const { body: response, date } = await api.jsonResponse(endpoint);
  if (!Array.isArray(response))
    throw githubReadError(path, "GitHub did not return pending deployments as a list");
  const gates: PendingGate[] = [];
  const failures: { id?: number; reason: string }[] = [];
  const seen = new Set<number>();
  const duplicates = new Set<number>();
  const owner = api.config.owner.github.toLowerCase();
  for (const entry of response) {
    const id = positiveId(field(field(entry, "environment"), "id"));
    try {
      if (id !== undefined && seen.has(id)) {
        duplicates.add(id);
        throw new Error("GitHub repeated a pending deployment environment");
      }
      if (id !== undefined) seen.add(id);
      const row = rowOf(entry, "pending deployments");
      const environment = environmentOf(row.environment);
      const reviewers = rows(row.reviewers, "deployment reviewers").map(({ type, reviewer }) => {
        const name = stringField(reviewer, type === "Team" ? "slug" : "login");
        if ((type !== "User" && type !== "Team") || !name)
          throw new Error("GitHub returned an invalid reviewer");
        return { type, name };
      });
      if (typeof row.current_user_can_approve !== "boolean") {
        throw new Error("GitHub did not identify the pending deployment review eligibility");
      }
      gates.push({
        environment,
        owned: reviewers.some(({ type, name }) => type === "User" && name.toLowerCase() === owner),
        eligible: row.current_user_can_approve,
        timer: instant(row.wait_timer_started_at),
      });
    } catch (error) {
      failures.push({ id, reason: githubReadError(path, error).message });
    }
  }
  return {
    gates: gates.filter(({ environment }) => !duplicates.has(environment.id)),
    date,
    failures,
  };
}

export function pendingGate(pending: PendingEnvironments, environment: Environment) {
  const gate = pending.gates.find(
    (row) => row.environment.id === environment.id && row.environment.name === environment.name
  );
  const failure = pending.failures.find(
    ({ id }) => id === environment.id || (id === undefined && !gate)
  );
  if (failure) throw new Error(failure.reason);
  return gate;
}
