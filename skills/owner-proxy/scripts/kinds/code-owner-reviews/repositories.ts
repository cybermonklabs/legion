import { asObject, isStrings, stringField } from "../../lib/json.ts";
import type { ProjectIndex } from "../github/projects.ts";
import { observeGitHubReadFailure } from "../github/source-deadline.ts";
import { type GitHubRead, githubPage } from "../github/transport.ts";
import type { JsonValue, SourceScope } from "../registry.ts";
import { repositoryName } from "./review-api.ts";
import { batches, projectFor, type ReviewReadProgress, recordReviewReadFailure } from "./scope.ts";

export interface SearchScope {
  organization: string;
  qualifier: string;
  repository?: string;
  fallback?: true;
}

interface RepositoryListCursor {
  page: number | null;
  repositories: Set<string>;
  malformedPages: number[];
}

export interface RepositoryListProgress extends ReviewReadProgress {
  repositoryLists: Map<string, RepositoryListCursor>;
}

function searchScopes(scope: SourceScope, projects: ProjectIndex) {
  const repositories = [...projects.keys()]
    .filter((repository) => projectFor(scope, projects, repository))
    .map((repository) => ({
      organization: repository.split("/")[0],
      repository,
      qualifier: `repo:${repository}`,
    }));
  const listings: string[] = [];
  if (scope.projects) return { scopes: repositories, listings };
  const organizations = [...new Set(scope.config.github.orgs.map((org) => org.toLowerCase()))];
  const scopes = organizations.flatMap((organization): SearchScope[] => {
    if (!/^[a-z\d-]+$/.test(organization))
      throw new Error("Invalid GitHub organization in the review scope");
    const excluded = [...projects.keys()].filter(
      (repository) =>
        repositoryName.test(repository) &&
        repository.split("/")[0] === organization &&
        !projectFor(scope, projects, repository)
    );
    if (excluded.length > 5) {
      listings.push(organization);
      return repositories.filter((entry) => entry.organization === organization);
    }
    return [
      {
        organization,
        qualifier: [`org:${organization}`, ...excluded.map((repo) => `-repo:${repo}`)].join(" "),
      },
    ];
  });
  return { scopes, listings };
}

async function readRepositoryPage(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  organization: string,
  page: number,
  path: string
) {
  const { body, next } = await githubPage(read, scope.config, organization, path);
  if (!Array.isArray(body)) throw new Error("GitHub repository list did not return a list");
  if (next && (next !== String(page + 1) || !body.length))
    throw new Error("GitHub repository list returned an invalid next page");
  const repositories: string[] = [];
  let malformed = false;
  for (const row of body) {
    const repository = stringField(row, "full_name").toLowerCase();
    if (!repositoryName.test(repository) || repository.split("/")[0] !== organization) {
      malformed = true;
      continue;
    }
    if (projectFor(scope, projects, repository)) repositories.push(repository);
  }
  return { repositories, nextPage: next ? page + 1 : null, malformed };
}

function repositoryListLabel(organization: string, page: number) {
  return `GitHub repository list for org:${organization} page ${page}`;
}

