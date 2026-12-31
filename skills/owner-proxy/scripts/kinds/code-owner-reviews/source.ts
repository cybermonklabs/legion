import type { ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { asObject, field, isStrings } from "../../lib/json.ts";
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
  JsonValue,
  Source,
  SourceItem,
  SourceResult,
  SourceScope,
} from "../registry.ts";
import { ownerPublications, readPending, reviewReadLabel } from "./pending.ts";
import { checkpointRepositoryLists, recordedRepositoryLists } from "./repositories.ts";
import { pullPath, pullTarget, repositoryName } from "./review-api.ts";
import {
  batches,
  orgInScope,
  projectFor,
  ReviewScanDeadline,
  recordReviewReadFailure,
  reviewScopeKey,
} from "./scope.ts";
import { type SearchCursor, type SearchProgress, searchReviews } from "./search.ts";

interface ReviewDependencies {
  read: GitHubRead;
  projects(): Promise<ProjectIndex>;
  records(config: ProxyConfig): Promise<readonly ProxyEntry[]>;
  remainingMs(): number;
}

function recordedLists(value: unknown): Map<string, string[]> {
  return new Map(
    Object.entries(asObject(value) ?? {}).filter((pair): pair is [string, string[]] =>
      isStrings(pair[1])
    )
  );
}

function recordedCursors(value: unknown): Map<string, SearchCursor> {
  const cursors = new Map<string, SearchCursor>();
  for (const [query, row] of Object.entries(asObject(value) ?? {})) {
    const {
      page,
      count,
      seen,
      consumed = Array.isArray(seen) ? seen.length : 0,
    } = asObject(row) ?? {};
    if (
      typeof page === "number" &&
      Number.isSafeInteger(page) &&
      page > 1 &&
      typeof count === "number" &&
      Number.isSafeInteger(count) &&
      count <= 1_000 &&
      isStrings(seen) &&
      typeof consumed === "number" &&
      Number.isSafeInteger(consumed) &&
      seen.length <= consumed &&
      page <= consumed + 1 &&
      consumed < count
    )
      cursors.set(query, { page, count, consumed, seen });
  }
  return cursors;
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
      const saved =
        field(scan, "version") === 1 && field(scan, "scope") === scopeKey ? scan : undefined;
      const pendingRows = field(saved, "pending");
      const checkedRows = field(saved, "checked");
      const pending = new Set(isStrings(pendingRows) ? pendingRows : []);
      const checked = new Set(isStrings(checkedRows) ? checkedRows : []);
      const history = new Map<string, JsonValue>(
        Object.entries({
          ...asObject(field(saved, "arrival_history")),
          ...eventHistory,
        } as Record<string, JsonValue>)
      );
      for (const [key, cursor] of Object.entries(eventHistory ?? {})) {
        if (cursor === null) history.delete(key);
        else {
          checked.delete(key);
          pending.add(key);
        }
      }
      const population = field(saved, "population_count");
      const previouslyFound =
        typeof population === "number" && Number.isSafeInteger(population) && population > 0
          ? population
          : 0;
      const completed = field(saved, "completed");
      const overflowed = field(saved, "overflowed");
      const legacyMatches = recordedLists(field(saved, "matches"));
      for (const matches of legacyMatches.values())
        for (const candidate of matches) pending.add(candidate);
      const search: SearchProgress = {
        completed: new Set(isStrings(completed) ? completed : legacyMatches.keys()),
        cursors: recordedCursors(field(saved, "cursors")),
        overflowed: new Set(isStrings(overflowed) ? overflowed : []),
        repositoryLists: recordedRepositoryLists(field(saved, "repository_lists")),
        unread: new Set(),
        failures: new Set(),
        deadline: false,
      };
      const items: SourceItem[] = [];
      const failed = new Map<string, string>();
      const interrupted = new Set<string>();

      async function verifyPending() {
        const candidates = [...pending].flatMap((key) => {
          if (failed.has(key) || interrupted.has(key)) return [];
          const target = pullTarget(key);
          const project = target && projectFor(scope, index, target.repository);
          if (!target || !project || checked.has(key)) {
            pending.delete(key);
            history.delete(key);
            return [];
          }
          return [{ key, target, project }];
        });
        await batches(
          candidates,
          async ({ key, target, project }) => {
            if (search.deadline) return undefined;
            const label = reviewReadLabel(target, "arrival");
            const readCandidate: GitHubRead = (...args) =>
              scopedRead(...args).catch((error: unknown) => {
                if (error instanceof ReviewScanDeadline) {
                  const readLabel =
                    error.path === pullPath(target)
                      ? reviewReadLabel(target, "verification")
                      : label;
                  recordReviewReadFailure(search, readLabel, error);
                }
                throw error;
              });
            try {
              const result = await readPending(
                readCandidate,
                scope.config,
                target,
                project,
                history.get(key),
                scope.observeGitHubRead
              );
              if (result.failure && (!result.continuation || result.item))
                search.failures.add(`${label}: ${result.failure}`);
              if (result.continuation) {
                history.set(key, result.continuation);
                interrupted.add(key);
                if (result.item) items.push(result.item);
                return undefined;
              }
              history.delete(key);
              return result.item;
            } catch (error) {
              if (error instanceof ReviewScanDeadline) return undefined;
              failed.set(key, error instanceof Error ? error.message : String(error));
              return undefined;
            }
          },
          ({ key }, item) => {
            if (item === undefined) return;
            pending.delete(key);
            checked.add(key);
            if (item) items.push(item);
          }
        );
      }

      await verifyPending();
      await searchReviews(scopedRead, scope, index, search, async (matches) => {
        for (const candidate of matches) if (!checked.has(candidate)) pending.add(candidate);
        await verifyPending();
      });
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
      const resumable =
        pending.size > 0 || search.cursors.size > 0 || search.deadline || repositoryLists.pending;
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
                completed: continueQueries ? [...search.completed] : [],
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
