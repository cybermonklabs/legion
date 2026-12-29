import type { ProxyConfig } from "../../lib/config.ts";
import { stringField } from "../../lib/json.ts";
import { type ProjectIndex, projectInScope } from "../github/projects.ts";
import type { GitHubRead } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { repositoryName, reviewRows } from "./review-api.ts";

export function orgInScope(config: ProxyConfig, org: string): boolean {
  return config.github.orgs.some((allowed) => allowed.toLowerCase() === org.toLowerCase());
}

export function projectFor(scope: SourceScope, projects: ProjectIndex, repository: string) {
  if (!repositoryName.test(repository) || !orgInScope(scope.config, repository.split("/")[0]))
    return undefined;
  const project = projectInScope(scope, projects, repository);
  return project && !scope.excludeProjects?.includes(project) ? project : undefined;
}

export async function batches<T, R>(
  values: readonly T[],
  read: (value: T) => Promise<R>
): Promise<R[]> {
  const results: R[] = [];
  for (let index = 0; index < values.length; index += 4) {
    const batch = await Promise.allSettled(values.slice(index, index + 4).map(read));
    for (const result of batch) {
      if (result.status === "rejected") throw result.reason;
      results.push(result.value);
    }
  }
  return results;
}

export function boundedRead(read: GitHubRead): GitHubRead {
  const started = performance.now();
  let calls = 0;
  return async (...args) => {
    if (++calls > 200 || performance.now() - started >= 4 * 60_000) {
      throw new Error("GitHub review scan could not finish within its read budget");
    }
    return await read(...args);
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
