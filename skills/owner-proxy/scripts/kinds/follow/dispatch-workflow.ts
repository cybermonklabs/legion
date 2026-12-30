import { object, text, timestamp } from "../dispatch/shape.ts";
import { approvalVersions } from "./dispatch-progress.ts";
import { type DispatchScope, type ReadPath, records, row, timeOf } from "./dispatch-source.ts";
import type { FollowCause, FollowDue, FollowWitness } from "./types.ts";

export type WorkflowObservation = { progress?: FollowWitness; cause?: FollowCause };

export async function dispatchWorkflow(
  read: ReadPath,
  issue: string,
  due: FollowDue,
  progressOnly = false
): Promise<WorkflowObservation> {
  const after = timeOf(due.since);
  const approved = due.step === "approval_progress" ? approvalVersions(due) : undefined;
  const attempts = new Map<string, { order: bigint; failure?: { at: bigint; evidence: string } }>();
  const ids = new Set<string>();
  let progress: FollowWitness | undefined;
  const limit = 200;
  for (let offset = 0; ; offset += limit) {
    const path = `/api/v2/issues/${issue}/steps?limit=${limit}&offset=${offset}`;
    const contents = row(await read(path), "workflow steps");
    const steps = records(contents.items, "workflow steps");
    if (contents.offset !== offset || contents.limit !== limit)
      throw new Error("Dispatch workflow steps did not advance the page");
    for (const [index, value] of steps.entries()) {
      const step = row(value, "workflow step");
      const id = text(step.id);
      if (!id || step.issue !== issue || ids.has(id))
        throw new Error("Dispatch returned an invalid workflow step");
      ids.add(id);
      const evidence = `${path}#/items/${index}`;
      const start = step.started_at == null ? undefined : timeOf(step.started_at);
      const plan = object(step.plan_document);
      if (
        start !== undefined &&
        start > after &&
        plan &&
        typeof plan.version === "number" &&
        approved?.get(String(plan.artifact_id)) === plan.version &&
        (!progress || timeOf(progress.at) > start)
      ) {
        progress = { at: timestamp(step.started_at, "workflow start"), ref: evidence };
      }
      if (progressOnly) continue;
      const end = step.ended_at == null ? undefined : timeOf(step.ended_at);
      const order = start ?? end;
      if (order === undefined) continue;
      const slot = JSON.stringify([step.generation, step.task, step.step, step.kind, step.role]);
      const head = attempts.get(slot);
      if (!head || order > head.order) {
        const failure =
          step.result === "failed" && end !== undefined && end > after
            ? { at: end, evidence }
            : undefined;
        attempts.set(slot, { order, failure });
      }
    }
    if (steps.length < limit) break;
  }
  if (progress) return { progress };
  let failed: { at: bigint; evidence: string } | undefined;
  for (const { failure } of attempts.values()) {
    if (failure && (!failed || failure.at > failed.at)) failed = failure;
  }
  return failed ? { cause: { reason: "failed_job", evidence: failed.evidence } } : {};
}

const parked = ["triage", "icebox", "backlog", "todo"];

function unstaffed(issue: Record<string, unknown>): boolean {
  const reach = row(issue.reach, "issue reach");
  if (
    reach.route_status === "live" ||
    reach.route_status === "holder_unresponsive" ||
    reach.holder_state === "live"
  )
    return false;
  return (
    reach.holder_state === "gone" || (reach.route_status === "no_holder" && issue.claim === null)
  );
}

export async function causeOf(
  read: (path: string) => Promise<unknown>,
  scope: DispatchScope,
  issue: Record<string, unknown> | undefined
): Promise<FollowCause> {
  if (issue && scope.issue) {
    const planNeeds = records(issue.plan_needs, "plan dependencies").map(
      (value) => row(value, "plan dependency").issue
    );
    for (const blocker of new Set([
      ...records(issue.blocked_by, "blockers"),
      ...records(issue.needs, "needs"),
      ...planNeeds,
    ])) {
      if (typeof blocker !== "string" || !/^[A-Z][A-Z0-9]*-\d+$/.test(blocker))
        throw new Error("Dispatch returned an invalid dependency key");
      const dependency = row(
        await read(`/api/v2/issues/${blocker}?exclude=artifacts&include=reach`),
        "dependency"
      );
      if (dependency.key !== blocker || !text(dependency.status))
        throw new Error("Dispatch returned the wrong dependency");
      if (
        dependency.status !== "done" &&
        (unstaffed(dependency) ||
          (parked.includes(String(dependency.status)) &&
            dependency.claim === null &&
            dependency.route === null))
      ) {
        return { reason: "unworked_dependency", evidence: `dispatch://${blocker}` };
      }
    }
    if (unstaffed(issue))
      return { reason: "no_running_owner", evidence: `dispatch://${scope.issue}` };
  }
  return { reason: "unresolved", evidence: scope.item };
}
