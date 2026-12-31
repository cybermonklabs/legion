import { GitHubSourceDeadline, observeGitHubReadFailure } from "../github/source-deadline.ts";
import type { SourceScope } from "../registry.ts";
import { type DeploymentReads, type Run, runOf, type WorkflowCursor, workflowPage } from "./api.ts";
import { unreadable } from "./candidate-gate.ts";

const waitingEndpoint = "/actions/runs?status=waiting&per_page=100";

export type WaitingPage = { cursor: WorkflowCursor; accepted: number[] };

export type WaitingPages = {
  cursor: WorkflowCursor;
  seen: number[];
  failedPages?: WaitingPage[];
  retryIds?: number[];
};

type PageResult = { runs: Run[]; next: "advance" | "blocked" | "restart" };

export async function readWaitingPage(
  api: DeploymentReads,
  observe: SourceScope["observeGitHubRead"],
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
    if (
      canRestart &&
      before.total !== null &&
      typeof page.total === "number" &&
      Number.isSafeInteger(page.total) &&
      page.total >= 0 &&
      page.total < 1000 &&
      page.total !== before.total
    )
      return { runs: [], next: "restart" };

    const failedPages = state.failedPages ?? [];
    const saved = failedPages.find(({ cursor }) => cursor.page === pageNumber);
    const accepted = saved?.accepted ?? state.retryIds ?? [];
    const failures = page.failures.map((failure) => `${label}: ${failure}`);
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
    scan.failures.push(...failures);
    observe?.({ path, ...(failures.length && { error: failures.join("\n") }) });
    state.failedPages = failedPages.filter(({ cursor }) => cursor.page !== pageNumber);
    if (failures.length) {
      state.failedPages.push({ cursor: before, accepted: [...new Set([...accepted, ...ids])] });
    }
    state.retryIds = undefined;
    if (!checkpoint && !page.failures.length) state.cursor = cursor;
    return { runs, next: page.failures.length ? "blocked" : "advance" };
  } catch (error) {
    observeGitHubReadFailure(observe, path, label, error);
    if (error instanceof GitHubSourceDeadline) throw error;
    scan.failures.push(unreadable(label, error));
    return { runs: [], next: "blocked" };
  }
}
