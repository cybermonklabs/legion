/**
 * The comment, the message and the approval ask a write of the Dispatch replay stand-in stores on
 * an issue, as the write's answer and the run's later reads give each: `postedComment`
 * (comment-routes.ts `postComment`), `postedMessage` (`postMessage`) and `openedApprovalAsk`
 * (approval-request.ts `requestApproval`), with the documents an approval ask names
 * (`approvalDocuments`). Each builds its entry from what it is given alone.
 */
import { isJson, type Json } from "./replay-values";

/** The two options of every approval ask, as Dispatch opens one (api/reviews.go
 *  approvalAskOptions; docs ApprovalOptionApprove and ApprovalOptionRequestChanges). An option's
 *  `id` is the block id of the part Dispatch indexes it as, which no write's answer carries and a
 *  read gives once the index reaches the ask (model.AskOption, attachAskPartIDs); the stand-in
 *  indexes no part, so its reads give none, as Dispatch's do before the index reaches the ask. */
const APPROVAL_ASK_OPTIONS: readonly Json[] = [
  { label: "Approve", description: "Approve this version of the document." },
  { label: "Request changes", description: "Say what must change before it can be approved." },
];

/** The documents an approval ask names (model.AskApproval's `documents`); none for no ask. */
export function approvalDocuments(ask: Json | undefined): Json[] {
  const approval = ask?.approval;
  return isJson(approval) && Array.isArray(approval.documents)
    ? approval.documents.filter(isJson)
    : [];
}

/** Whether an open approval ask names any of these documents. */
export function openApprovalNames(ask: Json, documents: readonly Json[]): boolean {
  return (
    ask.kind === "approval" &&
    ask.state === "open" &&
    approvalDocuments(ask).some((listed) =>
      documents.some((document) => document.artifact_id === listed.artifact_id)
    )
  );
}

/** The comment `POST /api/v1/issues/{key}/comments` stores of `input`, its body
 *  (comment-routes.ts `postComment`), as its answer and the run's later reads give it: `id`, by
 *  `actor` at `created`, on issue `key`, with its `body`, its `anchor` (null for none), the
 *  comment it replies to (`replyTo`), the ask it replies under (`askId`) and whose `turn` it
 *  leaves. */
export function postedComment(
  input: Json,
  {
    anchor,
    askId,
    actor,
    body,
    created,
    id,
    key,
    replyTo,
    turn,
  }: {
    readonly anchor: Json | null;
    readonly askId: string | null;
    readonly actor: Json;
    readonly body: string | undefined;
    readonly created: string;
    readonly id: string;
    readonly key: string;
    readonly replyTo: string | null;
    readonly turn: string | null;
  }
): Json {
  return {
    anchor,
    answers: null,
    // The route of an issue's comments stores the comment under its issue alone: its
    // artifact_id is the owning artifact's (owner.ArtifactID), which that route names none of.
    artifact_id: null,
    ask_id: askId,
    author: actor,
    body,
    created_at: created,
    deleted_at: null,
    deleted_by: null,
    deliveries: null,
    edited_at: null,
    id,
    issue_key: key,
    mentions: Array.isArray(input.mentions)
      ? input.mentions.filter(isJson).map((mention) => ({
          delivery: "pending",
          session_id: null,
          target: String(mention.target),
        }))
      : null,
    reply_block: null,
    reply_to: replyTo,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn,
  };
}

/** The message `POST /api/v1/issues/{key}/messages` stores (comment-routes.ts `postMessage`), as
 *  its answer and the run's later reads give it: `id`, by `actor` at `created`, on issue `key`,
 *  with its `body`. */
export function postedMessage({
  actor,
  body,
  created,
  id,
  key,
}: {
  readonly actor: Json;
  readonly body: string;
  readonly created: string;
  readonly id: string;
  readonly key: string;
}): Json {
  return {
    author: actor,
    body,
    broadcast_id: null,
    created_at: created,
    deleted_at: null,
    deleted_by: null,
    deliveries: null,
    edited_at: null,
    id,
    in_reply_to: null,
    issue_key: key,
    reply_block: null,
    target: null,
  };
}

/** The approval ask `POST /api/v1/artifacts/{id}/approval-requests` opens on issue `key`
 *  (approval-request.ts `requestApproval`), before the request names its documents and words its
 *  question: `id`, by `actor` at `created`, with the two options of every approval ask. */
export function openedApprovalAsk({
  actor,
  created,
  id,
  key,
}: {
  readonly actor: Json;
  readonly created: string;
  readonly id: string;
  readonly key: string;
}): Json {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: actor,
    block_id: null,
    created_at: created,
    edited_at: null,
    id,
    issue_key: key,
    kind: "approval",
    multiple: false,
    options: APPROVAL_ASK_OPTIONS.map((option) => ({ ...option })),
    question: "",
    state: "open",
    urgency: "high",
  };
}
