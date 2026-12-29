import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { DeploymentReads } from "../deployments/api.ts";

export { instant, positiveId, rows, sha } from "../deployments/api.ts";
export type { GitHubRead } from "../github/transport.ts";

const pullPath = /^\/([a-z0-9-]+\/[a-z0-9_.-]+)\/pull\/([1-9]\d*)$/i;
const runPath = /^\/([a-z0-9-]+\/[a-z0-9_.-]+)\/actions\/runs\/([1-9]\d*)$/i;

export class GitHubItem {
  readonly repository: string;
  readonly number: number;
  readonly root: string;
  readonly endpoint: string;
  readonly environmentId?: number;

  constructor(
    readonly kind: "code_owner_reviews" | "deployments",
    readonly ref: string
  ) {
    const url = URL.parse(ref);
    const pull = kind === "code_owner_reviews";
    const parts = url && (pull ? pullPath : runPath).exec(url.pathname);
    const environment = !pull && /^#environment-([1-9]\d*)$/.exec(url?.hash ?? "");
    if (
      url?.origin !== "https://github.com" ||
      url.username ||
      url.password ||
      url.search ||
      !parts?.[1] ||
      !parts[2] ||
      (pull ? url.hash : !environment)
    ) {
      throw new Error("Invalid GitHub follow-through item URL");
    }
    this.repository = parts[1].toLowerCase();
    this.number = Number(parts[2]);
    this.root = `https://github.com/${this.repository}${pull ? "/pull/" : "/actions/runs/"}${this.number}`;
    this.endpoint = `${pull ? "/pulls/" : "/actions/runs/"}${this.number}`;
    this.environmentId = environment ? Number(environment[1]) : undefined;
    if (
      !Number.isSafeInteger(this.number) ||
      (!pull && !Number.isSafeInteger(this.environmentId))
    ) {
      throw new Error("Invalid GitHub follow-through item ID");
    }
  }
}

export class GitHubSource extends DeploymentReads {
  constructor(
    readonly item: GitHubItem,
    config: ProxyConfig,
    read: ConstructorParameters<typeof DeploymentReads>[2]
  ) {
    super(config, item.repository, read);
  }
}

export function login(value: unknown): string {
  return stringField(value, "login").toLowerCase();
}

export function actor(value: unknown): string {
  return login(field(value, "user"));
}

export function later(at: string, since: string): boolean {
  return Date.parse(at) > Date.parse(since);
}
