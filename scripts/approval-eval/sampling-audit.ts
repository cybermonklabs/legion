import { readSampleJournal } from "../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import type { SampleJournalRecord } from "../../skills/owner-proxy/scripts/lib/sample-types.ts";
import {
  type EligibleSample,
  type OpenedSample,
  SAMPLING_STRATA,
  type SampleAnswer,
  type SampleIdentity,
  type SamplingPopulation,
  type SamplingRecord,
  SHADOW_KINDS,
  type ShadowKind,
  sampleIdentityKey,
  samplingPopulationIndex,
  scoreShadow,
} from "./shadow-sample";

interface SamplingProjection {
  records: readonly SamplingRecord[];
  opened: readonly { wakeId: string; sample: OpenedSample }[];
  answers: readonly SampleAnswer[];
}

export type SamplingReadInput = { owner: string } & (
  | SamplingProjection
  | { journal: readonly SampleJournalRecord[] }
);

export type SamplingAuditInput = SamplingReadInput & {
  movedKinds: readonly { kind: ShadowKind; at: string }[];
};

interface Wake {
  population: SamplingPopulation;
  eligible: Map<string, EligibleSample>;
  selected?: Map<string, EligibleSample>;
}

interface CompletedWake extends Wake {
  selected: Map<string, EligibleSample>;
}

function completedWakes(records: readonly SamplingRecord[]): Map<string, CompletedWake> {
  const wakes = new Map<string, Wake>();
  const completed = new Map<string, CompletedWake>();
  for (const record of records) {
    if (record.type === "population") {
      if (wakes.has(record.wakeId)) throw new Error(`Duplicated sampling wake ${record.wakeId}`);
      wakes.set(record.wakeId, { population: record, eligible: samplingPopulationIndex(record) });
      continue;
    }
    const wake = wakes.get(record.wakeId);
    if (record.type !== "selection" || !wake || wake.selected) {
      throw new Error(`Selection without a distinct preceding population for ${record.wakeId}`);
    }
    const selected = new Map<string, EligibleSample>();
    for (const draw of record.selected) {
      const id = sampleIdentityKey(draw);
      const item = wake.eligible.get(id);
      if (!item || selected.has(id)) {
        throw new Error(`Ineligible or duplicated selected item ${draw.key} in ${record.wakeId}`);
      }
      selected.set(id, item);
    }
    if (
      (wake.population.share === 0 && selected.size > 0) ||
      (wake.population.share === 1 && selected.size !== wake.eligible.size)
    ) {
      throw new Error(`Selection contradicts the configured share in ${record.wakeId}`);
    }
    wake.selected = selected;
    completed.set(record.wakeId, { ...wake, selected });
  }
  for (const [wakeId, wake] of wakes) {
    if (!wake.selected) throw new Error(`Missing selection record for ${wakeId}`);
  }
  return completed;
}

function drawKey(wakeId: string, item: SampleIdentity): string {
  return JSON.stringify([wakeId, sampleIdentityKey(item)]);
}

function openedDraws(opened: SamplingProjection["opened"], wakes: Map<string, CompletedWake>) {
  const joined = new Map<string, OpenedSample>();
  const asks = new Set<string>();
  for (const { wakeId, sample } of opened) {
    const { item, ask, fixedAt } = sample;
    const wake = wakes.get(wakeId);
    const row = wake?.selected.get(sampleIdentityKey(item));
    if (!wake || !row) throw new Error(`Sample ask ${ask} has no selected item in wake ${wakeId}`);
    const key = drawKey(wakeId, item);
    if (
      joined.has(key) ||
      asks.has(ask) ||
      item.samplingWakeId !== wakeId ||
      !(Date.parse(wake.population.wokeAt) <= Date.parse(fixedAt)) ||
      row.project !== item.project ||
      row.source !== item.source ||
      row.arrivedAt !== item.arrivedAt ||
      row.mode !== item.mode ||
      row.verdict !== item.verdict.category
    ) {
      throw new Error(`Sample ask ${ask} does not match a distinct recorded draw in ${wakeId}`);
    }
    asks.add(ask);
    joined.set(key, sample);
  }
  return { joined, asks };
}

/** @internal Normalize relative hypergeometric masses computed outward from the mode. */
function countMass(size: number, inStratum: number, draws: number, min: number, max: number) {
  const outside = size - inStratum;
  const modalCount = Math.floor(((draws + 1) * (inStratum + 1)) / (size + 2));
  const mode = Math.max(min, Math.min(max, modalCount));
  const mass = Array<number>(max - min + 1).fill(0);
  mass[mode - min] = 1;
  for (let count = mode; count > min; count--) {
    mass[count - min - 1] =
      (mass[count - min] * count * (outside - draws + count)) /
      ((inStratum - count + 1) * (draws - count + 1));
  }
  for (let count = mode; count < max; count++) {
    mass[count - min + 1] =
      (mass[count - min] * (inStratum - count) * (draws - count)) /
      ((count + 1) * (outside - draws + count + 1));
  }
  const total = mass.reduce((sum, value) => sum + value, 0);
  return mass.map((value) => value / total);
}

function sumMass(left: number[], right: number[]) {
  const total = Array<number>(left.length + right.length - 1).fill(0);
  for (const [leftCount, leftMass] of left.entries()) {
    for (const [rightCount, rightMass] of right.entries()) {
      total[leftCount + rightCount] += leftMass * rightMass;
    }
  }
  return total;
}

type Dimension = keyof typeof SAMPLING_STRATA;

