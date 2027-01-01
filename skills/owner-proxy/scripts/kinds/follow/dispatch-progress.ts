import { object, text, timestamp } from "../dispatch/shape.ts";
import {
  type DispatchEvent,
  type DispatchRow,
  type DispatchScope,
  eventRef,
  type ReadPost,
  records,
  referencesDispatchItem,
  row,
  sameActor,
  timeOf,
} from "./dispatch-source.ts";
import type { FollowDue, FollowInspection, FollowWitness } from "./types.ts";

const phases = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
];
const commitLink = /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/commit\/[0-9a-f]{40}$/i;

export function approvalVersions(due: FollowDue): Map<string, number> {
  const documents = records(object(due.decision.revision)?.documents, "approved document versions");
  if (!documents.length) throw new Error("Dispatch approval has no original document version");
  return new Map(
    documents.map((value) => {
      const document = row(value, "approval document");
      const artifact = text(document.artifact_id);
      const version = document.version;
      if (
        !artifact ||
        typeof version !== "number" ||
        !Number.isSafeInteger(version) ||
        version < 1
      ) {
        throw new Error("Dispatch returned an invalid original document version");
      }
      return [artifact, version];
    })
  );
}

export async function dispatchProgress(
  due: FollowDue,
  scope: DispatchScope,
  ask: DispatchRow,
  owner: DispatchRow | undefined,
  replies: DispatchRow[],
  events: DispatchEvent[],
  readPost: ReadPost
): Promise<Pick<FollowInspection, "progress" | "readFailure">> {
  const after = timeOf(due.since);
  const approval = due.step !== "asker_action";
  const versions = approval ? approvalVersions(due) : undefined;
  const document =
    text(ask.artifact_id) ??
    text(object(ask.anchor)?.artifact_id) ??
    text(object(ask.block_artifact)?.id) ??
    text(ask.question_document);
  const found: FollowWitness[] = [];
  let readFailure: FollowInspection["readFailure"];
  const resolution = object(ask.resolution);
  if (
    due.step === "document_revision" &&
    resolution?.kind === "withdrawn" &&
    timeOf(resolution.at) > after
  ) {
    found.push({ ref: scope.item, at: timestamp(resolution.at, "withdrawal time") });
  }
  if (due.step !== "document_revision") {
    for (const reply of replies) {
      if (reply.ask_id !== scope.ask)
        throw new Error("Dispatch returned a reply for a different ask");
      if (timeOf(reply.created_at) > after && sameActor(object(reply.author), owner)) {
        found.push({
          ref: scope.commentRef(reply.id),
          at: timestamp(reply.created_at, "reply time"),
        });
      }
    }
  }
  let previousPhase = -1;
  let previousLinks = new Set<string>();
  for (const event of events) {
    const { payload, at, type, actor } = event;
    const recent = timeOf(at) > after;
    const witness = { at, ref: eventRef(event.id) };
    const attributed = sameActor(actor, owner);
    if (
      scope.issue &&
      (type === "issue.created" || type === "issue.updated" || type === "issue.closed")
    ) {
      if (payload.key !== scope.issue || !text(payload.status))
        throw new Error("Dispatch returned an invalid issue write event");
      const phase = phases.indexOf(String(payload.status));
      const changed = Array.isArray(payload.changed) ? payload.changed : [];
      const statusChanged = changed.includes("status");
      if (
        recent &&
        due.step === "approval_progress" &&
        statusChanged &&
        previousPhase >= 0 &&
        phase > previousPhase &&
        phase >= phases.indexOf("in_progress")
      )
        found.push(witness);
      if (recent && !approval && statusChanged && attributed) found.push(witness);
      if (phase >= 0) previousPhase = phase;
      if (Array.isArray(payload.external_links)) {
        const links = new Set(
          payload.external_links
            .map((link) => text(object(link)?.url))
            .filter((url): url is string => !!url)
        );
        if (recent && !approval && attributed && changed.includes("external_links")) {
          for (const link of links) {
            if (commitLink.test(link) && !previousLinks.has(link)) found.push({ at, ref: link });
          }
        }
        previousLinks = links;
      }
    }
    if (!recent) continue;
    if (type === "comment.created" && attributed && due.step !== "document_revision") {
      if (payload.ask_id !== scope.ask) {
        if (payload.ask_id != null) continue;
        if (!approval) {
          let body = payload.body;
          if (payload.body_truncated === true) {
            try {
              const post = await readPost("comment", payload.id);
              if (
                post.ask_id != null ||
                post.deleted_at != null ||
                post.edited_at != null ||
                !sameActor(object(post.author), owner)
              )
                continue;
              body = post.body;
            } catch (error) {
              readFailure ??= { error };
              continue;
            }
          }
          if (!referencesDispatchItem(body, scope.item)) continue;
        }
      }
      found.push({ at, ref: scope.commentRef(payload.id) });
    }
    if (type === "artifact.version") {
      const id = text(payload.artifact_id);
      if (!id) throw new Error("Dispatch version event has no document ID");
      const base = versions?.get(id);
      if (base === undefined && (approval || document !== id)) continue;
      const version = row(payload.version, "document version");
      const number = version.number;
      if (typeof number !== "number" || !Number.isSafeInteger(number) || number < 1)
        throw new Error("Dispatch returned an invalid version number");
      if (base !== undefined && number <= base) continue;
      const authors = records(version.authors, "version authors");
      if (
        due.step === "document_revision" ||
        attributed ||
        authors.some((author) => sameActor(object(author), owner))
      )
        found.push(witness);
    }
    if (
      (type === "message.created" || type === "message.answered") &&
      attributed &&
      due.step !== "document_revision"
    ) {
      if (text(payload.body)?.includes(scope.item) || due.step === "approval_progress")
        found.push(witness);
    }
  }
  const [progress] = found.sort((a, b) =>
    timeOf(a.at) < timeOf(b.at) ? -1 : timeOf(a.at) > timeOf(b.at) ? 1 : 0
  );
  return { ...(progress && { progress }), ...(readFailure && { readFailure }) };
}
