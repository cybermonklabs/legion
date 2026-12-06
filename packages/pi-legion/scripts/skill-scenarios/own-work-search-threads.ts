import type { SearchIndex } from "./own-work-search-index";
import type { CutObservations } from "./own-work-search-observations";
import { unknownFields } from "./own-work-search-reads";
import {
  type Comment,
  GitHubGraphQLFailure,
  ReadFailure,
  type ReviewThread,
  type Turn,
} from "./own-work-search-sources";
import type { UnavailableRead } from "./scored-runs-contracts";

type Reason = UnavailableRead["reason"];
type Fields = Record<string, unknown>;
/** The fields of a thread that change after it is made. */
const mutable = ["isResolved", "line", "startLine", "isOutdated"] as const;

/** Review threads made from the comments the search already reconstructed at the cut, and the ids
 * of today's threads that had no comment then. Today's immutable thread ids join to REST comment
 * ids. A changing field is the eligible reads' answer where they give one, and that answer's
 * reason where they cannot; otherwise resolution is unknown, since no complete all-actor history
 * is held, and `line`, `startLine` and `isOutdated` are today's only where no later push moved
 * the thread. A failed thread read or an unjoined comment leaves the connection unavailable, not
 * shorter. */
export async function threadsAtCut(
  index: SearchIndex,
  { number, head, turn }: { number: number; head: string; turn: Turn },
  posted: readonly Comment[],
  atCut: readonly Comment[],
  observations: CutObservations
): Promise<{ connection?: Fields; afterCut: ReadonlySet<string> }> {
  let threads: ReviewThread[];
  try {
    threads = await index.reviewThreads(number);
  } catch (error) {
    if (!(error instanceof ReadFailure) && !(error instanceof GitHubGraphQLFailure)) throw error;
    return { afterCut: new Set() };
  }
  const cut = Date.parse(turn.at);
  const visible = posted.filter((row) => Date.parse(row.created_at) <= cut);
  const visibleIds = new Set(visible.map((row) => row.id));
  const afterCut = new Set(
    threads
      .filter(
        (thread) => !thread.comments.nodes.some(({ databaseId }) => visibleIds.has(databaseId))
      )
      .map((thread) => thread.id)
  );
  const byComment = new Map<number, ReviewThread>();
  for (const thread of threads)
    for (const comment of thread.comments.nodes) byComment.set(comment.databaseId, thread);
  const groups = new Map<string, { thread: ReviewThread; comments: Comment[] }>();
  for (const row of visible) {
    const root = (row as Comment & { in_reply_to_id?: number }).in_reply_to_id;
    const thread = byComment.get(row.id) ?? (root === undefined ? undefined : byComment.get(root));
    if (!thread) return { afterCut };
    const group = groups.get(thread.id) ?? { thread, comments: [] };
    group.comments.push(row);
    groups.set(thread.id, group);
  }
  const cutComments = new Map(atCut.map((row) => [row.id, row]));
  const nodes: Fields[] = [];
  for (const { thread, comments } of groups.values()) {
    const witness = observations.nodeFields({ kind: "thread", node: thread.id });
    const moved = !comments.every((comment) => comment.commit_id === head);
    const named: Record<string, Reason> = {};
    const changing: Fields = {};
    for (const field of mutable) {
      if (Object.hasOwn(witness.named, field)) named[field] = witness.named[field] as Reason;
      else if (Object.hasOwn(witness.values, field)) changing[field] = witness.values[field];
      else if (field === "isResolved") named[field] = "thread-resolution-history-incomplete";
      else if (moved) named[field] = "position-moved-after-cut";
      else changing[field] = thread[field];
    }
    const rows = comments.map((comment) => cutComments.get(comment.id));
    if (rows.some((row) => row === undefined)) return { afterCut };
    nodes.push({
      id: thread.id,
      path: thread.path,
      originalLine: thread.originalLine,
      originalStartLine: thread.originalStartLine,
      diffSide: thread.diffSide,
      startDiffSide: thread.startDiffSide,
      subjectType: thread.subjectType,
      ...changing,
      ...unknownFields("review-threads", "fields-not-recorded-at-cut", named),
      comments: {
        totalCount: rows.length,
        nodes: rows.map((row) => {
          if (!row) throw new Error("A cut comment disappeared while building its thread");
          return {
            id: row.node_id,
            databaseId: row.id,
            author: {
              login: row.user.login,
              ...unknownFields("review-threads", "fields-not-recorded-at-cut"),
            },
            ...("html_url" in row && typeof row.html_url === "string" && { url: row.html_url }),
            createdAt: row.created_at,
            body: row.body,
            ...unknownFields("review-threads", "fields-not-recorded-at-cut"),
          };
        }),
      },
    });
  }
  return { connection: { totalCount: nodes.length, nodes }, afterCut };
}
