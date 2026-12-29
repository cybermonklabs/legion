import { registeredKind, registeredSources } from "../kinds/registry.ts";
import { KINDS, type ProxyConfig } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";

export interface FeedbackCounts {
  agreements: number;
  disagreements: number;
}

export function inDailyWindow(value: string, from: Date, to: Date) {
  const time = Date.parse(value);
  return from.getTime() <= time && time < to.getTime();
}

export function actTime(entry: ProxyEntry): string {
  if (entry.type === "owner_answer" && typeof entry.answered_at === "string")
    return entry.answered_at;
  const receipt = asObject(entry.receipt);
  if (typeof entry.acted_at === "string") return entry.acted_at;
  const answer = asObject(receipt?.answer);
  const review = asObject(receipt?.review);
  for (const time of [
    answer?.at,
    review?.submitted_at,
    review?.created_at,
    receipt?.at,
    entry.sent_at,
  ]) {
    if (typeof time === "string" && Number.isFinite(Date.parse(time))) return time;
  }
  return entry.at;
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
  return [
    ...new Set([...KINDS, "graph_items", ...registeredSources().map((source) => source.kind)]),
  ];
}

export function inlineMarkdown(value: unknown) {
  return String(value ?? "")
    .replace(/\s+/g, " ")
    .trim()
    .replace(/([\\`*_{}[\]<>#|])/g, "\\$1");
}

export function sourceLink(label: string, ref: unknown) {
  return typeof ref === "string" && /^(?:dispatch:\/\/|https:\/\/)[^\s()<>]+$/.test(ref)
    ? `[${inlineMarkdown(label)}](${ref})`
    : inlineMarkdown(label);
}

export async function renderDailyReport({
  records,
  config,
  from,
  to,
  feedbackCounts,
  reviewWritten,
}: {
  records: readonly ProxyEntry[];
  config: ProxyConfig;
  from: Date;
  to: Date;
  feedbackCounts?: FeedbackCounts;
  reviewWritten: boolean;
}) {
  const costs = costByKind(records, from, to);
  const lines = [
    `# Owner proxy report for ${to.toISOString().slice(0, 10)}`,
    "",
    `From ${from.toISOString()} through ${to.toISOString()} (excluded).`,
    "",
  ];
  if (!reviewWritten) lines.push("No daily review was written.", "");
  lines.push(
    feedbackCounts
      ? `Inbox feedback: ${feedbackCounts.agreements} agreements, ${feedbackCounts.disagreements} disagreements.`
      : "Inbox feedback counts were unavailable.",
    ""
  );
  if (!records.some((entry) => entry.type === "cover_act" || entry.source === "manual_cover")) {
    lines.push("The ledger has no attributable manual cover acts for comparison.", "");
  }
  const verdicts = new Map<string, ProxyEntry>();
  for (const row of records) {
    if (row.type === "verdict" && row.item)
      verdicts.set(JSON.stringify([row.kind, row.item, row.revision]), row);
  }
  let acts = 0;
  for (const kind of reportKinds()) {
    lines.push(`## ${kind}`, "", `Model cost: $${(costs[kind] ?? 0).toFixed(4)}.`, "");
    const seenActs = new Set<unknown>();
    const seenStalls = new Set<string>();
    const day = records.filter((row) => row.kind === kind && inDailyWindow(actTime(row), from, to));
    for (const row of day) {
      const previous = verdicts.get(JSON.stringify([row.kind, row.item, row.revision]));
      if (row.type === "confirmed" && row.item) {
        const receipt = asObject(row.receipt);
        const key = row.intent_id ?? receipt?.id ?? row.id;
        if (seenActs.has(key)) continue;
        seenActs.add(key);
        acts++;
        const decision = row.action ?? previous?.action ?? row.verdict ?? previous?.verdict;
        lines.push(
          `- Proxy act at ${actTime(row)} on ${sourceLink(row.item, row.item)}. Verdict: ${inlineMarkdown(decision ?? "unavailable")}. ${sourceLink("Act receipt", receipt?.link ?? row.act_link ?? row.item)}.`
        );
      }
      if ((row.type === "owner_answer" || row.type === "cover_act") && row.item) {
        const owner = asObject(row.owner_answer);
        const attributed =
          row.type === "cover_act" || row.source === "manual_cover"
            ? "Manual cover"
            : row.actor === `person:${config.owner.email}` ||
                (owner?.user === config.owner.email && owner.act == null)
              ? "Owner"
              : undefined;
        if (attributed) {
          const actual =
            row.answer ??
            row.action ??
            owner?.text ??
            (Array.isArray(owner?.selected) ? owner.selected.join(", ") : undefined);
          const proxy = previous?.action ?? previous?.act_text ?? previous?.verdict;
          lines.push(
            `- ${attributed} on ${sourceLink(row.item, row.link ?? row.item)}: ${inlineMarkdown(actual ?? "answer unavailable")}. Proxy verdict: ${inlineMarkdown(proxy ?? "unavailable")}.`
          );
        }
      }
      if (row.type === "followed" && row.item && row.stalls === 2 && !seenStalls.has(row.item)) {
        seenStalls.add(row.item);
        lines.push(
          `- Stalled twice: ${sourceLink(row.item, row.item)}. ${inlineMarkdown(asObject(row.cause)?.reason ?? row.cause ?? "Cause unavailable")}.`
        );
      }
    }
    const hook = registeredKind(kind)?.reportSection;
    if (hook) {
      const text = await hook(day, config);
      if (text.trim()) lines.push("", text.trim());
    }
    lines.push("");
  }
  for (const line of records) {
    if (
      line.type !== "principle_line" ||
      line.destination !== "report" ||
      typeof line.line !== "string" ||
      !inDailyWindow(line.at, from, to) ||
      records.some((row) => row.type === "principle_retired" && row.principle_id === line.id)
    )
      continue;
    lines.push(
      `- Principle: ${inlineMarkdown(line.line)}. ${sourceLink("Owner's answer", line.answer_link)}.`
    );
  }
  return { body: lines.join("\n").trimEnd(), acts };
}
