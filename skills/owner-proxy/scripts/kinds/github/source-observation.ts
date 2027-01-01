import type { SourceScope } from "../registry.ts";

export interface GitHubReadObservation {
  path: string;
  request?: string;
  item?: string;
  error?: string;
}

export type GitHubSourceScope = SourceScope & {
  observeGitHubRead?: (observation: GitHubReadObservation) => void;
};

function requestIdentity(path: string): string {
  const url = new URL(path, "https://api.github.com");
  const pathname = url.pathname.replace(/^\/(repos|orgs)\/[^/]+(?:\/[^/]+)?/, (prefix) =>
    prefix.toLowerCase()
  );
  url.searchParams.sort();
  return pathname + url.search;
}

export function withGitHubReadObserver(input: GitHubSourceScope, defaultItem?: string) {
  const errors = new Map<string, string>();
  const reportedFailure = (error: string) => errors.get(error);
  const report = input.observeRead;
  if (!report) return { scope: input, reportedFailure };
  const scope: GitHubSourceScope = {
    ...input,
    observeGitHubRead(observation) {
      input.observeGitHubRead?.(observation);
      const { path, request, error } = observation;
      const item = observation.item ?? defaultItem;
      const message = error === undefined || error.includes(path) ? error : `${path}: ${error}`;
      if (error !== undefined && message !== undefined) errors.set(error, message);
      report({
        request: requestIdentity(request ?? path),
        ...(item === undefined ? {} : { item }),
        ...(message === undefined ? {} : { error: message }),
      });
    },
  };
  return { scope, reportedFailure };
}
