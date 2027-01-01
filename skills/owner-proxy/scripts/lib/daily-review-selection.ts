import { matchesPersonalDecision, personalDecision } from "./daily-answer-feedback.ts";
import { actTime, inDailyWindow, inlineMarkdown, reportKinds, sourceLink } from "./daily-report.ts";
import { type DailyReviewEvidence, parseDailyReviewEvidence } from "./daily-review-evidence.ts";
import type { ProxyEntry } from "./entry.ts";
import { matchesLifecycleItem as sameItem } from "./ledger-order.ts";

const labels: Record<DailyReviewEvidence["reason"], string> = {
  scope: "Possible use of the owner's words outside their scope",
  lesson: "Verdict applying an owner correction",
  close_call: "Close call with a large effect",
  owner_call: "Evidence against an earlier decision by the owner",
};

interface Candidate {
  id: string;
  entry: ProxyEntry;
  evidence: DailyReviewEvidence;
  act: string;
  cost?: number;
}

interface DailyReviewSelection {
  sections: Candidate[];
  omitted: Array<{ id: string; item: string; why: string }>;
}

export function selectDailyReview(
  records: readonly ProxyEntry[],
  from: Date,
  to: Date,
  ownerEmail: string
): DailyReviewSelection {
  const byId = new Map(records.map((entry) => [entry.id, entry]));
  const byRevision = new Map<string, ProxyEntry>();
  const ownerAnswers = new Map<string, ProxyEntry[]>();
  for (const entry of records) {
    if (entry.type !== "owner_answer" || !entry.item) continue;
    const answers = ownerAnswers.get(entry.item);
    if (answers) answers.push(entry);
    else ownerAnswers.set(entry.item, [entry]);
  }
  const withdrawn = new Set(
    records.filter((entry) => entry.type === "review_withdrawn").map((entry) => entry.entry_id)
  );
  const candidates: Candidate[] = [];
  const omitted: DailyReviewSelection["omitted"] = [];
  for (const entry of records) {
    if (!entry.item) continue;
    const key = JSON.stringify([entry.kind, entry.item, entry.revision]);
    const realAct = entry.type === "confirmed" && entry.mode === "decide";
    const shadow =
      entry.type === "verdict" &&
      entry.mode === "shadow" &&
      entry.verdict === "act" &&
      entry.sample !== true &&
      !withdrawn.has(entry.id);
    if (entry.type === "verdict") byRevision.set(key, entry);
    if (!realAct && !shadow) continue;
    const actedAt = actTime(entry);
    if (!inDailyWindow(actedAt, from, to)) continue;
    const explicit = typeof entry.verdict_id === "string" ? byId.get(entry.verdict_id) : undefined;
    const verdict = explicit ?? byRevision.get(key);
    const review = parseDailyReviewEvidence(entry.review ?? verdict?.review);
    const act = entry.act_text ?? verdict?.act_text ?? entry.action ?? verdict?.action;
    if (!review || typeof act !== "string" || !act.trim()) {
      omitted.push({
        id: entry.id,
        item: entry.item,
        why: "The record does not give a review reason and the evidence needed to judge it.",
      });
      continue;
    }
    const actTimestamp = Date.parse(actedAt);
    const selected = entry.selected ?? verdict?.selected;
    const matching = ownerAnswers.get(entry.item)?.find((answer) => {
      if (!sameItem(answer, entry)) return false;
      const decision = personalDecision(answer, ownerEmail);
      return (
        decision !== undefined &&
        Date.parse(decision.at) < actTimestamp &&
        matchesPersonalDecision(decision, act, selected)
      );
    });
    if (matching) {
      omitted.push({
        id: entry.id,
        item: entry.item,
        why: `Matches the owner's earlier decision ${matching.link ?? matching.item ?? matching.id}.`,
      });
      continue;
    }
    const cost = entry.cost ?? verdict?.cost;
    candidates.push({
      id: entry.id,
      entry,
      evidence: review,
      act,
      ...(typeof cost === "number" && { cost }),
    });
  }
  candidates.sort(
    (a, b) =>
      b.evidence.impact - a.evidence.impact ||
      a.evidence.confidence - b.evidence.confidence ||
      Date.parse(b.entry.at) - Date.parse(a.entry.at) ||
      a.id.localeCompare(b.id)
  );
  const picked = new Set<string>();
  const reasons = new Set<DailyReviewEvidence["reason"]>();
  for (const candidate of candidates) {
    if (reasons.has(candidate.evidence.reason)) continue;
    picked.add(candidate.id);
    reasons.add(candidate.evidence.reason);
  }
  for (const candidate of candidates) {
    if (picked.size < 7) picked.add(candidate.id);
    if (!picked.has(candidate.id)) {
      omitted.push({
        id: candidate.id,
        item: candidate.entry.item ?? "",
        why: "Seven candidates ranked ahead after retaining one per represented reason.",
      });
    }
  }
  return { sections: candidates.filter((candidate) => picked.has(candidate.id)), omitted };
}

export function renderDailyReview(
  selection: DailyReviewSelection,
  from: Date,
  to: Date,
  costs: Readonly<Record<string, number>>
) {
  const lines = [
    "# Daily owner proxy review",
    "",
    `From ${from.toISOString()} through ${to.toISOString()} (excluded).`,
    "",
  ];
  for (const kind of reportKinds())
    lines.push(`- ${kind} model cost: $${(costs[kind] ?? 0).toFixed(4)}.`);
  lines.push(
    "",
    "Comment on the section if the proxy got something wrong. If the decision should change, say what replaces it.",
    ""
  );
  if (selection.omitted.length) {
    lines.push("Items left out", "");
    for (const row of selection.omitted)
      lines.push(`- ${sourceLink(row.item, row.item)}. ${inlineMarkdown(row.why)}`);
    lines.push("");
  }
  for (const section of selection.sections) {
    const { evidence, entry } = section;
    lines.push(
      `## Review ${section.id}`,
      "",
      `${sourceLink(inlineMarkdown(entry.kind), entry.item)}. ${labels[evidence.reason]}.`,
      "",
      `Asked by ${inlineMarkdown(evidence.asker)}. ${inlineMarkdown(evidence.situation)}`,
      ""
    );
    for (const point of evidence.owner_words) {
      lines.push(
        `> ${inlineMarkdown(point.quote)}`,
        "",
        sourceLink("Owner's earlier words", point.link),
        ""
      );
    }
    if (!evidence.owner_words.length)
      lines.push("The recorded verdict relied on no earlier words from the owner.", "");
    lines.push(
      `${entry.mode === "shadow" ? "Would have acted" : "Act"}: ${inlineMarkdown(section.act)}`,
      "",
      `Model cost: ${typeof section.cost === "number" ? `$${section.cost.toFixed(4)}` : "unavailable"}.`,
      "",
      `Point of uncertainty: ${inlineMarkdown(evidence.uncertainty)}`,
      ""
    );
  }
  return lines.join("\n");
}
