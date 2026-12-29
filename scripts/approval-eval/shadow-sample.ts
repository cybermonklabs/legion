import { createHash } from "node:crypto";
import { clopperPearsonUpper, DEFAULT_CONFIDENCE } from "./stats";

export type ShadowKind = (typeof SHADOW_KINDS)[number];
const SAMPLE_AGES = ["under_1h", "1h_to_24h", "24h_or_more"] as const;
const SAMPLE_SOURCES = ["dispatch", "github"] as const;
const SAMPLE_VERDICTS = ["act", "hold", "cannot_judge"] as const;
export const SHADOW_KINDS = [
  "approvals",
  "questions",
  "code_owner_reviews",
  "deployments",
] as const;

type SampleMode = "shadow" | "decide";
type SampleVerdict = (typeof SAMPLE_VERDICTS)[number];

export interface SampleItem {
  key: string;
  kind: ShadowKind;
  project?: string;
  revision: string;
  source: (typeof SAMPLE_SOURCES)[number];
  arrivedAt: string;
  question: string;
  options: string[];
  verdict: { choice: string; text: string; category?: SampleVerdict };
  mode?: SampleMode;
  samplingWakeId?: string;
}

export type SamplingItem = SampleItem & {
  mode: SampleMode;
  verdict: { category: SampleVerdict };
};

export type SampleIdentity = Pick<SampleItem, "key" | "kind" | "revision">;

export interface EligibleSample extends SampleIdentity {
  project?: string;
  mode: SampleMode;
  source: SampleItem["source"];
  arrivedAt: string;
  age: (typeof SAMPLE_AGES)[number];
  verdict: SampleVerdict;
}

export interface SamplingPopulation {
  type: "population";
  wakeId: string;
  wokeAt: string;
  share: number;
  eligible: readonly EligibleSample[];
}

export interface SamplingSelection {
  type: "selection";
  wakeId: string;
  selected: readonly SampleIdentity[];
}

export type SamplingRecord = SamplingPopulation | SamplingSelection;

export const SAMPLING_STRATA = {
  age: SAMPLE_AGES,
  source: SAMPLE_SOURCES,
  verdict: SAMPLE_VERDICTS,
};

export interface SampleAnswer {
  ask: string;
  actor: { kind: string; id: string; act?: unknown };
  user: string;
  at: string;
  choice: string;
}

interface FixedSample {
  item: SampleItem;
  fixedAt: string;
  hash: string;
}

export type OpenedSample = FixedSample & { ask: string; openedAt: string };

export function sampleIdentityKey({ key, kind, revision }: SampleIdentity): string {
  if (
    typeof key !== "string" ||
    !key ||
    typeof revision !== "string" ||
    !revision ||
    !SHADOW_KINDS.includes(kind)
  ) {
    throw new Error("A sampling identity needs a key, kind and revision");
  }
  return JSON.stringify([kind, key, revision]);
}

function samplingAge(arrivedAt: string, wokeAt: string): EligibleSample["age"] {
  const hours = (Date.parse(wokeAt) - Date.parse(arrivedAt)) / 3_600_000;
  if (!(hours >= 0)) throw new Error("An eligible sample must arrive by its sampling wake");
  if (hours < 1) return "under_1h";
  if (hours < 24) return "1h_to_24h";
  return "24h_or_more";
}

