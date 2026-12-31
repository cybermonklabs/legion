import { remainingWakeMs, withReadBudget } from "../../lib/wake-deadline.ts";
import type { SourceScope } from "../registry.ts";
import type { GitHubRead } from "./transport.ts";

const persistenceAndNoticeMs = 35_000;

export function remainingGitHubSourceMs(): number {
  return remainingWakeMs() - persistenceAndNoticeMs;
}

export class GitHubSourceDeadline extends Error {
  constructor(readonly path?: string) {
    super(`GitHub source read reached its wake deadline${path ? ` while reading ${path}` : ""}`);
  }
}

export function observeGitHubReadFailure(
  observe: SourceScope["observeGitHubRead"],
  path: string,
  label: string,
  error: unknown
): void {
  if (!observe || (error instanceof GitHubSourceDeadline && error.path === undefined)) return;
  const cause = error instanceof Error ? error.message : String(error);
  observe({ path, error: `${label}: ${cause}` });
}

export function boundedGitHubSourceRead(read: GitHubRead, remainingMs: () => number): GitHubRead {
  return async (config, repository, path, accept, transportMs) => {
    const remaining = remainingMs();
    if (remaining <= 0) throw new GitHubSourceDeadline();
    if (!Number.isFinite(remaining)) return read(config, repository, path, accept, transportMs);
    return withReadBudget(
      remaining,
      () => new GitHubSourceDeadline(path),
      (budget) => read(config, repository, path, accept, Math.min(budget, transportMs ?? Infinity))
    );
  };
}
