import { expect, test } from "bun:test";
import {
  neutralSampleAsk,
  sampleRequestKey,
} from "../../../skills/owner-proxy/scripts/lib/sample-commitment.ts";
import { identityOf } from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";
import type { SampleJournalRecord } from "../../../skills/owner-proxy/scripts/lib/sample-types.ts";
import { auditSampling, type SamplingAuditInput } from "../sampling-audit";
import type { SampleAnswer, SamplingItem, SamplingRecord } from "../shadow-sample";
import * as sampler from "../shadow-sample";

const wokeAt = "2020-01-02T00:00:00Z";
const fixedAt = "2020-01-02T00:01:00Z";
const openedAt = "2020-01-02T00:02:00Z";
const answeredAt = "2020-01-02T00:03:00Z";
const owner = "c9-owner@example.test";

function item(key: string, fields: Partial<SamplingItem> = {}): SamplingItem {
  return {
    key: `fixture:c9:${key}`,
    revision: "fixture-revision",
    kind: "questions",
    mode: "decide",
    source: "dispatch",
    arrivedAt: "2020-01-01T23:55:00Z",
    question: "Which color should the test fixture use?",
    options: ["blue", "red"],
    verdict: { category: "act", choice: "blue", text: "Private fixture verdict." },
    verdictEntry: `verdict-${key}`,
    ...fields,
  };
}

function recorder() {
  const records: SamplingRecord[] = [];
  return {
    records,
    persist: async (row: SamplingRecord) => {
      await Promise.resolve();
      records.push(structuredClone(row));
    },
  };
}

function fixtureDraws(size: number, count: number, random: () => number) {
  const indices = Array.from({ length: size }, (_, index) => index);
  for (let index = 0; index < count; index++) {
    const swap = index + Math.floor(random() * (size - index));
    [indices[index], indices[swap]] = [indices[swap], indices[index]];
  }
  const selected = new Set(indices.slice(0, count));
  return indices.map((_, index) => (selected.has(index) ? 0.01 : 0.9));
}

test("C9 sampling persists eligible identities before any draw and selected identities before an ask", async () => {
  expect(typeof sampler.recordSampleWake).toBe("function");
  const { records, persist } = recorder();
  const items = [
    item("drawn"),
    item("unselected", { kind: "code_owner_reviews", source: "github" }),
  ];
  const draws = [0.01, 0.9];
  const samples = await sampler.recordSampleWake(
    { wakeId: "fixture-wake", wokeAt, share: 0.05, items },
    persist,
    () => {
      expect(records).toEqual([
        {
          type: "population",
          wakeId: "fixture-wake",
          wokeAt,
          share: 0.05,
          eligible: [
            {
              key: "fixture:c9:drawn",
              revision: "fixture-revision",
              kind: "questions",
              mode: "decide",
              source: "dispatch",
              arrivedAt: "2020-01-01T23:55:00Z",
              age: "under_1h",
              verdict: "act",
            },
            {
              key: "fixture:c9:unselected",
              revision: "fixture-revision",
              kind: "code_owner_reviews",
              mode: "decide",
              source: "github",
              arrivedAt: "2020-01-01T23:55:00Z",
              age: "under_1h",
              verdict: "act",
            },
          ],
        },
      ]);
      return draws.shift() ?? Number.NaN;
    }
  );
  expect(samples.map(({ key }) => key)).toEqual(["fixture:c9:drawn"]);
  const fixed = sampler.fixSample(samples[0], fixedAt);
  await sampler.openSample(
    fixed,
    async (commitment) => commitment,
    async (ask) => {
      expect(records[1]).toEqual({
        type: "selection",
        wakeId: "fixture-wake",
        selected: [{ key: "fixture:c9:drawn", revision: "fixture-revision", kind: "questions" }],
      });
      expect(ask).toEqual({
        item: "fixture:c9:drawn",
        revision: "fixture-revision",
        question: "Which color should the test fixture use?",
        options: ["blue", "red"],
      });
      return { ask: "fixture:c9:sample-ask", openedAt };
    }
  );
  await expect(
    sampler.recordSampleWake(
      { wakeId: "fixture-write-failure", wokeAt, share: 1, items: [item("blocked")] },
      async (row) => {
        if (row.type === "selection") throw new Error("fixture private storage unavailable");
      }
    )
  ).rejects.toThrow("fixture private storage unavailable");
});

