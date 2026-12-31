import { type ProxyEntry, registerEntryType, utcTime } from "./entry.ts";
import "./learning-daily-entries.ts";
import "./learning-daily-followups-entries.ts";
import { decisionInterval } from "./learning-times.ts";

function hasText(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function fields(entry: ProxyEntry, names: string[]) {
  for (const name of names) {
    if (!hasText(entry[name])) throw new Error(`${entry.type} needs ${name}`);
  }
}

registerEntryType("owner_answer", (entry): undefined => {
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
registerEntryType("principle_line", (entry): undefined => {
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
registerEntryType("principle_retired", (entry): undefined => {
  if (entry.principle_id === undefined && hasText(entry.line_id)) return;
  fields(entry, ["principle_id", "reason"]);
});
registerEntryType("principle_file_restored", (entry): undefined => {
  fields(entry, ["principle_id", "link"]);
});
registerEntryType("principle_file_change", (entry): undefined => {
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
registerEntryType("principle_update", (entry): undefined => {
  fields(entry, ["principle_id", "destination", "link"]);
});
registerEntryType("learning_skipped", (entry): undefined => {
  fields(entry, ["answer_id", "reason"]);
});
registerEntryType("principle_target", (entry): undefined => {
  fields(entry, ["principle_id", "publication_id"]);
  if (!entry.target || typeof entry.target !== "object" || Array.isArray(entry.target)) {
    throw new Error("A principle target needs a publication destination");
  }
});
registerEntryType("learning_attribution", (entry): undefined => {
  fields(entry, ["source_entry", "reason", "link", "project"]);
  if (!decisionInterval(entry.decision_interval))
    throw new Error("Learning attribution needs both decision bounds");
});
