import { registerEntryType, utcTime } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { learningReviewAskId } from "./learning-review-ref.ts";

const requestKey = /^owner-proxy:[0-9a-f]{64}$/;
const artifactId = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
const projectKey = /^[A-Z][A-Z0-9]*$/;

function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function integerAtLeast(value: unknown, minimum: number): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= minimum;
}

function isRequestKey(value: unknown) {
  return hasText(value) && requestKey.test(value);
}

registerEntryType("learning_source", (entry) => {
  if (!hasText(entry.learning_owner)) throw new Error("A learning source window needs its owner");
  utcTime(entry.source_from, "source_from");
});

registerEntryType("learning_day", (entry) => {
  const boundary = utcTime(entry.arrived, "arrived");
  if (
    !hasText(entry.learning_owner) ||
    entry.day !== boundary.slice(0, 10) ||
    entry.revision !== entry.day ||
    !Array.isArray(entry.edits)
  )
    throw new Error("Daily learning needs a dated window and edits");
  if (
    (entry.source_cursor !== undefined && !integerAtLeast(entry.source_cursor, 0)) ||
    (entry.source_ids !== undefined && !isStrings(entry.source_ids))
  )
    throw new Error("Daily learning needs a completed source boundary and decision IDs");
  for (const value of entry.edits) {
    const edit = asObject(value);
    if (
      !edit ||
      !hasText(edit.artifact) ||
      !artifactId.test(edit.artifact) ||
      !hasText(edit.project) ||
      !projectKey.test(edit.project) ||
      !hasText(edit.document) ||
      !/^spec-[\w-]+\.md$/i.test(edit.document) ||
      !hasText(edit.text) ||
      !hasText(edit.source) ||
      !isRequestKey(edit.words) ||
      (edit.supersedes !== undefined && !isRequestKey(edit.supersedes)) ||
      (edit.block === null ? edit.old !== null : !hasText(edit.block) || !hasText(edit.old))
    ) {
      throw new Error("Daily learning contains an invalid proposed edit");
    }
  }
});

registerEntryType("learning_batch", (entry) => {
  if (
    !isRequestKey(entry.batch_key) ||
    !["asking", "receipt", "open", "answer", "closed", "refused"].includes(entry.state ?? "")
  ) {
    throw new Error("A daily learning ask needs its checkpoint key and state");
  }
  if (
    entry.state === "open" &&
    (!learningReviewAskId(entry) || !integerAtLeast(entry.opened_event_id, 1))
  ) {
    throw new Error("An opened daily learning ask needs its native receipt");
  }
  if (entry.state === "answer") {
    const answer = asObject(entry.answer);
    const event = answer?.answer_event_id;
    if (
      !isStrings(answer?.selected) ||
      (event === null ? answer.selected.length !== 0 : !integerAtLeast(event, 1))
    ) {
      throw new Error("A daily learning answer needs its selected choices and native event ID");
    }
  }
});

registerEntryType("learning_edit", (entry) => {
  if (
    !isRequestKey(entry.batch_key) ||
    !isRequestKey(entry.edit_key) ||
    !["sending", "receipt", "applied", "stale", "refused"].includes(entry.state ?? "")
  ) {
    throw new Error("A daily learning edit needs its checkpoint key and state");
  }
  if (entry.state === "sending") {
    const revision = asObject(entry.revision_read);
    if (
      !hasText(revision?.token) ||
      !isRequestKey(revision.expected) ||
      !integerAtLeast(revision.delete_count, 0) ||
      (revision.version != null && !integerAtLeast(revision.version, 1)) ||
      (revision.block_ids !== undefined && !isStrings(revision.block_ids))
    )
      throw new Error("A daily learning edit needs the native version precondition");
  }
  if (entry.state === "receipt" && entry.version !== null && !integerAtLeast(entry.version, 1))
    throw new Error("A daily learning edit receipt needs its immutable version number");
  if (
    entry.state === "applied" &&
    (!integerAtLeast(entry.version, 1) || (entry.block !== null && !hasText(entry.block)))
  ) {
    throw new Error("An applied daily learning edit needs the native version and block");
  }
});
