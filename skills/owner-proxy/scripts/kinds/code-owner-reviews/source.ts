import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { asObject, field } from "../../lib/json.ts";
import { openLedger } from "../../lib/ledger.ts";
import {
  type ProjectAmbiguities,
  type ProjectIndex,
  projectsForGitHub,
  scopeProjectWork,
} from "../github/projects.ts";
import { boundedGitHubSourceRead, remainingGitHubSourceMs } from "../github/source-deadline.ts";
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type {
  GitHubReviewDelivery,
  GitHubReviewEventResult,
  Source,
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
  async function readWaiting(scope: SourceScope, continuation?: unknown): Promise<SourceResult> {
    if (scope.projects?.length === 0 || !scope.config.github.orgs.length)
      return { ok: true, count: 0, items: [] };
    try {
      const scopedRead = boundedGitHubSourceRead(read, remainingMs);
      const eventHistory = asObject(field(continuation, "event_history"));
      const scan = eventHistory ? field(continuation, "scan") : continuation;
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
      } = await readWaitingReviews(scopedRead, scope, index, scopeKey, scan, eventHistory);
      const failures = [...search.failures];
      const unread = [...search.unread, ...failures];
      for (const key of pending) {
        const target = pullTarget(key);
        if (!target) continue;
        const label = reviewReadLabel(target, "verification");
        const error = failed.get(key);
        if (error) failures.push(`${label}: ${error}`);
        unread.push(error ? `${label}: ${error}` : label);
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
    scope: SourceScope,
    event: GitHubReviewDelivery,
    continuation?: unknown
  ): Promise<GitHubReviewEventResult> {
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

  function scopeWork(scope: SourceScope, readProjects = projects) {
    return scopeProjectWork(readProjects, (item, index) => {
      const target = pullTarget(item);
      return target ? projectFor(scope, index, target.repository) : undefined;
    });
  }

  return {
    readWaiting,
    readFull: readWaiting,
    fullFromWaiting: true,
    readGitHubEvent,
    scopeWork,
  } satisfies Omit<Source, "kind">;
}

export const reviewSource = createReviewSource();
