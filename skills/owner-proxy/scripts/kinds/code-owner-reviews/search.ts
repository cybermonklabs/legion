import { field, stringField } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { pullTarget, repositoryName } from "./review-api.ts";
import { batches, liveRepositories, projectFor, ReviewScanDeadline } from "./scope.ts";

interface SearchScope {
  organization: string;
  qualifier: string;
  repository?: string;
}

export type SearchCursor = { page: number; count: number; seen: string[] };

export interface SearchProgress {
  repositories: Map<string, string[]>;
  completed: Set<string>;
  cursors: Map<string, SearchCursor>;
  unread: Set<string>;
  failures: Set<string>;
  deadline: boolean;
}

function failedSearch(progress: SearchProgress, label: string, error: unknown): undefined {
  if (error instanceof ReviewScanDeadline) progress.deadline = true;
  else {
    const cause = error instanceof Error ? error.message : String(error);
    progress.failures.add(`${label}: ${cause}`);
    progress.unread.delete(label);
  }
  return undefined;
}

async function searchScopes(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  progress: SearchProgress
): Promise<SearchScope[]> {
  if (scope.projects) {
    return [...projects.keys()]
      .filter((repository) => projectFor(scope, projects, repository))
      .map((repository) => ({
        organization: repository.split("/")[0],
        repository,
        qualifier: `repo:${repository}`,
      }));
  }
  const organizations = [...new Set(scope.config.github.orgs.map((org) => org.toLowerCase()))];
  const boundaries = organizations.map((organization) => {
    if (!/^[a-z\d-]+$/.test(organization))
      throw new Error("Invalid GitHub organization in the review scope");
    const excluded = [...projects.keys()].filter(
      (repository) =>
        repositoryName.test(repository) &&
        repository.split("/")[0] === organization &&
        !projectFor(scope, projects, repository)
    );
    return {
      organization,
      listRepositories: excluded.length > 5,
      qualifier: [`org:${organization}`, ...excluded.map((repo) => `-repo:${repo}`)].join(" "),
    };
  });
  const listings = boundaries.filter(
    ({ organization, listRepositories }) =>
      listRepositories && !progress.repositories.has(organization)
  );
  const repositoryLabel = (organization: string) =>
    `GitHub repository list for org:${organization}`;
  for (const { organization } of listings) progress.unread.add(repositoryLabel(organization));
  await batches(
    listings,
    ({ organization }) =>
      liveRepositories(read, scope, projects, organization).catch((error: unknown) =>
        failedSearch(progress, repositoryLabel(organization), error)
      ),
    ({ organization }, repositories) => {
      if (!repositories) return;
      progress.repositories.set(organization, repositories);
      progress.unread.delete(repositoryLabel(organization));
    }
  );
  return boundaries.flatMap(({ organization, qualifier, listRepositories }): SearchScope[] => {
    if (!listRepositories) return [{ organization, qualifier }];
    return (progress.repositories.get(organization) ?? [])
      .filter(
        (repository) =>
          repository.split("/")[0] === organization && projectFor(scope, projects, repository)
      )
      .map((repository) => ({ organization, repository, qualifier: `repo:${repository}` }));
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
  const scopes = await searchScopes(read, scope, projects, progress);
  const queries = scopes.flatMap((boundary) =>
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
          ) {
            throw new Error("GitHub review search returned incomplete or changing results");
          }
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
              (repository !== undefined && repository.toLowerCase() !== name)
            ) {
              throw new Error(
                "GitHub review search returned a pull request outside the query scope"
              );
            }
            if (!projectFor(scope, projects, name)) {
              throw new Error(
                "GitHub review search returned a pull request outside the live project scope"
              );
            }
            const key = `https://github.com/${name}/pull/${target.number}`;
            if (seen.has(key))
              throw new Error("GitHub review search returned a duplicate across pages");
            seen.add(key);
            matches.push(key);
          }
          if (next && (next !== String(page + 1) || !matches.length || seen.size >= count))
            throw new Error("GitHub review search returned an invalid next page");
          if (!next && count !== seen.size)
            throw new Error("GitHub review search did not return all matching pull requests");
          return { matches, cursor: next ? { page: page + 1, count, seen: [...seen] } : undefined };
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
