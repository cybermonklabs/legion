import { field, stringField } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { pullTarget, repositoryName } from "./review-api.ts";
import { batches, projectFor, ReviewScanDeadline } from "./scope.ts";

interface SearchScope {
  organization: string;
  qualifier: string;
  repository?: string;
}

export type SearchCursor = { page: number; count: number; consumed: number; seen: string[] };

export interface SearchProgress {
  completed: Set<string>;
  cursors: Map<string, SearchCursor>;
  unread: Set<string>;
  failures: Set<string>;
  deadline: boolean;
}

function failedSearch(progress: SearchProgress, query: string, error: unknown): undefined {
  if (error instanceof ReviewScanDeadline) progress.deadline = true;
  else {
    const cause = error instanceof Error ? error.message : String(error);
    progress.failures.add(`${query}: ${cause}`);
    progress.unread.delete(query);
  }
  return undefined;
}

function searchScopes(scope: SourceScope, projects: ProjectIndex): SearchScope[] {
  const repositories = [...projects.keys()]
    .filter((repository) => projectFor(scope, projects, repository))
    .map((repository) => ({
      organization: repository.split("/")[0],
      repository,
      qualifier: `repo:${repository}`,
    }));
  if (scope.projects) return repositories;
  const organizations = [...new Set(scope.config.github.orgs.map((org) => org.toLowerCase()))];
  return organizations.flatMap((organization) => {
    if (!/^[a-z\d-]+$/.test(organization))
      throw new Error("Invalid GitHub organization in the review scope");
    const excluded = [...projects.keys()].filter(
      (repository) =>
        repositoryName.test(repository) &&
        repository.split("/")[0] === organization &&
        !projectFor(scope, projects, repository)
    );
    if (excluded.length > 5)
      return repositories.filter((entry) => entry.organization === organization);
    return [
      {
        organization,
        qualifier: [`org:${organization}`, ...excluded.map((repo) => `-repo:${repo}`)].join(" "),
      },
    ];
  });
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
  const queries = searchScopes(scope, projects).flatMap((boundary) =>
    [
      `review-requested:${owner}`,
      ...teams
        .filter((team) => team.startsWith(`${boundary.organization}/`))
        .map((team) => `team-review-requested:${team}`),
    ].map((reviewer) => ({ ...boundary, query: `is:pr is:open ${boundary.qualifier} ${reviewer}` }))
  );
  let remaining = queries.filter(({ query }) => !progress.completed.has(query));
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
        const response = await githubPage(
          read,
          scope.config,
          organization,
          `/search/issues?${params}`
        ).catch((error: unknown) => failedSearch(progress, query, error));
        if (!response) return undefined;
        try {
          const { body, next } = response;
          const count = field(body, "total_count");
          const rows = field(body, "items");
          if (
            field(body, "incomplete_results") !== false ||
            typeof count !== "number" ||
            !Number.isSafeInteger(count) ||
            count < 0 ||
            count > 1_000 ||
            !Array.isArray(rows) ||
            (cursor && cursor.count !== count)
          )
            throw new Error("GitHub review search returned incomplete or changing results");
          const consumed = (cursor?.consumed ?? 0) + rows.length;
          if (next && (next !== String(page + 1) || !rows.length || consumed >= count))
            throw new Error("GitHub review search returned an invalid next page");
          if (!next && count !== consumed)
            throw new Error("GitHub review search did not return all matching pull requests");
          const seen = new Set(cursor?.seen);
          const matches: string[] = [];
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
              progress.failures.add(
                `${query}: unreadable or out-of-scope GitHub review match on page ${page}`
              );
              continue;
            }
            const key = `https://github.com/${name}/pull/${target.number}`;
            if (seen.has(key)) {
              progress.failures.add(
                `${query}: GitHub review search returned a duplicate across pages`
              );
              continue;
            }
            seen.add(key);
            matches.push(key);
          }
          if (!next && seen.size !== consumed)
            progress.failures.add(
              `${query}: GitHub returned ${seen.size} readable matches of ${consumed}`
            );
          return {
            matches,
            cursor: next ? { page: page + 1, count, seen: [...seen], consumed } : undefined,
          };
        } catch (error) {
          progress.cursors.delete(query);
          return failedSearch(progress, query, error);
        }
      },
      (search, result) => {
        if (!result) return;
        for (const candidate of result.matches) candidates.add(candidate);
        if (result.cursor) {
          progress.cursors.set(search.query, result.cursor);
          nextQueries.push(search);
        } else {
          progress.cursors.delete(search.query);
          progress.completed.add(search.query);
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
