import { newEntry, type ProxyEntry } from "../../skills/owner-proxy/scripts/lib/entry.ts";
import type { ShadowKind } from "./shadow-sample";

interface ShadowReportEvidence {
  kind: ShadowKind;
  project?: string;
  report: string;
  sampled: number;
  answered: number;
  matched: number;
  interval: { lower: number; upper: number; confidence: number } | null;
}

interface ReportAsk {
  ref: string;
  question: string;
  openedAt: string;
  answer?: {
    user: string;
    actor: { kind: string; id: string; act?: unknown };
    at: string;
  };
}

export function makeShadowReportReceipt(
  shadow: ShadowReportEvidence,
  round: ProxyEntry,
  ask: ReportAsk,
  writer: { session: string; actor: string },
  owner: string,
  minimum: number
): ProxyEntry {
  if (
    !/^dispatch:\/\/[A-Z][A-Z0-9]*-\d+(?:\/artifact\/[a-zA-Z0-9._-]+)?\/ask\/[a-f0-9-]{36}$/.test(
      ask.ref
    ) ||
    !/^(dispatch:\/\/|https:\/\/)/.test(shadow.report) ||
    !ask.question.includes(shadow.report)
  ) {
    throw new Error("The Dispatch ask must contain the shadow report it acknowledges");
  }
  if (
    round.type !== "round" ||
    round.kind !== shadow.kind ||
    round.project !== shadow.project ||
    !["met", "unmet", "unmeasured"].includes(round.state ?? "")
  ) {
    throw new Error("The shadow report must name its kind and scope's measured round");
  }
  if (
    ![shadow.sampled, shadow.answered, shadow.matched, minimum].every(Number.isSafeInteger) ||
    minimum < 1 ||
    shadow.answered > shadow.sampled ||
    shadow.answered < shadow.matched ||
    shadow.matched < 0 ||
    (shadow.answered > 0 &&
      (!shadow.interval ||
        !(
          0 <= shadow.interval.lower &&
          shadow.interval.lower <= shadow.interval.upper &&
          shadow.interval.upper <= 1
        )))
  ) {
    throw new Error("Invalid shadow sample counts or confidence interval");
  }
  const at = new Date().toISOString();
  const answer = ask.answer;
  const who = owner.toLowerCase();
  if (
    answer?.actor.kind !== "user" ||
    answer.actor.act != null ||
    !who ||
    answer.user.toLowerCase() !== who ||
    answer.actor.id.toLowerCase() !== who ||
    !(
      Date.parse(round.at) <= Date.parse(ask.openedAt) &&
      Date.parse(ask.openedAt) < Date.parse(answer.at) &&
      Date.parse(answer.at) <= Date.parse(at)
    )
  ) {
    throw new Error("The owner's direct Dispatch answer must follow the report ask");
  }
  if (shadow.answered < minimum)
    throw new Error(
      `The ${shadow.kind} shadow report has ${shadow.answered} owner answers, needs ${minimum}`
    );
  return newEntry({
    ...writer,
    at,
    type: "shadow_report",
    kind: shadow.kind,
    project: shadow.project,
    round_id: round.id,
    report: shadow.report,
    ask: ask.ref,
    opened_at: ask.openedAt,
    answered_at: answer.at,
    sample_count: shadow.sampled,
    owner_answers: shadow.answered,
    unanswered: shadow.sampled - shadow.answered,
    matched: shadow.matched,
    interval: shadow.interval,
    state: round.state,
  });
}
