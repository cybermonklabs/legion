import { field, stringField } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import { type GitHubRead, githubPages } from "../github/transport.ts";
import type { SourceScope } from "../registry.ts";
import { pullTarget, repositoryName } from "./review-api.ts";
import { batches, liveRepositories, projectFor } from "./scope.ts";

interface SearchScope {
  organization: string;
  qualifier: string;
  repository?: string;
}

export interface SearchProgress {
  repositories: Map<string, string[]>;
  matches: Map<string, string[]>;
  unread: Set<string>;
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
  for (const { organization } of listings)
    progress.unread.add(`GitHub repository list for org:${organization}`);
  for (const { organization, qualifier, listRepositories } of boundaries) {
    progress.unread.add(
      `GitHub review searches in ${listRepositories ? `org:${organization}` : qualifier}`
    );
  }
  await batches(
    listings,
    ({ organization }) => liveRepositories(read, scope, projects, organization),
    ({ organization }, repositories) => {
      progress.repositories.set(organization, repositories);
      progress.unread.delete(`GitHub repository list for org:${organization}`);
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
  progress: SearchProgress
): Promise<Set<string>> {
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

  const remaining = queries.filter(({ query }) => !progress.matches.has(query));
  progress.unread = new Set(remaining.map(({ query }) => query));
  await batches(
    remaining,
    async ({ organization, repository, query }) => {
      const params = new URLSearchParams({ q: query, per_page: "100" });
      const matches = new Set<string>();
      let expectedCount: number | undefined;
      for await (const page of githubPages(
        read,
        scope.config,
        organization,
        `/search/issues?${params}`
      )) {
        const count = field(page, "total_count");
        const rows = field(page, "items");
        if (
          field(page, "incomplete_results") !== false ||
          typeof count !== "number" ||
          !Number.isSafeInteger(count) ||
          count < 0 ||
          count > 1_000 ||
          !Array.isArray(rows) ||
          (expectedCount !== undefined && expectedCount !== count)
        ) {
          throw new Error("GitHub review search returned incomplete or changing results");
        }
        expectedCount = count;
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
            throw new Error("GitHub review search returned a pull request outside the query scope");
          }
          if (!projectFor(scope, projects, name))
            throw new Error(
              "GitHub review search returned a pull request outside the live project scope"
            );
          const key = `https://github.com/${name}/pull/${target.number}`;
          if (matches.has(key))
            throw new Error("GitHub review search returned a duplicate across pages");
          matches.add(key);
        }
      }
      if (expectedCount !== matches.size)
        throw new Error("GitHub review search did not return all matching pull requests");
      return [...matches];
    },
    ({ query }, matches) => {
      progress.matches.set(query, matches);
      progress.unread.delete(query);
    }
  );
  return new Set(queries.flatMap(({ query }) => progress.matches.get(query) ?? []));
}
