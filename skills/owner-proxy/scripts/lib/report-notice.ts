import { AsyncLocalStorage } from "node:async_hooks";
import { pathToFileURL } from "node:url";
import { MAX_REPORT_ITEMS, MAX_REPORT_UNITS } from "./config-values.ts";
import { failureCommentBody, normalizeDispatchCommentBody } from "./failure-delivery.ts";
import type { ProxyFailure, ReportConfig } from "./failure-report.ts";
import { planDelivery } from "./failure-report-plan.ts";
import { asObject } from "./json.ts";
import { REPORT_ISSUE, reportFilePath } from "./report-destination.ts";
import { isReportDocument, type ReportDocument } from "./report-document.ts";
import {
  documentItemStarts,
  type NoticeSection,
  planReportDocument,
  reportDocumentURL,
} from "./report-document-markdown.ts";
import { sourceReadEpisodePrefix } from "./wake-state-types.ts";

const maxDocumentBytes = 1_048_576;
const itemLimits = new AsyncLocalStorage<number>();
const documentByteLimits = new AsyncLocalStorage<number>();
const documentItemLimits = new AsyncLocalStorage<number>();

export function withReportNoticeItemLimit<T>(limit: number, run: () => T): T {
  return itemLimits.run(Math.min(limit, MAX_REPORT_ITEMS), run);
}

export function withReportDocumentByteLimit<T>(limit: number, run: () => T): T {
  return documentByteLimits.run(Math.min(limit, maxDocumentBytes), run);
}

export function reportDocumentByteLimit(): number {
  return documentByteLimits.getStore() ?? maxDocumentBytes;
}

export function withReportDocumentItemLimit<T>(limit: number, run: () => T): T {
  if (!Number.isSafeInteger(limit) || limit < 1)
    throw new Error("The report document item limit must be a positive integer");
  return documentItemLimits.run(limit, run);
}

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
  fullList?: string | ReportDocument;
  closureMembers?: string[];
}

function failureOf(input: unknown): ProxyFailure {
  const failure = asObject(input);
  if (
    !failure ||
    typeof failure.type !== "string" ||
    typeof failure.message !== "string" ||
    typeof failure.at !== "string"
  ) {
    throw new Error("Invalid saved R13 failure");
  }
  return failure as unknown as ProxyFailure;
}

export function occurrenceOf(input: unknown): Occurrence {
  const row = asObject(input);
  if (
    !row ||
    typeof row.id !== "string" ||
    typeof row.cause !== "string" ||
    typeof row.source !== "string" ||
    typeof row.notice !== "string" ||
    typeof row.at !== "string"
  ) {
    throw new Error("Invalid saved R13 cause observation");
  }
  return {
    id: row.id,
    cause: row.cause,
    source: row.source,
    notice: row.notice,
    at: row.at,
    failure: failureOf(row.failure),
  };
}

export function noticeOf(input: unknown): Notice {
  const row = asObject(input);
  if (
    !row ||
    typeof row.key !== "string" ||
    typeof row.destination !== "string" ||
    !(REPORT_ISSUE.test(row.destination) || reportFilePath(row.destination)) ||
    typeof row.body !== "string"
  ) {
    throw new Error("Invalid saved R13 issue notice");
  }
  const { fullList, closureMembers } = row;
  if (
    (fullList !== undefined &&
      (reportFilePath(row.destination)
        ? typeof fullList !== "string"
        : !isReportDocument(fullList))) ||
    (closureMembers !== undefined &&
      (!Array.isArray(closureMembers) || !closureMembers.every((id) => typeof id === "string")))
  ) {
    throw new Error("Invalid saved R13 full list or closure");
  }
  return {
    key: row.key,
    destination: row.destination,
    body: row.body,
    failure: failureOf(row.failure),
    fullList: fullList as Notice["fullList"],
    closureMembers: closureMembers as Notice["closureMembers"],
  };
}

function describeFailure({ type, kind, item, at }: ProxyFailure): string {
  const location = [kind, item].filter(Boolean).join(" ");
  return `- ${type} at ${at}${location ? ` (${location})` : ""}`;
}

