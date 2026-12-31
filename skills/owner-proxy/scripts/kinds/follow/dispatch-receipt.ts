import { object } from "../dispatch/shape.ts";
import {
  type DispatchEvent,
  type DispatchScope,
  type ReadPath,
  timeline,
  timeOf,
} from "./dispatch-source.ts";
import { sameAttribution, sourceAttribution } from "./identity.ts";
import type { FollowActionReceipt, FollowAttribution, FollowDue } from "./types.ts";

export function deliveryAttemptRef(ref: string, attempt: number): string {
  return attempt === 1 ? ref : `${ref}#delivery-attempt-${attempt}`;
}

function uniqueAttribution(values: readonly FollowAttribution[]) {
  const first = values[0];
  if (first && values.every((value) => sameAttribution(value, first))) return first;
}

export function deliveryAttribution(
  events: readonly DispatchEvent[],
  id: string,
  target: string,
  attempt: number
): FollowAttribution | undefined {
  const matches = events.flatMap(({ type, payload, actor }) => {
    if (
      type !== "comment.delivery" ||
      payload.comment_id !== id ||
      payload.target !== target ||
      payload.attempt !== attempt
    )
      return [];
    const attribution = sourceAttribution(actor);
    return attribution ? [attribution] : [];
  });
  return uniqueAttribution(matches);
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
  const comment = object(value);
  if (
    comment?.ask_id !== scope.ask ||
    comment.issue_key !== (scope.issue ?? null) ||
    (!scope.issue && comment.artifact_id !== scope.artifact) ||
    comment.deleted_at != null ||
    comment.edited_at != null ||
    comment.body !== body ||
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
  mode: string;
}

export async function confirmFollowDelivery(
  read: ReadPath,
  binding: RetryBinding,
  writers: readonly FollowAttribution[],
  response?: unknown
): Promise<FollowActionReceipt | undefined> {
  const { scope, id, ref, target, attempt, mode } = binding;
  const returned = object(response);
  if (returned && (returned.comment_id !== id || returned.target !== target)) return;
  const requested = sourceAttribution(returned?.requested_by);
  if (
    returned?.attempt === attempt + 1 &&
    returned.delivery === mode &&
    requested &&
    writers.some((writer) => sameAttribution(writer, requested))
  )
    return { ref: deliveryAttemptRef(ref, attempt + 1), ...requested };

  const events = await timeline(read, scope);
  const matching = events.filter(
    ({ type, payload }) =>
      type === "comment.delivery" &&
      payload.comment_id === id &&
      payload.ask_id === scope.ask &&
      payload.target === target &&
      payload.attempt === attempt + 1 &&
      payload.delivery === mode
  );
  const attribution = deliveryAttribution(matching, id, target, attempt + 1);
  if (attribution && writers.some((writer) => sameAttribution(writer, attribution))) {
    return { ref: deliveryAttemptRef(ref, attempt + 1), ...attribution };
  }
}
