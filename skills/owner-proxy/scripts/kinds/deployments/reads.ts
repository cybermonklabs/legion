import type { ProxyConfig } from "../../lib/config.ts";
import { asObject, field, stringField } from "../../lib/json.ts";
import {
  type GitHubRead,
  githubPage,
  githubPageResponses,
  githubReadError,
  githubResponsePath,
} from "../github/transport.ts";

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

export function rowOf(value: unknown, label: string): Row {
  const row = asObject(value);
  if (!row) throw new Error(`GitHub returned an invalid ${label} entry`);
  return row;
}

export function rows(value: unknown, label: string): Row[] {
  return listEntries(value, label).map((entry) => rowOf(entry, label));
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

  pagePath(endpoint: string, page: number): string {
    return this.path(page === 1 ? endpoint : `${endpoint}&page=${page}`);
  }

  async get(endpoint: string): Promise<Response> {
    const path = this.path(endpoint);
    const result = await this.read(this.config, this.repository, path);
    if (!result.ok) {
      const observed = githubResponsePath(result) ?? path;
      throw new Error(`GitHub ${observed} returned HTTP ${result.status}`);
    }
    return result;
  }

  async jsonResponse(endpoint: string) {
    const response = await this.get(endpoint);
    const body: unknown = await response.json().catch(() => {
      throw githubReadError(this.path(endpoint), "invalid JSON");
    });
    return { body, date: response.headers.get("date") };
  }

  async json(endpoint: string): Promise<unknown> {
    return (await this.jsonResponse(endpoint)).body;
  }

  async run(id: number): Promise<Run> {
    const endpoint = `/actions/runs/${id}`;
    const value = await this.json(endpoint);
    try {
      return runOf(value);
    } catch (error) {
      throw githubReadError(this.path(endpoint), error);
    }
  }

  async page(endpoint: string, page: number) {
    const path = this.pagePath(endpoint, page);
    const { body, next } = await githubPage(this.read, this.config, this.repository, path);
    if (next !== undefined && Number(next) !== page + 1) {
      throw githubReadError(path, "nonconsecutive pagination link");
    }
    return { body, next: next === undefined ? null : Number(next) };
  }

  paginate(endpoint: string) {
    return githubPageResponses(this.read, this.config, this.repository, this.path(endpoint));
  }

  async pages(endpoint: string, list?: string): Promise<Row[]> {
    return (await this.pageRows(endpoint, list)).map(({ row }) => row);
  }

  async pageRows(endpoint: string, list?: string) {
    const accumulated: { row: Row; path: string }[] = [];
    let total: number | undefined;
    let last = this.path(endpoint);
    for await (const { body, path } of this.paginate(endpoint)) {
      last = path;
      try {
        if (list) {
          const nextTotal = field(body, "total_count");
          if (
            typeof nextTotal !== "number" ||
            !Number.isSafeInteger(nextTotal) ||
            nextTotal < 0 ||
            (total !== undefined && total !== nextTotal)
          ) {
            throw new Error(`did not enumerate all ${list}`);
          }
          total = nextTotal;
        }
        for (const row of rows(list ? field(body, list) : body, list ?? endpoint))
          accumulated.push({ row, path });
      } catch (error) {
        throw githubReadError(path, error);
      }
    }
    if (total !== undefined && accumulated.length !== total) {
      throw githubReadError(last, `returned ${accumulated.length} of ${total} ${list}`);
    }
    return accumulated;
  }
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
    started: instant(field(value, "run_started_at")),
  };
}
