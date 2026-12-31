import { object, text } from "../dispatch/shape.ts";
import { sessionDelivery } from "./dispatch-attempt.ts";
import { type DispatchScope, type ReadPath, timeOf } from "./dispatch-source.ts";
import { sameAttribution, sourceAttribution } from "./identity.ts";
import type { FollowActionReceipt, FollowAttribution, FollowDue } from "./types.ts";

export function deliveryAttemptRef(ref: string, attempt: number): string {
  return attempt === 1 ? ref : `${ref}#delivery-attempt-${attempt}`;
}

export function dispatchNotificationMarker(mark: string, target: string): string {
  return `[owner-proxy follow ${mark} for ${target}]`;
}

function sourceComment(value: unknown, scope: DispatchScope) {
  const comment = object(value);
  if (
    comment?.ask_id === scope.ask &&
    comment.issue_key === (scope.issue ?? null) &&
    (scope.issue || comment.artifact_id === scope.artifact) &&
    comment.deleted_at == null &&
    comment.edited_at == null
  )
    return comment;
}

interface CommentBinding {
  scope: DispatchScope;
  since: string;
  target: string;
  body: string;
}

function commentReceipt(
  value: unknown,
  { scope, since, target, body }: CommentBinding,
  writers: readonly FollowAttribution[]
): FollowActionReceipt | undefined {
  const comment = sourceComment(value, scope);
  if (
    comment?.body !== body ||
    !Array.isArray(comment.mentions) ||
    !comment.mentions.some((mention) => object(mention)?.target === target) ||
    timeOf(comment.created_at) <= timeOf(since)
  )
    return;
  const attribution = sourceAttribution(comment.author);
  if (!attribution || !writers.some((writer) => sameAttribution(writer, attribution))) return;
  return { ref: scope.commentRef(comment.id), ...attribution };
}

export async function confirmFollowComment(
  read: ReadPath,
  due: FollowDue,
  binding: CommentBinding,
  writers: readonly FollowAttribution[],
  response?: unknown
) {
  const direct = commentReceipt(response, binding, writers);
  if (direct) return direct;
  const { scope } = binding;
  const detail = object(await read(`/api/v1/asks/${scope.ask}`));
  const ask = object(detail?.ask);
  if (
    ask?.id !== scope.ask ||
    ask.kind !== (due.decision.kind === "questions" ? "question" : "approval") ||
    ask.issue_key !== (scope.issue ?? null) ||
    (!scope.issue && ask.artifact_id !== scope.artifact) ||
    !Array.isArray(detail?.replies)
  )
    return;
  const responseId = object(response)?.id;
  const receipts = new Map<string, FollowActionReceipt>();
  for (const reply of detail.replies) {
    if (responseId !== undefined && object(reply)?.id !== responseId) continue;
    const receipt = commentReceipt(reply, binding, writers);
    if (!receipt) continue;
    const prior = receipts.get(receipt.ref);
    if (prior && !sameAttribution(prior, receipt)) return;
    receipts.set(receipt.ref, receipt);
  }
  return receipts.size === 1 ? receipts.values().next().value : undefined;
}

interface RetryBinding {
  scope: DispatchScope;
  id: string;
  ref: string;
  target: string;
  attempt: number;
  mode?: string;
  mark: string;
}

export async function confirmFollowDelivery(
  read: ReadPath,
  binding: RetryBinding,
  writers: readonly FollowAttribution[],
  response?: unknown
): Promise<FollowActionReceipt | undefined> {
  const { scope, id, ref, target, attempt, mode, mark } = binding;
  const returned = object(response);
  const attemptNumber = (receipt: Record<string, unknown> | undefined, delivery = mode) => {
    const number = receipt?.attempt;
    if (
      receipt?.comment_id === id &&
      receipt.target === target &&
      delivery !== undefined &&
      receipt.delivery === delivery &&
      typeof number === "number" &&
      Number.isSafeInteger(number) &&
      number === attempt + 1
    )
      return number;
  };
  const returnedNumber = attemptNumber(returned);
  if (response !== undefined && returnedNumber === undefined) return;
  if (returnedNumber !== undefined && returned?.requested_by != null) {
    const requester = sourceAttribution(returned.requested_by);
    if (requester && writers.some((writer) => sameAttribution(writer, requester))) {
      return { ref: deliveryAttemptRef(ref, returnedNumber), ...requester };
    }
    return;
  }

  const detail = object(await read(`/api/v1/comments/${id}`));
  const comment = sourceComment(detail?.comment, scope);
  if (
    comment?.id !== id ||
    !text(comment.body)?.split(/\r?\n/).includes(dispatchNotificationMarker(mark, target)) ||
    !Array.isArray(comment.deliveries)
  )
    return;
  const delivery =
    mode ??
    sessionDelivery(
      {
        ...comment,
        deliveries: comment.deliveries.filter((value) => object(value)?.attempt === attempt),
      },
      target,
      "comment"
    )?.retryMode;
  let match: FollowActionReceipt | undefined;
  for (const value of comment.deliveries) {
    const receipt = object(value);
    const number = attemptNumber(receipt, delivery);
    if (number === undefined || (returnedNumber !== undefined && number !== returnedNumber))
      continue;
    const requester = sourceAttribution(receipt?.requested_by);
    if (!requester || !writers.some((writer) => sameAttribution(writer, requester))) continue;
    if (match) return;
    match = { ref: deliveryAttemptRef(ref, number), ...requester };
  }
  return match;
}
