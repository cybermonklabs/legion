import { remainingWakeMs } from "../../lib/wake-deadline.ts";
import type { SourceItem } from "../registry.ts";
import type { GitHubSourceScope } from "./source-observation.ts";
import { type GitHubRead, GitHubReadError } from "./transport.ts";

const persistenceAndNoticeMs = 35_000;

export type GitHubSourceItem = SourceItem & { source_observed_at: string };

export function githubSourceObservedAt(path: string, header: string | null): string {
  const at = new Date(header ?? "");
  if (at.toUTCString() !== header || !Number.isFinite(at.valueOf())) {
    throw new GitHubReadError(path, "missing or invalid Date header");
  }
  return at.toISOString();
}

export function remainingGitHubSourceMs(): number {
  return remainingWakeMs() - persistenceAndNoticeMs;
}

export async function withGitHubReadBudget<T>(
  remainingMs: number,
  expired: () => Error,
  read: (remainingMs: number) => Promise<T>
): Promise<T> {
  if (remainingMs <= 0) throw expired();
  if (!Number.isFinite(remainingMs)) return read(remainingMs);
  const timeout = Promise.withResolvers<never>();
  const timer = setTimeout(() => timeout.reject(expired()), remainingMs);
  try {
    return await Promise.race([read(remainingMs), timeout.promise]);
  } finally {
    clearTimeout(timer);
  }
}

export class GitHubSourceDeadline extends Error {
  constructor(readonly path?: string) {
    super(`GitHub source read reached its wake deadline${path ? ` while reading ${path}` : ""}`);
  }
}

export function observeGitHubReadFailure(
  observe: GitHubSourceScope["observeGitHubRead"],
  path: string,
  label: string,
  error: unknown,
  item?: string
): void {
  if (!observe || (error instanceof GitHubSourceDeadline && error.path === undefined)) return;
  const cause = error instanceof Error ? error.message : String(error);
  const actual =
    error instanceof GitHubSourceDeadline || error instanceof GitHubReadError
      ? (error.path ?? path)
      : path;
  observe({
    path: actual,
    ...(actual !== path && { request: path }),
    error: `${label}: ${cause}`,
    item,
  });
}

export function boundedGitHubSourceRead(read: GitHubRead, remainingMs: () => number): GitHubRead {
  return async (config, repository, path, accept, transportMs, observe) => {
    const remaining = remainingMs();
    if (remaining <= 0) throw new GitHubSourceDeadline();
    if (!Number.isFinite(remaining))
      return read(config, repository, path, accept, transportMs, observe);
    let activePath: (() => string | undefined) | undefined;
    return withGitHubReadBudget(
      remaining,
      () => new GitHubSourceDeadline(activePath?.() ?? path),
      (budget) =>
        read(
          config,
          repository,
          path,
          accept,
          Math.min(budget, transportMs ?? Infinity),
          (getPath) => {
            activePath = getPath;
            observe?.(getPath);
          }
        )
    );
  };
}
