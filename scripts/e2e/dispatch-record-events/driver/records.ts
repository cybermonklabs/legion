import { options } from "./options";

export const recordTypes = ["step.recorded", "plan.recorded"];
export function recordSubjects(key: string, type: string): string[] {
  const record = `notifications.dispatch.record.${options.project}.${key}.${type}`;
  if (type !== "plan.recorded") return [record];
  const issue = `notifications.dispatch.issue.${options.project}.${key}`;
  return [record, `${issue}.workflow.task.dependency_changed`];
}
