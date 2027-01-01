import { asObject, field, isStrings } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import type { GitHubSourceScope } from "../github/source-observation.ts";
import type { GitHubRead } from "../github/transport.ts";
import type { JsonValue, SourceItem } from "../registry.ts";
import { readPending, reviewReadLabel } from "./pending.ts";
import { recordedRepositoryLists } from "./repository-list-checkpoint.ts";
import { pullPath, pullTarget } from "./review-api.ts";
import { batches, projectFor, ReviewScanDeadline, recordReviewReadFailure } from "./scope.ts";
import { type SearchCursor, type SearchProgress, searchReviews } from "./search.ts";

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

export async function readWaitingReviews(
  read: GitHubRead,
  scope: GitHubSourceScope,
  index: ProjectIndex,
  scopeKey: string,
  scan: unknown,
  eventHistory: Record<string, unknown> | null
) {
  const saved =
    field(scan, "version") === 1 && field(scan, "scope") === scopeKey ? scan : undefined;
  const pendingRows = field(saved, "pending");
  const checkedRows = field(saved, "checked");
  const pending = new Set(isStrings(pendingRows) ? pendingRows : []);
  const pendingObservations = new Map<string, string>();
  for (const [key, at] of Object.entries(asObject(field(saved, "pending_observations")) ?? {})) {
    if (pending.has(key) && typeof at === "string" && Number.isFinite(Date.parse(at))) {
      pendingObservations.set(key, at);
    }
  }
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
        pendingObservations.delete(key);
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
          read(...args).catch((error: unknown) => {
            if (error instanceof ReviewScanDeadline) {
              const readLabel =
                error.path === pullPath(target) ? reviewReadLabel(target, "verification") : label;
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
            scope.observeGitHubRead,
            pendingObservations.get(key)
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
        pendingObservations.delete(key);
        checked.add(key);
        if (item) items.push(item);
      }
    );
  }

  await verifyPending();
  await searchReviews(read, scope, index, search, async (matches) => {
    for (const [key, at] of matches) {
      if (checked.has(key)) continue;
      pending.add(key);
      if (!pendingObservations.has(key)) pendingObservations.set(key, at);
    }
    await verifyPending();
  });
  return { pending, pendingObservations, checked, history, previouslyFound, search, items, failed };
}
