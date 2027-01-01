import { field } from "./json.ts";
import {
  type EligibleSample,
  SAMPLE_SOURCES,
  SAMPLE_VERDICTS,
  type SampleIdentity,
  type SampleJournal,
  type SampleJournalRecord,
  type SamplingItem,
  type SamplingPopulation,
  type SamplingRecord,
  SHADOW_KINDS,
} from "./sample-types.ts";

export function nonEmpty(value: unknown): value is string {
  return typeof value === "string" && value !== "";
}

export function validIdentity(value: unknown): value is SampleIdentity {
  const kind = field(value, "kind");
  return (
    nonEmpty(field(value, "key")) &&
    nonEmpty(field(value, "revision")) &&
    SHADOW_KINDS.some((name) => name === kind)
  );
}

export function sampleIdentityKey(identity: SampleIdentity): string {
  if (!validIdentity(identity))
    throw new Error("A sampling identity needs a key, kind and revision");
  return JSON.stringify([identity.kind, identity.key, identity.revision]);
}

export function identityOf({ key, kind, revision }: SampleIdentity): SampleIdentity {
  return { key, kind, revision };
}

export function drawKey(wakeId: string, item: SampleIdentity): string {
  return JSON.stringify([wakeId, sampleIdentityKey(item)]);
}

export function policyKey(mode: unknown, share: unknown): string {
  return JSON.stringify([mode, share]);
}

function samplingAge(arrivedAt: string, wokeAt: string): EligibleSample["age"] {
  const hours = (Date.parse(wokeAt) - Date.parse(arrivedAt)) / 3_600_000;
  if (!(hours >= 0)) throw new Error("An eligible sample must arrive by its sampling wake");
  if (hours < 1) return "under_1h";
  if (hours < 24) return "1h_to_24h";
  return "24h_or_more";
}

export function checkShare(share: number) {
  if (!Number.isFinite(share) || share < 0 || share > 1) {
    throw new Error("The sample share needs a number from 0 to 1");
  }
}

export function samplingPopulationIndex(record: SamplingPopulation) {
  if (!record.wakeId || !Number.isFinite(Date.parse(record.wokeAt))) {
    throw new Error("A sampling population needs a wake identity and time");
  }
  checkShare(record.share);
  const items = new Map<string, EligibleSample>();
  const keys = new Set<string>();
  for (const item of record.eligible) {
    const id = sampleIdentityKey(item);
    const key = JSON.stringify([item.kind, item.key]);
    if (keys.has(key)) throw new Error(`Duplicated eligible sample ${item.key}`);
    if (
      !SAMPLE_SOURCES.includes(item.source) ||
      !SAMPLE_VERDICTS.includes(item.verdict) ||
      (item.mode !== "shadow" && item.mode !== "decide") ||
      item.age !== samplingAge(item.arrivedAt, record.wokeAt)
    ) {
      throw new Error(`Invalid eligible sample strata for ${item.key}`);
    }
    keys.add(key);
    items.set(id, item);
  }
  return items;
}

function samplingPopulation(wake: {
  wakeId: string;
  wokeAt: string;
  share: number;
  items: readonly SamplingItem[];
}): SamplingPopulation {
  const { wakeId, wokeAt, share } = wake;
  const population: SamplingPopulation = {
    type: "population",
    wakeId,
    wokeAt,
    share,
    eligible: wake.items.map(
      ({ key, kind, revision, project, mode, source, arrivedAt, verdict }) => ({
        key,
        kind,
        revision,
        ...(project === undefined ? {} : { project }),
        mode,
        source,
        arrivedAt,
        age: samplingAge(arrivedAt, wokeAt),
        verdict: verdict.category,
      })
    ),
  };
  samplingPopulationIndex(population);
  return population;
}

