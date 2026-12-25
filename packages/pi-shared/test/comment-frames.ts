/**
 * A targeted `comment.created` frame as the listener publishes it to a session, for the tests of
 * the accept step and the answer route: by default a person's post to that session's direct
 * conversation, built as a direct post's sender builds it; `owner` makes it any other comment.
 */

/** The members of a comment that name what owns it. */
export interface CommentOwner {
  readonly direct_session_id: string | null;
  readonly issue_key: string | null;
  readonly artifact_id: string | null;
}

export interface CommentFrameOptions {
  /** The session the frame is delivered to. */
  readonly session: string;
  readonly id: string;
  readonly body: string;
  readonly mode?: "aside" | "steer" | "btw";
  readonly attempt?: number;
  readonly author?: { readonly id: string; readonly kind: string };
  /** The attempt's target; `session:<session>` by default. */
  readonly target?: string;
  /** The comment's owner; a post of `session`'s direct conversation by default. */
  readonly owner?: CommentOwner;
  /** The event header's issue key, where it differs from the owner's: a carried post's header is
   *  built from its row and names none. */
  readonly eventIssueKey?: string | null;
  readonly broadcastId?: string;
}

export function commentFrame(options: CommentFrameOptions): string {
  const mode = options.mode ?? "steer";
  const attempt = options.attempt ?? 1;
  const target = options.target ?? `session:${options.session}`;
  const author = options.author ?? { id: "alice", kind: "user" };
  const owner = options.owner ?? {
    direct_session_id: options.session,
    issue_key: null,
    artifact_id: null,
  };
  const createdAt = "2026-09-30T00:00:00Z";
  return JSON.stringify({
    dedupe_key: `agent.${options.session}.${options.id}:${mode}`,
    event_id: `evt-${options.id}`,
    issued_at: 1_760_000_000_000,
    payload: JSON.stringify({
      delivery: { attempt, mode, comment_id: options.id, target },
      event: {
        id: 0,
        seq: 0,
        type: "comment.created",
        issue_key: options.eventIssueKey === undefined ? owner.issue_key : options.eventIssueKey,
        artifact_id: owner.artifact_id,
        project: "",
        actor: author,
        notify: false,
        created_at: createdAt,
        payload: {
          id: options.id,
          ...owner,
          artifact_name: "",
          broadcast_id: options.broadcastId ?? null,
          author,
          body: options.body,
          body_truncated: false,
          reply_to: null,
          answers: null,
          ask_id: null,
          thread_root_id: options.id,
          created_at: createdAt,
          edited_at: null,
          deleted_at: null,
          deleted_by: null,
          mentions: [{ target, delivery: mode, session_id: options.session }],
          deliveries: [
            {
              comment_id: options.id,
              target,
              attempt,
              delivery: mode,
              session_id: options.session,
              envelope_id: null,
              duplicate: false,
              state: "pending",
              error: null,
              resolve_error: null,
              reply_id: null,
              created_at: createdAt,
            },
          ],
          reply_block: null,
        },
      },
    }),
    payload_summary: options.body,
    source: "dispatch",
    source_event_id: `src-${options.id}`,
    topic: `notifications.agent.${options.session}`,
  });
}
