import { dispatchCreateKey } from "./commands.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableDispatchFact } from "./judge-read-failures.ts";
import type { AppliedSpecEdit } from "./learning-daily-followups.ts";
import {
  followupID,
  type NoticeTarget,
  noticeIssue,
  personLogin,
} from "./learning-daily-followups-entries.ts";
import { specRef } from "./learning-daily-followups-native.ts";
import type { FollowupWrite } from "./learning-daily-followups-send.ts";
import {
  type DailyReadConfig,
  DailyReadFailure,
  dailyFactReader,
  dailyReadKey,
} from "./learning-daily-history-read.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

type NoticeBlock = Pick<AppliedSpecEdit, "artifact" | "project" | "slug" | "block" | "old">;

function paragraphRef(edit: NoticeBlock, version?: number) {
  const block = `${specRef(edit)}#b-${encodeURIComponent(edit.block)}`;
  return version === undefined ? block : `${block}@v${version}`;
}

function noticeIndex(edit: NoticeBlock, pin?: number) {
  const item = paragraphRef(edit, pin);
  return { item, path: `/api/v1/references?to=${encodeURIComponent(item)}` };
}

export function noticeIndexUnavailable(records: readonly ProxyEntry[], edit: AppliedSpecEdit) {
  const version = edit.text === "" ? edit.version - 1 : edit.version;
  const { item, path } = noticeIndex(edit, edit.text === "" ? version : undefined);
  return records.some(
    (row) =>
      row.type === "verdict" &&
      row.kind === "proxy" &&
      row.verdict === "cannot_judge" &&
      row.item === item &&
      row.revision === version &&
      row.required_read === path
  );
}

type NoticeRevision = { config: DailyReadConfig; version: number };

export function noticeFollowupKey({ editKey }: AppliedSpecEdit, { issue, owner }: NoticeTarget) {
  return dispatchCreateKey("learning-spec-notice", editKey, issue, owner);
}

export async function specNoticeTargets(
  edit: NoticeBlock,
  options: {
    known?: readonly NoticeTarget[];
    failed?: (ref: string, error: unknown) => void | Promise<void>;
    records?: readonly ProxyEntry[];
  } & ({ pinned: NoticeRevision; current?: never } | { pinned?: never; current: NoticeRevision })
) {
  const { known = [], failed, records = [], pinned } = options;
  const { config, version } = options.pinned !== undefined ? options.pinned : options.current;
  const { item: ref, path } = noticeIndex(edit, pinned?.version);
  const readIndex = dailyFactReader(config, {
    kind: "proxy",
    item: ref,
    project: edit.project,
    revision: version,
    arrived: null,
  });

  const edges = await readIndex(path, (value) => {
    const graph = asObject(value);
    const node = asObject(graph?.node);
    const parent = asObject(node?.parent);
    const pin = asObject(node?.pin);
    if (
      node?.kind !== "block" ||
      node.block_id !== edit.block ||
      node.project !== edit.project ||
      parent?.kind !== "artifact" ||
      parent.id !== edit.artifact ||
      !Array.isArray(graph?.edges)
    )
      throw new UnreadableDispatchFact(`Dispatch did not identify the changed paragraph at ${ref}`);
    if (
      pinned &&
      (pin?.version !== pinned.version ||
        typeof pin.text !== "string" ||
        pin.text.trim() !== edit.old)
    )
      throw new UnreadableDispatchFact(
        `Dispatch did not prove the text of the removed paragraph at ${ref}`
      );
    return graph.edges;
  });

  const sources = new Map<string, Set<string>>();
  for (const value of edges) {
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
    const item = `dispatch://${issue}`;
    const project = issue.split("-")[0];
    const revision = paragraphRef(edit, version);
    const path = `/api/v1/issues/${issue}`;
    const key = dailyReadKey(config.owner.email.toLowerCase(), item, revision, path);
    if (
      records.some(
        (row) => row.type === "verdict" && row.verdict === "cannot_judge" && row.failure_key === key
      )
    )
      continue;
    const readIssue = dailyFactReader(config, {
      kind: "proxy",
      item,
      project,
      revision,
      arrived: null,
    });
    try {
      const fact = await readIssue(path, (value) => {
        const result = asObject(value);
        if (
          result?.key !== issue ||
          result.project !== project ||
          (result.primary_artifact_id !== null && typeof result.primary_artifact_id !== "string") ||
          (result.assignee !== null && typeof result.assignee !== "string")
        )
          throw new UnreadableDispatchFact(
            `Dispatch did not identify issue ${issue} and its owner`
          );
        return result;
      });
      const spec = fact.primary_artifact_id;
      if (typeof spec !== "string" || !candidates.has(spec)) continue;
      if (typeof fact.assignee === "string" && personLogin.test(fact.assignee))
        targets.push({ issue, owner: fact.assignee });
    } catch (error) {
      if (!failed) throw error;
      if (!(error instanceof DailyReadFailure && error.terminal)) complete = false;
      await failed(item, error);
    }
  }
  return { targets, complete };
}

export function specNotice(edit: AppliedSpecEdit, target: NoticeTarget): FollowupWrite {
  const { issue, owner } = target;
  const key = noticeFollowupKey(edit, target);
  const root = `/api/v1/issues/${issue}`;
  const ref = `dispatch://${issue}`;
  const removal = edit.text === "" && edit.old !== null;
  const block = paragraphRef(edit, removal ? edit.version - 1 : edit.version);
  const change = removal ? edit.old : edit.text;
  const action = removal ? "was removed" : "changed";
  const label = removal ? "Removed paragraph" : "Changed paragraph";
  const marker = `Owner proxy request key: ${key}`;
  const recipient = `[@${owner}](dispatch://person/${owner})`;
  return {
    write: { key, ref, operation: "learning_daily_notice" },
    project: issue.split("-")[0],
    root,
    route: `${root}/comments`,
    message: `${recipient}, a paragraph that your Spec cites ${action}.\n\n${marker}\n\n${change}\n\n[${label}](${block}) · [Source decision](${edit.source})`,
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
