import { newEntry, type ProxyEntry } from "../../skills/owner-proxy/scripts/lib/entry.ts";
import { DISAGREEMENT_LIMIT } from "./policy-round";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import { readSampleDraws, type SamplingReadInput } from "./sampling-audit";
import { SHADOW_KINDS, type ShadowKind, shadowAgreementInterval } from "./shadow-sample";
import { clopperPearsonUpper, DEFAULT_CONFIDENCE } from "./stats";

interface ShadowReportEvidence {
  kind: ShadowKind;
  project?: string;
  report: string;
  sampled: number;
  answered: number;
  matched: number;
  interval: { lower: number; upper: number; confidence: number } | null;
}

type ShadowMeasurement = Pick<ShadowReportEvidence, "kind" | "project" | "report"> &
  SamplingReadInput & { measuredAt: string; dispatchMeasuredAt: string; configAt?: string };

const dispatchAsk =
  /^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+)?(?:\/artifact\/[a-zA-Z0-9._-]+)?\/ask\/[a-f0-9-]{36}$/;

function mentionsReport(question: string, report: string): boolean {
  const links = question.match(/(?:dispatch|https):\/\/[^\s<>"'()[\]]+/g) ?? [];
  return links.some((link) => link === report || link.replace(/[.,!?;:]+$/, "") === report);
}

function checkShadowCounts(shadow: ShadowReportEvidence, minimum: number) {
  if (
    ![shadow.sampled, shadow.answered, shadow.matched, minimum].every(Number.isSafeInteger) ||
    minimum < 0 ||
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
}

export async function makeShadowRoundReceipt(
  shadow: ShadowMeasurement,
  writer: { session: string; actor: string; at: string },
  minimum: number
): Promise<ProxyEntry> {
  if (
    !SHADOW_KINDS.includes(shadow.kind) ||
    !/^(dispatch:\/\/|https:\/\/)/.test(shadow.report) ||
    !(compareReplayTimes(shadow.measuredAt, writer.at) <= 0) ||
    replayNanoseconds(shadow.dispatchMeasuredAt) === null ||
    (shadow.configAt !== undefined && replayNanoseconds(shadow.configAt) === null)
  ) {
    throw new Error("A shadow round needs the dated report that measured it");
  }
  const { draws } = await readSampleDraws(shadow);
  const inScope = draws.filter(
    ({ kind, project, mode, wokeAt }) =>
      kind === shadow.kind &&
      (shadow.project === undefined || project === shadow.project) &&
      mode === "shadow" &&
      compareReplayTimes(wokeAt, shadow.measuredAt) <= 0
  );
  if (inScope.some(({ ask }) => ask !== null && !dispatchAsk.test(ask))) {
    throw new Error("A shadow round needs dated Dispatch sample asks");
  }
  const answered = inScope.filter(
    ({ answeredAt }) => compareReplayTimes(answeredAt, shadow.dispatchMeasuredAt) <= 0
  );
  const matched = answered.filter(({ agreed }) => agreed).length;
  const interval = shadowAgreementInterval(answered.length, matched);
  checkShadowCounts(
    { ...shadow, sampled: inScope.length, answered: answered.length, matched, interval },
    minimum
  );
  const disagreements = answered.length - matched;
  const upperDisagreement = answered.length
    ? clopperPearsonUpper(disagreements, answered.length, DEFAULT_CONFIDENCE)
    : null;
  const state =
    answered.length < minimum || upperDisagreement === null
      ? "unmeasured"
      : upperDisagreement <= DISAGREEMENT_LIMIT
        ? "met"
        : "unmet";
  return newEntry({
    ...writer,
    type: "round",
    measurement: "shadow",
    kind: shadow.kind,
    project: shadow.project,
    state,
    owner_answers: answered.length,
    total: inScope.length,
    disagreements,
    confidence: DEFAULT_CONFIDENCE,
    disagreement_limit: DISAGREEMENT_LIMIT,
    upper_disagreement: upperDisagreement,
    interval,
    measured_at: shadow.measuredAt,
    dispatch_measured_at: shadow.dispatchMeasuredAt,
    config_at: shadow.configAt,
    report: shadow.report,
  });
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
    !dispatchAsk.test(ask.ref) ||
    !/^(dispatch:\/\/|https:\/\/)/.test(shadow.report) ||
    !mentionsReport(ask.question, shadow.report)
  ) {
    throw new Error("The Dispatch ask must contain the shadow report it acknowledges");
  }
  if (
    round.type !== "round" ||
    round.kind !== shadow.kind ||
    round.project !== shadow.project ||
    !["met", "unmet", "unmeasured"].includes(round.state ?? "") ||
    round.measurement !== "shadow" ||
    round.report !== shadow.report ||
    round.owner_answers !== shadow.answered ||
    round.total !== shadow.sampled ||
    round.disagreements !== shadow.answered - shadow.matched
  ) {
    throw new Error("The shadow report must name its kind and scope's measured round");
  }
  checkShadowCounts(shadow, minimum);
  const at = new Date().toISOString();
  const answer = ask.answer;
  const who = owner.toLowerCase();
  if (
    answer?.actor.kind !== "user" ||
    answer.actor.act != null ||
    !who ||
    answer.user.toLowerCase() !== who ||
    answer.actor.id.toLowerCase() !== who ||
    !(compareReplayTimes(ask.openedAt, answer.at) < 0)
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
    interval: round.interval,
    upper_disagreement: round.upper_disagreement,
    config_at: round.config_at,
    state: round.state,
  });
}
