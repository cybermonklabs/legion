import { GitHubSourceDeadline, observeGitHubReadFailure } from "../github/source-deadline.ts";
import type { GitHubSourceScope } from "../github/source-observation.ts";
import { type DeploymentReads, type Run, runOf, type WorkflowCursor, workflowPage } from "./api.ts";
import { unreadable } from "./candidate-gate.ts";

const waitingEndpoint = "/actions/runs?status=waiting&per_page=100";

export type WaitingPage = { cursor: WorkflowCursor; accepted: number[]; counted?: number };

export type WaitingPages = {
  cursor: WorkflowCursor;
  seen: number[];
  failedPages?: WaitingPage[];
  retryIds?: number[];
};

type PageResult = { runs: Run[]; next: "advance" | "blocked" | "restart" };

export async function readWaitingPage(
  api: DeploymentReads,
  observe: GitHubSourceScope["observeGitHubRead"],
  state: WaitingPages,
  scan: { paused?: string; failures: string[] },
  checkpoint: WaitingPage | undefined,
  canRestart: boolean
): Promise<PageResult> {
  const before = checkpoint?.cursor ?? state.cursor;
  const cursor = { ...before };
  if (cursor.page === null) return { runs: [], next: "blocked" };
  const pageNumber = cursor.page;
  const label = `waiting deployments in ${api.repository} page ${pageNumber}`;
  const path = api.pagePath(waitingEndpoint, pageNumber);
  scan.paused = label;
  try {
    const page = await workflowPage(api, waitingEndpoint, cursor);
    const expectedTotal = state.cursor.total ?? before.total;
    if (
      canRestart &&
      expectedTotal !== null &&
      typeof page.total === "number" &&
      Number.isSafeInteger(page.total) &&
      page.total >= 0 &&
      page.total < 1000 &&
      page.total !== expectedTotal
    )
      return { runs: [], next: "restart" };

    const failedPages = state.failedPages ?? [];
    const saved = failedPages.find(({ cursor }) => cursor.page === pageNumber);
    const accepted = saved?.accepted ?? state.retryIds ?? [];
    const earlierUnread = failedPages.some(
      ({ cursor: { page } }) => page !== null && page < pageNumber
    );
    const pageFailures = page.failures.filter(
      (failure) => !earlierUnread || failure !== page.countFailure
    );
    const failures = pageFailures.map((failure) => `${label}: ${failure}`);
    const ids = new Set<number>();
    const runs: Run[] = [];
    for (const row of page.entries) {
      try {
        const run = runOf(row);
        if (run.status !== "waiting")
          throw new Error("GitHub returned a run outside the waiting filter");
        if (ids.has(run.id) || (state.seen.includes(run.id) && !accepted.includes(run.id))) {
          throw new Error(`GitHub repeated workflow run ${run.id}`);
        }
        ids.add(run.id);
        if (state.seen.includes(run.id)) continue;
        state.seen.push(run.id);
        runs.push(run);
      } catch (error) {
        failures.push(unreadable(label, error));
      }
    }
    state.failedPages = failedPages.filter(({ cursor }) => cursor.page !== pageNumber);
    state.retryIds = undefined;
    const advance = cursor.page !== null || pageFailures.length === 0;
    if (!checkpoint && advance) {
      state.cursor = cursor;
      if (cursor.page === null) {
        state.failedPages = state.failedPages.filter(
          ({ cursor: { page } }) => page !== null && page <= pageNumber
        );
      }
    } else if (checkpoint && saved?.counted !== undefined) {
      const repaired = page.entries.length - saved.counted;
      if (state.cursor.page === null || state.cursor.page > pageNumber)
        state.cursor.listed += repaired;
      for (const { cursor } of state.failedPages)
        if (cursor.page !== null && cursor.page > pageNumber) cursor.listed += repaired;
    }
    if (
      !failures.length &&
      !state.failedPages.length &&
      state.cursor.page === null &&
      state.cursor.total !== null &&
      state.cursor.listed !== state.cursor.total
    ) {
      if (canRestart) return { runs: [], next: "restart" };
      failures.push(
        `${label}: GitHub returned ${state.cursor.listed} of ${state.cursor.total} workflow_runs`
      );
    }
    if (failures.length) {
      state.failedPages.push({
        cursor: before,
        accepted: [...new Set([...accepted, ...ids])],
        ...(((!checkpoint && advance) || saved?.counted !== undefined) && {
          counted: page.entries.length,
        }),
      });
    }
    scan.failures.push(...failures);
    observe?.({ path, ...(failures.length && { error: failures.join("\n") }) });
    return { runs, next: advance ? "advance" : "blocked" };
  } catch (error) {
    observeGitHubReadFailure(observe, path, label, error);
    if (error instanceof GitHubSourceDeadline) throw error;
    scan.failures.push(unreadable(label, error));
    state.failedPages ??= [];
    if (!state.failedPages.some(({ cursor }) => cursor.page === pageNumber)) {
      state.failedPages.push({ cursor: before, accepted: state.retryIds ?? [] });
    }
    return { runs: [], next: "blocked" };
  }
}
