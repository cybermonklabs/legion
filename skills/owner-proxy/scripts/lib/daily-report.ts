import { registeredKind, registeredSources } from "../kinds/registry.ts";
import { activePrincipleLines } from "./active-principles.ts";
import { KINDS, type ProxyConfig } from "./config.ts";
import { personalDecision } from "./daily-answer-feedback.ts";
import { followSummary } from "./daily-follow-summary.ts";
import { repairDecision } from "./daily-review-repair-contract.ts";
import {
  dispatchAnswerDecision,
  dispatchAnswerEventLink,
  dispatchReceiptOrigin,
  isDispatchEventId,
} from "./dispatch-answer-receipt.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import type { DailyRunReport } from "./run-report-file.ts";

export interface FeedbackCounts {
  agreements: number;
  disagreements: number;
  unattributed?: number;
  unreadableAskIds?: readonly string[];
  readableAskCount?: number;
  lateFeedback?: readonly { kind: "agreement" | "disagreement"; at: string }[];
}

export function inDailyWindow(value: string, from: Date, to: Date) {
  const time = Date.parse(value);
  return from.getTime() <= time && time < to.getTime();
}

export function actTime(entry: ProxyEntry): string {
  if (entry.type === "owner_answer" && typeof entry.answered_at === "string")
    return entry.answered_at;
  const receipt = asObject(entry.receipt);
  const readBack = asObject(entry.read_back);
  if (typeof entry.acted_at === "string") return entry.acted_at;
  const answer = asObject(receipt?.answer ?? readBack?.answer);
  const review = asObject(receipt?.review ?? readBack?.review);
  return (
    sourceTime(
      asObject(entry.owner_answer)?.at,
      answer?.at,
      review?.submitted_at,
      review?.created_at,
      receipt?.at,
      entry.sent_at
    ) ?? entry.at
  );
}

export function costByKind(records: readonly ProxyEntry[], from: Date, to: Date) {
  const totals: Record<string, number> = {};
  for (const entry of records) {
    if (
      (entry.type === "verdict" ||
        entry.type === "retry" ||
        (entry.type === "owner_answer" && entry.source === "daily_review")) &&
      typeof entry.cost === "number" &&
      Number.isFinite(entry.cost) &&
      inDailyWindow(entry.at, from, to)
    ) {
      totals[entry.kind] = (totals[entry.kind] ?? 0) + entry.cost;
    }
  }
  return totals;
}

export function reportKinds() {
  return [...new Set([...KINDS, ...registeredSources().map((source) => source.kind)])];
}