function noticeFailure(
  occurrences: readonly Occurrence[],
  summary: boolean,
  closure: boolean
): { proposed: ProxyFailure; sections?: readonly NoticeSection[] } {
  const first = occurrences[0];
  if (!first) throw new Error("An R13 issue notice requires at least one failure");
  const failures = occurrences.map(({ failure }) => failure);
  const members = occurrences.map(({ id }) => id);
  if (failures.length === 1 && !summary && (!closure || first.failure.type === "source_recovered"))
    return { proposed: { ...first.failure, batchMembers: members } };
  const sections: NoticeSection[] = [];
  if (closure && !summary) sections.push({ text: "The source recovered and found these items." });
  const byItem = new Map<string, NoticeSection>();
  for (const failure of failures) {
    const previous = failure.item ? byItem.get(failure.item) : undefined;
    if (previous) {
      previous.text += `\n\n${describeFailure({ ...failure, item: undefined })}\n\n${failure.message}`;
      continue;
    }
    const section = {
      item: failure.item,
      text: `${describeFailure(failure)}\n\n${failure.message}`,
    };
    sections.push(section);
    if (failure.item) byItem.set(failure.item, section);
  }
  return {
    sections,
    proposed: {
      type: summary ? "failure_summary" : closure ? "source_recovered" : first.failure.type,
      at: first.failure.at,
      kind: summary ? undefined : first.failure.kind,
      message: sections.map(({ text }) => text).join("\n\n"),
      batchMembers: members,
    },
  };
}

export function planNotice(
  config: ReportConfig,
  destination: string,
  key: string,
  group: readonly Occurrence[],
  summary: boolean,
  closureMembers: string[]
): Notice {
  const closure = closureMembers.length === group.length;
  const { proposed, sections } = noticeFailure(group, summary, closure);
  const file = reportFilePath(destination);
  const failure = {
    ...proposed,
    key,
    message: file ? proposed.message : proposed.message.replaceAll("\0", "\\u0000"),
  };
  const render = (candidate: ProxyFailure) => {
    const delivery = file ? undefined : planDelivery(config, candidate, destination, undefined);
    const body = file ? candidate.message : delivery?.body;
    if (body === undefined)
      throw new Error("An R13 notice requires an explicit report destination");
    return { body, units: delivery ? failureCommentBody(delivery).length : body.length };
  };
  const original = render(failure);
  const base = {
    key,
    destination,
    failure,
    body: original.body,
    ...(closureMembers.length && { closureMembers }),
  };
  const limit = itemLimits.getStore() ?? config.report_notice_items ?? MAX_REPORT_ITEMS;
  const unitLimit = config.report_notice_units ?? MAX_REPORT_UNITS;
  const items = new Set(group.map(({ failure }) => failure.item).filter(Boolean)).size;
  if (items <= limit && original.units <= unitLimit) return base;

  const causes = new Set(group.map(({ cause }) => cause)).size;
  const count = `${causes} cause${causes === 1 ? "" : "s"}, ${items} item${items === 1 ? "" : "s"}.`;
  let fullList: string | ReportDocument;
  let link: string;
  if (file) {
    fullList = failure.item ? `${describeFailure(failure)}\n\n${original.body}` : original.body;
    link = `${pathToFileURL(file)}#${key}`;
  } else {
    const text =
      !sections && failure.item
        ? `${describeFailure(failure)}\n\n${failure.message}`
        : original.body;
    fullList = planReportDocument(
      destination,
      key,
      count,
      normalizeDispatchCommentBody(text),
      MAX_REPORT_UNITS,
      reportDocumentByteLimit(),
      documentItemStarts(failure, sections),
      documentItemLimits.getStore() ?? config.report_part_items
    );
    link = reportDocumentURL(destination, fullList.slug);
  }

  const preview = { ...failure, item: undefined, message: `${count}\n\nFull list: ${link}` };
  const envelopeUnits = render(preview).units;
  if (envelopeUnits > unitLimit)
    throw new Error(
      `report_notice_units needs ${envelopeUnits} units for the count and full-list link`
    );
  const listedItems = new Set<string>();
  for (const { failure: member } of group) {
    if (member.item && !listedItems.has(member.item) && listedItems.size >= limit) continue;
    const message = `${preview.message}\n\n${describeFailure(member)}`;
    if (render({ ...preview, message }).units > unitLimit) break;
    preview.message = message;
    if (member.item) listedItems.add(member.item);
  }
  return { ...base, failure: preview, body: render(preview).body, fullList };
}

export function reportCauseKey({
  type,
  kind,
  item,
  key,
  sourceFailure,
}: Pick<ProxyFailure, "type" | "kind" | "item" | "key" | "sourceFailure">): string {
  if (type === "source_unreadable" && sourceFailure && kind)
    return JSON.stringify([type, "source", kind]);
  if (type === "source_unreadable" && key?.startsWith(sourceReadEpisodePrefix))
    return JSON.stringify([type, key]);
  if ((type === "heartbeat_failed" || type === "downtime_failed") && key?.startsWith("monitoring:"))
    return JSON.stringify([type, key]);
  const source = type === "source_unreadable" ? sourceFailure : undefined;
  const grant =
    type === "grant_expiring" && key?.startsWith("grant_expiring:")
      ? key.slice("grant_expiring:".length)
      : undefined;
  return JSON.stringify([type, source ?? grant ?? item ?? kind ?? "proxy"]);
}
