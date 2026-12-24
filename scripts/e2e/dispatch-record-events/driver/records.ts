import { options } from "./options";

export const recordTypes = ["step.recorded", "plan.recorded"];
export const recordSubject = (key: string, type: string) =>
  `notifications.dispatch.record.${options.project}.${key}.${type}`;
