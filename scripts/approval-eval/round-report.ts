import type { PolicyRound } from "./policy-round";

export interface MeasuredRound {
  revision: string;
  cohort: string;
  model: string;
  repetitions: number;
  measuredAt: string;
  source: string;
  platformRun: string;
  round: PolicyRound;
}

interface Reading {
  series: string;
  measured_at: string;
  source: string;
  n: number;
  n_unit: "cases";
  unit: "fraction";
  value?: number;
  no_value_reason?: string;
  bound?: "<=";
  ci_level?: number;
  note: string;
}

interface ReceiptWriter {
  id: string;
  at: string;
  session: string;
  actor: string;
  project?: string;
}

function registeredSummary(measured: MeasuredRound) {
  if (!measured.revision || !measured.source || !measured.platformRun) {
    throw new Error("Expected a revision, a source report, and the registered platform run");
  }
  return {
    revision: measured.revision,
    report: measured.source,
    platformRun: measured.platformRun,
    agreement: measured.round.agreement,
    state: measured.round.state,
  };
}

export function pairRoundReports(previous: MeasuredRound, current: MeasuredRound) {
  if (
    !current.cohort ||
    current.cohort !== previous.cohort ||
    current.round.kind !== previous.round.kind
  ) {
    throw new Error("Paired reports must name the same frozen cohort and kind");
  }
  if (
    !current.model?.trim() ||
    !Number.isSafeInteger(current.repetitions) ||
    current.repetitions < 3 ||
    current.model !== previous.model ||
    current.repetitions !== previous.repetitions ||
    current.round.minimumAnswers !== previous.round.minimumAnswers ||
    current.round.confidence !== previous.round.confidence ||
    current.round.disagreementLimit !== previous.round.disagreementLimit
  ) {
    throw new Error("Paired reports must use the same model and measurement settings");
  }
  if (current.revision === previous.revision || current.platformRun === previous.platformRun) {
    throw new Error("Paired reports must name distinct versions and platform runs");
  }
  const previousCases = new Set(previous.round.cases.map((row) => row.caseId));
  if (
    previousCases.size === 0 ||
    previousCases.size !== previous.round.cases.length ||
    previousCases.size !== current.round.cases.length ||
    new Set(current.round.cases.map((row) => row.caseId)).size !== previousCases.size ||
    current.round.cases.some((row) => !previousCases.has(row.caseId))
  ) {
    throw new Error("Paired reports must contain the same nonempty case population");
  }
  return {
    kind: current.round.kind,
    cases: previousCases.size,
    previous: registeredSummary(previous),
    current: registeredSummary(current),
  };
}

export function readRoundMetrics(measured: MeasuredRound): Reading[] {
  const { round, measuredAt, source, revision } = measured;
  if (!source || !Number.isFinite(Date.parse(measuredAt)) || !revision) {
    throw new Error("A reading needs a dated source report and its revision");
  }
  const prefix = `owner_proxy_${round.kind}_`;
  const base = {
    source,
    measured_at: measuredAt,
    n_unit: "cases" as const,
    unit: "fraction" as const,
    note: `${revision}: ${round.state}; ${round.eligible} would-write cases of ${round.total}; ${measured.model}, ${measured.repetitions} repeats per case, floor ${round.minimumAnswers}`,
  };
  const measures = [
    { suffix: "agreement", value: round.agreement, n: round.eligible },
    { suffix: "baseline", value: round.baseline.agreement, n: round.baseline.counted },
    { suffix: "share_decided_at_bound", value: round.shareDecidedAtBound, n: round.total },
    { suffix: "upper_disagreement", value: round.upperDisagreement, n: round.eligible },
  ];
  return measures.map(({ suffix, value, n }) => ({
    ...base,
    series: prefix + suffix,
    n,
    ...(value === null ? { no_value_reason: "No cases in this measure's denominator" } : { value }),
    ...(suffix === "upper_disagreement" && value !== null
      ? { bound: "<=" as const, ci_level: round.confidence }
      : {}),
  }));
}

export function makeRoundReceipt(measured: MeasuredRound, writer: ReceiptWriter) {
  const evidence = registeredSummary(measured);
  if (!(Date.parse(measured.measuredAt) <= Date.parse(writer.at))) {
    throw new Error("The receipt cannot precede the measured round");
  }
  const { kind, eligible, disagreements, total, confidence, disagreementLimit, upperDisagreement } =
    measured.round;
  return {
    ...writer,
    type: "round" as const,
    measurement: "historical" as const,
    kind,
    state: evidence.state,
    owner_answers: eligible,
    total,
    disagreements,
    confidence,
    disagreement_limit: disagreementLimit,
    upper_disagreement: upperDisagreement,
    measured_at: measured.measuredAt,
    report: evidence.report,
    platform_run: evidence.platformRun,
  };
}
