export const dispatchKinds = ["approvals", "questions"] as const;
export const githubKinds = ["code_owner_reviews", "deployments"] as const;
export type DispatchKind = (typeof dispatchKinds)[number];
export type GitHubKind = (typeof githubKinds)[number];
export type Kind = DispatchKind | GitHubKind;
export type Source = "dispatch" | "github";
export type Row = Record<string, unknown>;
export const dispatchLog = "/api/v2/events";
export const dispatchAsks = "/api/v2/asks";
export const dispatchIdentity = "/api/v2/me";
export const githubHistory = "github-app-deliveries";
export const githubLists = "github-rest-waiting";

export interface ReadConfig {
  url: string;
  owner: string;
  token_env: string;
}

export interface GitHubConfig extends ReadConfig {
  repositories: string[];
  deploy_repositories: string[];
  teams: string[];
  events_file: string | null;
}

export interface EvidenceItem {
  item: string;
  revision: string | null;
  source_at: string | null;
  target: string | null;
  event_id: string | null;
  last_reply_at?: string | null;
  partition?: string;
}

export interface Actor {
  kind: string;
  id: string;
  proven?: boolean;
  owner?: string;
}

export interface DispatchAnswerAct {
  session: string | null;
  token_id: string | null;
  has_personal_token: boolean;
}

export function dispatchArtifactReviewOutcome(eventType: unknown) {
  switch (eventType) {
    case "artifact.approved":
      return "approved";
    case "artifact.changes_requested":
      return "changes_requested";
  }
}

export interface HistoryEvent extends EvidenceItem {
  type: "event";
  source: Source;
  transport: string;
  scope: string;
  event_id: string;
  kind: Kind;
  action: "arrival" | "close";
  source_at: string;
  observed_at: string;
  actor: Actor | null;
  source_type: string;
  source_ref?: string;
  review_id?: string;
  approval_comment_digest?: string;
  unmatched?: true;
  answer_at?: string;
  answer_by?: string;
  answer_act?: DispatchAnswerAct | null;
}

export type Snapshot = Record<string, EvidenceItem[]>;
export interface Cursor {
  dispatch: number;
  dispatch_at: string | null;
  github: number;
  github_stream: string | null;
  github_through: string | null;
  github_offset: number;
}

export class SourceError extends Error {}

export function object(value: unknown, label: string): Row {
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new SourceError(`${label} did not contain an object`);
  }
  return value as Row;
}

export function rows(value: unknown, label: string): Row[] {
  if (!Array.isArray(value)) throw new SourceError(`${label} did not contain a list`);
  return value.map((field) => object(field, label));
}

export function text(value: unknown): string | null {
  return typeof value === "string" && value.length > 0 ? value : null;
}

export function required(value: unknown, label: string): string {
  const result = text(value);
  if (result === null) throw new SourceError(`${label} did not contain a string`);
  return result;
}

export function id(value: unknown, label: string): number {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new SourceError(`${label} did not contain a safe nonnegative integer`);
  }
  return value;
}

export function time(value: unknown, label: string): string {
  const date = required(value, label);
  if (
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(date) ||
    !Number.isFinite(Date.parse(date))
  ) {
    throw new SourceError(`${label} did not contain a UTC timestamp`);
  }
  return date;
}

export function compareTime(left: string, right: string): number {
  const second = left.slice(0, 19).localeCompare(right.slice(0, 19));
  if (second !== 0) return second;
  const nanoseconds = (value: string) =>
    Number(value.slice(19, -1).replace(".", "").padEnd(9, "0"));
  return nanoseconds(left) - nanoseconds(right);
}

export function recordTime(): string {
  return new Date().toISOString();
}

export function matching(value: unknown, owner: string): boolean {
  return text(value)?.toLowerCase() === owner.toLowerCase();
}

export function parseReadConfig(value: unknown): ReadConfig {
  const input = object(value, "source config");
  let url: URL;
  try {
    url = new URL(required(input.url, "source URL"));
  } catch {
    throw new SourceError("invalid source URL");
  }
  if (
    url.username ||
    url.password ||
    url.search ||
    url.hash ||
    (url.protocol !== "https:" && !(url.protocol === "http:" && url.hostname === "127.0.0.1"))
  ) {
    throw new SourceError(
      "source URL must use HTTPS or loopback HTTP and carry no credentials or query"
    );
  }
  const token_env = required(input.token_env, "credential environment name");
  if (!/^[A-Za-z_][A-Za-z_0-9]*$/.test(token_env))
    throw new SourceError("invalid credential environment name");
  return {
    url: url.href.replace(/\/$/, ""),
    owner: required(input.owner, "source owner"),
    token_env,
  };
}

export class ReadClient {
  constructor(
    private config: ReadConfig,
    private source: Source
  ) {}

  async get(path: string, asOf?: string): Promise<{ body: unknown; headers: Headers }> {
    const token = process.env[this.config.token_env]?.trim();
    if (!token) throw new SourceError(`${this.source} credential environment is missing`);
    const route = path.split("?")[0];
    const query = asOf ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(asOf)}` : "";
    let response: Response;
    try {
      response = await fetch(this.config.url + path + query, {
        headers: { Authorization: `Bearer ${token}`, Accept: "application/json" },
        redirect: "error",
        signal: AbortSignal.timeout(30_000),
      });
    } catch {
      throw new SourceError(`${this.source} ${route} request failed`);
    }
    if (!response.ok)
      throw new SourceError(`${this.source} ${route} returned HTTP ${response.status}`);
    if (asOf !== undefined) {
      const returned = time(response.headers.get("Dispatch-As-Of"), "Dispatch historical response");
      if (compareTime(returned, asOf) !== 0)
        throw new SourceError(`${route} did not confirm the historical cut`);
    }
    try {
      return { body: await response.json(), headers: response.headers };
    } catch {
      throw new SourceError(`${this.source} ${route} returned invalid JSON`);
    }
  }
}
