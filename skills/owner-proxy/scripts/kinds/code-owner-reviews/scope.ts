import { createHash } from "node:crypto";
import type { ProxyConfig } from "../../lib/config.ts";
import { stringField } from "../../lib/json.ts";
import { type ProjectAmbiguities, type ProjectIndex, projectInScope } from "../github/projects.ts";
import type { GitHubRead } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { repositoryName, reviewRows } from "./review-api.ts";

export function orgInScope(config: ProxyConfig, org: string): boolean {
  return config.github.orgs.some((allowed) => allowed.toLowerCase() === org.toLowerCase());
}

export function projectFor(
  scope: SourceScope,
  projects: ProjectIndex,
  repository: string,
  ambiguities?: ProjectAmbiguities
) {
  if (!repositoryName.test(repository) || !orgInScope(scope.config, repository.split("/")[0]))
    return undefined;
  return projectInScope(scope, projects, repository, ambiguities)?.project;
}

export function reviewScopeKey(
  scope: SourceScope,
  projects: ProjectIndex,
  ambiguities: ProjectAmbiguities
): string {
  const binding = [...projects.keys()]
    .sort()
    .map((repository) => [
      repository,
      projectFor(scope, projects, repository, ambiguities) ?? null,
    ]);
  return createHash("sha256")
    .update(
      JSON.stringify({
        owner: scope.config.owner.github.toLowerCase(),
        orgs: scope.config.github.orgs.map((org) => org.toLowerCase()).sort(),
        teams: scope.config.github.teams.map((team) => team.toLowerCase()).sort(),
        projects: scope.projects ? [...scope.projects].sort() : null,
        excluded: [...(scope.excludeProjects ?? [])].sort(),
        binding,
      })
    )
    .digest("hex");
}

export async function batches<T, R>(
  values: readonly T[],
  read: (value: T) => Promise<R>,
  accept: (value: T, result: R) => void,
  flush?: () => Promise<void>
): Promise<void> {
  for (let index = 0; index < values.length; index += 4) {
    const valuesInBatch = values.slice(index, index + 4);
    const batch = await Promise.allSettled(valuesInBatch.map(read));
    for (const [position, result] of batch.entries()) {
      if (result.status === "fulfilled") accept(valuesInBatch[position], result.value);
    }
    const failure =
      batch.find(
        (result) => result.status === "rejected" && !(result.reason instanceof ReviewScanDeadline)
      ) ?? batch.find((result) => result.status === "rejected");
    if (failure?.status === "rejected") throw failure.reason;
    if (flush) await flush();
  }
}

export class ReviewScanDeadline extends Error {
  constructor() {
    super("GitHub review scan could not finish within four minutes");
  }
}

export function boundedRead(read: GitHubRead): GitHubRead {
  const deadline = performance.now() + 4 * 60_000;
  return async (...args) => {
    const remaining = deadline - performance.now();
    if (remaining <= 0) throw new ReviewScanDeadline();
    const timeout = Promise.withResolvers<never>();
    const timer = setTimeout(() => timeout.reject(new ReviewScanDeadline()), remaining);
    try {
      return await Promise.race([read(...args), timeout.promise]);
    } finally {
      clearTimeout(timer);
    }
  };
}

export async function liveRepositories(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  org: string
) {
  const repositories = new Set<string>();
  for await (const row of reviewRows(
    read,
    scope.config,
    org,
    `/orgs/${org}/repos?type=all&per_page=100`
  )) {
    const repository = stringField(row, "full_name").toLowerCase();
    if (!repositoryName.test(repository) || repository.split("/")[0] !== org) {
      throw new Error("GitHub returned a repository outside the requested organization");
    }
    if (projectFor(scope, projects, repository)) repositories.add(repository);
  }
  return [...repositories];
}
