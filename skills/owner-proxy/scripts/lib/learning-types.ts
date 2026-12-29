import type { ProxyEntry } from "./entry.ts";

export type Owner = { email: string; github: string };
export type GitHubDestination = { kind: "github"; repo: string; path: string };
export type DirectDestination = { kind: "document"; ref: string } | { kind: "file"; path: string };
export type Destination = GitHubDestination | DirectDestination | { kind: "report" };
export type ReviewState =
  | { state: "active"; open?: boolean }
  | { state: "retired"; reason: string };
export type Lesson = {
  id: string;
  project: string;
  issue: string;
  owner: Owner;
  line: string;
  previousLine?: string;
  answerLinks: readonly string[];
};

export function decisionAction(action: string): string {
  return action
    .toLowerCase()
    .replace(/^approve$/, "approved")
    .replace(/^request[ _]changes$/, "changes_requested");
}

export function activePrincipleLines(records: readonly ProxyEntry[], asOf = Infinity) {
  const visible = records.filter((entry) => Date.parse(entry.at) <= asOf);
  const retired = new Set(
    visible.flatMap((entry) => {
      if (entry.type === "principle_retired") return [entry.principle_id];
      if (entry.type === "principle_line" && typeof entry.replaces === "string") {
        return [entry.replaces];
      }
      return [];
    })
  );
  return visible.filter((entry) => entry.type === "principle_line" && !retired.has(entry.id));
}

export function renderLesson(lesson: Lesson): string {
  return `- ${lesson.line} ${lesson.answerLinks.map((link) => `[Owner answer](${link})`).join(" ")}`;
}

export function replacePrinciple(text: string, line: string, previous?: string): string {
  const ending = text.includes("\r\n") ? "\r\n" : "\n";
  const lines = text.split(/\r?\n/);
  if (lines.includes(line)) return text;
  if (previous) {
    const index = lines.indexOf(previous);
    if (index < 0 || index !== lines.lastIndexOf(previous))
      throw new Error("The previous principle is missing or ambiguous");
    lines[index] = line;
    return lines.join(ending);
  }
  const heading = lines.findIndex((value) => /^#{1,6} (?:Design )?Principles\s*$/i.test(value));
  let end =
    heading < 0
      ? lines.length
      : lines.findIndex((value, index) => index > heading && /^#{1,6} /.test(value));
  if (end < 0) end = lines.length;
  while (end > heading + 1 && lines[end - 1]?.trim() === "") end--;
  lines.splice(end, 0, line);
  return lines.join(ending);
}
