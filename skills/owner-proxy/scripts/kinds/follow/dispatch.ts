import type { ProxyConfig } from "../../lib/config.ts";
import { object, text } from "../dispatch/shape.ts";
import { type DispatchRead, readAsDispatchOwner } from "../dispatch/transport.ts";
import { dispatchDelivery } from "./dispatch-delivery.ts";
import { dispatchProgress } from "./dispatch-progress.ts";
import { records, row, scopedPostReader, scopeOf, timeline } from "./dispatch-source.ts";
import { causeOf, dispatchWorkflow, type WorkflowObservation } from "./dispatch-workflow.ts";
import { dispatchAction, ownNotification } from "./dispatch-write.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

function person(login: unknown) {
  const id = text(login)?.toLowerCase();
  return id ? { kind: "user", id } : undefined;
}

function targetOf(actor: Record<string, unknown> | undefined): string | undefined {
  const id = text(actor?.id);
  if (!id) return;
  if (actor?.kind === "user" && /^[a-z0-9._%+@-]+$/i.test(id)) return `person:${id.toLowerCase()}`;
  if (actor?.kind === "session" && actor.proven === true && /^[a-z0-9_-]+$/i.test(id))
    return `session:${id}`;
}

export function createDispatchInspector(
  read: DispatchRead = readAsDispatchOwner,
  notification = ownNotification
) {
  return async (
    due: FollowDue,
    mark: string,
    config: ProxyConfig,
    progressOnly = false
  ): Promise<FollowInspection> => {
    const scope = scopeOf(due);
    const get = (path: string) => read(config, path);
    const [detailValue, issueValue] = await Promise.all([
      get(`/api/v1/asks/${scope.ask}`),
      scope.issue &&
        get(`/api/v2/issues/${scope.issue}?exclude=artifacts&include=reach,plan_needs`),
    ]);
    const detail = row(detailValue, "ask detail");
    const ask = row(detail.ask, "ask");
    if (
      ask.id !== scope.ask ||
      ask.issue_key !== (scope.issue ?? null) ||
      (!scope.issue && ask.artifact_id !== scope.artifact) ||
      ask.kind !== (due.decision.kind === "questions" ? "question" : "approval")
    )
      throw new Error("Dispatch returned a different ask");
    const issue = scope.issue ? row(issueValue, "issue") : undefined;
    if (issue && (issue.key !== scope.issue || !text(issue.status)))
      throw new Error("Dispatch returned a different issue");
    const asker = row(ask.author, "ask author");
    if (asker.kind !== "system" && (!text(asker.id) || !text(asker.kind)))
      throw new Error("Dispatch returned an invalid asker");
    const assignee = person(issue?.assignee);
    let workOwner =
      due.step !== "asker_action" && issue
        ? (assignee ?? object(object(issue.claim)?.actor) ?? asker)
        : asker;
    if (due.step === "approval_progress" && scope.artifact) {
      const document = row(await get(scope.path), "approval document");
      if (
        document.id !== scope.artifact ||
        document.project !== due.decision.project ||
        document.issue_key !== null
      ) {
        throw new Error("Dispatch returned a different approval document");
      }
      workOwner = row(document.created_by, "document creator");
    }
    const target = targetOf(workOwner);
    const replies = records(detail.replies, "ask replies").map((value) => row(value, "ask reply"));
    const events = await timeline(get, scope);
    const readPost = scopedPostReader(get, scope);
    const observed = await dispatchProgress(due, scope, ask, workOwner, replies, events, readPost);
    if (observed.progress) return observed;
    const readDelivery = await dispatchDelivery(
      readPost,
      due,
      scope,
      target,
      mark,
      replies,
      events
    ).then(
      (delivery) => ({ delivery }),
      (error: unknown) => ({ error })
    );
    let workflow: WorkflowObservation | undefined;
    let readFailure = observed.readFailure;
    if (scope.issue && due.step === "approval_progress") {
      try {
        workflow = await dispatchWorkflow(get, scope.issue, due, progressOnly);
      } catch (error) {
        readFailure ??= { error };
      }
    }
    if (workflow?.progress) return { progress: workflow.progress };
    if ("error" in readDelivery) throw readFailure?.error ?? readDelivery.error;
    const { delivery } = readDelivery;
    if (progressOnly) {
      if (delivery.delivered) {
        const failed = readFailure ?? delivery.readFailure;
        return { delivered: delivery.delivered, ...(failed && { readFailure: failed }) };
      }
      if (readFailure) throw readFailure.error;
      return {};
    }
    let cause: FollowInspection["cause"];
    try {
      if (readFailure) throw readFailure.error;
      const diagnosis =
        scope.issue && due.step !== "approval_progress" && !delivery.cause
          ? await dispatchWorkflow(get, scope.issue, due)
          : workflow;
      cause = delivery.cause ?? diagnosis?.cause ?? (await causeOf(get, scope, issue));
    } catch (error) {
      if (delivery.delivered) return { delivered: delivery.delivered, readFailure: { error } };
      throw error;
    }
    if (delivery.delivered) {
      return {
        delivered: delivery.delivered,
        ...(cause.reason !== "unresolved" && { cause }),
        ...(delivery.readFailure && { readFailure: delivery.readFailure }),
      };
    }
    if (delivery.hold || !target) return { cause };
    return delivery.retries?.length
      ? {
          cause,
          retries: delivery.retries.map((retry) =>
            dispatchAction(notification, get, due, scope, target, mark, retry)
          ),
        }
      : { cause, action: dispatchAction(notification, get, due, scope, target, mark) };
  };
}

export const inspectDispatch = createDispatchInspector();