/** @internal A uniform subset of each wake with the observed draw count is hypergeometric. */
function compareStratum(wakes: readonly CompletedWake[], dimension: Dimension, stratum: string) {
  let eligible = 0;
  let selected = 0;
  let expected = 0;
  let offset = 0;
  let distribution = [1];
  for (const wake of wakes) {
    const size = wake.eligible.size;
    const draws = wake.selected.size;
    if (size === 0) continue;
    const inStratum = wake.population.eligible.filter((item) => item[dimension] === stratum).length;
    eligible += inStratum;
    selected += [...wake.selected.values()].filter((item) => item[dimension] === stratum).length;
    expected += (draws * inStratum) / size;
    const min = Math.max(0, draws - (size - inStratum));
    const max = Math.min(inStratum, draws);
    offset += min;
    if (min < max)
      distribution = sumMass(distribution, countMass(size, inStratum, draws, min, max));
  }
  const difference = Math.abs(selected - expected);
  const pValue =
    distribution.length === 1
      ? null
      : Math.min(
          1,
          distribution.reduce(
            (sum, mass, index) =>
              Math.abs(offset + index - expected) >= difference - 1e-9 ? sum + mass : sum,
            0
          )
        );
  return { dimension, stratum, eligible, selected, expected, pValue };
}

const SIGNIFICANCE = 0.05;

function samplingBias(wakes: readonly CompletedWake[]) {
  const rows = (Object.keys(SAMPLING_STRATA) as Dimension[]).flatMap((dimension) =>
    SAMPLING_STRATA[dimension].map((stratum) => compareStratum(wakes, dimension, stratum))
  );
  const measured = rows.filter(({ pValue }) => pValue !== null).length;
  const strata = rows.map((row) => {
    const adjustedPValue = row.pValue === null ? null : Math.min(1, row.pValue * measured);
    const status =
      adjustedPValue === null
        ? "unmeasured"
        : adjustedPValue <= SIGNIFICANCE
          ? "biased"
          : "no_bias_detected";
    return { ...row, adjustedPValue, status };
  });
  const bias = !measured
    ? "unmeasured"
    : strata.some(({ status }) => status === "biased")
      ? "biased"
      : "no_bias_detected";
  return { bias, significance: SIGNIFICANCE, strata };
}

export async function readSampleDraws(input: SamplingReadInput) {
  const verifiedOrder = "journal" in input;
  const { records, opened, answers } = verifiedOrder ? readSampleJournal(input.journal) : input;
  const indexedWakes = completedWakes(records);
  const wakes = [...indexedWakes.values()];
  const { joined, asks } = openedDraws(opened, indexedWakes);
  for (const answer of answers) {
    if (!asks.has(answer.ask)) throw new Error(`Captured answer has no sample ask: ${answer.ask}`);
  }
  const samples = [...joined.values()];
  const scored = [];
  for (const kind of SHADOW_KINDS) {
    scored.push(
      await scoreShadow(
        samples,
        answers,
        kind,
        input.owner,
        async (sample, answer) => sample.item.verdict.choice === answer.choice,
        verifiedOrder ? "journal" : "timestamp"
      )
    );
  }
  const answeredAsks = new Map(
    scored.flatMap(({ answeredCases }) => answeredCases.map((row) => [row.ask, row] as const))
  );
  const draws = wakes.flatMap(({ population: { wakeId, wokeAt }, selected }) =>
    [...selected.values()].map(({ key, kind, revision, mode, project }) => {
      const sample = joined.get(drawKey(wakeId, { key, kind, revision }));
      const answer = sample && answeredAsks.get(sample.ask);
      return {
        wakeId,
        wokeAt,
        key,
        kind,
        revision,
        mode,
        project,
        ask: sample?.ask ?? null,
        fixedAt: sample?.fixedAt ?? null,
        hash: sample?.hash ?? null,
        openedAt: sample?.openedAt ?? null,
        answeredAt: answer?.answeredAt ?? null,
        agreed: answer?.agreed ?? null,
      };
    })
  );
  return { wakes, draws, answered: answeredAsks.size };
}

export async function auditSampling(input: SamplingAuditInput) {
  const { wakes, draws, answered } = await readSampleDraws(input);
  const seenKinds = new Set<ShadowKind>();
  const kinds = input.movedKinds.map(({ kind, at }) => {
    if (!SHADOW_KINDS.includes(kind) || seenKinds.has(kind) || !Number.isFinite(Date.parse(at))) {
      throw new Error(`Invalid or duplicated decide transition for ${kind}`);
    }
    seenKinds.add(kind);
    const answered = draws.filter(
      (draw) =>
        draw.kind === kind &&
        draw.mode === "decide" &&
        draw.answeredAt !== null &&
        Date.parse(at) < Date.parse(draw.wokeAt)
    ).length;
    return { kind, answered, status: answered ? "answered" : "pending" };
  });
  const eligible = wakes.reduce((sum, wake) => sum + wake.eligible.size, 0);
  return {
    ...samplingBias(wakes),
    wakes: wakes.map(({ population: { wakeId, wokeAt, share }, eligible, selected }) => ({
      wakeId,
      wokeAt,
      share,
      eligible: eligible.size,
      selected: selected.size,
    })),
    draws,
    eligible,
    selected: draws.length,
    share: eligible ? draws.length / eligible : null,
    answered,
    unanswered: draws.length - answered,
    postMove: {
      status:
        kinds.length > 0 && kinds.every(({ status }) => status === "answered")
          ? "answered"
          : "pending",
      kinds,
    },
  };
}
