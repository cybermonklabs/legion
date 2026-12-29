import { newEntry, type ProxyEntry } from "../../skills/owner-proxy/scripts/lib/entry.ts";
import { DISAGREEMENT_LIMIT } from "./policy-round";
import {
  type OpenedSample,
  type SampleAnswer,
  type ShadowKind,
  scoreShadow,
} from "./shadow-sample";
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

type GitHubShadowMeasurement = Pick<ShadowReportEvidence, "project" | "report"> & {
  kind: "code_owner_reviews" | "deployments";
  measuredAt: string;
  owner: string;
  samples: readonly OpenedSample[];
  answers: readonly SampleAnswer[];
};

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
  shadow: GitHubShadowMeasurement,
  writer: { session: string; actor: string; at: string },
  minimum: number
): Promise<ProxyEntry> {
  if (
    !["code_owner_reviews", "deployments"].includes(shadow.kind) ||
    !/^(dispatch:\/\/|https:\/\/)/.test(shadow.report) ||
    !(Date.parse(shadow.measuredAt) <= Date.parse(writer.at))
  ) {
    throw new Error("A GitHub shadow round needs the dated report that measured it");
  }
  const measuredAt = Date.parse(shadow.measuredAt);
  const samples = shadow.samples.filter(
    ({ item }) => item.kind === shadow.kind && (!shadow.project || item.project === shadow.project)
  );
  if (
    samples.some(
      (sample) => !dispatchAsk.test(sample.ask) || !Number.isFinite(Date.parse(sample.openedAt))
    )
  ) {
    throw new Error("A GitHub shadow round needs dated Dispatch sample asks");
  }
  const opened = samples.filter((sample) => Date.parse(sample.openedAt) <= measuredAt);
  const itemRevisions = new Set(
    opened.map(({ item }) => JSON.stringify([item.key, item.revision]))
  );
  if (itemRevisions.size !== opened.length)
    throw new Error("A GitHub shadow round counts each sampled item and revision at most once");
  const score = await scoreShadow(
    opened,
    shadow.answers.filter((answer) => Date.parse(answer.at) <= measuredAt),
    shadow.kind,
    shadow.owner,
    async (sample, answer) => sample.item.verdict.choice === answer.choice
  );
  checkShadowCounts({ ...score, report: shadow.report }, minimum);
  const disagreements = score.answered - score.matched;
  const upperDisagreement = score.answered
    ? clopperPearsonUpper(disagreements, score.answered, DEFAULT_CONFIDENCE)
    : null;
  const state =
    score.answered < minimum || upperDisagreement === null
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
    owner_answers: score.answered,
    total: score.sampled,
    disagreements,
    confidence: DEFAULT_CONFIDENCE,
    disagreement_limit: DISAGREEMENT_LIMIT,
    upper_disagreement: upperDisagreement,
    interval: score.interval,
    measured_at: shadow.measuredAt,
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
    ((shadow.kind === "code_owner_reviews" || shadow.kind === "deployments") &&
      (round.measurement !== "shadow" ||
        round.report !== shadow.report ||
        round.owner_answers !== shadow.answered ||
        round.total !== shadow.sampled ||
        round.disagreements !== shadow.answered - shadow.matched))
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
    interval:
      shadow.kind === "code_owner_reviews" || shadow.kind === "deployments"
        ? round.interval
        : shadow.interval,
    state: round.state,
  });
}
