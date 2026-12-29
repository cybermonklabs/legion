import { stringField } from "../../lib/json.ts";
import type { AgentGitHub } from "./github-agent.ts";
import { actor, instant, later, positiveId } from "./github-source.ts";
import type { FollowInspection } from "./types.ts";

type Comment = Record<string, unknown>;

export function issueCommentsPath(number: number): string {
  return `/issues/${number}/comments`;
}

export function commentRef(pull: string, comment: Comment, review = false): string {
  const id = positiveId(comment.id);
  if (!id) throw new Error("GitHub comment did not include a valid ID");
  return `${pull}#${review ? "discussion_r" : "issuecomment-"}${id}`;
}

export function authorReply(
  comments: Comment[],
  author: string,
  pull: string,
  since: string,
  review = false
) {
  for (const comment of comments) {
    if (actor(comment) !== author) continue;
    const at = instant(comment.created_at);
    if (!at) throw new Error("GitHub comment did not include its creation time");
    if (later(at, since)) return { at, ref: commentRef(pull, comment, review) };
  }
}

export async function notifyOnPull(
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
  if (!/^[a-z\d](?:[a-z\d-]*[a-z\d])?$/i.test(author) || !/^[\w-]+$/.test(mark)) return { cause };
  const writer = await agent.writer("comment");
  if (!writer) return { cause };
  const body = `@${author} ${request}\n\n<!-- ${mark} -->`;
  const sameMessage = comments.find((comment) => {
    const at = instant(comment.created_at);
    return (
      at && later(at, from) && actor(comment) === writer && stringField(comment, "body") === body
    );
  });
  if (sameMessage) return { delivered: commentRef(pull, sameMessage) };
  return {
    cause:
      cause?.reason === "unresolved" ? { reason: "message_not_delivered", evidence: pull } : cause,
    action: {
      type: "notify",
      target: `${pull} @${author}`,
      async send(sendingMark, beforeWrite) {
        if (sendingMark !== mark || (await agent.writer("comment")) !== writer) {
          throw new Error("GitHub notification identity or operation changed before sending");
        }
        if (beforeWrite && !(await beforeWrite())) return;
        const response = await agent.post(issueCommentsPath(number), { body });
        if (
          actor(response) !== writer ||
          typeof response !== "object" ||
          !response ||
          stringField(response, "body") !== body
        ) {
          throw new Error("GitHub comment response did not confirm the session's notification");
        }
        return commentRef(pull, response as Comment);
      },
    },
  };
}
