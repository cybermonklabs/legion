import { expect, test } from "bun:test";
import {
  chooseSamples,
  fixSample,
  openSample,
  type SampleAnswer,
  type SampleItem,
  scoreShadow,
} from "../shadow-sample";

const fixedAt = "2026-01-02T00:10:00Z";
const openedAt = "2026-01-02T00:11:00Z";
const answeredAt = "2026-01-02T00:12:00Z";
const owner = "owner@example.test";
const item: SampleItem = {
  key: "dispatch://EXAMPLE-1/ask/item1",
  kind: "questions",
  revision: "edit-2",
  source: "dispatch",
  arrivedAt: "2026-01-01T23:00:00Z",
  question: "Retain the cache for this release?",
  options: ["Keep", "Remove"],
  verdict: { choice: "keep", text: "Keep it until deployment." },
};

function answer(sample: string, choice: string, actor = { kind: "user", id: owner }): SampleAnswer {
  return { ask: sample, actor, user: owner, at: answeredAt, choice };
}

test("every eligible item draws against the same share regardless of source and verdict", () => {
  const population: SampleItem[] = [
    item,
    { ...item, key: "b", source: "github", verdict: { choice: "remove", text: "Remove it." } },
  ];
  const values = [0.9, 0.1];
  expect(chooseSamples(population, 0.2, () => values.shift() ?? Number.NaN)).toEqual([
    { item: population[1], draw: 0.1 },
  ]);
  expect(chooseSamples(population, 0, () => 0)).toEqual([]);
});

test("the owner ask opens after a successful private commit and contains no verdict", async () => {
  const sample = fixSample(item, fixedAt);
  const order: string[] = [];
  const opened = await openSample(
    sample,
    async (record) => {
      order.push("save");
      return structuredClone(record);
    },
    async (publicAsk) => {
      order.push("open");
      expect(publicAsk).toEqual({
        item: item.key,
        revision: item.revision,
        question: item.question,
        options: item.options,
      });
      return { ask: "dispatch://EXAMPLE-1/ask/sample1", openedAt };
    }
  );
  expect(order).toEqual(["save", "open"]);
  expect(opened.hash).toBe(sample.hash);
  await expect(
    openSample(
      sample,
      async () => {
        throw new Error("disk full");
      },
      async () => {
        throw new Error("opened without a commitment");
      }
    )
  ).rejects.toThrow(/disk full/);
});

test("shadow reporting uses only direct, later owner answers and lists unanswered samples", async () => {
  const samples = await Promise.all(
    ["one", "two", "three", "four"].map(async (name) => {
      const sample = fixSample({ ...item, key: name }, fixedAt);
      return openSample(
        sample,
        async (record) => record,
        async () => ({ ask: `ask-${name}`, openedAt })
      );
    })
  );
  const answers = [
    answer("ask-one", "keep"),
    answer("ask-two", "remove"),
    {
      ...answer("ask-three", "keep"),
      actor: { kind: "user", id: owner, act: { token_name: "cover" } },
    },
    { ...answer("ask-four", "keep"), at: "2026-01-02T00:00:00Z" },
  ];
  const report = await scoreShadow(
    samples,
    answers,
    "questions",
    owner,
    async (sample, response) => sample.item.verdict.choice === response.choice
  );
  expect(report).toMatchObject({
    sampled: 4,
    answered: 2,
    matched: 1,
    agreement: 0.5,
    unanswered: 2,
    interval: { lower: expect.any(Number), upper: expect.any(Number) },
  });
  expect(report.answeredCases.map((row) => row.item)).toEqual(["one", "two"]);
  const tampered = [{ ...samples[0], item: { ...samples[0].item, revision: "edit-3" } }];
  await expect(
    scoreShadow(tampered, answers, "questions", owner, async () => true)
  ).rejects.toThrow(/commitment/);
});
