import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import { githubAnsweredWithoutFact, githubJson } from "../github/request.ts";
import {
  type GitHubRead,
  githubPageResponses,
  githubReadError,
  githubResponsePath,
} from "../github/transport.ts";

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
    throw githubReadError(
      pullPath(expected),
      `did not return the pull request bound to ${expected.repository}#${expected.number}`
    );
  }
  return { item, head, base: stringField(base, "sha"), state };
}

export async function readPullResponse(read: GitHubRead, config: ProxyConfig, target: PullTarget) {
  const path = pullPath(target);
  const response = await read(config, target.repository, path);
  const actual = githubResponsePath(response) ?? path;
  if (!response.ok)
    throw githubReadError(actual, `pull request read returned HTTP ${response.status}`);
  const body = await githubJson(response, actual, "pull request reply is not JSON");
  return { body, date: response.headers.get("date"), path: actual };
}

export async function readPull(
  read: GitHubRead,
  config: ProxyConfig,
  target: PullTarget
): Promise<unknown> {
  return (await readPullResponse(read, config, target)).body;
}

export async function* reviewRows(
  read: GitHubRead,
  config: ProxyConfig,
  ownerOrRepository: string,
  path: string
) {
  for await (const { body, path: page, response } of githubPageResponses(
    read,
    config,
    ownerOrRepository,
    path
  )) {
    if (!Array.isArray(body))
      return githubAnsweredWithoutFact(response, page, "did not return a list");
    yield* body as unknown[];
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

export function activeReviewers(
  config: ProxyConfig,
  repository: string,
  pull: unknown
): Set<string> {
  const users = field(pull, "requested_reviewers");
  const teams = field(pull, "requested_teams");
  if (!Array.isArray(users) || !Array.isArray(teams))
    throw new Error("GitHub did not return the requested reviewers");
  const owner = config.owner.github.toLowerCase();
  const active = new Set<string>();
  for (const user of users) {
    const login = stringField(user, "login").toLowerCase();
    if (!login) throw new Error("GitHub returned a requested reviewer without a login");
    if (login === owner) active.add(login);
  }
  for (const team of teams) {
    const name = teamName(team, repository);
    if (!name) throw new Error("GitHub returned a requested team without a slug");
    if (config.github.teams.some((allowed) => allowed.toLowerCase() === name)) active.add(name);
  }
  return active;
}