function checkShare(share: number) {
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

export async function recordSampleWake(
  wake: { wakeId: string; wokeAt: string; share: number; items: readonly SamplingItem[] },
  persistPrivate: (record: SamplingRecord) => Promise<void>,
  random = Math.random
): Promise<(SamplingItem & { samplingWakeId: string })[]> {
  const { wakeId, wokeAt, share } = wake;
  const items = wake.items.map((item) => structuredClone(item));
  const population: SamplingPopulation = {
    type: "population",
    wakeId,
    wokeAt,
    share,
    eligible: items.map(({ key, kind, revision, project, mode, source, arrivedAt, verdict }) => ({
      key,
      kind,
      revision,
      ...(project === undefined ? {} : { project }),
      mode,
      source,
      arrivedAt,
      age: samplingAge(arrivedAt, wokeAt),
      verdict: verdict.category,
    })),
  };
  samplingPopulationIndex(population);
  await persistPrivate(population);
  const selected = chooseSamples(items, share, random).map(({ item }) => ({
    ...item,
    samplingWakeId: wakeId,
  }));
  await persistPrivate({
    type: "selection",
    wakeId,
    selected: selected.map(({ key, kind, revision }) => ({ key, kind, revision })),
  });
  return selected;
}

export function chooseSamples<T extends SampleItem>(
  items: readonly T[],
  share: number,
  random = Math.random
) {
  checkShare(share);
  const draws = items.map((item) => ({ item, draw: random() }));
  if (draws.some(({ draw }) => !(0 <= draw && draw < 1))) throw new Error("Invalid sample draw");
  return draws.filter(({ draw }) => draw < share);
}

export function fixSample(item: SampleItem, fixedAt: string): FixedSample {
  if (!item.key || !item.revision || !(Date.parse(item.arrivedAt) <= Date.parse(fixedAt))) {
    throw new Error("A sample commitment needs its item, revision and ordered source times");
  }
  const fixed = structuredClone(item);
  const hash = createHash("sha256")
    .update(
      JSON.stringify({
        item: fixed.key,
        kind: fixed.kind,
        project: fixed.project,
        revision: fixed.revision,
        source: fixed.source,
        question: fixed.question,
        options: fixed.options,
        arrivedAt: fixed.arrivedAt,
        fixedAt,
        choice: fixed.verdict.choice,
        text: fixed.verdict.text,
        category: fixed.verdict.category,
        mode: fixed.mode,
        samplingWakeId: fixed.samplingWakeId,
      })
    )
    .digest("hex");
  return { item: fixed, fixedAt, hash };
}

export async function openSample(
  sample: FixedSample,
  persistAndReadBack: (entry: FixedSample) => Promise<FixedSample>,
  open: (ask: {
    item: string;
    revision: string;
    question: string;
    options: string[];
  }) => Promise<{ ask: string; openedAt: string }>
): Promise<OpenedSample> {
  const saved = await persistAndReadBack(structuredClone(sample));
  if (saved.hash !== sample.hash || fixSample(saved.item, saved.fixedAt).hash !== sample.hash) {
    throw new Error("The stored sample commitment does not match");
  }
  const { key, revision, question, options } = saved.item;
  const response = await open({ item: key, revision, question, options: [...options] });
  if (!response.ask || !(Date.parse(saved.fixedAt) < Date.parse(response.openedAt))) {
    throw new Error("The sample ask must open after its stored commitment");
  }
  return { ...saved, ...response };
}

export function shadowAgreementInterval(answered: number, matched: number) {
  if (answered === 0) return null;
  const twoSidedTail = (1 + DEFAULT_CONFIDENCE) / 2;
  return {
    confidence: DEFAULT_CONFIDENCE,
    lower: 1 - clopperPearsonUpper(answered - matched, answered, twoSidedTail),
    upper: clopperPearsonUpper(matched, answered, twoSidedTail),
  };
}

export async function scoreShadow(
  samples: readonly OpenedSample[],
  answers: readonly SampleAnswer[],
  kind: ShadowKind,
  owner: string,
  agrees: (sample: OpenedSample, answer: SampleAnswer) => Promise<boolean>
) {
  if (!owner) throw new Error("An owner identity is required for attribution");
  const who = owner.toLowerCase();
  const sampleRows = samples.filter((sample) => sample.item.kind === kind);
  const sampleAsks = new Set<string>();
  const answeredCases = [];
  const unansweredAsks = [];
  for (const sample of sampleRows) {
    if (
      !sample.ask ||
      sampleAsks.has(sample.ask) ||
      fixSample(sample.item, sample.fixedAt).hash !== sample.hash ||
      !(Date.parse(sample.fixedAt) < Date.parse(sample.openedAt))
    ) {
      throw new Error(`Invalid or duplicated shadow commitment for ${sample.item.key}`);
    }
    sampleAsks.add(sample.ask);
    const own = answers.filter(
      (response) =>
        response.ask === sample.ask &&
        response.actor.kind === "user" &&
        response.actor.act == null &&
        response.actor.id.toLowerCase() === who &&
        response.user.toLowerCase() === who &&
        Date.parse(sample.openedAt) < Date.parse(response.at)
    );
    own.sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
    const answer = own[0];
    if (!answer) {
      unansweredAsks.push(sample.ask);
      continue;
    }
    answeredCases.push({
      item: sample.item.key,
      revision: sample.item.revision,
      ask: sample.ask,
      fixedAt: sample.fixedAt,
      openedAt: sample.openedAt,
      answeredAt: answer.at,
      hash: sample.hash,
      agreed: await agrees(sample, answer),
    });
  }
  const answered = answeredCases.length;
  const matched = answeredCases.filter((row) => row.agreed).length;
  return {
    kind,
    sampled: sampleRows.length,
    answered,
    matched,
    agreement: answered ? matched / answered : null,
    unanswered: unansweredAsks.length,
    unansweredAsks,
    answeredCases,
    interval: shadowAgreementInterval(answered, matched),
  };
}
