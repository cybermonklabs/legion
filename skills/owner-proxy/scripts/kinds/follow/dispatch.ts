import { captureKeyedDispatchCreate, dispatchCreateKey } from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import { proxySession } from "../../lib/failure-report.ts";
import { object, text } from "../dispatch/shape.ts";
import { type DispatchRead, readAsDispatchOwner } from "../dispatch/transport.ts";
import {
  dispatchDelivery,
  dispatchNotificationText,
  type StoppedComment,
} from "./dispatch-delivery.ts";
import { dispatchProgress } from "./dispatch-progress.ts";
import { records, row, scopeOf, timeline } from "./dispatch-source.ts";
import { causeOf, dispatchWorkflow, type WorkflowObservation } from "./dispatch-workflow.ts";
import { requireDispatchSession } from "./identity.ts";
import type { FollowAction, FollowDue, FollowInspection } from "./types.ts";

interface DispatchNotification {
  session(): string;
  checkIdentity(session: string): Promise<void>;
  post(path: string, body: Record<string, unknown>, key: string): Promise<unknown>;
}

const ownNotification: DispatchNotification = {
  session: proxySession,
  checkIdentity: requireDispatchSession,
  async post(path, body, key) {
    const result = await captureKeyedDispatchCreate(path, key, body, { timeoutMs: 30_000 });
    if (result.code !== 0) throw new Error("Dispatch could not confirm the follow-through comment");
    return JSON.parse(result.stdout) as unknown;
  },
};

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
    const progress = dispatchProgress(due, scope, ask, workOwner, replies, events);
    if (progress) return { progress };
    const readDelivery = await dispatchDelivery(
      get,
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
    let workflowReadFailure: { error: unknown } | undefined;
    if (scope.issue && due.step === "approval_progress") {
      try {
        workflow = await dispatchWorkflow(get, scope.issue, due, progressOnly);
      } catch (error) {
        workflowReadFailure = { error };
      }
    }
    if (workflow?.progress) return { progress: workflow.progress };
    if ("error" in readDelivery) throw readDelivery.error;
    const { delivery } = readDelivery;
    if (progressOnly) {
      if (delivery.delivered) return { delivered: delivery.delivered };
      if (workflowReadFailure) throw workflowReadFailure.error;
      return {};
    }
    let cause: FollowInspection["cause"];
    try {
      if (workflowReadFailure) throw workflowReadFailure.error;
      const diagnosis =
        scope.issue && due.step !== "approval_progress" && !delivery.cause
          ? await dispatchWorkflow(get, scope.issue, due)
          : workflow;
      cause = delivery.cause ?? diagnosis?.cause ?? (await causeOf(get, scope, issue));
    } catch (error) {
      if (delivery.delivered) return { delivered: delivery.delivered };
      throw error;
    }
    if (delivery.delivered) {
      return { delivered: delivery.delivered, ...(cause.reason === "unresolved" ? {} : { cause }) };
    }
    if (delivery.hold || !target) return { cause };
    const action = (retry?: StoppedComment): FollowAction => ({
      type: "notify",
      target,
      ...(retry && {
        retryOf: deliveryAttemptRef(retry.ref, retry.attempt),
        retrySource: { comment: retry.ref, author: retry.author },
      }),
      async send(sendMark, beforeWrite) {
        if (sendMark !== mark) throw new Error("Dispatch follow-through operation mark changed");
        const session = notification.session();
        if (!session || target === `session:${session}`)
          throw new Error("Dispatch follow-through requires a separate session recipient");
        await notification.checkIdentity(session);
        if (beforeWrite && !(await beforeWrite())) return;
        const post = (path: string, body: Record<string, unknown>) =>
          notification.post(
            path,
            body,
            dispatchCreateKey(
              "follow-through",
              mark,
              path,
              target,
              retry ? String(retry.attempt) : "initial"
            )
          );
        if (retry) {
          const written = row(
            await post(`/api/v1/comments/${retry.id}/deliveries`, {
              actor: { kind: "session", id: session },
              target,
              delivery: retry.mode,
            }),
            "written delivery attempt"
          );
          if (
            written.comment_id !== retry.id ||
            written.target !== target ||
            typeof written.attempt !== "number" ||
            !Number.isSafeInteger(written.attempt) ||
            written.attempt <= retry.attempt
          )
            throw new Error(
              "Dispatch did not confirm a new attempt for this comment and recipient"
            );
          return deliveryAttemptRef(retry.ref, written.attempt);
        }
        const written = row(
          await post(`${scope.path}/comments`, {
            ask_id: scope.ask,
            actor: { kind: "session", id: session },
            mentions: [{ target }],
            body: dispatchNotificationText(due.step, scope.item, mark, target),
          }),
          "written comment"
        );
        const author = object(written.author);
        if (
          written.ask_id !== scope.ask ||
          author?.kind !== "session" ||
          author.id !== session ||
          author.proven !== true
        ) {
          throw new Error(
            "Dispatch did not confirm the follow-through comment as the proxy session"
          );
        }
        return scope.commentRef(written.id);
      },
    });
    return delivery.retries?.length
      ? { cause, retries: delivery.retries.map(action) }
      : { cause, action: action() };
  };
}

function deliveryAttemptRef(ref: string, attempt: number): string {
  return attempt === 1 ? ref : `${ref}#delivery-attempt-${attempt}`;
}

export const inspectDispatch = createDispatchInspector();
