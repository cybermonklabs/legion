/** Objects a captured issue, object read or events page holds for replay-memory.ts lookups.
 *  These reads never add an issue or document to the run's memory. */
import { isJson, type Json } from "./replay-values";

export type CapturedLookup = (path: string) => unknown;

/** The row-shaped objects in captured issue events pages, under any paging query. Ask and
 *  comment events embed their rows (model.AskEventPayload, AskEditEventPayload,
 *  CommentEventPayload); artifact.created and artifact.renamed embed artifacts. The newest
 *  captured identity event wins, and artifact.removed holds no standing document.
 *  Receipt/follower payloads and artifact.version do not hold those complete rows. */
export function capturedEventObjects(
  paths: Iterable<string>,
  captured: CapturedLookup,
  kind: "ask" | "comment" | "artifact"
): Json[] {
  const objects = new Map<string, { event: number; object: Json | undefined }>();
  for (const path of paths) {
    if (!/^\/api\/v1\/issues\/[^/?]+\/events(?:\?|$)/.test(path)) continue;
    const body = captured(path);
    if (!Array.isArray(body)) continue;
    for (const event of body) {
      if (
        !isJson(event) ||
        typeof event.id !== "number" ||
        typeof event.type !== "string" ||
        !isJson(event.payload)
      )
        continue;
      const matches =
        kind === "artifact"
          ? ["artifact.created", "artifact.renamed", "artifact.removed"].includes(event.type)
          : event.type.startsWith(`${kind}.`) ||
            (kind === "comment" && event.type.startsWith("suggestion."));
      if (!matches) continue;
      const object = kind === "artifact" ? event.payload.artifact : event.payload;
      if (!isJson(object) || typeof object.id !== "string" || typeof object.issue_key !== "string")
        continue;
      const prior = objects.get(object.id);
      if (prior !== undefined && prior.event >= event.id) continue;
      objects.set(object.id, {
        event: event.id,
        object: event.type === "artifact.removed" ? undefined : object,
      });
    }
  }
  return [...objects.values()].flatMap(({ object }) => (object === undefined ? [] : [object]));
}

/** An artifact as an issue's read or documents list, its own read, or its captured identity
 *  events hold it, with its issue; no partial artifact is built from an artifact.version event. */
export function capturedArtifact(
  paths: Iterable<string>,
  captured: CapturedLookup,
  match: (artifact: Json) => boolean,
  key?: string
): { artifact: Json; issueKey: string } | undefined {
  const all = [...paths];
  for (const path of all) {
    const owner = /^\/api\/v1\/issues\/([^/?]+)(?:\/artifacts)?$/.exec(path)?.[1];
    if (owner === undefined || (key !== undefined && owner !== key)) continue;
    const body = captured(path);
    const listed = Array.isArray(body)
      ? body
      : isJson(body) && Array.isArray(body.artifacts)
        ? body.artifacts
        : [];
    const artifact = listed.find((entry): entry is Json => isJson(entry) && match(entry));
    if (artifact !== undefined) return { artifact, issueKey: owner };
  }
  const owned = (artifact: unknown): artifact is Json =>
    isJson(artifact) &&
    typeof artifact.issue_key === "string" &&
    (key === undefined || artifact.issue_key === key) &&
    match(artifact);
  for (const path of all) {
    if (!/^\/api\/v1\/(?:artifacts\/[^/?]+|issues\/[^/?]+\/artifacts\/[^/?]+)$/.test(path))
      continue;
    const artifact = captured(path);
    if (owned(artifact)) return { artifact, issueKey: String(artifact.issue_key) };
  }
  const artifact = capturedEventObjects(all, captured, "artifact").find(owned);
  return artifact === undefined ? undefined : { artifact, issueKey: String(artifact.issue_key) };
}

/** Whether a captured list, comment thread or row-shaped event holds comment id of key. */
export function capturedCommentKnown(
  paths: Iterable<string>,
  captured: CapturedLookup,
  key: string,
  id: string
): boolean {
  const listed = captured(`/api/v1/issues/${key}/comments`);
  if (Array.isArray(listed) && listed.some((comment) => isJson(comment) && comment.id === id))
    return true;
  const ofIssue = (comment: unknown) =>
    isJson(comment) && comment.id === id && comment.issue_key === key;
  const all = [...paths];
  for (const path of all) {
    if (!/^\/api\/v1\/comments\/[^/?]+$/.test(path)) continue;
    const read = captured(path);
    if (
      isJson(read) &&
      (ofIssue(read.comment) || (Array.isArray(read.replies) && read.replies.some(ofIssue)))
    )
      return true;
  }
  return capturedEventObjects(all, captured, "comment").some(ofIssue);
}

/** Whether a captured asks list, ask read or row-shaped event holds an issue-level ask. */
export function capturedAskKnown(
  paths: Iterable<string>,
  captured: CapturedLookup,
  key: string,
  id: string
): boolean {
  const held = (ask: Json) => ask.id === id;
  const ofIssue = (ask: unknown) =>
    isJson(ask) && ask.id === id && ask.issue_key === key && (ask.artifact_id ?? null) === null;
  const asks = `/api/v1/issues/${key}/asks`;
  const all = [...paths];
  for (const path of all) {
    if (path === asks || path.startsWith(`${asks}?`)) {
      if (capturedAskRows(path, captured).some(held)) return true;
    }
    if (!/^\/api\/v1\/asks\/[^/?]+$/.test(path)) continue;
    if (capturedAskRows(path, captured).some(ofIssue)) return true;
  }
  return capturedEventObjects(all, captured, "ask").some(ofIssue);
}

/** Asks listed by an issue, an asks list (including threads), or an ask's own read: the route is
 *  tested first, and only a read of one of those routes is looked up. */
function capturedAskRows(path: string, captured: CapturedLookup): Json[] {
  const route = path.split("?")[0] ?? "";
  if (!/^\/api\/v1\/(?:issues\/[^/]+(?:\/asks)?|asks\/[^/]+)$/.test(route)) return [];
  const body = captured(path);
  const listed = Array.isArray(body)
    ? body
    : isJson(body)
      ? (body.open_asks ?? body.threads ?? [body.ask])
      : [];
  return Array.isArray(listed) ? listed.filter(isJson) : [];
}

/** Captured ask rows, including events pages. Explicit reads override event history. */
export function capturedAsks(paths: Iterable<string>, captured: CapturedLookup): Json[] {
  const all = [...paths];
  const asks = new Map(
    capturedEventObjects(all, captured, "ask").map((ask) => [String(ask.id), ask])
  );
  for (const path of all) {
    for (const ask of capturedAskRows(path, captured)) {
      if (typeof ask.id === "string") asks.set(ask.id, ask);
    }
  }
  return [...asks.values()];
}

/** Captured open approval asks. */
export function capturedApprovalAsks(paths: Iterable<string>, captured: CapturedLookup): Json[] {
  return capturedAsks(paths, captured).filter(
    (ask) => ask.kind === "approval" && ask.state === "open"
  );
}
