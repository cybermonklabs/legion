import { type ProxyEntry, registerEntryType, utcTime } from "./entry.ts";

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
  utcTime(entry.answered_at, "answered_at");
});
registerEntryType("principle_line", (entry) => {
  fields(entry, ["line"]);
  if (entry.destination !== undefined || entry.answer_id !== undefined) {
    fields(entry, ["answer_id", "answer_link", "destination"]);
  }
  if (/[\r\n]/.test(String(entry.line))) throw new Error("A learned principle needs one line");
});
registerEntryType("principle_retired", (entry) => {
  if (entry.principle_id === undefined && hasText(entry.line_id)) return;
  fields(entry, ["principle_id", "reason"]);
});
registerEntryType("principle_update", (entry) => {
  fields(entry, ["principle_id", "destination", "link"]);
});
registerEntryType("learning_skipped", (entry) => {
  fields(entry, ["answer_id", "reason"]);
});
