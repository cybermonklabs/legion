import { asObject, isStrings } from "../../lib/json.ts";
import type { JsonValue } from "../registry.ts";

export interface RepositoryListCursor {
  page: number | null;
  repositories: Set<string>;
  malformedPages: number[];
}

export function hasUnreadRepositoryPages({ page, malformedPages }: RepositoryListCursor): boolean {
  return page !== null || malformedPages.length > 0;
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
  const lists = [...repositoryLists].filter(
    ([, cursor]) => keepCompleted || hasUnreadRepositoryPages(cursor)
  );
  const saved = lists.map<[string, JsonValue]>(([organization, { repositories, ...cursor }]) => [
    organization,
    { ...cursor, repositories: [...repositories] },
  ]);
  return {
    pending: lists.some(([, cursor]) => hasUnreadRepositoryPages(cursor)),
    continuation: saved.length ? Object.fromEntries(saved) : undefined,
  };
}
