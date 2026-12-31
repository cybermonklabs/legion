import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { getLearning } from "./learning-daily-events.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import {
  followupID,
  type NoticeTarget,
  noticeIssue,
  personLogin,
} from "./learning-daily-followups-entries.ts";
import { specRef } from "./learning-daily-followups-native.ts";
import type { FollowupWrite } from "./learning-daily-followups-send.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

export function noticeFollowupKey({ editKey }: AppliedSpecEdit, { issue, owner }: NoticeTarget) {
  return dispatchCreateKey("learning-spec-notice", editKey, issue, owner);
}

export async function specNoticeTargets(
  edit: AppliedSpecEdit,
  known: readonly NoticeTarget[],
  failed: (ref: string, error: unknown) => void
) {
  const ref = `${specRef(edit)}#b-${encodeURIComponent(edit.block)}`;
  const graph = asObject(await getLearning(`/api/v1/references?to=${encodeURIComponent(ref)}`));
  const node = asObject(graph?.node);
  const parent = asObject(node?.parent);
  if (
    node?.kind !== "block" ||
    node.block_id !== edit.block ||
    node.project !== edit.project ||
    parent?.kind !== "artifact" ||
    parent.id !== edit.artifact ||
    !Array.isArray(graph?.edges)
  )
    throw new Error(`Dispatch did not identify the changed paragraph at ${ref}`);

  const sources = new Map<string, Set<string>>();
  for (const value of graph.edges) {
    const edge = asObject(value);
    if (edge?.direction !== "in" || edge.kind !== "mentions") continue;
    const from = asObject(edge.node);
    const block = from?.kind === "block" ? from : asObject(edge.block);
    const artifact = asObject(block?.parent);
    const issue = block?.issue_key;
    if (
      block?.kind !== "block" ||
      typeof issue !== "string" ||
      !noticeIssue.test(issue) ||
      artifact?.kind !== "artifact" ||
      typeof artifact.id !== "string" ||
      !followupID.test(artifact.id)
    )
      continue;
    const refs = sources.get(issue) ?? new Set<string>();
    refs.add(artifact.id);
    sources.set(issue, refs);
  }

  const targets = [...known];
  let complete = true;
  for (const [issue, candidates] of sources) {
    if (known.some((target) => target.issue === issue)) continue;
    try {
      const fact = asObject(await getLearning(`/api/v1/issues/${issue}`));
      const spec = fact?.primary_artifact_id;
      if (fact?.key !== issue) throw new Error(`Dispatch did not identify issue ${issue}`);
      if (typeof spec !== "string" || !candidates.has(spec)) continue;
      if (typeof fact.assignee === "string" && personLogin.test(fact.assignee))
        targets.push({ issue, owner: fact.assignee });
    } catch (error) {
      complete = false;
      failed(`dispatch://${issue}`, error);
    }
  }
  return { targets, complete };
}

export function specNotice(edit: AppliedSpecEdit, target: NoticeTarget): FollowupWrite {
  const { issue, owner } = target;
  const key = noticeFollowupKey(edit, target);
  const root = `/api/v1/issues/${issue}`;
  const ref = `dispatch://${issue}`;
  const block = `${specRef(edit)}#b-${encodeURIComponent(edit.block)}@v${edit.version}`;
  const marker = `Owner proxy request key: ${key}`;
  const recipient = `[@${owner}](dispatch://person/${owner})`;
  return {
    write: { key, ref, operation: "learning_daily_notice" },
    root,
    route: `${root}/comments`,
    message: `${recipient}, a paragraph that your Spec cites changed.\n\n${marker}\n\n${edit.text}\n\n[Changed paragraph](${block}) · [Source decision](${edit.source})`,
    payload: (body) => ({ body, mentions: [{ target: `person:${owner}` }] }),
    receipt(value, message) {
      const post = asObject(value);
      if (
        post?.issue_key === issue &&
        post.artifact_id === null &&
        post.body === message &&
        typeof post.id === "string" &&
        followupID.test(post.id)
      )
        return { id: post.id };
    },
    event(event, message, session) {
      if (
        event.type !== "comment.created" ||
        event.issue_key !== issue ||
        event.artifact_id !== null
      )
        return;
      const post = asObject(event.payload);
      if (
        post?.issue_key === issue &&
        post.artifact_id === null &&
        learningWriter(post.author, session) &&
        typeof post.id === "string" &&
        followupID.test(post.id) &&
        typeof post.body === "string" &&
        (post.body === message ||
          (post.body_truncated === true &&
            post.body.includes(marker) &&
            message.startsWith(post.body)))
      )
        return post.id;
    },
  };
}
