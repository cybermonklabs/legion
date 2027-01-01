import { createHash } from "node:crypto";
import { asObject, isStrings } from "./json.ts";
import { nonEmpty, sampleIdentityKey, validIdentity } from "./sample-population.ts";
import {
  type EligibleSample,
  type FixedSample,
  type NeutralSampleAsk,
  type OpenedSample,
  SAMPLE_SOURCES,
  SAMPLE_VERDICTS,
  type SampleIdentity,
  type SampleItem,
} from "./sample-types.ts";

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
        multiple: fixed.multiple,
        arrivedAt: fixed.arrivedAt,
        fixedAt,
        choice: fixed.verdict.choice,
        text: fixed.verdict.text,
        category: fixed.verdict.category,
        verdictEntry: fixed.verdictEntry,
        judgeSession: fixed.judgeSession,
        mode: fixed.mode,
        samplingWakeId: fixed.samplingWakeId,
      })
    )
    .digest("hex");
  return { item: fixed, fixedAt, hash };
}

export function storedCommitment(sample: FixedSample, saved: FixedSample | undefined): FixedSample {
  if (
    !saved ||
    saved.hash !== sample.hash ||
    fixSample(saved.item, saved.fixedAt).hash !== sample.hash
  ) {
    throw new Error("The stored sample commitment does not match");
  }
  return saved;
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
  const saved = storedCommitment(sample, await persistAndReadBack(structuredClone(sample)));
  const { key, revision, question, options } = saved.item;
  const response = await open({ item: key, revision, question, options: [...options] });
  if (!response.ask || !(Date.parse(saved.fixedAt) < Date.parse(response.openedAt))) {
    throw new Error("The sample ask must open after its stored commitment");
  }
  return { ...saved, ...response };
}

export function neutralSampleAsk(item: SampleItem, owner: string, issue: string): NeutralSampleAsk {
  return {
    issue,
    kind: "question",
    asked_of: owner,
    question: item.question,
    options: item.options.map((label) => ({ label })),
    multiple: item.multiple ?? false,
  };
}

export function sampleRequestKey(wakeId: string, identity: SampleIdentity): string {
  const digest = createHash("sha256")
    .update(JSON.stringify(["owner-proxy-sample", wakeId, sampleIdentityKey(identity)]))
    .digest("hex");
  return `owner-proxy.${digest}`;
}

function canonical(value: unknown): string {
  return JSON.stringify(value, (_key, part: unknown) => {
    const object = asObject(part);
    if (!object) return part;
    return Object.fromEntries(Object.entries(object).sort(([a], [b]) => (a < b ? -1 : 1)));
  });
}

export function validCandidate(item: SampleItem): boolean {
  const verdict = asObject(item.verdict);
  const category = verdict?.category;
  return (
    validIdentity(item) &&
    typeof item.question === "string" &&
    isStrings(item.options) &&
    (item.multiple === undefined || typeof item.multiple === "boolean") &&
    (item.project === undefined || typeof item.project === "string") &&
    SAMPLE_SOURCES.some((source) => source === item.source) &&
    Number.isFinite(Date.parse(item.arrivedAt)) &&
    (item.mode === "shadow" || item.mode === "decide") &&
    typeof verdict?.choice === "string" &&
    typeof verdict.text === "string" &&
    SAMPLE_VERDICTS.some((name) => name === category) &&
    nonEmpty(item.verdictEntry) &&
    (item.judgeSession === undefined || nonEmpty(item.judgeSession))
  );
}

export function commitmentFits(
  sample: FixedSample,
  row: EligibleSample,
  wakeId: string,
  wokeAt: string
) {
  const { item } = sample;
  return (
    validCandidate(item) &&
    item.samplingWakeId === wakeId &&
    row.project === item.project &&
    row.source === item.source &&
    row.arrivedAt === item.arrivedAt &&
    row.mode === item.mode &&
    row.verdict === item.verdict.category &&
    nonEmpty(sample.fixedAt) &&
    Date.parse(wokeAt) <= Date.parse(sample.fixedAt) &&
    nonEmpty(sample.hash) &&
    fixSample(item, sample.fixedAt).hash === sample.hash
  );
}

export function requestFits(request: NeutralSampleAsk, item: SampleItem): boolean {
  const { issue, asked_of: owner } = asObject(request) ?? {};
  return (
    nonEmpty(issue) &&
    nonEmpty(owner) &&
    canonical(request) === canonical(neutralSampleAsk(item, owner, issue))
  );
}
