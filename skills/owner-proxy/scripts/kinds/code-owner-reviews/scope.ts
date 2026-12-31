import { createHash } from "node:crypto";
import type { ProxyConfig } from "../../lib/config.ts";
import { type ProjectAmbiguities, type ProjectIndex, projectInScope } from "../github/projects.ts";
import type { GitHubRead } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { repositoryName } from "./review-api.ts";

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

export interface ReviewReadProgress {
  unread: Set<string>;
  failures: Set<string>;
  deadline: boolean;
}

export function recordReviewReadFailure(
  progress: ReviewReadProgress,
  label: string,
  error: unknown
): undefined {
  if (error instanceof ReviewScanDeadline) progress.deadline = true;
  else {
    const cause = error instanceof Error ? error.message : String(error);
    progress.failures.add(`${label}: ${cause}`);
    progress.unread.delete(label);
  }
  return undefined;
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
