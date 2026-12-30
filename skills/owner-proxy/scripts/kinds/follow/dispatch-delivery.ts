import { object, text } from "../dispatch/shape.ts";
import {
  type DispatchEvent,
  type DispatchRow,
  type DispatchScope,
  type ReadPath,
  row,
  timeOf,
} from "./dispatch-source.ts";
import type { FollowCause, FollowDue, FollowStep } from "./types.ts";

const nextStepWords: Partial<Record<FollowStep, { request: string; equivalent: RegExp }>> = {
  approval_progress: {
    request: "Please start the next phase or update the approved document.",
    equivalent:
      /\b(?:start|begin|move [^.!?\n]* to) the next phase\b|\bupdate the approved document\b/i,
  },
  document_revision: {
    request: "Please submit a new version of the document or withdraw the request.",
    equivalent:
      /\b(?:submit|publish|post|write|send) (?:a|the) (?:new|revised|next) (?:document|version)\b|\bwithdraw the (?:approval )?request\b/i,
  },
  asker_action: {
    request: "Please post your next action on this answer.",
    equivalent: /\b(?:post|record|share|report|take) (?:your|the|a) next (?:action|step)\b/i,
  },
};

export function dispatchNotificationText(
  step: FollowStep,
  item: string,
  mark: string,
  target: string
): string {
  const words = nextStepWords[step];
  if (!words || !/^[\w:-]+$/.test(mark))
    throw new Error("Invalid Dispatch follow-through operation");
  return `${words.request}\n\n${item}\n\n[owner-proxy follow ${mark} for ${target}]`;
}

export interface StoppedComment {
  id: string;
  mode: string;
  ref: string;
  attempt: number;
  author?: string;
}

interface DeliveryObservation {
  delivered?: string;
  cause?: FollowCause;
  hold?: boolean;
  retries?: StoppedComment[];
}

