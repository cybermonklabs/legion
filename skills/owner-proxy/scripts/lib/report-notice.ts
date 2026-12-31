import type { ProxyFailure } from "./failure-report.ts";
import { asObject } from "./json.ts";
import { reportFilePath, REPORT_ISSUE } from "./report-destination.ts";

export interface Occurrence {
  id: string;
  cause: string;
  source: string;
  notice: string;
  at: string;
  failure: ProxyFailure;
}

export interface Notice {
  key: string;
  destination: string;
  body: string;
  failure: ProxyFailure;
}

function failureOf(input: unknown): ProxyFailure {
  const failure = asObject(input);
  if (!failure || typeof failure.type !== "string" || typeof failure.message !== "string" || typeof failure.at !== "string") {
    throw new Error("Invalid saved R13 failure");
  }
  return failure as unknown as ProxyFailure;
}

export function occurrenceOf(input: unknown): Occurrence {
  const row = asObject(input);
  if (!row || typeof row.id !== "string" || typeof row.cause !== "string" || typeof row.source !== "string" ||
      typeof row.notice !== "string" || typeof row.at !== "string") {
    throw new Error("Invalid saved R13 cause observation");
  }
  return { id: row.id, cause: row.cause, source: row.source, notice: row.notice, at: row.at, failure: failureOf(row.failure) };
}

export function noticeOf(input: unknown): Notice {
  const row = asObject(input);
  if (!row || typeof row.key !== "string" || typeof row.destination !== "string" ||
      !(REPORT_ISSUE.test(row.destination) || reportFilePath(row.destination)) || typeof row.body !== "string") {
    throw new Error("Invalid saved R13 issue notice");
  }
  return { key: row.key, destination: row.destination, body: row.body, failure: failureOf(row.failure) };
}

export function noticeFailure(occurrences: readonly Occurrence[], summary: boolean): ProxyFailure {
  const first = occurrences[0];
  if (!first) throw new Error("An R13 issue notice requires at least one failure");
  const failures = occurrences.map(({ failure }) => failure);
  const members = occurrences.map(({ id }) => id);
  if (failures.length === 1 && !summary) return { ...first.failure, batchMembers: members };
  const description = failures.map(({ type, kind, item, message, at }) => {
    const location = [kind, item].filter(Boolean).join(" ");
    return `- ${type} at ${at}${location ? ` (${location})` : ""}\n\n${message}`;
  }).join("\n\n");
  return {
    type: summary ? "failure_summary" : first.failure.type,
    at: first.failure.at,
    kind: summary ? undefined : first.failure.kind,
    message: description,
    batchMembers: members,
  };
}

export function reportCauseKey(
  { type, kind, item, key, sourceFailure }: Pick<ProxyFailure, "type" | "kind" | "item" | "key" | "sourceFailure">
): string {
  const source = type === "source_unreadable" || type === "missed_event" ? sourceFailure : undefined;
  const grant = type === "grant_expiring" && key?.startsWith("grant_expiring:")
    ? key.slice("grant_expiring:".length)
    : undefined;
  return JSON.stringify([type, source ?? grant ?? item ?? kind ?? "proxy"]);
}
