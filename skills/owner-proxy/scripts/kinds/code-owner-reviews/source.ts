import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { field } from "../../lib/json.ts";
import { openLedger } from "../../lib/ledger.ts";
import {
  type ProjectAmbiguities,
  type ProjectIndex,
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
import type {
  GitHubReviewDelivery,
  NamedSourceRead,
  NamedSourceResult,
  Source,
  SourceDelivery,
  SourceResult,
  SourceScope,
} from "../registry.ts";
import { readPending, reviewReadLabel } from "./pending.ts";
import { checkpointRepositoryLists } from "./repositories.ts";
import { pullTarget, repositoryName } from "./review-api.ts";
import { orgInScope, projectFor, reviewScopeKey } from "./scope.ts";
import { readWaitingReviews } from "./waiting-reviews.ts";

interface ReviewDependencies {
  read: GitHubRead;
  projects(): Promise<ProjectIndex>;
  records(config: ProxyConfig): Promise<readonly ProxyEntry[]>;
  remainingMs(): number;
}

function ownerPublications(records: readonly ProxyEntry[]): Set<string> {
  return new Set(
    records.flatMap((entry) => {
      if (
        entry.type !== "principle_update" ||
        entry.destination !== "github" ||
        !entry.principle_id ||
        typeof entry.link !== "string"
      ) {
        return [];
      }
      return pullTarget(entry.link) ? [entry.link.toLowerCase()] : [];
    })
  );
}

export function createReviewSource({
  read = readAsGitHubOwner,
  projects = projectsForGitHub,
  records = (config) => openLedger(config.ledger).readDays(),
  remainingMs = remainingGitHubSourceMs,
}: Partial<ReviewDependencies> = {}) {
  async function readWaiting(
    input: GitHubSourceScope,
    continuation?: unknown
  ): Promise<SourceResult> {
    const { scope, reportedFailure } = withGitHubReadObserver(input);
    if (scope.projects?.length === 0 || !scope.config.github.orgs.length)
      return { ok: true, count: 0, items: [] };
    try {
      const scopedRead = boundedGitHubSourceRead(read, remainingMs);
      const eventHistory = scope.namedContinuations ?? null;
      const index = await projects();
      const ambiguities: ProjectAmbiguities = {};
      const scopeKey = reviewScopeKey(scope, index, ambiguities);
      const {
        pending,
        pendingObservations,
        checked,
        history,
        previouslyFound,
        search,
        items,
        failed,
      } = await readWaitingReviews(scopedRead, scope, index, scopeKey, continuation, eventHistory);
      const failures = [...search.failures].map((error) => reportedFailure(error) ?? error);
      const unread = [...search.unread, ...failures];
      for (const key of pending) {
        const target = pullTarget(key);
        if (!target) continue;
        const label = reviewReadLabel(target, "verification");
        const error = failed.get(key);
        if (!error) {
          unread.push(label);
          continue;
        }
        const failure = `${label}: ${error}`;
        const message = reportedFailure(failure) ?? failure;
        failures.push(message);
        unread.push(message);
      }
      const repositoryLists = checkpointRepositoryLists(search.repositoryLists, true);
      const continueQueries =
        search.unread.size > 0 || search.cursors.size > 0 || repositoryLists.pending;
      const resumable = pending.size > 0 || continueQueries || search.deadline;
      const paused = resumable || failures.length > 0;
      const populationCount = previouslyFound + items.length;
      if (!resumable && failures.length && !items.length)
        return { ok: false, error: failures.join("\n") };
      if (items.length) {
        const own = ownerPublications(await records(scope.config));
        for (const item of items) if (own.has(item.item.toLowerCase())) item.ownerWait = true;
      }
      return {
        ok: true,
        count: items.length,
        items,
        ...(previouslyFound > 0 && {
          population_count: populationCount,
          ...(!paused && items.length === 0 && { emptyConfirmed: true as const }),
        }),
        ...(paused && {
          partial: {
            unread,
            ...(failures.length > 0 && { failures }),
            ...(resumable && {
              continuation: {
                version: 1,
                scope: scopeKey,
                pending: [...pending],
                ...(pendingObservations.size > 0 && {
                  pending_observations: Object.fromEntries(pendingObservations),
                }),
                checked: [...checked],
                population_count:
                  previouslyFound +
                  items.filter(({ item }) => !pending.has(item.toLowerCase())).length,
                cursors: Object.fromEntries(search.cursors),
                ...(continueQueries &&
                  repositoryLists.continuation && {
                    repository_lists: repositoryLists.continuation,
                  }),
                arrival_history: Object.fromEntries(history),
                completed: search.deadline && continueQueries ? [...search.completed] : [],
                ...(continueQueries &&
                  search.overflowed.size > 0 && {
                    overflowed: [...search.overflowed],
                  }),
              },
            }),
          },
        }),
        ...(Object.keys(ambiguities).length > 0 && { project_ambiguities: ambiguities }),
      };
    } catch (error) {
      return { ok: false, error: error instanceof Error ? error.message : String(error) };
    }
  }

  async function readGitHubEvent(
    scope: GitHubSourceScope,
    event: GitHubReviewDelivery,
    continuation?: unknown
  ): Promise<NamedSourceResult> {
    const { repository, number } = event;
    if (
      scope.projects?.length === 0 ||
      !repositoryName.test(repository) ||
      !orgInScope(scope.config, repository.split("/")[0])
    )
      return { item: null };
    const ambiguities: ProjectAmbiguities = {};
    const project = projectFor(scope, await projects(), repository, ambiguities);
    const projectAmbiguity = ambiguities[repository.toLowerCase()];
    if (!project) return { item: null, projectAmbiguity };
    if (!Number.isSafeInteger(number) || number < 1)
      throw new Error("GitHub review delivery has an invalid pull request number");
    const target = { repository, number };
    const result = await readPending(
      boundedGitHubSourceRead(read, remainingMs),
      scope.config,
      target,
      project,
      continuation,
      scope.observeGitHubRead
    );
    if (
      result.item &&
      ownerPublications(await records(scope.config)).has(result.item.item.toLowerCase())
    )
      result.item.ownerWait = true;
    return { ...result, projectAmbiguity };
  }

  function namedRead(delivery: SourceDelivery): NamedSourceRead | undefined {
    const { repository, number, at, action } = delivery;
    if (
      typeof repository !== "string" ||
      !repositoryName.test(repository) ||
      typeof number !== "number" ||
      !Number.isSafeInteger(number) ||
      number < 1 ||
      typeof at !== "string" ||
      typeof action !== "string"
    )
      return undefined;
    const projectScope = repository.toLowerCase();
    const item = `https://github.com/${projectScope}/pull/${number}`;
    const target = { repository, number };
    return {
      item,
      projectScope,
      matchesItem: (candidate) => candidate.toLowerCase() === item,
      async read(input, continuation) {
        const { scope, reportedFailure } = withGitHubReadObserver(input, item);
        try {
          const result = await readGitHubEvent(
            scope,
            { repository, number, at, action },
            continuation
          );
          const revision = result.item?.revision ?? field(result.continuation, "revision");
          const failure =
            result.failure === undefined
              ? undefined
              : (reportedFailure(`${reviewReadLabel(target, "arrival")}: ${result.failure}`) ??
                result.failure);
          return {
            ...result,
            ...(failure === undefined ? {} : { failure }),
            ...(typeof revision === "string" ? { revision } : {}),
          };
        } catch (error) {
          if (error instanceof GitHubSourceDeadline && error.path === undefined) return undefined;
          if (error instanceof Error) {
            const failure = reportedFailure(
              `${reviewReadLabel(target, "verification")}: ${error.message}`
            );
            if (failure !== undefined) return { item: null, failure };
          }
          throw error;
        }
      },
    };
  }

  function scopeWork(scope: SourceScope, readProjects = projects) {
    return scopeProjectWork(readProjects, (item, index) => {
      const target = pullTarget(item);
      return target ? projectFor(scope, index, target.repository) : undefined;
    });
  }

  const source = {
    readWaiting,
    readFull: readWaiting,
    fullFromWaiting: true,
    namedRead,
    scopeWork,
  } satisfies Omit<Source, "kind">;
  return { ...source, readGitHubEvent };
}

export const reviewSource = createReviewSource();
