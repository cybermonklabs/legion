import { field, stringField } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import { observeGitHubReadFailure } from "../github/source-deadline.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import {
  type RepositoryListProgress,
  type SearchScope,
  visitReviewScopes,
} from "./repositories.ts";
import { pullTarget } from "./review-api.ts";
import { batches, projectFor, recordReviewReadFailure } from "./scope.ts";

export type SearchCursor = { page: number; count: number; consumed: number; seen: string[] };

export interface SearchProgress extends RepositoryListProgress {
  completed: Set<string>;
  cursors: Map<string, SearchCursor>;
  overflowed: Set<string>;
}

async function searchQueries(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  progress: SearchProgress,
  queries: (SearchScope & { query: string })[],
  verify: (matches: string[]) => Promise<void>
): Promise<void> {
  let remaining = queries.filter(
    ({ query }) => !progress.completed.has(query) && !progress.overflowed.has(query)
  );
  for (const { query } of remaining) progress.unread.add(query);
  while (remaining.length && !progress.deadline) {
    const nextQueries: typeof remaining = [];
    const candidates = new Set<string>();
    await batches(
      remaining,
      async ({ organization, repository, query }) => {
        const cursor = progress.cursors.get(query);
        const page = cursor?.page ?? 1;
        const params = new URLSearchParams({ q: query, per_page: "100" });
        if (page > 1) params.set("page", String(page));
        const path = `/search/issues?${params}`;
        const response = await githubPage(read, scope.config, organization, path).catch(
          (error: unknown) => {
            observeGitHubReadFailure(scope.observeGitHubRead, path, query, error);
            return recordReviewReadFailure(progress, query, error);
          }
        );
        if (!response) return undefined;
        try {
          const { body, next } = response;
          const count = field(body, "total_count");
          const rows = field(body, "items");
          if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0)
            throw new Error("GitHub review search returned an invalid result count");
          const overflow = repository === undefined && count > 1_000;
          if (
            !Array.isArray(rows) ||
            (!overflow && (field(body, "incomplete_results") !== false || count > 1_000))
          )
            throw new Error("GitHub review search returned incomplete or changing results");
          if (!overflow && cursor && cursor.count !== count) {
            const error = new Error(
              `GitHub review search result count changed from ${cursor.count} to ${count}`
            );
            progress.cursors.delete(query);
            observeGitHubReadFailure(scope.observeGitHubRead, path, query, error);
            recordReviewReadFailure(progress, query, error);
            progress.unread.add(query);
            return undefined;
          }
          const consumed = (cursor?.consumed ?? 0) + rows.length;
          if (!overflow && next && (next !== String(page + 1) || !rows.length || consumed >= count))
            throw new Error("GitHub review search returned an invalid next page");
          if (!overflow && !next && count !== consumed)
            throw new Error("GitHub review search did not return all matching pull requests");
          const seen = new Set(cursor?.seen);
          const matches: string[] = [];
          const errors = new Set<string>();
          for (const row of rows) {
            const target = pullTarget(stringField(field(row, "pull_request"), "html_url"));
            const name = target?.repository.toLowerCase();
            if (
              !target ||
              !name ||
              field(row, "number") !== target.number ||
              name.split("/")[0] !== organization ||
              (repository !== undefined && repository.toLowerCase() !== name) ||
              !projectFor(scope, projects, name)
            ) {
              errors.add(
                `${query}: unreadable or out-of-scope GitHub review match on page ${page}`
              );
              continue;
            }
            const key = `https://github.com/${name}/pull/${target.number}`;
            if (seen.has(key)) {
              errors.add(`${query}: GitHub review search returned a duplicate across pages`);
              continue;
            }
            seen.add(key);
            matches.push(key);
          }
          if (!overflow && !next && seen.size !== consumed)
            errors.add(`${query}: GitHub returned ${seen.size} readable matches of ${consumed}`);
          for (const error of errors) progress.failures.add(error);
          scope.observeGitHubRead?.({
            path,
            ...(errors.size > 0 && { error: [...errors].join("\n") }),
          });
          return {
            matches,
            overflow,
            malformed: errors.size > 0,
            cursor:
              !overflow && next ? { page: page + 1, count, seen: [...seen], consumed } : undefined,
          };
        } catch (error) {
          observeGitHubReadFailure(scope.observeGitHubRead, path, query, error);
          return recordReviewReadFailure(progress, query, error);
        }
      },
      (search, result) => {
        if (!result) return;
        for (const candidate of result.matches) candidates.add(candidate);
        if (result.malformed && !result.overflow) {
          progress.unread.delete(search.query);
          return;
        }
        if (result.cursor) {
          progress.cursors.set(search.query, result.cursor);
          nextQueries.push(search);
        } else {
          progress.cursors.delete(search.query);
          if (result.overflow) progress.overflowed.add(search.query);
          else progress.completed.add(search.query);
          progress.unread.delete(search.query);
        }
      },
      async () => {
        if (!candidates.size) return;
        const matches = [...candidates];
        candidates.clear();
        await verify(matches);
      }
    );
    remaining = nextQueries;
  }
}

export async function searchReviews(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  progress: SearchProgress,
  verify: (matches: string[]) => Promise<void>
): Promise<void> {
  const owner = scope.config.owner.github.toLowerCase();
  if (!/^[a-z\d-]+$/.test(owner)) throw new Error("Invalid GitHub login in the review scope");
  const teams = [...new Set(scope.config.github.teams.map((team) => team.toLowerCase()))];
  if (teams.some((team) => !/^[a-z\d-]+\/[a-z\d_-]+$/.test(team)))
    throw new Error("Invalid GitHub team in the review scope");
  const fallbackReviewers = new Map<string, string[]>();
  await visitReviewScopes(
    read,
    scope,
    projects,
    progress,
    async (boundaries) => {
      const queries = boundaries.flatMap((boundary) => {
        const reviewers = boundary.fallback
          ? (fallbackReviewers.get(boundary.organization) ?? [])
          : [
              `review-requested:${owner}`,
              ...teams
                .filter((team) => team.startsWith(`${boundary.organization}/`))
                .map((team) => `team-review-requested:${team}`),
            ];
        return reviewers.map((reviewer) => ({
          ...boundary,
          reviewer,
          query: `is:pr is:open ${boundary.qualifier} ${reviewer}`,
        }));
      });
      await searchQueries(read, scope, projects, progress, queries, verify);
      for (const { organization, repository, reviewer, query } of queries) {
        if (repository !== undefined || !progress.overflowed.has(query)) continue;
        const selected = fallbackReviewers.get(organization) ?? [];
        selected.push(reviewer);
        fallbackReviewers.set(organization, selected);
      }
    },
    () => fallbackReviewers.keys()
  );
}
