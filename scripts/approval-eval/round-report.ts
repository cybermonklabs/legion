import { createHash } from "node:crypto";
import { isDeepStrictEqual } from "node:util";
import type { HistoricalRoundReceipt } from "../../skills/owner-proxy/scripts/lib/spec-round-receipt.ts";
import type { PolicyRound } from "./policy-round";
import { compareReplayTimes, replayNanoseconds } from "./replay-time";
import type { SpecComparisonEvidence } from "./spec-round";
import type { SpecSnapshotEvidence } from "./spec-round-input";

export interface MeasuredRound {
  revision: string;
  cohort: string;
  model: string;
  repetitions: number;
  measuredAt: string;
  source: string;
  platformRun: string;
  round: PolicyRound;
  specComparison?: SpecComparisonEvidence;
  specSnapshot?: SpecSnapshotEvidence;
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
  config_at?: string;
}

function registeredSummary(measured: MeasuredRound) {
  if (!measured.revision || !measured.source || !measured.platformRun) {
    throw new Error("Expected a revision, a source report, and the registered platform run");
  }
  return {
    ...(measured.specComparison && {
      specVersions: measured.specComparison[measured.specComparison.arm],
    }),
    ...(measured.specSnapshot && { specVersions: measured.specSnapshot.versions }),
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
  const oldSpec = previous.specComparison;
  const newSpec = current.specComparison;
  if (current.platformRun === previous.platformRun)
    throw new Error("Paired reports must name distinct platform runs");
  if (oldSpec || newSpec) {
    if (
      !oldSpec ||
      !newSpec ||
      oldSpec.arm !== "previous" ||
      newSpec.arm !== "current" ||
      current.revision !== previous.revision ||
      isDeepStrictEqual(newSpec.previous, newSpec.current) ||
      !isDeepStrictEqual({ ...oldSpec, arm: "current" }, newSpec)
    ) {
      throw new Error("Paired Spec reports need the same edit, cases and skill revision");
    }
  } else {
    if (current.revision === previous.revision)
      throw new Error("Paired reports must name distinct skill versions");
    if (!isDeepStrictEqual(current.specSnapshot, previous.specSnapshot))
      throw new Error("Paired skill reports must use the same fixed Spec set");
  }
  const previousCases = new Set(previous.round.cases.map((row) => row.caseId));
  if (
    (!newSpec && previousCases.size === 0) ||
    previousCases.size !== previous.round.cases.length ||
    previousCases.size !== current.round.cases.length ||
    new Set(current.round.cases.map((row) => row.caseId)).size !== previousCases.size ||
    current.round.cases.some((row) => !previousCases.has(row.caseId))
  ) {
    throw new Error("Paired reports must contain the same case population");
  }
  const excluded = newSpec?.excluded.filter(({ kind }) => kind === current.round.kind);
  if (excluded?.some(({ caseId }) => previousCases.has(caseId))) {
    throw new Error("The Spec comparison scored an excluded answer");
  }
  return {
    kind: current.round.kind,
    cases: previousCases.size,
    previous: registeredSummary(previous),
    current: registeredSummary(current),
    ...(newSpec && { excluded, scheduledAt: newSpec.scheduledAt }),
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

function scheduledRoundId(kind: string, at: string, platformRun: string): string {
  const entropy = createHash("sha256").update(`${kind}\n${at}\n${platformRun}`).digest("hex");
  const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
  let value = (BigInt(new Date(at).valueOf()) << 80n) | BigInt(`0x${entropy.slice(0, 20)}`);
  let id = "";
  for (let index = 0; index < 26; index++) {
    id = alphabet[Number(value & 31n)] + id;
    value >>= 5n;
  }
  return id;
}

export function makeRoundReceipt(
  measured: MeasuredRound,
  writer: ReceiptWriter
): HistoricalRoundReceipt {
  const evidence = registeredSummary(measured);
  const spec = measured.specComparison;
  if (spec && spec.arm !== "current")
    throw new Error("Only the current Spec score can authorize this round");
  if (!(Date.parse(measured.measuredAt) <= Date.parse(writer.at))) {
    throw new Error("The receipt cannot precede the measured round");
  }
  const { kind, eligible, disagreements, total, confidence, disagreementLimit, upperDisagreement } =
    measured.round;
  const ownerAnswerRefs = measured.round.cases.flatMap(({ attempts, ownerAnswer }) =>
    attempts[0]?.verdict === "act" && ownerAnswer ? [ownerAnswer] : []
  );
  if (
    ownerAnswerRefs.some(
      ({ ref, at }) =>
        !/^dispatch:\/\/\S+$/.test(ref) || !(compareReplayTimes(at, measured.measuredAt) <= 0)
    )
  ) {
    throw new Error("The historical round needs dated Dispatch references for its owner answers");
  }
  if (
    writer.config_at !== undefined &&
    (replayNanoseconds(writer.config_at) === null || ownerAnswerRefs.length !== eligible)
  ) {
    throw new Error("A config transition needs its date and every eligible owner's answer");
  }
  const snapshot = measured.specSnapshot;
  const specAt = spec?.currentAt ?? spec?.scheduledAt ?? snapshot?.at;
  if (specAt && !(Date.parse(specAt) <= Date.parse(measured.measuredAt)))
    throw new Error("The fixed Spec set cannot follow the measured round");
  return {
    ...writer,
    ...(spec && {
      id: scheduledRoundId(kind, spec.scheduledAt, evidence.platformRun),
      at: measured.measuredAt,
      arrived: spec.scheduledAt,
    }),
    type: "round" as const,
    measurement: "historical" as const,
    kind,
    state: evidence.state,
    owner_answers: eligible,
    owner_answer_refs: ownerAnswerRefs,
    total,
    disagreements,
    confidence,
    disagreement_limit: disagreementLimit,
    upper_disagreement: upperDisagreement,
    measured_at: measured.measuredAt,
    report: evidence.report,
    platform_run: evidence.platformRun,
    ...(specAt && { spec_guidance_at: specAt }),
    ...(spec && {
      spec_versions: { previous: spec.previous, current: spec.current },
      excluded_cases: spec.excluded.filter((entry) => entry.kind === kind).length,
      scheduled_at: spec.scheduledAt,
    }),
    ...(snapshot && { spec_versions: { current: snapshot.versions } }),
  };
}
