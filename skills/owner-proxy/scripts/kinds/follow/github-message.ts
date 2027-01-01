import { stringField } from "../../lib/json.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { actor, instant, later, positiveId } from "./github-source.ts";
import { type FollowInspection, followWriteCancelled } from "./types.ts";

type Comment = Record<string, unknown>;
type CommentAnchor = "issuecomment-" | "discussion_r" | "commitcomment-";

export interface CommentThread {
  root: string;
  path: string;
  commit?: string;
}

export interface ObservedCommentThread extends CommentThread {
  comments: Comment[];
}

export function issueCommentsPath(number: number): string {
  return `/issues/${number}/comments`;
}

function commentRef(root: string, comment: Comment, anchor: CommentAnchor) {
  const id = positiveId(comment.id);
  if (!id) throw new Error("GitHub comment did not include a valid ID");
  return `${root}#${anchor}${id}`;
}

export function authorReply(
  comments: Comment[],
  author: string,
  root: string,
  since: string,
  anchor: CommentAnchor = "issuecomment-"
) {
  for (const comment of comments) {
    if (actor(comment) !== author) continue;
    const at = instant(comment.created_at);
    if (!at) throw new Error("GitHub comment did not include its creation time");
    if (later(at, since)) return { at, ref: commentRef(root, comment, anchor) };
  }
}

export function notifyOnPull(
  agent: AgentGitHub,
  comments: Comment[],
  pull: string,
  number: number,
  author: string,
  request: string,
  mark: string,
  from: string,
  cause: FollowInspection["cause"]
): Promise<FollowInspection> {
  const thread = { root: pull, path: issueCommentsPath(number) };
  return notifyOnThread(
    agent,
    [{ ...thread, comments }],
    thread,
    author,
    request,
    mark,
    from,
    cause
  );
}

export async function notifyOnThread(
  agent: AgentGitHub,
  evidence: readonly ObservedCommentThread[],
  thread: CommentThread,
  author: string,
  request: string,
  mark: string,
  from: string,
  cause: FollowInspection["cause"],
  readFailure?: { error: unknown }
): Promise<FollowInspection> {
  if (!/^[a-z\d](?:[a-z\d-]*[a-z\d])?$/i.test(author) || !/^[\w-]+$/.test(mark)) return { cause };
  const { root, path, commit } = thread;
  const permission = commit ? "contents" : "comment";
  const anchor = commit ? "commitcomment-" : "issuecomment-";
  const writer = await agent.writer(permission);
  if (!writer) {
    if (readFailure) throw readFailure.error;
    return { cause };
  }
  const body = `@${author} ${request}\n\n<!-- ${mark} -->`;
  for (const observed of evidence) {
    const sameMessage = observed.comments.find((comment) => {
      const at = instant(comment.created_at);
      return (
        at && later(at, from) && actor(comment) === writer && stringField(comment, "body") === body
      );
    });
    if (sameMessage) {
      return {
        delivered: commentRef(
          observed.root,
          sameMessage,
          observed.commit ? "commitcomment-" : "issuecomment-"
        ),
        ...(readFailure && { readFailure }),
      };
    }
  }
  if (readFailure) throw readFailure.error;
  return {
    cause:
      cause?.reason === "unresolved" ? { reason: "message_not_delivered", evidence: root } : cause,
    action: {
      type: "notify",
      target: `${root} @${author}`,
      async send(sendingMark, beforeWrite) {
        if (sendingMark !== mark || (await agent.writer(permission)) !== writer) {
          throw new Error("GitHub notification identity or operation changed before sending");
        }
        const response = await agent.post(path, { body }, beforeWrite);
        if (response === followWriteCancelled) return;
        if (
          actor(response) !== writer ||
          typeof response !== "object" ||
          !response ||
          stringField(response, "body") !== body ||
          (commit !== undefined && stringField(response, "commit_id") !== commit)
        ) {
          throw new Error("GitHub comment response did not confirm the session's notification");
        }
        return commentRef(root, response as Comment, anchor);
      },
    },
  };
}
