import { field } from "../../lib/json.ts";
import {
  type ProjectAmbiguities,
  type ProjectIndex,
  projectInScope,
  projectsForGitHub,
  scopeProjectWork,
} from "../github/projects.ts";
import {
  boundedGitHubSourceRead,
  GitHubSourceDeadline,
  remainingGitHubSourceMs,
} from "../github/source-deadline.ts";
import { type GitHubSourceScope, withGitHubReadObserver } from "../github/source-observation.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { Source, SourceResult, SourceScope } from "../registry.ts";
import { configuredDeployments, DeploymentReads, deploymentRepository } from "./api.ts";
import {
  type RepositoryProgress,
  repositoryProgress,
  resumeRepository,
} from "./repository-checkpoint.ts";
import { type DeploymentScan, readWaitingRepository } from "./waiting-repository.ts";

type ScanProgress = {
  version: 2;
  scope: string;
  repositories: (RepositoryProgress | null)[];
  population: number;
  completed?: Record<number, number>;
  cutoff?: { index: number; rotate?: true };
};

function scanProgress(scope: string, targets: number, value: unknown): ScanProgress {
  const progress: ScanProgress = {
    version: 2,
    scope,
    repositories: Array.from({ length: targets }, repositoryProgress),
    population: 0,
  };
  const version = field(value, "version");
  const population = field(value, "population");
  if (field(value, "scope") !== scope || typeof population !== "number") return progress;
  const repositories = field(value, "repositories");
  if (version === 2 && Array.isArray(repositories) && repositories.length === targets) {
    return structuredClone(value as ScanProgress);
  }
  const target = field(value, "target");
  if (
    version === 1 &&
    typeof target === "number" &&
    Number.isSafeInteger(target) &&
    target >= 0 &&
    target < targets
  ) {
    const repository = resumeRepository(structuredClone(field(value, "repository")));
    if (repository) {
      const unread = field(value, "unread");
      if (Array.isArray(unread) && unread.length > 0) {
        if (repository.cursor.page !== 1 || repository.runs.length > 0) {
          repository.refreshAfterResume = true;
        }
      } else {
        progress.repositories.fill(null, 0, target);
      }
      progress.cutoff = { index: target };
      progress.repositories[target] = repository;
      progress.population = population;
    }
  }
  return progress;
}

export function createDeploymentSource(
  read: GitHubRead,
  projects: () => Promise<ProjectIndex>,
  clock: () => Date = () => new Date(),
  remainingMs: () => number = remainingGitHubSourceMs
) {
  async function readWaiting(
    input: GitHubSourceScope,
    continuation?: unknown
  ): Promise<SourceResult> {
    const { scope, reportedFailure } = withGitHubReadObserver(input);
    const scan: DeploymentScan = { items: new Map(), gateErrors: {}, failures: [] };
    const { items, gateErrors } = scan;
    const ambiguities: ProjectAmbiguities = {};
    try {
      const repositories = configuredDeployments(scope.config);
      if (!repositories.size || scope.projects?.length === 0)
        return { ok: true, count: 0, items: [] };
      const projectMap = await projects();
      const targets = [...repositories.keys()].flatMap((repository) => {
        const project = projectInScope(scope, projectMap, repository, ambiguities)?.project;
        return project === undefined ? [] : [{ repository, project }];
      });
      const scopeKey = JSON.stringify([scope.config.owner.github.toLowerCase(), targets]);
      const progress = scanProgress(scopeKey, targets.length, continuation);
      const scopedRead = boundedGitHubSourceRead(read, remainingMs);
      let deadlineFailure: string | undefined;
      const completed = progress.completed ?? {};
      progress.completed = completed;
      const previousCutoff = progress.cutoff;
      progress.cutoff = undefined;
      const start = previousCutoff
        ? (previousCutoff.index + (previousCutoff.rotate ? 1 : 0)) % targets.length
        : 0;
      let interrupted = start;
      try {
        for (let offset = 0; offset < targets.length; offset++) {
          const index = (start + offset) % targets.length;
          const { repository, project } = targets[index];
          const saved = progress.repositories[index];
          if (!saved && previousCutoff && !previousCutoff.rotate) continue;
          const checkpoint = saved ?? repositoryProgress();
          interrupted = index;
          progress.repositories[index] = checkpoint;
          const api = new DeploymentReads(scope.config, repository, scopedRead);
          if (await readWaitingRepository(api, scope, project, checkpoint, scan, clock)) {
            progress.repositories[index] = null;
            completed[index] = checkpoint.observed?.length ?? 0;
          }
        }
        scan.paused = undefined;
      } catch (error) {
        if (!(error instanceof GitHubSourceDeadline)) throw error;
        progress.cutoff = {
          index: interrupted,
          ...(error.path !== undefined && previousCutoff && { rotate: true as const }),
        };
        if (scan.paused && error.path !== undefined)
          deadlineFailure = `${scan.paused}: ${error.message}`;
      }
      const { paused } = scan;
      if (deadlineFailure) scan.failures.push(deadlineFailure);
      const failures = [...new Set(scan.failures)].map((error) => reportedFailure(error) ?? error);
      const unread = [...failures];
      if (paused && !deadlineFailure) unread.push(`Wake deadline reached before reading ${paused}`);
      const incomplete = progress.repositories.some((checkpoint) => checkpoint !== null);
      const population = Math.max(
        progress.population,
        progress.repositories.reduce(
          (count, checkpoint, index) =>
            count + (checkpoint ? (checkpoint.observed?.length ?? 0) : (completed[index] ?? 0)),
          0
        )
      );
      return {
        ok: true,
        count: items.size,
        items: [...items.values()],
        ...(population !== items.size && { population_count: population }),
        ...(!unread.length && items.size === 0 && { emptyConfirmed: true as const }),
        ...(unread.length > 0 && {
          partial: {
            unread,
            ...(failures.length > 0 && { failures }),
            ...(incomplete && { continuation: progress }),
          },
        }),
        ...(Object.keys(gateErrors).length > 0 && { gate_errors: gateErrors }),
        ...(Object.keys(ambiguities).length > 0 && { project_ambiguities: ambiguities }),
      };
    } catch (error) {
      return { ok: false, error: error instanceof Error ? error.message : String(error) };
    }
  }

  function scopeWork(scope: SourceScope, readProjects = projects) {
    let repositories: ReadonlyMap<string, string> | undefined;
    return scopeProjectWork(readProjects, (item, index) => {
      repositories ??= configuredDeployments(scope.config);
      const repository = deploymentRepository(item);
      return repository && repositories.has(repository)
        ? projectInScope(scope, index, repository)?.project
        : undefined;
    });
  }

  return { readWaiting, readFull: readWaiting, scopeWork } satisfies Omit<Source, "kind">;
}

export const deploymentSource = createDeploymentSource(readAsGitHubOwner, projectsForGitHub);
