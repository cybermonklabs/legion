import { type ProxyEntry, registerEntryType, utcTime } from "./entry.ts";
import { asObject, isStrings } from "./json.ts";
import { learningReviewAskId } from "./learning-review-ref.ts";
import { decisionInterval } from "./learning-times.ts";

function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function fields(entry: ProxyEntry, names: string[]) {
  for (const name of names) {
    if (!hasText(entry[name])) throw new Error(`${entry.type} needs ${name}`);
  }
}

registerEntryType("owner_answer", (entry) => {
  if (entry.trigger === undefined) return;
  fields(entry, ["answer", "link", "source", "trigger", "project"]);
  if (entry.decision_interval === undefined) {
    utcTime(entry.answered_at, "answered_at");
  } else if (
    entry.kind !== "deployments" ||
    entry.answered_at !== undefined ||
    decisionInterval(entry.decision_interval)?.upper !== utcTime(entry.observed_at, "observed_at")
  ) {
    throw new Error("A bounded owner answer needs a deployment interval and its observation time");
  }
});
registerEntryType("principle_line", (entry) => {
  fields(entry, ["line"]);
  if (entry.destination !== undefined || entry.answer_id !== undefined) {
    fields(entry, ["answer_id", "answer_link", "destination"]);
  }
  if (/[\r\n]/.test(String(entry.line))) throw new Error("A learned principle needs one line");
  if (
    entry.verification !== undefined &&
    entry.verification !== "supported" &&
    entry.verification !== "unverified"
  ) {
    throw new Error("A learned principle needs a valid verification result");
  }
  if (
    entry.verification_outcome !== undefined &&
    (entry.verification !== "unverified" ||
      (entry.verification_outcome !== "rejected" && entry.verification_outcome !== "retryable"))
  ) {
    throw new Error("An unverified draft needs a valid verification outcome");
  }
  if (
    entry.review_principle_id !== undefined &&
    (entry.verification_outcome !== "rejected" || !hasText(entry.review_principle_id))
  ) {
    throw new Error("Only a rejected review can reuse the earlier draft's review");
  }
  if (
    (entry.verification === "unverified" &&
      (entry.destination !== "review" || entry.replaces !== undefined)) ||
    (entry.destination === "review" && entry.verification !== "unverified")
  ) {
    throw new Error("An unverified draft can only go to review and cannot replace a principle");
  }
});
registerEntryType("principle_retired", (entry) => {
  if (entry.principle_id === undefined && hasText(entry.line_id)) return;
  fields(entry, ["principle_id", "reason"]);
});
registerEntryType("principle_file_restored", (entry) => {
  fields(entry, ["principle_id", "link"]);
});
registerEntryType("principle_file_change", (entry) => {
  fields(entry, ["principle_id", "path"]);
  if (entry.operation !== "publish" && entry.operation !== "restore")
    throw new Error("A principles file change needs a supported operation");
  switch (entry.state) {
    case "prepared":
      fields(entry, ["stage"]);
      break;
    case "committed":
    case "aborted":
      fields(entry, ["intent_id"]);
      break;
    case "unchanged":
      break;
    default:
      throw new Error("A principles file change needs a valid transaction state");
  }
});
registerEntryType("principle_update", (entry) => {
  fields(entry, ["principle_id", "destination", "link"]);
});
registerEntryType("learning_skipped", (entry) => {
  fields(entry, ["answer_id", "reason"]);
});
registerEntryType("principle_target", (entry) => {
  fields(entry, ["principle_id", "publication_id"]);
  if (!entry.target || typeof entry.target !== "object" || Array.isArray(entry.target)) {
    throw new Error("A principle target needs a publication destination");
  }
});
registerEntryType("learning_attribution", (entry) => {
  fields(entry, ["source_entry", "reason", "link", "project"]);
  if (!decisionInterval(entry.decision_interval))
    throw new Error("Learning attribution needs both decision bounds");
});

const requestKey = /^owner-proxy:[0-9a-f]{64}$/;
const artifactId = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
const projectKey = /^[A-Z][A-Z0-9]*$/;

registerEntryType("learning_day", (entry) => {
  fields(entry, ["day", "learning_owner"]);
  const boundary = utcTime(entry.arrived, "arrived");
  if (
    entry.day !== boundary.slice(0, 10) ||
    entry.revision !== entry.day ||
    !Array.isArray(entry.edits)
  )
    throw new Error("Daily learning needs a dated review window and edits");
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
      !hasText(edit.words) ||
      !requestKey.test(edit.words) ||
      (edit.block === null ? edit.old !== null : !hasText(edit.block) || !hasText(edit.old))
    ) {
      throw new Error("Daily learning contains an invalid proposed edit");
    }
  }
});

registerEntryType("learning_batch", (entry) => {
  if (
    !hasText(entry.batch_key) ||
    !requestKey.test(entry.batch_key) ||
    !["asking", "receipt", "open", "answer", "closed", "refused"].includes(entry.state ?? "")
  ) {
    throw new Error("A daily learning ask needs its checkpoint key and state");
  }
  if (
    entry.state === "open" &&
    (!learningReviewAskId(entry) ||
      typeof entry.opened_event_id !== "number" ||
      !Number.isSafeInteger(entry.opened_event_id) ||
      entry.opened_event_id < 1)
  ) {
    throw new Error("An opened daily learning ask needs its native receipt");
  }
  if (entry.state === "answer") {
    const answer = asObject(entry.answer);
    const event = answer?.answer_event_id;
    if (
      !isStrings(answer?.selected) ||
      (event === null
        ? answer.selected.length !== 0
        : typeof event !== "number" || !Number.isSafeInteger(event) || event < 1)
    ) {
      throw new Error("A daily learning answer needs its selected choices and native event ID");
    }
  }
});

registerEntryType("learning_edit", (entry) => {
  if (
    !hasText(entry.batch_key) ||
    !requestKey.test(entry.batch_key) ||
    !hasText(entry.edit_key) ||
    !requestKey.test(entry.edit_key) ||
    !["sending", "applied", "stale", "refused"].includes(entry.state ?? "")
  ) {
    throw new Error("A daily learning edit needs its checkpoint key and state");
  }
  if (entry.state === "sending") {
    const revision = asObject(entry.revision_read);
    if (
      !hasText(revision?.token) ||
      !hasText(revision?.expected) ||
      !requestKey.test(revision.expected) ||
      typeof revision.delete_count !== "number" ||
      !Number.isSafeInteger(revision.delete_count) ||
      revision.delete_count < 0
    )
      throw new Error("A daily learning edit needs the native version precondition");
  }
  if (
    entry.state === "applied" &&
    (typeof entry.version !== "number" ||
      !Number.isSafeInteger(entry.version) ||
      entry.version < 1 ||
      (entry.block !== null && !hasText(entry.block)))
  ) {
    throw new Error("An applied daily learning edit needs the native version and block");
  }
});
