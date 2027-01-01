import {
  drawKey,
  sampleIdentityKey,
} from "../../skills/owner-proxy/scripts/lib/sample-population.ts";
import {
  type EligibleSample,
  SAMPLING_STRATA,
  type SampleJournalRecord,
  type SamplingPopulation,
  SHADOW_KINDS,
  type ShadowKind,
} from "../../skills/owner-proxy/scripts/lib/sample-types.ts";
import { readShadowJournal } from "./shadow-sample";

export type SamplingReadInput = {
  journal: readonly SampleJournalRecord[];
  owner: string;
};

export type SamplingAuditInput = SamplingReadInput & {
  movedKinds: readonly { kind: ShadowKind; at: string }[];
};

interface CompletedWake {
  population: SamplingPopulation;
  eligible: Map<string, EligibleSample>;
  selected: Map<string, EligibleSample>;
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

export async function readSampleDraws({ journal, owner }: SamplingReadInput) {
  const { populations, selections, opened, ownerAnswers, unknown } = readShadowJournal(
    journal,
    owner
  );
  const wakes = [...populations].map(([wakeId, { record: population, eligible }]) => {
    const selection = selections.get(wakeId);
    if (!selection) throw new Error(`Missing selection record for ${wakeId}`);
    const selected = new Map(
      selection.flatMap((item) => {
        const key = sampleIdentityKey(item);
        const row = eligible.get(key);
        return row ? [[key, row] as const] : [];
      })
    );
    return { population, eligible, selected };
  });
  const openedDraws = new Map(
    opened.map(({ wakeId, sample }) => [drawKey(wakeId, sample.item), sample] as const)
  );
  const draws = wakes.flatMap(({ population: { wakeId, wokeAt }, selected }) =>
    [...selected.values()].map(({ key, kind, revision, mode, project }) => {
      const sample = openedDraws.get(drawKey(wakeId, { key, kind, revision }));
      const answer = sample && ownerAnswers.get(sample.ask);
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
        answeredAt: answer?.at ?? null,
        agreed: answer ? sample?.item.verdict.choice === answer.choice : null,
      };
    })
  );
  return { wakes, draws, answered: ownerAnswers.size, unknown: unknown.size };
}

export async function auditSampling(input: SamplingAuditInput) {
  const { wakes, draws, answered, unknown } = await readSampleDraws(input);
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
    unanswered: draws.length - answered - unknown,
    unknown,
    postMove: {
      status:
        kinds.length > 0 && kinds.every(({ status }) => status === "answered")
          ? "answered"
          : "pending",
      kinds,
    },
  };
}