export async function visitReviewScopes(
  read: GitHubRead,
  scope: SourceScope,
  projects: ProjectIndex,
  progress: RepositoryListProgress,
  search: (scopes: SearchScope[]) => Promise<void>,
  overflowedOrganizations: () => Iterable<string>
): Promise<void> {
  const { scopes, listings } = searchScopes(scope, projects);
  await search(scopes);
  const overflowed = new Set(overflowedOrganizations());
  const scheduled = new Set(scopes.flatMap(({ repository }) => (repository ? [repository] : [])));
  const newlyListed: SearchScope[] = [];

  function includeRepositories(organization: string, repositories: Iterable<string>) {
    for (const repository of repositories) {
      if (
        scheduled.has(repository) ||
        repository.split("/")[0] !== organization ||
        !projectFor(scope, projects, repository)
      )
        continue;
      scheduled.add(repository);
      newlyListed.push({
        organization,
        repository,
        qualifier: `repo:${repository}`,
        ...(overflowed.has(organization) && { fallback: true }),
      });
    }
  }

  let remaining = [...listings, ...overflowed]
    .map((organization) => {
      const cursor: RepositoryListCursor = progress.repositoryLists.get(organization) ?? {
        page: 1,
        repositories: new Set<string>(),
        malformedPages: [],
      };
      progress.repositoryLists.set(organization, cursor);
      includeRepositories(organization, cursor.repositories);
      for (const page of cursor.malformedPages) {
        progress.failures.add(
          `${repositoryListLabel(organization, page)}: unreadable or out-of-scope repository rows`
        );
      }
      if (cursor.page !== null) progress.unread.add(repositoryListLabel(organization, cursor.page));
      return { organization, cursor };
    })
    .filter(({ cursor }) => cursor.page !== null);

  await search(newlyListed.splice(0));
  while (remaining.length && !progress.deadline) {
    const nextLists: typeof remaining = [];
    await batches(
      remaining,
      async ({ organization, cursor: { page } }) => {
        if (page === null || progress.deadline) return undefined;
        const base = `/orgs/${organization}/repos?type=all&per_page=100`;
        const path = page === 1 ? base : `${base}&page=${page}`;
        const label = repositoryListLabel(organization, page);
        try {
          const result = await readRepositoryPage(read, scope, projects, organization, page, path);
          scope.observeGitHubRead?.({
            path,
            ...(result.malformed && {
              error: `${label}: unreadable or out-of-scope repository rows`,
            }),
          });
          return { page, ...result };
        } catch (error) {
          observeGitHubReadFailure(scope.observeGitHubRead, path, label, error);
          return recordReviewReadFailure(progress, label, error);
        }
      },
      (entry, result) => {
        if (!result) return;
        const { organization, cursor } = entry;
        const label = repositoryListLabel(organization, result.page);
        progress.unread.delete(label);
        if (result.malformed) {
          cursor.malformedPages.push(result.page);
          progress.failures.add(`${label}: unreadable or out-of-scope repository rows`);
        }
        cursor.page = result.nextPage;
        for (const repository of result.repositories) cursor.repositories.add(repository);
        if (cursor.page !== null) {
          progress.unread.add(repositoryListLabel(organization, cursor.page));
          nextLists.push(entry);
        }
        includeRepositories(organization, result.repositories);
      },
      async () => {
        await search(newlyListed.splice(0));
      }
    );
    remaining = nextLists;
  }
}

export function recordedRepositoryLists(value: unknown): Map<string, RepositoryListCursor> {
  const lists = new Map<string, RepositoryListCursor>();
  for (const [organization, row] of Object.entries(asObject(value) ?? {})) {
    const { page, repositories, malformedPages } = asObject(row) ?? {};
    if (
      (page === null || (typeof page === "number" && Number.isSafeInteger(page) && page >= 1)) &&
      isStrings(repositories) &&
      Array.isArray(malformedPages) &&
      malformedPages.every(
        (invalidPage) =>
          Number.isSafeInteger(invalidPage) &&
          invalidPage >= 1 &&
          (page === null || invalidPage < page)
      )
    ) {
      lists.set(organization, { page, repositories: new Set(repositories), malformedPages });
    }
  }
  return lists;
}

export function checkpointRepositoryLists(
  repositoryLists: ReadonlyMap<string, RepositoryListCursor>,
  keepCompleted: boolean
) {
  const lists = [...repositoryLists].filter(([, { page }]) => page !== null || keepCompleted);
  const saved = lists.map<[string, JsonValue]>(([organization, { repositories, ...cursor }]) => [
    organization,
    { ...cursor, repositories: [...repositories] },
  ]);
  return {
    pending: lists.some(([, { page }]) => page !== null),
    continuation: saved.length ? Object.fromEntries(saved) : undefined,
  };
}
