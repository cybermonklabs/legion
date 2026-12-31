import { asObject } from "./json.ts";
import { getLearning } from "./learning-daily-events.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

type Read = (path: string) => Promise<unknown>;

interface DraftEditIdentity {
  version: number;
  key: string;
  sessions: readonly string[];
}

interface PriorApproval {
  approvalVersion: number;
  approvalEventId: number;
  approvalSeq: number;
}

export type DraftEditHistory = {
  editEventId: number;
  editSeq: number;
  editSession: string;
} & (PriorApproval | { approvalVersion?: undefined });

function positiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function incomplete(artifact: string, detail: string) {
  return new Error(`Incomplete Dispatch approval history for ${artifact}: ${detail}`);
}

function directOwner(value: unknown, owner: string, artifact: string): boolean {
  const actor = asObject(value);
  if (
    !actor ||
    typeof actor.kind !== "string" ||
    !actor.kind ||
    typeof actor.id !== "string" ||
    !actor.id
  ) {
    throw incomplete(artifact, "a review lacks its native actor");
  }
  if (actor.kind !== "user" || actor.id.toLowerCase() !== owner.toLowerCase()) return false;
  if (actor.act != null) {
    if (!asObject(actor.act))
      throw incomplete(artifact, "an owner review has unreadable attribution");
    return false;
  }
  if (actor.proven !== true && actor.proven !== undefined) {
    throw incomplete(artifact, "an owner review has unreadable attribution");
  }
  return true;
}

function ownerApproval(value: unknown, artifact: string, owner: string, eventActor?: unknown) {
  const review = asObject(value);
  if (!review || review.artifact_id !== artifact || !positiveInteger(review.version)) {
    throw incomplete(artifact, "a review lacks its document and version");
  }
  const { kind, carries_version, version } = review;
  if (
    kind !== undefined &&
    kind !== "person" &&
    kind !== "plan_review" &&
    kind !== "parent_owner"
  ) {
    throw incomplete(artifact, "a review has an unreadable kind");
  }
  const carriedFrom = positiveInteger(carries_version) ? carries_version : undefined;
  if (carries_version != null && (carriedFrom === undefined || carriedFrom >= version)) {
    throw incomplete(artifact, "a carried approval lacks its earlier version");
  }
  const isOwner = directOwner(eventActor ?? review.actor, owner, artifact);
  if (
    eventActor !== undefined &&
    review.actor !== undefined &&
    directOwner(review.actor, owner, artifact) !== isOwner
  ) {
    throw incomplete(artifact, "a review disagrees with its event actor");
  }
  if (isOwner && (kind === undefined || kind === "person")) return { version, carriedFrom };
}

export async function hasOwnerSpecApproval(
  artifact: string,
  owner: string,
  read: Read = getLearning
) {
  const reviews = await read(`/api/v1/artifacts/${artifact}/reviews`);
  if (!Array.isArray(reviews)) throw incomplete(artifact, "the review list was unreadable");
  const direct = new Set<number>();
  const carriedFrom: number[] = [];
  for (const value of reviews) {
    const review = asObject(value);
    if (!review || (review.state !== "approved" && review.state !== "changes_requested")) {
      throw incomplete(artifact, "a review lacks its native state");
    }
    const approval = ownerApproval(review, artifact, owner);
    if (!approval || review.state !== "approved") continue;
    if (approval.carriedFrom == null) direct.add(approval.version);
    else carriedFrom.push(approval.carriedFrom);
  }
  if (carriedFrom.some((version) => !direct.has(version))) {
    throw incomplete(artifact, "the original owner approval of a carried review was missing");
  }
  return direct.size > 0;
}

/** @internal A carried review can be appended in the edit transaction before its version event. */
export async function ownerApprovedBeforeDraftEdit(
  artifact: string,
  owner: string,
  edit: DraftEditIdentity,
  read: Read = getLearning
): Promise<DraftEditHistory> {
  const limit = 100;
  let after = 0;
  let approval: PriorApproval | undefined;
  const approvedVersions = new Set<number>();
  for (;;) {
    const page = await read(
      `/api/v1/artifacts/${artifact}/events?after=${after}&order=asc&limit=${limit}`
    );
    if (!Array.isArray(page) || page.length > limit) {
      throw incomplete(artifact, "the event page was unreadable");
    }
    for (const value of page) {
      const event = asObject(value);
      if (
        !event ||
        !positiveInteger(event.id) ||
        event.seq !== after + 1 ||
        event.artifact_id !== artifact ||
        typeof event.type !== "string" ||
        !event.type
      ) {
        throw incomplete(artifact, `expected document event sequence ${after + 1}`);
      }
      const seq = ++after;
      if (event.type === "artifact.approved") {
        if (!asObject(event.actor)) throw incomplete(artifact, "an approval event lacks its actor");
        const review = ownerApproval(event.payload, artifact, owner, event.actor);
        if (!review) continue;
        if (review.carriedFrom != null) {
          if (!approvedVersions.has(review.carriedFrom)) {
            throw incomplete(
              artifact,
              "the original owner approval of a carried event was missing"
            );
          }
        } else if (review.version < edit.version) {
          approvedVersions.add(review.version);
          approval = {
            approvalVersion: review.version,
            approvalEventId: event.id,
            approvalSeq: seq,
          };
        }
      }
      if (event.type !== "artifact.version") continue;
      const payload = asObject(event.payload);
      const version = asObject(payload?.version);
      if (!version || payload?.artifact_id !== artifact || !positiveInteger(version.number)) {
        throw incomplete(artifact, "a version event lacks its document and version");
      }
      if (version.number !== edit.version) continue;
      const authors = version.authors;
      const session = edit.sessions.find((candidate) => learningWriter(event.actor, candidate));
      if (
        version.summary !== edit.key ||
        !session ||
        !Array.isArray(authors) ||
        authors.length !== 1 ||
        !learningWriter(authors[0], session)
      ) {
        throw incomplete(
          artifact,
          "the recorded version lacks the draft write key and original writer"
        );
      }
      const written = { editEventId: event.id, editSeq: seq, editSession: session };
      return approval ? { ...written, ...approval } : written;
    }
    if (page.length < limit)
      throw incomplete(artifact, "the exact draft version event was missing");
  }
}
