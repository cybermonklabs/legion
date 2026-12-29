import { createHash } from "node:crypto";
import { clopperPearsonUpper, DEFAULT_CONFIDENCE } from "./stats";

export type ShadowKind = "approvals" | "questions" | "code_owner_reviews" | "deployments";

export interface SampleItem {
  key: string;
  kind: ShadowKind;
  project?: string;
  revision: string;
  source: "dispatch" | "github";
  arrivedAt: string;
  question: string;
  options: string[];
  verdict: { choice: string; text: string };
}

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

export function chooseSamples(items: readonly SampleItem[], share: number, random = Math.random) {
  if (!(0 <= share && share <= 1)) throw new Error("The sample share needs a number from 0 to 1");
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
  const twoSidedTail = (1 + DEFAULT_CONFIDENCE) / 2;
  return {
    kind,
    sampled: sampleRows.length,
    answered,
    matched,
    agreement: answered ? matched / answered : null,
    unanswered: unansweredAsks.length,
    unansweredAsks,
    answeredCases,
    interval: answered
      ? {
          confidence: DEFAULT_CONFIDENCE,
          lower: 1 - clopperPearsonUpper(answered - matched, answered, twoSidedTail),
          upper: clopperPearsonUpper(matched, answered, twoSidedTail),
        }
      : null,
  };
}
