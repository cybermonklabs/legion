import { asObject, field } from "../../lib/json.ts";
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
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type { Source, SourceResult, SourceScope } from "../registry.ts";
import { configuredDeployments, DeploymentReads, deploymentRepository } from "./api.ts";
import {
  type DeploymentScan,
  type RepositoryProgress,
  readWaitingRepository,
  repositoryProgress,
} from "./waiting-repository.ts";

type ScanProgress = {
  version: 1;
  scope: string;
  target: number;
  repository: RepositoryProgress;
  unread: string[];
  population: number;
};

function scanProgress(scope: string, targets: number, value: unknown): ScanProgress {
  const target = field(value, "target");
  const repository = field(value, "repository");
  if (
    field(value, "version") === 1 &&
    field(value, "scope") === scope &&
    typeof target === "number" &&
    Number.isSafeInteger(target) &&
    target >= 0 &&
    target < targets &&
    asObject(field(repository, "cursor")) &&
    Array.isArray(field(repository, "seen")) &&
    Array.isArray(field(repository, "runs")) &&
    Array.isArray(field(value, "unread")) &&
    typeof field(value, "population") === "number"
  ) {
    return structuredClone(value as ScanProgress);
  }
  return {
    version: 1,
    scope,
    target: 0,
    repository: repositoryProgress(),
    unread: [],
    population: 0,
  };
}

export function createDeploymentSource(
  read: GitHubRead,
  projects: () => Promise<ProjectIndex>,
  clock: () => Date = () => new Date(),
  remainingMs: () => number = remainingGitHubSourceMs
) {
  async function readWaiting(scope: SourceScope, continuation?: unknown): Promise<SourceResult> {
    const scan: DeploymentScan = { items: new Map(), gateErrors: {}, failures: [] };
    const { items, gateErrors, failures } = scan;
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
      try {
        for (const { repository, project } of targets.slice(progress.target)) {
          const api = new DeploymentReads(scope.config, repository, scopedRead);
          await readWaitingRepository(api, scope, project, progress.repository, scan, clock);
          progress.repository = repositoryProgress();
          progress.target += 1;
        }
        scan.paused = undefined;
      } catch (error) {
        if (!(error instanceof GitHubSourceDeadline)) throw error;
        if (scan.paused && error.path !== undefined)
          deadlineFailure = `${scan.paused}: ${error.message}`;
      }
      const { paused } = scan;
      progress.unread = [...new Set([...progress.unread, ...failures])];
      const unread = paused
        ? [...progress.unread, deadlineFailure ?? `Wake deadline reached before reading ${paused}`]
        : progress.unread;
      if (deadlineFailure) failures.push(deadlineFailure);
      const population = progress.population + items.size;
      progress.population = population;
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
            ...(paused && { continuation: progress }),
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
