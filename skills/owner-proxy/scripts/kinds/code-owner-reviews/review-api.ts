import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { type GitHubRead, githubPages } from "../github/transport.ts";

export const repositoryName = /^[a-z\d-]+\/(?!\.{1,2}$)[a-z\d_.-]+$/i;
export const commitSha = /^[0-9a-f]{40}$/i;

export interface PullTarget {
  repository: string;
  number: number;
}

export function pullTarget(url: string): PullTarget | undefined {
  const match = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/([1-9]\d*)$/.exec(url);
  const repository = match?.[1];
  const number = Number(match?.[2]);
  if (repository && repositoryName.test(repository) && Number.isSafeInteger(number))
    return { repository, number };
}

export function pullPath({ repository, number }: PullTarget): string {
  return `/repos/${repository}/pulls/${number}`;
}

export function pullBinding(pull: unknown, expected: PullTarget) {
  const item = stringField(pull, "html_url");
  const target = pullTarget(item);
  const base = field(pull, "base");
  const head = stringField(field(pull, "head"), "sha");
  const state = stringField(pull, "state");
  if (
    target?.repository.toLowerCase() !== expected.repository.toLowerCase() ||
    target.number !== expected.number ||
    field(pull, "number") !== expected.number ||
    !commitSha.test(head) ||
    (state !== "open" && state !== "closed")
  ) {
    throw new Error(
      `GitHub did not return the pull request bound to ${expected.repository}#${expected.number}`
    );
  }
  return { item, head, base: stringField(base, "sha"), state };
}

export async function readPull(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget
): Promise<unknown> {
  const response = await read(config, target.repository, pullPath(target));
  if (!response.ok) throw new Error(`GitHub pull request read returned HTTP ${response.status}`);
  return await response.json();
}

export async function* reviewRows(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
) {
  for await (const page of githubPages(read, config, ownerOrRepository, path)) {
    if (!Array.isArray(page)) throw new Error(`GitHub ${path.split("?")[0]} did not return a list`);
    yield* page as unknown[];
  }
}

export function teamName(team: unknown, repository: string): string {
  const slug = stringField(team, "slug");
  if (!slug) return "";
  const organization =
    stringField(field(team, "organization"), "login") ||
    /^https:\/\/(?:api\.)?github\.com\/orgs\/([^/]+)\/teams\//i.exec(
      stringField(team, "url")
    )?.[1] ||
    repository.split("/")[0];
  return `${organization}/${slug}`.toLowerCase();
}
