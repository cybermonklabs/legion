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
import { type GitHubRead, readAsGitHubOwner } from "../github/transport.ts";
import type {
  GitHubReviewDelivery,
  GitHubReviewEventResult,
  Source,
  SourceItem,
  SourceResult,
  SourceScope,
} from "../registry.ts";
import { ownerPublications, readPending } from "./pending.ts";
import { pullTarget, repositoryName } from "./review-api.ts";
import {
  batches,
  boundedRead,
  orgInScope,
  projectFor,
  ReviewScanDeadline,
  reviewScopeKey,
} from "./scope.ts";
import { type SearchProgress, searchReviews } from "./search.ts";

interface ReviewDependencies {
  read: GitHubRead;
  projects(): Promise<ProjectIndex>;
  records(config: ProxyConfig): Promise<readonly ProxyEntry[]>;
}

function recordedLists(value: unknown): Map<string, string[]> {
  return new Map(
    Object.entries(asObject(value) ?? {}).filter((pair): pair is [string, string[]] =>
      isStrings(pair[1])
    )
  );
}

export function createReviewSource({
  read = readAsGitHubOwner,
  projects = projectsForGitHub,
  records = (config) => openLedger(config.ledger).readDays(),
}: Partial<ReviewDependencies> = {}) {
  async function readWaiting(scope: SourceScope, continuation?: unknown): Promise<SourceResult> {
    if (scope.projects?.length === 0 || !scope.config.github.orgs.length)
      return { ok: true, count: 0, items: [] };
    try {
      const scopedRead = boundedRead(read);
      const index = await projects();
      const ambiguities: ProjectAmbiguities = {};
      const scopeKey = reviewScopeKey(scope, index, ambiguities);
      const saved =
        field(continuation, "version") === 1 && field(continuation, "scope") === scopeKey
          ? continuation
          : undefined;
      const pendingRows = field(saved, "pending");
      const checkedRows = field(saved, "checked");
      const pending = new Set(isStrings(pendingRows) ? pendingRows : []);
      const checked = new Set(isStrings(checkedRows) ? checkedRows : []);
      const population = field(saved, "population_count");
      const previouslyFound =
        typeof population === "number" && Number.isSafeInteger(population) && population > 0
          ? population
          : 0;
      const search: SearchProgress = {
        repositories: recordedLists(field(saved, "repositories")),
        matches: recordedLists(field(saved, "matches")),
        unread: new Set(),
      };
      const items: SourceItem[] = [];
      const failed = new Map<string, string>();

      async function verifyPending() {
        const candidates = [...pending].flatMap((key) => {
          if (failed.has(key)) return [];
          const target = pullTarget(key);
          const project = target && projectFor(scope, index, target.repository);
          if (!target || !project || checked.has(key)) {
            pending.delete(key);
            return [];
          }
          return [{ key, target, project }];
        });
        await batches(
          candidates,
          async ({ key, target, project }) => {
            try {
              return await readPending(scopedRead, scope.config, target, project);
            } catch (error) {
              if (error instanceof ReviewScanDeadline) throw error;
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

      let interrupted = false;
      try {
        await verifyPending();
        for (const candidate of await searchReviews(scopedRead, scope, index, search)) {
          if (!checked.has(candidate)) pending.add(candidate);
        }
        search.matches.clear();
        search.repositories.clear();
        await verifyPending();
      } catch (error) {
        const deadline = error instanceof ReviewScanDeadline;
        if (!deadline && !items.length && !pending.size) throw error;
        interrupted = true;
        if (!deadline || (!search.unread.size && !pending.size))
          search.unread.add(error instanceof Error ? error.message : String(error));
      }
      const paused = interrupted || failed.size > 0;
      const populationCount = previouslyFound + items.length;
      const unverified = new Set(pending);
      for (const matches of search.matches.values()) {
        for (const candidate of matches) if (!checked.has(candidate)) unverified.add(candidate);
      }
      const unread = [...search.unread];
      for (const key of unverified) {
        const target = pullTarget(key);
        if (!target) continue;
        const label = `GitHub review verification for ${target.repository}#${target.number}`;
        const error = failed.get(key);
        unread.push(error ? `${label}: ${error}` : label);
      }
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
            continuation: {
              version: 1,
              scope: scopeKey,
              pending: [...pending],
              checked: [...checked],
              population_count: populationCount,
              repositories: Object.fromEntries(search.repositories),
              matches: Object.fromEntries(search.matches),
            },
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
    event: GitHubReviewDelivery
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
    const item = await readPending(boundedRead(read), scope.config, target, project);
    if (item && ownerPublications(await records(scope.config)).has(item.item.toLowerCase()))
      item.ownerWait = true;
    return { item, projectAmbiguity };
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