export async function recordSampleWake(
  wake: { wakeId: string; wokeAt: string; share: number; items: readonly SamplingItem[] },
  persistPrivate: (record: SamplingRecord) => Promise<void>,
  random = Math.random
): Promise<(SamplingItem & { samplingWakeId: string })[]> {
  const items = wake.items.map((item) => structuredClone(item));
  await persistPrivate(samplingPopulation({ ...wake, items }));
  const selected = chooseSamples(items, wake.share, random).map(({ item }) => ({
    ...item,
    samplingWakeId: wake.wakeId,
  }));
  await persistPrivate({
    type: "selection",
    wakeId: wake.wakeId,
    selected: selected.map(identityOf),
  });
  return selected;
}

export function chooseSamples<T>(items: readonly T[], share: number, random = Math.random) {
  checkShare(share);
  const draws = items.map((item) => ({ item, draw: random() }));
  if (draws.some(({ draw }) => !(0 <= draw && draw < 1))) throw new Error("Invalid sample draw");
  return draws.filter(({ draw }) => draw < share);
}

export function indexSamplingRecords(records: readonly SampleJournalRecord[]) {
  const sampling: SamplingRecord[] = [];
  const populations: SampleJournal["populations"] = new Map();
  const homes = new Map<string, string>();
  for (const record of records) {
    if (record.type !== "population") continue;
    if (!nonEmpty(record.wakeId) || populations.has(record.wakeId)) {
      throw new Error(`Duplicated sampling wake ${record.wakeId}`);
    }
    const eligible = samplingPopulationIndex(record);
    for (const [id, row] of eligible) {
      const policy = JSON.stringify([id, policyKey(row.mode, record.share)]);
      const home = homes.get(policy);
      if (home !== undefined) {
        throw new Error(
          `Sample item ${id} is drawn under one policy in wakes ${home} and ${record.wakeId}`
        );
      }
      homes.set(policy, record.wakeId);
    }
    populations.set(record.wakeId, { record, eligible });
    sampling.push(record);
  }

  const selections = new Map<string, readonly SampleIdentity[]>();
  const selected = new Map<string, EligibleSample>();
  const selectedIn = new Map<string, string>();
  for (const record of records) {
    if (record.type !== "selection") continue;
    const wake = populations.get(record.wakeId);
    if (!wake || selections.has(record.wakeId) || !Array.isArray(record.selected)) {
      throw new Error(`Selection without a distinct preceding population for ${record.wakeId}`);
    }
    const chosen = new Set<string>();
    for (const draw of record.selected) {
      const id = sampleIdentityKey(draw);
      const row = wake.eligible.get(id);
      if (!row || chosen.has(id)) {
        throw new Error(`Ineligible or duplicated selected item ${draw.key} in ${record.wakeId}`);
      }
      const home = selectedIn.get(id);
      if (home !== undefined) {
        throw new Error(`Sample item ${id} is selected in wakes ${home} and ${record.wakeId}`);
      }
      selectedIn.set(id, record.wakeId);
      chosen.add(id);
      selected.set(drawKey(record.wakeId, draw), row);
    }
    const { share } = wake.record;
    if ((share === 0 && chosen.size > 0) || (share === 1 && chosen.size !== wake.eligible.size)) {
      throw new Error(`Selection contradicts the configured share in ${record.wakeId}`);
    }
    selections.set(record.wakeId, record.selected.map(identityOf));
    sampling.push(record);
  }

  return { sampling, populations, selections, selected };
}

/**
 * Where a revision stands: `selected` in any wake (its one ask governs under every policy),
 * `pending` in a wake whose selection is not recorded yet, `unselected` in a completed draw
 * under `policy`, or `undrawn` under it.
 */
export function drawStatus(journal: SampleJournal, id: string, policy: string) {
  let pending = false;
  let drawn = false;
  for (const [wakeId, { record, eligible }] of journal.populations) {
    const row = eligible.get(id);
    if (!row) continue;
    const selected = journal.selections.get(wakeId);
    if (!selected) pending = true;
    else if (selected.some((item) => sampleIdentityKey(item) === id)) return "selected";
    else if (policyKey(row.mode, record.share) === policy) drawn = true;
  }
  if (pending) return "pending";
  return drawn ? "unselected" : "undrawn";
}
