import { ISSUE_KEY } from "./config-values.ts";
import { registerEntryType, utcTime } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { readLandedDraftEdit } from "./learning-draft-history-resolution.ts";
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

registerEntryType("learning_source", (entry): undefined => {
  if (!hasText(entry.learning_owner)) throw new Error("A learning source window needs its owner");
  utcTime(entry.source_from, "source_from");
});

registerEntryType("learning_day", (entry): undefined => {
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
  if (entry.source_cursor_at !== undefined) {
    utcTime(entry.source_cursor_at, "source_cursor_at");
    if (!integerAtLeast(entry.source_cursor, 0))
      throw new Error("A dated learning cursor needs its native event ID");
  }
  if (
    entry.learning_issue !== undefined &&
    (!hasText(entry.learning_issue) || !ISSUE_KEY.test(entry.learning_issue))
  )
    throw new Error("A daily learning destination must be a Dispatch issue");
  const drafts = entry.draft_edits ?? [];
  if (!Array.isArray(drafts)) throw new Error("Daily learning needs a list of draft edits");
  for (const value of [...entry.edits, ...drafts]) {
    const edit = asObject(value);
    const keep = asObject(edit?.keep);
    const removal =
      edit?.text === "" &&
      isRequestKey(edit.revert) &&
      hasText(edit.block) &&
      integerAtLeast(edit.baseVersion, 1) &&
      !drafts.includes(value);
    if (
      !edit ||
      !hasText(edit.artifact) ||
      !artifactId.test(edit.artifact) ||
      !hasText(edit.project) ||
      !projectKey.test(edit.project) ||
      !hasText(edit.document) ||
      !/^spec-[\w-]+\.md$/i.test(edit.document) ||
      (!hasText(edit.text) && !removal) ||
      !hasText(edit.source) ||
      !isRequestKey(edit.words) ||
      (edit.baseVersion !== undefined && !integerAtLeast(edit.baseVersion, 1)) ||
      (edit.supersedes !== undefined && !isRequestKey(edit.supersedes)) ||
      (edit.keep !== undefined &&
        (!isRequestKey(keep?.key) ||
          !integerAtLeast(keep?.version, 1) ||
          !hasText(keep?.block) ||
          drafts.includes(value))) ||
      (edit.block === null ? edit.old !== null : !hasText(edit.block) || !hasText(edit.old))
    ) {
      throw new Error("Daily learning contains an invalid proposed edit");
    }
  }
});

registerEntryType("learning_batch", (entry): undefined => {
  if (
    !isRequestKey(entry.batch_key) ||
    !["asking", "receipt", "open", "answer", "closed", "refused"].includes(entry.state ?? "")
  ) {
    throw new Error("A daily learning ask needs its checkpoint key and state");
  }
  if (
    entry.learning_issue !== undefined &&
    (!hasText(entry.learning_issue) ||
      !ISSUE_KEY.test(entry.learning_issue) ||
      (entry.state === "open" &&
        entry.ask_ref !== `dispatch://${entry.learning_issue}/ask/${entry.ask_id}`))
  )
    throw new Error("The daily learning ask must name its recorded issue");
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

registerEntryType("learning_proposal", (entry): undefined => {
  if (
    !isRequestKey(entry.proposal_key) ||
    !["sending", "receipt", "fixed", "refused"].includes(entry.state ?? "")
  )
    throw new Error("A learning proposal document needs its checkpoint key and state");
  if (
    entry.state === "fixed" &&
    (!hasText(entry.proposal_id) ||
      !artifactId.test(entry.proposal_id) ||
      !hasText(entry.proposal_slug) ||
      !/^[\w.-]+$/.test(entry.proposal_slug) ||
      !hasText(entry.proposal_writer))
  )
    throw new Error("A fixed proposal document needs its native artifact and writer");
});

registerEntryType("learning_edit", (entry): undefined => {
  if (
    !isRequestKey(entry.batch_key) ||
    !isRequestKey(entry.edit_key) ||
    ![
      "sending",
      "receipt",
      "applied",
      "stale",
      "refused",
      "requires_approval",
      "landed_after_approval",
    ].includes(entry.state ?? "")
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
  if (entry.state === "landed_after_approval" && !readLandedDraftEdit(entry))
    throw new Error("A raced draft edit needs its exact approval and edit receipts");
});

registerEntryType("learning_draft_decision", (entry): undefined => {
  if (
    !isRequestKey(entry.edit_key) ||
    !isRequestKey(entry.decision_key) ||
    !["kept", "reverted", "changed"].includes(entry.state ?? "")
  )
    throw new Error("A draft decision needs its original edit and final result");
});