test("C9 sampling catches the oldest-only plant at the same draw share and preserves wake effects", async () => {
  const oldest = recorder();
  const representative = recorder();
  let seed = 0x12345678;
  const random = () => {
    seed = (Math.imul(seed, 1_664_525) + 1_013_904_223) >>> 0;
    return seed / 2 ** 32;
  };
  for (let wake = 0; wake < 8; wake++) {
    const size = wake % 2 === 0 ? 40 : 80;
    const count = size / 20;
    const items = Array.from({ length: size }, (_, index) =>
      item(`${wake}-${index}`, {
        arrivedAt: index < size / 2 ? "2019-12-31T12:00:00Z" : "2020-01-01T23:55:00Z",
        kind: index % 2 === 0 ? "questions" : "code_owner_reviews",
        source: index % 2 === 0 ? "dispatch" : "github",
        verdict: {
          category: index % 4 < 2 ? "act" : "hold",
          choice: "blue",
          text: "Private fixture verdict.",
        },
      })
    );
    const wakeInput = {
      wakeId: `fixture-age-${wake}`,
      wokeAt: new Date(Date.parse(wokeAt) + wake * 60_000).toISOString(),
      share: 0.05,
      items,
    };
    const draws = fixtureDraws(size, count, random);
    let biasedIndex = 0;
    let representativeIndex = 0;
    await sampler.recordSampleWake(wakeInput, oldest.persist, () =>
      biasedIndex++ < count ? 0.01 : 0.9
    );
    await sampler.recordSampleWake(
      wakeInput,
      representative.persist,
      () => draws[representativeIndex++]
    );
  }
  const audit = (journal: SamplingRecord[]) => auditSampling({ journal, owner, movedKinds: [] });
  expect(oldest.records.filter(({ type }) => type === "population")).toEqual(
    representative.records.filter(({ type }) => type === "population")
  );
  const plant = await audit(oldest.records);
  const control = await audit(representative.records);
  expect(plant).toMatchObject({ eligible: 480, selected: 24, unanswered: 24, share: 0.05 });
  expect(control).toMatchObject({ eligible: 480, selected: 24, unanswered: 24, share: 0.05 });
  expect(plant.wakes.map(({ selected }) => selected)).toEqual([2, 4, 2, 4, 2, 4, 2, 4]);
  expect(control.wakes.map(({ selected }) => selected)).toEqual([2, 4, 2, 4, 2, 4, 2, 4]);
  expect(plant.bias).toBe("biased");
  expect(control.bias).toBe("no_bias_detected");
  expect(plant.strata).toContainEqual(
    expect.objectContaining({
      dimension: "age",
      stratum: "24h_or_more",
      eligible: 240,
      selected: 24,
      expected: 12,
      status: "biased",
    })
  );
  const allOldIn40 = (20 * 19) / (40 * 39);
  const allOldIn80 = (40 * 39 * 38 * 37) / (80 * 79 * 78 * 77);
  const oldestAge = plant.strata.find(
    ({ dimension, stratum }) => dimension === "age" && stratum === "24h_or_more"
  );
  expect(oldestAge?.pValue).toBeCloseTo(2 * (allOldIn40 * allOldIn80) ** 4, 14);
  expect(plant.strata).toContainEqual(
    expect.objectContaining({
      dimension: "age",
      stratum: "under_1h",
      eligible: 240,
      selected: 0,
      status: "biased",
    })
  );
  expect(plant.strata).toContainEqual(
    expect.objectContaining({ dimension: "source", stratum: "github", eligible: 240 })
  );
  expect(plant.strata).toContainEqual(
    expect.objectContaining({ dimension: "verdict", stratum: "hold", eligible: 240 })
  );
  expect(plant.strata).toContainEqual(
    expect.objectContaining({
      dimension: "verdict",
      stratum: "cannot_judge",
      eligible: 0,
      status: "unmeasured",
      pValue: null,
    })
  );
  expect(plant.postMove).toEqual({ status: "pending", kinds: [] });

  const separated = recorder();
  await sampler.recordSampleWake(
    {
      wakeId: "fixture-all",
      wokeAt,
      share: 0.05,
      items: [item("all", { kind: "code_owner_reviews", source: "github" })],
    },
    separated.persist,
    () => 0.01
  );
  await sampler.recordSampleWake(
    {
      wakeId: "fixture-none",
      wokeAt,
      share: 0.05,
      items: Array.from({ length: 39 }, (_, index) => item(`none-${index}`)),
    },
    separated.persist,
    () => 0.9
  );
  const fixedCounts = await audit(separated.records);
  expect(fixedCounts.bias).toBe("unmeasured");
  expect(fixedCounts.strata).toContainEqual(
    expect.objectContaining({
      dimension: "source",
      stratum: "github",
      eligible: 1,
      selected: 1,
      expected: 1,
      status: "unmeasured",
      pValue: null,
    })
  );
});