export async function dispatchDelivery(
  read: ReadPath,
  due: FollowDue,
  scope: DispatchScope,
  target: string | undefined,
  mark: string,
  replies: DispatchRow[],
  events: DispatchEvent[]
): Promise<DeliveryObservation> {
  const words = nextStepWords[due.step];
  if (!target || !words) return {};
  const after = timeOf(due.since);
  const marker = `[owner-proxy follow ${mark} for ${target}]`;
  const addressesNextStep = (post: DispatchRow) => {
    const body = text(post.body) ?? "";
    const linksAsk = body
      .match(/dispatch:\/\/[^\s<>()[\]"'`,;]+/g)
      ?.some((ref) => ref.replace(/[.!?]+$/, "") === scope.item);
    return (
      (post.ask_id === scope.ask || linksAsk) &&
      (body.split(/\r?\n/).includes(marker) || words.equivalent.test(body))
    );
  };
  const candidates: {
    post: DispatchRow;
    ref: string;
    kind: "comment" | "message";
    threadLogins?: unknown;
  }[] = [];
  let readFailure: { error: unknown } | undefined;
  async function readCandidate(kind: "comment" | "message", path: string, id: unknown) {
    try {
      const detail = row(await read(path), `${kind} detail`);
      const post = row(detail[kind], kind);
      if (
        post.id !== id ||
        (scope.issue ? post.issue_key !== scope.issue : post.artifact_id !== scope.artifact)
      )
        throw new Error(`Dispatch returned a different ${kind}`);
      return post;
    } catch (error) {
      readFailure ??= { error };
    }
  }
  for (const reply of replies) {
    if (timeOf(reply.created_at) > after && reply.deleted_at == null && addressesNextStep(reply)) {
      candidates.push({ post: reply, ref: scope.commentRef(reply.id), kind: "comment" });
    }
  }
  for (const { type, at, payload } of events) {
    if (
      type !== "comment.created" ||
      timeOf(at) <= after ||
      (!addressesNextStep(payload) && payload.body_truncated !== true)
    )
      continue;
    const ref = scope.commentRef(payload.id);
    const existing = candidates.find((entry) => entry.ref === ref);
    if (existing) {
      existing.threadLogins = payload.thread_logins;
      continue;
    }
    const post = await readCandidate("comment", `/api/v1/comments/${payload.id}`, payload.id);
    if (post && post.deleted_at == null && addressesNextStep(post)) {
      candidates.push({ post, ref, kind: "comment", threadLogins: payload.thread_logins });
    }
  }
  if (scope.issue) {
    for (const event of events) {
      const payload = event.payload;
      if (
        (event.type !== "message.created" && event.type !== "message.answered") ||
        timeOf(event.at) <= after ||
        (!addressesNextStep(payload) && payload.body_truncated !== true)
      )
        continue;
      const id = text(payload.id);
      if (!id || !/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(id))
        throw new Error("Dispatch returned an invalid message ID");
      const message = await readCandidate("message", `${scope.path}/messages/${id}`, id);
      if (message && message.deleted_at == null && addressesNextStep(message)) {
        candidates.push({
          post: message,
          ref: `dispatch://${scope.issue}/message/${id}`,
          kind: "message",
          threadLogins: payload.thread_logins,
        });
      }
    }
  }
  const retries: StoppedComment[] = [];
  let cause: FollowCause | undefined;
  let hold = false;
  for (const { post, ref, kind, threadLogins } of candidates) {
    const ownMark = text(post.body)?.split(/\r?\n/).includes(marker);
    const failure = { reason: "message_not_delivered", evidence: ref } as const;
    if (target.startsWith("person:")) {
      if (
        post.edited_at == null &&
        Array.isArray(threadLogins) &&
        threadLogins.every((login) => typeof login === "string")
      ) {
        if (threadLogins.some((login) => login.toLowerCase() === target.slice("person:".length)))
          return { delivered: ref };
        if (!ownMark) {
          cause ??= failure;
          continue;
        }
      }
      hold = true;
      cause = failure;
      continue;
    }
    const attempt = sessionDelivery(post, target, kind);
    const state = attempt?.state;
    if (state === "sent") return { delivered: ref };
    if (ownMark && attempt?.retryMode && typeof post.id === "string") {
      const author = object(post.author);
      retries.push({
        id: post.id,
        mode: attempt.retryMode,
        ref,
        attempt: attempt.number,
        author: author?.kind === "session" && author.proven === true ? text(author.id) : undefined,
      });
      cause ??= failure;
    } else if (ownMark || (attempt && !attempt.unsent)) {
      hold = true;
      cause = failure;
    } else if (state === "failed") {
      cause ??= failure;
    }
  }
  if (readFailure) throw readFailure.error;
  return { cause, hold, retries };
}

function sessionDelivery(
  post: DispatchRow,
  target: string,
  kind: "comment" | "message"
): { number: number; state: string; unsent: boolean; retryMode?: string } | undefined {
  const { deliveries } = post;
  if (deliveries === null) return undefined;
  if (!Array.isArray(deliveries)) throw new Error("Dispatch returned unreadable delivery attempts");
  let latest: { number: number; state: string; retryMode?: string } | undefined;
  let uncertain = false;
  for (const value of deliveries) {
    const receipt = row(value, "delivery attempt");
    if (
      receipt.session_id !== target.slice("session:".length) &&
      !(receipt.target === target && receipt.session_id == null)
    )
      continue;
    const { attempt, state } = receipt;
    if (
      receipt[`${kind}_id`] !== post.id ||
      typeof attempt !== "number" ||
      !Number.isSafeInteger(attempt) ||
      attempt < 1 ||
      typeof state !== "string" ||
      !["pending", "queued", "sent", "failed"].includes(state)
    ) {
      throw new Error("Dispatch returned an invalid recipient delivery attempt");
    }
    if (
      (state === "sent" || (kind === "message" && receipt.accepted_at != null)) &&
      (post.edited_at == null || timeOf(post.edited_at) <= timeOf(receipt.created_at))
    )
      return { number: attempt, state: "sent", unsent: false };
    const mode = text(receipt.delivery);
    const unsent =
      state === "failed" &&
      receipt.first_tried_at == null &&
      Number.isFinite(Date.parse(String(receipt.stopped_at)));
    uncertain ||= !unsent;
    const retryMode =
      kind === "comment" &&
      unsent &&
      receipt.target === target &&
      post.edited_at == null &&
      mode &&
      ["btw", "aside", "steer"].includes(mode)
        ? mode
        : undefined;
    if (!latest || attempt > latest.number)
      latest = { number: attempt, state: state === "sent" ? "pending" : state, retryMode };
  }
  return (
    latest && { ...latest, unsent: !uncertain, retryMode: uncertain ? undefined : latest.retryMode }
  );
}
