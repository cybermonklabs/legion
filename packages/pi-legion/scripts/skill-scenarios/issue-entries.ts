import { isJson, type Json } from "./replay-values";

const APPROVAL_ASK_OPTIONS: readonly Json[] = [
  { label: "Approve", description: "Approve this version of the document." },
  { label: "Request changes", description: "Say what must change before it can be approved." },
];

export function approvalDocuments(ask: Json | undefined): Json[] {
  const approval = ask?.approval;
  return isJson(approval) && Array.isArray(approval.documents)
    ? approval.documents.filter(isJson)
    : [];
}

export function openApprovalNames(ask: Json, artifactIds: readonly unknown[]): boolean {
  return (
    ask.kind === "approval" &&
    ask.state === "open" &&
    approvalDocuments(ask).some((listed) => artifactIds.includes(listed.artifact_id))
  );
}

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
    artifact_id: null,
    ask_id: askId,
    author: actor,
    body,
    broadcast_id: null,
    created_at: created,
    deleted_at: null,
    deleted_by: null,
    deliveries: null,
    direct_session_id: null,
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
