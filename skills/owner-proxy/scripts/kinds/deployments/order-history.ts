import { field, stringField } from "../../lib/json.ts";
import { githubReadError } from "../github/transport.ts";
import {
  type DeploymentReads,
  deploymentUrl,
  type Environment,
  instant,
  positiveId,
  type Run,
  runOf,
  workflowCursor,
  workflowPage,
} from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
import type { DeploymentRef } from "./rule.ts";

export function newerRun(candidate: Run, current: Run): boolean | undefined {
  if (candidate.id === current.id) return false;
  const created = Date.parse(candidate.created) - Date.parse(current.created);
  if (created !== 0) return created > 0;
  if (candidate.workflowId === current.workflowId && candidate.number !== current.number) {
    return candidate.number > current.number;
  }
  return undefined;
}

function newestFirst(a: Run, b: Run): number {
  return (
    Date.parse(b.created) - Date.parse(a.created) ||
    (a.workflowId === b.workflowId ? b.number - a.number : 0)
  );
}

export async function listNewerRuns(
  api: DeploymentReads,
  run: Run,
  gate: Environment,
  unknownPage: (reason: string) => void,
  recordUnknown: (ref: DeploymentRef, reason: string) => void
): Promise<Run[]> {
  const query = new URLSearchParams({ created: `>=${run.created}`, per_page: "100" });
  const newer = new Map<number, Run>();
  const repeated = new Map<number, string>();
  const uncertain = new Set<number>();
  const cursor = workflowCursor();
  while (cursor.page !== null) {
    const page = await workflowPage(api, `/actions/runs?${query}`, cursor).catch(
      (error: unknown) => {
        unknownPage(unreadable("run order", error));
        return undefined;
      }
    );
    if (!page) break;
    for (const failure of page.failures)
      unknownPage(unreadable("run order", githubReadError(page.path, failure)));
    for (const row of page.entries) {
      try {
        const candidate = runOf(row);
        if (candidate.workflowFile !== run.workflowFile || newerRun(candidate, run) === false)
          continue;
        if (newer.has(candidate.id)) repeated.set(candidate.id, page.path);
        else newer.set(candidate.id, candidate);
      } catch (error) {
        const id = positiveId(field(row, "id"));
        const path = stringField(row, "path").split("@", 1)[0];
        const created = instant(field(row, "created_at"));
        if (
          id === run.id ||
          (path && path !== run.workflowFile) ||
          (created && Date.parse(created) < Date.parse(run.created))
        )
          continue;
        const reason = unreadable("run order", githubReadError(page.path, error));
        if (id === undefined) {
          unknownPage(reason);
          continue;
        }
        repeated.set(id, page.path);
        uncertain.add(id);
        const attempt = positiveId(field(row, "run_attempt"));
        recordUnknown(
          {
            item: deploymentUrl(api.repository, id, gate.id),
            revision: {
              run_id: id,
              ...(attempt && { run_attempt: attempt }),
              environment_id: gate.id,
              environment: gate.name,
            },
          },
          reason
        );
      }
    }
  }
  for (const [id, path] of repeated) {
    if (newer.delete(id) && !uncertain.has(id)) {
      unknownPage(unreadable("run order", githubReadError(path, `repeated workflow run ${id}`)));
    }
  }
  return [...newer.values()].sort(newestFirst);
}
