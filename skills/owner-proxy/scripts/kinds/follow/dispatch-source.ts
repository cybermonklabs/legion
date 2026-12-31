import { object, text, timestamp } from "../dispatch/shape.ts";
import type { FollowDue } from "./types.ts";

export type DispatchRow = Record<string, unknown>;
export type ReadPath = (path: string) => Promise<unknown>;
export type ReadPost = (kind: "comment" | "message", id: unknown) => Promise<DispatchRow>;

export interface DispatchScope {
  item: string;
  ask: string;
  issue?: string;
  artifact?: string;
  path: string;
  commentRef(id: unknown): string;
}

const uuid = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
const issueAsk = new RegExp(`^dispatch://([A-Z][A-Z0-9]*-[1-9][0-9]*)/ask/(${uuid})$`);
const documentAsk = new RegExp(`^dispatch://([A-Z][A-Z0-9]*)/artifact/(${uuid})/ask/(${uuid})$`);
const objectId = new RegExp(`^${uuid}$`);

export function referencesDispatchItem(body: unknown, item: string): boolean {
  return (
    text(body)
      ?.match(/dispatch:\/\/[^\s<>()[\]"'`,;]+/g)
      ?.some((ref) => ref.replace(/[.!?]+$/, "") === item) ?? false
  );
}

const excludedAskEventTypes = [
  "artifact.approved",
  "artifact.changes_requested",
  "ask.anchor_refreshed",
  "ask.answered",
  "ask.asked_of",
  "ask.edited",
  "ask.rewrite_failed",
  "ask.rewriting",
  "ask.follower_added",
  "ask.follower_removed",
  "ask.handed_back",
  "ask.opened",
  "ask.resolved",
  "block.invalid",
  "block.repaired",
  "comment.anchor_refreshed",
  "comment.answered",
  "comment.deleted",
  "comment.delivery",
  "comment.edited",
  "comment.reopened",
  "comment.resolved",
  "suggestion.accepted",
  "suggestion.rejected",
  "thread.follower_added",
  "thread.follower_removed",
  "user_thread_state.updated",
].join(",");

export function scopeOf({ decision, step }: FollowDue): DispatchScope {
  if (
    (decision.kind === "questions" && step !== "asker_action") ||
    (decision.kind === "approvals" &&
      step !== "approval_progress" &&
      step !== "document_revision") ||
    !["questions", "approvals"].includes(decision.kind)
  )
    throw new Error("Invalid Dispatch follow-through step");
  const issue = issueAsk.exec(decision.item);
  const doc = documentAsk.exec(decision.item);
  if ((!issue || issue[1]?.split("-")[0] !== decision.project) && doc?.[1] !== decision.project) {
    throw new Error("Dispatch follow-through requires the full ask reference and its project");
  }
  const ask = issue?.[2] ?? doc?.[3];
  if (!ask) throw new Error("Dispatch follow-through ask reference has no ID");
  const owner = decision.item.slice(0, decision.item.lastIndexOf("/ask/"));
  return {
    item: decision.item,
    ask,
    issue: issue?.[1],
    artifact: doc?.[2],
    path: issue ? `/api/v1/issues/${issue[1]}` : `/api/v1/artifacts/${doc?.[2]}`,
    commentRef(id) {
      if (typeof id !== "string" || !objectId.test(id))
        throw new Error("Dispatch returned an invalid comment ID");
      return `${owner}/comment/${id}`;
    },
  };
}

export function row(value: unknown, field: string): DispatchRow {
  const result = object(value);
  if (!result) throw new Error(`Dispatch returned an invalid ${field}`);
  return result;
}

export function scopedPostReader(read: ReadPath, scope: DispatchScope): ReadPost {
  const pending = new Map<string, Promise<DispatchRow>>();
  return (kind, id) => {
    if (typeof id !== "string" || !objectId.test(id))
      throw new Error(`Dispatch returned an invalid ${kind} ID`);
    const path = kind === "comment" ? `/api/v1/comments/${id}` : `${scope.path}/messages/${id}`;
    const previous = pending.get(path);
    if (previous) return previous;
    const request = read(path).then((value) => {
      const detail = row(value, `${kind} detail`);
      const post = row(detail[kind], kind);
      if (
        post.id !== id ||
        (scope.issue ? post.issue_key !== scope.issue : post.artifact_id !== scope.artifact)
      )
        throw new Error(`Dispatch returned a different ${kind}`);
      return post;
    });
    pending.set(path, request);
    return request;
  };
}

export function records(value: unknown, field: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`Dispatch returned an invalid ${field} list`);
  return value;
}

export function timeOf(value: unknown): bigint {
  const at = timestamp(value, "record time");
  const submillis = /\.\d{3}(\d+)/.exec(at)?.[1] ?? "";
  return BigInt(Date.parse(at)) * 1_000_000n + BigInt(submillis.padEnd(6, "0").slice(0, 6));
}

export function sameActor(
  attributed: DispatchRow | undefined,
  expected: DispatchRow | undefined
): boolean {
  if (!expected || attributed?.proven !== true) return false;
  const act = object(attributed.act);
  if (expected.kind === "session" && attributed.kind === "user" && act?.session_proven === true) {
    return typeof expected.id === "string" && act.session === expected.id;
  }
  if (attributed.kind !== expected.kind) return false;
  const id = text(attributed.id);
  const target = text(expected.id);
  return (
    !!id &&
    !!target &&
    (expected.kind === "user" ? id.toLowerCase() === target.toLowerCase() : id === target)
  );
}

export interface DispatchEvent {
  id: number;
  type: string;
  payload: DispatchRow;
  actor: DispatchRow;
  at: string;
}

export async function timeline(read: ReadPath, scope: DispatchScope): Promise<DispatchEvent[]> {
  const limit = 200;
  const events: DispatchEvent[] = [];
  let before = Number.POSITIVE_INFINITY;
  for (;;) {
    const afterPage = Number.isFinite(before) ? `&before=${before}` : "";
    const page = records(
      await read(
        `${scope.path}/events?order=desc&limit=${limit}&exclude_types=${excludedAskEventTypes}${afterPage}`
      ),
      "timeline"
    );
    for (const value of page) {
      const event = row(value, "event");
      const { id, seq, type } = event;
      if (
        typeof id !== "number" ||
        !Number.isSafeInteger(id) ||
        id < 1 ||
        typeof seq !== "number" ||
        !Number.isSafeInteger(seq) ||
        seq < 1 ||
        seq >= before ||
        typeof type !== "string" ||
        (scope.issue
          ? event.issue_key !== scope.issue
          : event.issue_key !== null || event.artifact_id !== scope.artifact)
      ) {
        throw new Error("Dispatch returned an invalid or out-of-scope timeline event");
      }
      before = seq;
      events.push({
        id,
        type,
        at: timestamp(event.created_at, "event time"),
        actor: row(event.actor, "event actor"),
        payload: row(event.payload, "event payload"),
      });
    }
    if (page.length < limit) return events.reverse();
  }
}

export function eventRef(id: number): string {
  return `/api/v2/events/${id}`;
}
