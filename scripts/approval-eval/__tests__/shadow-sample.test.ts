import { expect, test } from "bun:test";
import {
  readSampleJournal,
  runSampleWake,
  type SampleCandidate,
  type SampleJournalRecord,
  type SampleWakePorts,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { auditSampling } from "../sampling-audit";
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
const wokeAt = "2026-03-01T10:00:00Z";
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

function at(seconds: number) {
  return new Date(Date.parse(wokeAt) + seconds * 1000).toISOString();
}

test("the production sample journal is the audit's input, in fixed, opened, answered order", async () => {
  const session = "6f1c4d2e-0000-4000-8000-000000000001";
  const journal: SampleJournalRecord[] = [];
  const asks = new Map<string, Record<string, unknown>>();
  const threads: unknown[][] = [];
  let clock = Date.parse(wokeAt);
  const tick = () => {
    clock += 1000;
    return new Date(clock).toISOString();
  };
  const candidates = ["a", "b", "c", "d"].map(
    (name, index): SampleCandidate => ({
      key: `dispatch://EXAMPLE/ask/${name}`,
      kind: index % 2 ? "approvals" : "questions",
      revision: '"edit-1"',
      source: "dispatch",
      arrivedAt: "2026-03-01T09:30:00Z",
      question: `Which cache policy should ${name} use?`,
      options: ["Keep", "Remove"],
      mode: "shadow",
      verdict: { category: "act", choice: "Keep", text: `Private verdict for ${name}.` },
      verdictEntry: `01JN00000000000000000000${index}A`,
    })
  );
  const draws = [0.01, 0.01, 0.01, 0.9];
  const ports: SampleWakePorts = {
    journal: {
      read: async () => structuredClone(journal),
      append: async (record) => {
        journal.push(structuredClone(record));
      },
    },
    dispatch: {
      open: async (ask) => {
        const id = `843b4aec-2804-42a5-9459-${String(asks.size + 1).padStart(12, "0")}`;
        const answers: unknown[] = [];
        threads.push(answers);
        asks.set(id, {
          ...ask,
          options: ask.options.map(({ label }) => ({ label })),
          id,
          ref: `dispatch://${ask.issue}/ask/${id}`,
          issue_key: ask.issue,
          author: { kind: "session", id: session },
          created_at: new Date(Date.parse(tick()) - 2050).toISOString(),
          edited_at: null,
          opened_event_id: asks.size + 1,
          state: "open",
          answer: null,
          thread: { answers },
        });
        return { status: "opened", id };
      },
      read: async (id) => structuredClone(asks.get(id)),
    },
    now: tick,
    random: () => draws.shift() ?? 0.99,
  };
  const wake = {
    wokeAt,
    share: 0.1,
    owner,
    issue: "EXAMPLE-7",
    authScope: "proxy-login@example.test",
    session,
  };
  await runSampleWake({ ...wake, wakeId: "wake-1", candidates }, ports);
  const rows = [...asks.values()];
  for (const [index, choice] of ["Keep", "Remove"].entries()) {
    const row = rows[index];
    if (!row) throw new Error("sample ask missing");
    const entry = { user: owner, act: null, selected: [choice], text: null, at: tick() };
    threads[index]?.push(entry);
    Object.assign(row, { answer: entry, state: "answered" });
  }
  await runSampleWake({ ...wake, wakeId: "wake-2", candidates: [] }, ports);
  const input = { ...readSampleJournal(journal), owner, movedKinds: [] };
  const report = await auditSampling({ ...input, journal });
  await expect(auditSampling(input)).rejects.toThrow("commitment");
  const reordered = [...journal];
  [reordered[2], reordered[3]] = [reordered[3], reordered[2]];
  await expect(auditSampling({ ...input, journal: reordered })).rejects.toThrow("commitment");
  expect(report).toMatchObject({ eligible: 4, selected: 3, answered: 2, unanswered: 1 });
  const [a, b, c] = candidates;
  if (!a || !b || !c) throw new Error("candidates missing");
  const fixedHash = new Map(
    journal.flatMap((record) =>
      record.type === "fixed" ? [[record.sample.item.key, record.sample.hash] as const] : []
    )
  );
  const openedHash = new Map(
    journal.flatMap((record) =>
      record.type === "opened" ? [[record.identity.key, record.hash] as const] : []
    )
  );
  expect([...fixedHash.keys()]).toEqual([a.key, b.key, c.key]);
  expect([...fixedHash.values()].every((hash) => /^[0-9a-f]{64}$/.test(hash))).toBe(true);
  expect(new Set(fixedHash.values()).size).toBe(3);
  expect([...openedHash]).toEqual([...fixedHash]);
  expect(
    report.draws.map((draw) => [
      draw.key,
      draw.fixedAt,
      draw.openedAt,
      draw.answeredAt,
      draw.hash,
      draw.agreed,
    ])
  ).toEqual([
    [a.key, at(1), at(0.95), at(10), fixedHash.get(a.key) ?? "missing", true],
    [b.key, at(4), at(3.95), at(11), fixedHash.get(b.key) ?? "missing", false],
    [c.key, at(7), at(6.95), null, fixedHash.get(c.key) ?? "missing", null],
  ]);
});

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
  const names = ["one", "two", "three", "four", "five", "six"];
  const samples = await Promise.all(
    names.map(async (name) => {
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
    answer("ask-five", "keep", { kind: "user", id: "cover@example.test" }),
    { ...answer("ask-six", "keep"), user: "cover@example.test" },
  ];
  const agrees = async (sample: { item: SampleItem }, response: SampleAnswer) =>
    sample.item.verdict.choice === response.choice;
  const report = await scoreShadow(samples, answers, "questions", owner, agrees);
  expect(report).toMatchObject({
    sampled: 6,
    answered: 2,
    matched: 1,
    agreement: 0.5,
    unanswered: 4,
  });
  expect(report.unansweredAsks).toEqual(["ask-three", "ask-four", "ask-five", "ask-six"]);
  expect(report.answeredCases.map((row) => [row.item, row.answeredAt])).toEqual([
    ["one", answeredAt],
    ["two", answeredAt],
  ]);
  expect(report.interval?.lower).toBeCloseTo(1 - Math.sqrt(0.95), 9);
  expect(report.interval?.upper).toBeCloseTo(Math.sqrt(0.95), 9);
  const silent = await scoreShadow(samples, [], "questions", owner, agrees);
  expect([silent.answered, silent.unanswered, silent.interval]).toEqual([0, 6, null]);
  const [first] = samples;
  if (!first) throw new Error("sample missing");
  const tampers = [
    { ...first, item: { ...first.item, revision: "edit-3" } },
    { ...first, item: { ...first.item, verdict: { ...first.item.verdict, text: "Edited." } } },
    { ...first, fixedAt: "2026-01-02T00:09:00Z" },
    { ...first, item: { ...first.item, key: "dispatch://EXAMPLE-1/ask/other" } },
    { ...first, item: { ...first.item, verdict: { ...first.item.verdict, choice: "Remove" } } },
  ];
  for (const tampered of tampers) {
    await expect(
      scoreShadow([tampered], answers, "questions", owner, async () => true)
    ).rejects.toThrow(/commitment/);
  }
});
