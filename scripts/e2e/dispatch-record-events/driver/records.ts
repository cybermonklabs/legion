// The record family: the two event types Dispatch appends for the daemon's step and plan writes,
// and the subject it publishes a record of an issue on.
import { options } from "./options";

export const recordTypes = ["step.recorded", "plan.recorded"];
export const recordSubject = (key: string, type: string) =>
  `notifications.dispatch.record.${options.project}.${key}.${type}`;