export function inlineMarkdown(value: unknown) {
  return String(value ?? "")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/([\\`*_{}[\]<>#|])/g, "\\$1");
}

export function sourceLink(label: string, ref: unknown) {
  return typeof ref === "string" &&
    /^(?:dispatch:\/\/|https:\/\/|http:\/\/127\.0\.0\.1:\d+\/)[^\s()<>]+$/.test(ref)
    ? `[${inlineMarkdown(label)}](${ref})`
    : inlineMarkdown(label);
}

function repairKey(entry: ProxyEntry) {
  return JSON.stringify([entry.repair_of, entry.correction_id]);
}

function sourceTime(...values: unknown[]): string | undefined {
  return values.find(
    (value): value is string => typeof value === "string" && Number.isFinite(Date.parse(value))
  );
}

function reversal(row: ProxyEntry) {
  if (!row.item || row.type !== "stale_caught" || row.undo_state !== "reversed") return;
  const proof = asObject(row.undo_read_back);
  const review = asObject(proof?.review);
  if (row.kind === "deployments" && review?.state === "rejected") {
    const identity = review.id ?? stringField(review, "comment");
    const itemUrl = URL.parse(row.item);
    if (!identity || itemUrl?.origin !== "https://github.com") return;
    const link = URL.parse(stringField(review, "html_url"));
    const receipt =
      link?.origin === itemUrl.origin &&
      (link.pathname === itemUrl.pathname || link.pathname.startsWith(`${itemUrl.pathname}/`))
        ? link.href
        : row.item;
    return {
      key: JSON.stringify(["undo", row.kind, row.item, String(identity)]),
      at: sourceTime(review.submitted_at, review.created_at),
      verdict: "rejected",
      receipt,
    };
  }
  const event = asObject(proof?.dismissal);
  if (
    row.kind === "code_owner_reviews" &&
    review?.state === "DISMISSED" &&
    event?.event === "review_dismissed" &&
    review.id !== undefined &&
    field(event.dismissed_review, "review_id") === review.id
  ) {
    const eventId = String(event.id);
    const receipt = /^[1-9]\d*$/.test(eventId)
      ? `${row.item}#event-${eventId}`
      : stringField(review, "html_url");
    return {
      key: JSON.stringify(["undo", row.kind, row.item, String(review.id)]),
      at: sourceTime(event.created_at),
      verdict: "dismissed",
      receipt,
    };
  }
}

function previousReports(
  records: readonly ProxyEntry[],
  fileReports: readonly DailyRunReport[],
  from: Date,
  to: Date
) {
  const keys = new Set<string>();
  const legacy: { start: number; end: number; recorded: number }[] = [];
  const cutoff = to.toISOString();
  const duration = to.getTime() - from.getTime();
  const completed = records.filter(
    (row) => row.type === "daily_report" && (row.state === "sent" || row.state === "local")
  );
  for (const row of [...completed, ...fileReports]) {
    if (typeof row.day !== "string") continue;
    const end = Date.parse(`${row.day}${cutoff.slice(10)}`);
    if (!Number.isFinite(end)) continue;
    const start = end - duration;
    if (Array.isArray(row.act_keys)) {
      for (const key of row.act_keys) if (typeof key === "string") keys.add(key);
    } else if (row.day < cutoff.slice(0, 10) && typeof row.acts === "number" && row.acts > 0) {
      legacy.push({ start, end, recorded: Date.parse(row.at) });
    }
  }
  return { keys, legacy };
}

export async function renderDailyReport({
  records,
  fileReports = [],
  config,
  from,
  to,
  feedbackCounts,
  reviewWritten,
  reviewStatus,
  allowCorrectionReply = false,
  dispatchOrigin,
}: {
  records: readonly ProxyEntry[];
  fileReports?: readonly DailyRunReport[];
  config: ProxyConfig;
  from: Date;
  to: Date;
  feedbackCounts?: FeedbackCounts;
  reviewWritten: boolean;
  reviewStatus?: { state: "pending" | "failed"; reason: string };
  allowCorrectionReply?: boolean;
  dispatchOrigin?: string;
}) {
  const costs = costByKind(records, from, to);
  const reportDay = to.toISOString().slice(0, 10);
  const lines = [
    `# Owner proxy report for ${reportDay}`,
    "",
    `From ${from.toISOString()} through ${to.toISOString()} (excluded).`,
    "",
  ];
  if (reviewStatus)
    lines.push(
      `Daily review ${reviewStatus.state === "pending" ? "is pending" : "failed"}. ${inlineMarkdown(reviewStatus.reason)}`,
      ""
    );
  else if (!reviewWritten)
    lines.push(
      "No daily review was written. No recorded act or shadow verdict qualified for review.",
      ""
    );
  const unreadableAskIds = feedbackCounts?.unreadableAskIds ?? [];
  lines.push(
    feedbackCounts && feedbackCounts.readableAskCount !== 0
      ? `Inbox feedback: ${feedbackCounts.agreements} agreements, ${feedbackCounts.disagreements} disagreements.`
      : "Inbox feedback counts were unavailable.",
    ...(feedbackCounts?.unattributed
      ? [
          `${feedbackCounts.unattributed} unattributed Inbox ${feedbackCounts.unattributed === 1 ? "answer" : "answers"}.`,
        ]
      : []),
    ...(unreadableAskIds.length
      ? [
          `Inbox feedback could not be read for ${unreadableAskIds.length} ${unreadableAskIds.length === 1 ? "ask" : "asks"} (${unreadableAskIds.map(inlineMarkdown).join(", ")}).`,
        ]
      : []),
    ...(feedbackCounts?.lateFeedback?.map(
      ({ kind, at }) => `Late Inbox ${kind} at ${inlineMarkdown(at)}.`
    ) ?? []),
    ""
  );
  const coverActs = new Set(
    records
      .filter(
        (entry) =>
          entry.item &&
          (entry.type === "cover_act" || entry.source === "manual_cover") &&
          inDailyWindow(actTime(entry), from, to)
      )
      .map((entry) => entry.id)
  );
  if (!coverActs.size)
    lines.push("The ledger has no attributable manual cover acts for comparison.", "");
  const verdicts = new Map<string, ProxyEntry>();
  const corrections = new Map<string, ProxyEntry>();
  const originals = new Map<string, ProxyEntry>();
  const repairAttempts = new Set<string>();
  const nativeOwnerAnswers = new Map<string, ProxyEntry>();
  const displayOrigin = dispatchReceiptOrigin(dispatchOrigin);
  let missingReceiptOrigin = false;
  function receiptLink(row: ProxyEntry) {
    const item = row.item ?? "";
    const receipt = asObject(row.receipt);
    const repair = row.type === "review_repair_attempt";
    const links = repair ? [receipt?.link] : [row.link, receipt?.link, row.act_link];
    const dispatchAnswer =
      item.startsWith("dispatch://") && (row.kind === "questions" || row.kind === "approvals");
    const eventId = repair
      ? receipt?.source_event_id
      : (row.source_event_id ?? receipt?.source_event_id);
    if (dispatchAnswer && isDispatchEventId(eventId)) {
      if (!displayOrigin) {
        missingReceiptOrigin = true;
        return;
      }
      return dispatchAnswerEventLink(item, row.kind, eventId, displayOrigin, links);
    }
    return links.find(
      (link) =>
        typeof link === "string" &&
        (!dispatchAnswer || (link.startsWith("dispatch://") && link !== item))
    );
  }
  for (const row of records) {
    if (row.type === "verdict" && row.item)
      verdicts.set(JSON.stringify([row.kind, row.item, row.revision]), row);
    if (row.type === "owner_answer") {
      corrections.set(row.id, row);
      if (
        row.item &&
        !row.trigger &&
        !coverActs.has(row.id) &&
        isDispatchEventId(row.event_id) &&
        inDailyWindow(actTime(row), from, to) &&
        asObject(row.owner_answer) &&
        personalDecision(row, config.owner.email)
      )
        nativeOwnerAnswers.set(String(row.event_id), row);
    }
    if (row.type === "confirmed") originals.set(row.id, row);
    if (
      row.type === "review_repair_attempt" &&
      row.stage === "repair" &&
      typeof row.repair_of === "string" &&
      typeof row.correction_id === "string" &&
      asObject(row.write_request)?.authority === "owner"
    )
      repairAttempts.add(repairKey(row));
  }
  const { keys: seenActs, legacy } = previousReports(records, fileReports, from, to);
  const actKeys: string[] = [];
  const correctionEntryIds: string[] = [];
  function includeAct(row: ProxyEntry, key: string, sourceAt = actTime(row)) {
    const time = Date.parse(sourceAt);
    const recorded = Date.parse(row.at);
    if (
      !Number.isFinite(time) ||
      time >= to.getTime() ||
      seenActs.has(key) ||
      ((row.type === "confirmed" || row.type === "review_repair_attempt") &&
        legacy.some(
          (window) => window.start <= time && time < window.end && recorded <= window.recorded
        ))
    )
      return false;
    seenActs.add(key);
    actKeys.push(key);
    return true;
  }
  for (const kind of reportKinds()) {
    lines.push(`## ${kind}`, "", `Model cost: $${(costs[kind] ?? 0).toFixed(4)}.`, "");
    const kindRows = records.filter((row) => row.kind === kind);
    const day = kindRows.filter((row) => inDailyWindow(actTime(row), from, to));
    for (const row of kindRows) {
      const previous = verdicts.get(JSON.stringify([row.kind, row.item, row.revision]));
      const readBack = asObject(row.read_back);
      const sourceAcceptedStaleAct =
        row.type === "stale_caught" &&
        typeof row.source_id === "string" &&
        row.source_id.length > 0 &&
        typeof row.link === "string" &&
        row.link.length > 0 &&
        asObject(readBack?.review) !== null;
      const receipt = asObject(row.receipt);
      const identity =
        row.source_event_id ?? row.source_id ?? row.intent_id ?? receipt?.id ?? row.id;
      if (
        row.item &&
        (row.type === "confirmed" || sourceAcceptedStaleAct) &&
        includeAct(row, JSON.stringify([kind, row.item, String(identity)]))
      ) {
        const canCorrect = allowCorrectionReply && row.type === "confirmed";
        const correction = canCorrect ? ` Correction prefix: \`Correct act ${row.id}:\`.` : "";
        if (canCorrect) correctionEntryIds.push(row.id);
        const sourceAnswer = readBack?.answer ?? receipt?.answer;
        const decision =
          dispatchAnswerDecision(sourceAnswer) ??
          row.act_text ??
          previous?.act_text ??
          row.action ??
          previous?.action ??
          row.verdict ??
          previous?.verdict;
        const link = receiptLink(row);
        const act = link ? sourceLink("Act receipt", link) : "Exact act receipt unavailable";
        lines.push(
          `- Proxy act at ${actTime(row)} on ${sourceLink(row.item, row.item)}. Verdict: ${inlineMarkdown(decision ?? "unavailable")}. ${act}.${correction}`
        );
      }
      const undo = reversal(row);
      if (row.item && undo && includeAct(row, undo.key, undo.at ?? row.at)) {
        const at = undo.at ? ` at ${undo.at}` : "";
        const recorded = undo.at ? "" : ` Source time unavailable. Recorded at ${row.at}.`;
        const link = undo.receipt
          ? sourceLink("Reversal receipt", undo.receipt)
          : "Exact reversal receipt unavailable";
        lines.push(
          `- Reversal${at} on ${sourceLink(row.item, row.item)}. Verdict: ${undo.verdict}. ${link}.${recorded}`
        );
      }
      if (row.type === "review_repair_attempt" && row.stage === "repaired" && row.item) {
        if (
          typeof receipt?.at === "string" &&
          typeof receipt.link === "string" &&
          repairAttempts.has(repairKey(row)) &&
          includeAct(row, JSON.stringify(["repair", row.repair_of, row.correction_id]), receipt.at)
        ) {
          const correction =
            typeof row.correction_id === "string" ? corrections.get(row.correction_id) : undefined;
          const link = receiptLink(row);
          const proof = link
            ? sourceLink("Repair receipt", link)
            : "Exact repair receipt unavailable";
          const corrected =
            typeof row.repair_of === "string" ? originals.get(row.repair_of) : undefined;
          const original = corrected && receiptLink(corrected);
          const prior = original ? ` ${sourceLink("Original act", original)}.` : "";
          lines.push(
            `- Corrected act at ${receipt.at} on ${sourceLink(row.item, row.item)}. Verdict: ${inlineMarkdown(receipt.decision ?? repairDecision(correction))}. ${proof}.${prior}`
          );
        }
      }
      if (!inDailyWindow(actTime(row), from, to)) continue;
      const cover = coverActs.has(row.id);
      const native =
        row.trigger === "correction" &&
        row.source === "dispatch" &&
        typeof row.answer_event_id === "string"
          ? nativeOwnerAnswers.get(row.answer_event_id)
          : undefined;
      const duplicateCorrection =
        native &&
        native.kind === row.kind &&
        native.item === row.item &&
        native.project === row.project;
      const owner =
        cover || duplicateCorrection ? undefined : personalDecision(row, config.owner.email);
      if (row.item && (owner || cover)) {
        const actual = owner
          ? [...owner.selected, owner.text].filter(Boolean).join(", ") || "answer unavailable"
          : (row.answer ?? row.action ?? "answer unavailable");
        const proxy = previous?.act_text ?? previous?.action ?? previous?.verdict;
        lines.push(
          `- ${owner ? "Owner" : "Manual cover"} on ${sourceLink(row.item, row.link ?? row.item)}: ${inlineMarkdown(actual)}. Proxy verdict: ${inlineMarkdown(proxy ?? "unavailable")}.`
        );
      }
    }
    const hook = registeredKind(kind)?.reportSection;
    if (hook) {
      const text = await hook(day, config, reportDay);
      if (text.trim()) lines.push("", text.trim());
    }
    lines.push("");
  }
  const follow = followSummary(records, from, to, sourceLink);
  if (follow.length) lines.push("## Follow-through", "", ...follow, "");
  for (const line of activePrincipleLines(records, to.getTime() - 1)) {
    if (
      line.destination !== "report" ||
      typeof line.line !== "string" ||
      !inDailyWindow(line.at, from, to)
    )
      continue;
    lines.push(
      `- Principle: ${inlineMarkdown(line.line)}. ${sourceLink("Owner's answer", line.answer_link)}.`
    );
  }
  if (missingReceiptOrigin)
    lines.splice(
      4,
      0,
      "Exact Dispatch answer links require DISPATCH_PUBLIC_URL to be an HTTPS origin with a DNS hostname, or an attested isolated Dispatch origin.",
      ""
    );
  if (correctionEntryIds.length)
    lines.splice(
      4,
      0,
      "To correct an act, reply directly to this report. Start with the act’s correction prefix and give the replacement.",
      ""
    );
  return { body: lines.join("\n").trimEnd(), acts: actKeys.length, actKeys, correctionEntryIds };
}
