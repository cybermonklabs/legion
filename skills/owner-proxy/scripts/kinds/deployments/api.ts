import type { ProxyConfig } from "../../lib/config.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import { type GitHubRead, githubPage, githubPages } from "../github/transport.ts";

type Row = Record<string, unknown>;

export function positiveId(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

export function instant(value: unknown): string | undefined {
  return typeof value === "string" &&
    /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/.test(value) &&
    Number.isFinite(Date.parse(value))
    ? value
    : undefined;
}

export function sha(value: unknown): string | undefined {
  return typeof value === "string" && /^[0-9a-f]{40}$/.test(value) ? value : undefined;
}

export function listEntries(value: unknown, label: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`GitHub did not return ${label} as a list`);
  return value;
}

function rowOf(value: unknown, label: string): Row {
  const row = asObject(value);
  if (!row) throw new Error(`GitHub returned an invalid ${label} entry`);
  return row;
}

export function rows(value: unknown, label: string): Row[] {
  return listEntries(value, label).map((entry) => rowOf(entry, label));
}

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

export class DeploymentReads {
  constructor(
    readonly config: ProxyConfig,
    readonly repository: string,
    readonly read: GitHubRead
  ) {}

  path(endpoint: string): string {
    return `/repos/${this.repository}${endpoint}`;
  }

  async get(endpoint: string): Promise<Response> {
    const result = await this.read(this.config, this.repository, this.path(endpoint));
    if (!result.ok)
      throw new Error(`GitHub ${endpoint.split("?")[0]} returned HTTP ${result.status}`);
    return result;
  }

  async json(endpoint: string): Promise<unknown> {
    return (await this.get(endpoint)).json();
  }

  async page(endpoint: string, page: number) {
    const route = page === 1 ? endpoint : `${endpoint}&page=${page}`;
    const { body, next } = await githubPage(
      this.read,
      this.config,
      this.repository,
      this.path(route)
    );
    if (next !== undefined && Number(next) !== page + 1) {
      throw new Error("GitHub returned a nonconsecutive pagination link");
    }
    return { body, next: next === undefined ? null : Number(next) };
  }

  paginate(endpoint: string) {
    return githubPages(this.read, this.config, this.repository, this.path(endpoint));
  }

  async pages(endpoint: string, list?: string, cap?: number): Promise<Row[]> {
    const accumulated: Row[] = [];
    let total: number | undefined;
    for await (const body of this.paginate(endpoint)) {
      if (list) {
        const nextTotal = field(body, "total_count");
        if (
          typeof nextTotal !== "number" ||
          !Number.isSafeInteger(nextTotal) ||
          nextTotal < 0 ||
          (total !== undefined && total !== nextTotal) ||
          (cap !== undefined && nextTotal >= cap)
        ) {
          throw new Error(`GitHub did not enumerate all ${list}`);
        }
        total = nextTotal;
      }
      accumulated.push(...rows(list ? field(body, list) : body, list ?? endpoint));
    }
    if (total !== undefined && accumulated.length !== total) {
      throw new Error(`GitHub returned ${accumulated.length} of ${total} ${list}`);
    }
    return accumulated;
  }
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
  if (next === null && cursor.total !== null && cursor.listed !== cursor.total) {
    failures.push(`GitHub returned ${cursor.listed} of ${cursor.total} workflow_runs`);
  }
  return { entries, failures };
}

export type Run = {
  id: number;
  attempt: number;
  number: number;
  workflowId: number;
  workflowFile: string;
  head: string;
  status: string;
  event: string;
  created: string;
  started?: string;
};

export function runOf(value: unknown): Run {
  rowOf(value, "workflow_runs");
  const id = positiveId(field(value, "id"));
  const attempt = positiveId(field(value, "run_attempt"));
  const number = positiveId(field(value, "run_number"));
  const workflowId = positiveId(field(value, "workflow_id"));
  const workflowFile = stringField(value, "path").split("@", 1)[0] ?? "";
  const head = sha(field(value, "head_sha"));
  const status = stringField(value, "status");
  const created = instant(field(value, "created_at"));
  const started = instant(field(value, "run_started_at"));
  if (!id || !attempt || !number || !workflowId || !workflowFile || !head || !status || !created) {
    throw new Error("GitHub returned incomplete workflow run metadata");
  }
  return {
    id,
    attempt,
    number,
    workflowId,
    workflowFile,
    head,
    status,
    created,
    event: stringField(value, "event"),
    ...(started && { started }),
  };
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
  failures: { id?: number; reason: string }[];
};

function pendingEnvironment(row: Row, owner: string, requireEligibility = false): PendingGate {
  const environment = environmentOf(row.environment);
  const reviewers = rows(row.reviewers, "deployment reviewers").map(({ type, reviewer }) => {
    const name = stringField(reviewer, type === "Team" ? "slug" : "login");
    if ((type !== "User" && type !== "Team") || !name)
      throw new Error("GitHub returned an invalid reviewer");
    return { type, name };
  });
  if (requireEligibility && typeof row.current_user_can_approve !== "boolean")
    throw new Error("GitHub did not identify the pending deployment review eligibility");
  return {
    environment,
    owned: reviewers.some(({ type, name }) => type === "User" && name.toLowerCase() === owner),
    eligible: row.current_user_can_approve === true,
    timer: instant(row.wait_timer_started_at),
  };
}

export async function pendingEnvironmentsForAct(
  api: DeploymentReads,
  run: number
): Promise<PendingGate[]> {
  const pending = rows(
    await api.json(`/actions/runs/${run}/pending_deployments`),
    "pending deployments"
  );
  const owner = api.config.owner.github.toLowerCase();
  return pending.map((row) => pendingEnvironment(row, owner));
}

export async function pendingEnvironments(
  api: DeploymentReads,
  run: number
): Promise<PendingEnvironments> {
  const entries = listEntries(
    await api.json(`/actions/runs/${run}/pending_deployments`),
    "pending deployments"
  );
  const gates: PendingGate[] = [];
  const failures: { id?: number; reason: string }[] = [];
  const seen = new Set<number>();
  const duplicates = new Set<number>();
  const owner = api.config.owner.github.toLowerCase();
  for (const entry of entries) {
    const id = positiveId(field(field(entry, "environment"), "id"));
    try {
      if (id !== undefined && seen.has(id)) {
        duplicates.add(id);
        throw new Error("GitHub repeated a pending deployment environment");
      }
      if (id !== undefined) seen.add(id);
      const row = rowOf(entry, "pending deployments");
      gates.push(pendingEnvironment(row, owner, true));
    } catch (error) {
      failures.push({ id, reason: error instanceof Error ? error.message : String(error) });
    }
  }
  return { gates: gates.filter(({ environment }) => !duplicates.has(environment.id)), failures };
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
