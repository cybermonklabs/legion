import { captureKeyedDispatchCreate, dispatchCreateKey } from "../../lib/commands.ts";
import { proxySession } from "../../lib/failure-report.ts";
import { object } from "../dispatch/shape.ts";
import { guardedFollowWrite } from "./before-spawn.ts";
import { dispatchNotificationText, type StoppedComment } from "./dispatch-delivery.ts";
import {
  confirmFollowComment,
  confirmFollowDelivery,
  deliveryAttemptRef,
} from "./dispatch-receipt.ts";
import type { DispatchScope, ReadPath } from "./dispatch-source.ts";
import { requireDispatchSession } from "./identity.ts";
import {
  type FollowAction,
  type FollowAttribution,
  type FollowDue,
  type FollowWrite,
  followWriteCancelled,
} from "./types.ts";

export interface DispatchNotification {
  session(): string;
  checkIdentity(session: string): Promise<FollowAttribution>;
  post(
    path: string,
    body: Record<string, unknown>,
    key: string,
    beforeWrite?: () => Promise<boolean>
  ): Promise<unknown>;
}

export const ownNotification: DispatchNotification = {
  session: proxySession,
  checkIdentity: requireDispatchSession,
  async post(path, body, key, beforeWrite) {
    const result = await guardedFollowWrite(beforeWrite, (beforeSpawn) =>
      captureKeyedDispatchCreate(path, key, body, {
        timeoutMs: 30_000,
        keyedOutcome: true,
        beforeSpawn,
      })
    );
    if (result === followWriteCancelled) return result;
    if (result.dispatchRefusal || result.code === 2 || result.code === 77 || result.code === 127)
      throw new Error("Dispatch refused to run the follow-through write");
    try {
      const answer = object(JSON.parse(result.stdout));
      if (result.code === 0 || (result.code === 1 && answer?.status === "refused")) return answer;
    } catch {
      return undefined;
    }
  },
};

export function dispatchAction(
  notification: DispatchNotification,
  read: ReadPath,
  due: FollowDue,
  scope: DispatchScope,
  target: string,
  mark: string,
  retry?: StoppedComment
): FollowAction {
  const path = retry ? `/api/v1/comments/${retry.id}/deliveries` : `${scope.path}/comments`;
  const key = dispatchCreateKey(
    "follow-through",
    mark,
    path,
    target,
    retry ? String(retry.attempt) : "initial"
  );
  const item = retry?.ref ?? scope.item;
  const operation = retry ? "follow_comment_delivery" : "follow_comment";
  const write: FollowWrite = { key, item, operation };
  const body = retry
    ? { target, delivery: retry.mode }
    : {
        ask_id: scope.ask,
        mentions: [{ target }],
        body: dispatchNotificationText(due.step, scope.item, mark, target),
      };
  const identify = async () => {
    const session = notification.session();
    if (!session || target === `session:${session}`)
      throw new Error("Dispatch follow-through requires a separate session recipient");
    return notification.checkIdentity(session);
  };
  return {
    type: "notify",
    target,
    ...(retry && {
      retryOf: deliveryAttemptRef(retry.ref, retry.attempt),
      retrySource: { comment: retry.ref, attribution: retry.attribution },
    }),
    write: { ...write, body, identify },
    async send(sendMark, beforeWrite, recordedWriters, requestBody = body) {
      if (sendMark !== mark) throw new Error("Dispatch follow-through operation mark changed");
      const writers = recordedWriters ?? [await identify()];
      const result = await notification.post(path, requestBody, key, beforeWrite);
      if (result === followWriteCancelled) return;
      const outcome = object(result);
      if (outcome?.status === "refused")
        throw new Error(`Dispatch refused the follow-through write (${String(outcome.code)})`);
      if (outcome?.status === "in_flight") return { state: "pending" };
      if (
        outcome?.status !== "created" &&
        outcome?.status !== "replayed" &&
        outcome?.status !== "committed_no_receipt"
      )
        return { state: "unknown" };
      const response = outcome.status === "committed_no_receipt" ? undefined : outcome.receipt;
      const receipt = await (retry
        ? confirmFollowDelivery(read, { scope, target, mark, ...retry }, writers, response)
        : confirmFollowComment(
            read,
            due,
            { scope, since: due.since, target, body: String(requestBody.body) },
            writers,
            response
          )
      ).catch(() => undefined);
      return receipt ? { state: "confirmed", receipt } : { state: "committed_unattributed" };
    },
  };
}