test("C9 sampling joins only selected revisions and keeps kinds without direct answers pending", async () => {
  const { records, persist } = recorder();
  const items = [
    item("answered"),
    item("cover", { kind: "approvals" }),
    item("not-opened"),
    item("skipped"),
  ];
  const values = [0.02, 0.04, 0.03, 0.5];
  const wakeId = "fixture-join";
  const selected = await sampler.recordSampleWake(
    { wakeId, wokeAt, share: 0.1, items },
    persist,
    () => values.shift() ?? Number.NaN
  );
  const issue = "EXAMPLE-1";
  const session = "audit-session";
  const ask = "dispatch://EXAMPLE-1/ask/843b4aec-2804-42a5-9459-000000000001";
  const coverAsk = "dispatch://EXAMPLE-1/ask/843b4aec-2804-42a5-9459-000000000002";
  function openedRows(item: SamplingItem, ref = ask, openedEventId = 1): SampleJournalRecord[] {
    const sample = sampler.fixSample(item, fixedAt);
    const identity = identityOf(item);
    return [
      { type: "fixed", wakeId, sample },
      {
        type: "opening",
        wakeId,
        identity,
        attempt: 1,
        hash: sample.hash,
        key: sampleRequestKey(wakeId, identity),
        request: neutralSampleAsk(item, owner, issue),
        authScope: "fixture-proxy",
        session,
        at: fixedAt,
      },
      {
        type: "opened",
        wakeId,
        identity,
        hash: sample.hash,
        ask: ref,
        session,
        openedAt,
        openedEventId,
      },
    ];
  }
  const answer: SampleAnswer = {
    ask,
    actor: { kind: "user", id: owner },
    user: owner,
    at: answeredAt,
    choice: "blue",
  };
  const input: SamplingAuditInput = {
    journal: [
      ...records,
      ...openedRows(selected[0]),
      ...openedRows(selected[1], coverAsk, 2),
      { type: "answer", ask, answer },
    ],
    owner,
    movedKinds: [
      { kind: "questions", at: "2020-01-01T21:00:00Z" },
      { kind: "approvals", at: "2020-01-01T21:00:00Z" },
    ],
  };
  const report = await auditSampling(JSON.parse(JSON.stringify(input)));
  expect(report).toMatchObject({ eligible: 4, selected: 3, answered: 1, unanswered: 2 });
  expect(report.draws.map(({ key, ask, answeredAt }) => [key, ask, answeredAt])).toEqual([
    ["fixture:c9:answered", ask, "2020-01-02T00:03:00Z"],
    ["fixture:c9:cover", coverAsk, null],
    ["fixture:c9:not-opened", null, null],
  ]);
  expect(report.postMove).toEqual({
    status: "pending",
    kinds: [
      { kind: "questions", answered: 1, status: "answered" },
      { kind: "approvals", answered: 0, status: "pending" },
    ],
  });
  const movedAfterSelection = await auditSampling({
    ...input,
    movedKinds: [{ kind: "questions", at: "2020-01-02T00:00:30Z" }],
  });
  expect(movedAfterSelection.postMove).toEqual({
    status: "pending",
    kinds: [{ kind: "questions", answered: 0, status: "pending" }],
  });
  await expect(
    auditSampling({ ...input, journal: [...records, ...openedRows(items[3])] })
  ).rejects.toThrow(/commitment/);
  await expect(
    auditSampling({
      ...input,
      journal: [...records, ...openedRows({ ...selected[0], revision: "later" })],
    })
  ).rejects.toThrow(/commitment/);
  await expect(
    auditSampling({
      ...input,
      journal: [...records, ...openedRows({ ...selected[0], source: "github" })],
    })
  ).rejects.toThrow(/commitment/);
  await expect(auditSampling({ ...input, journal: records.slice(0, 1) })).rejects.toThrow(
    /selection/
  );
  await expect(
    auditSampling({
      ...input,
      journal: [
        ...input.journal,
        {
          type: "answer",
          ask: coverAsk,
          answer: {
            ...answer,
            ask: coverAsk,
            actor: { ...answer.actor, act: { token_name: "fixture-cover" } },
          },
        },
      ],
    })
  ).rejects.toThrow("no single opened ask");
  const selection = records[1];
  if (selection.type !== "selection") throw new Error("Fixture selection missing");
  await expect(
    auditSampling({
      ...input,
      journal: [
        records[0],
        { ...selection, selected: [selection.selected[0], selection.selected[0]] },
      ],
    })
  ).rejects.toThrow(/duplicated/);
  const otherWake = recorder();
  await sampler.recordSampleWake(
    { wakeId: "fixture-other-wake", wokeAt, share: 0.2, items: [items[0]] },
    otherWake.persist,
    () => 0.9
  );
  await expect(
    auditSampling({
      ...input,
      journal: [
        ...records,
        ...otherWake.records,
        ...openedRows(selected[0]).map((record) =>
          record.type === "opened" ? { ...record, wakeId: "fixture-other-wake" } : record
        ),
        { type: "answer", ask, answer },
      ],
    })
  ).rejects.toThrow(/no matching stored commitment/);
});
