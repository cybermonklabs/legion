import { captureCommand } from "../../lib/commands.ts";
import type { ProxyConfig } from "../../lib/config.ts";
import { proxySession } from "../../lib/failure-report.ts";
import { object, text } from "../dispatch/shape.ts";
import { type DispatchRead, readAsDispatchOwner } from "../dispatch/transport.ts";
import { dispatchDelivery, dispatchNotificationText } from "./dispatch-delivery.ts";
import { dispatchProgress } from "./dispatch-progress.ts";
import { records, row, scopeOf, timeline } from "./dispatch-source.ts";
import { causeOf, dispatchWorkflow } from "./dispatch-workflow.ts";
import type { FollowDue, FollowInspection } from "./types.ts";

interface DispatchNotification {
  session(): string;
  checkIdentity(session: string, owner: string): Promise<void>;
  post(path: string, body: Record<string, unknown>): Promise<unknown>;
}

const ownNotification: DispatchNotification = {
  session: proxySession,
  async checkIdentity(session, owner) {
    const result = await captureCommand(["dispatch", "api", "--path", "/api/v1/whoami"], {
      timeoutMs: 30_000,
    });
    if (result.code !== 0)
      throw new Error("Dispatch could not verify the follow-through credential");
    const actor = row(JSON.parse(result.stdout), "credential");
    if (
      actor.kind !== "agent" ||
      actor.session !== session ||
      !Array.isArray(actor.scopes) ||
      actor.scopes.some((scope) => scope === "approve" || scope === "person" || scope === "read") ||
      text(actor.owner)?.toLowerCase() === owner.toLowerCase() ||
      actor.sign_in_required === true
    ) {
      throw new Error("Dispatch follow-through needs the proxy's own writable session credential");
    }
  },
  async post(path, body) {
    const result = await captureCommand(
      ["dispatch", "api", "--method", "POST", "--path", path, "--body-file", "-"],
      {
        timeoutMs: 30_000,
        stdin: JSON.stringify(body),
      }
    );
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
  return async (due: FollowDue, mark: string, config: ProxyConfig): Promise<FollowInspection> => {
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
    const target = targetOf(due.step === "asker_action" ? asker : (assignee ?? asker));
    const replies = records(detail.replies, "ask replies").map((value) => row(value, "ask reply"));
    const events = await timeline(get, scope);
    const progress = dispatchProgress(due, scope, ask, workOwner, replies, events);
    if (progress) return { progress };
    const workflow =
      scope.issue && due.step === "approval_progress"
        ? await dispatchWorkflow(get, scope.issue, due)
        : undefined;
    if (workflow?.progress) return { progress: workflow.progress };
    const delivery = await dispatchDelivery(get, due, scope, target, mark, replies, events);
    const diagnosis =
      scope.issue && due.step !== "approval_progress" && !delivery.cause
        ? await dispatchWorkflow(get, scope.issue, due)
        : workflow;
    const cause = delivery.cause ?? diagnosis?.cause ?? (await causeOf(get, scope, issue));
    if (delivery.delivered) {
      return { delivered: delivery.delivered, ...(cause.reason === "unresolved" ? {} : { cause }) };
    }
    if (delivery.hold || !target) return { cause };
    return {
      cause,
      action: {
        type: "notify",
        target,
        async send(sendMark) {
          if (sendMark !== mark) throw new Error("Dispatch follow-through operation mark changed");
          const session = notification.session();
          if (!session || target === `session:${session}`)
            throw new Error("Dispatch follow-through requires a separate session recipient");
          await notification.checkIdentity(session, config.owner.email);
          const written = row(
            await notification.post(`${scope.path}/comments`, {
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
      },
    };
  };
}

export const inspectDispatch = createDispatchInspector();
