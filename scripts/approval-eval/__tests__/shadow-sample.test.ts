import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  neutralSampleAsk,
  sampleRequestKey,
} from "../../../skills/owner-proxy/scripts/lib/sample-commitment.ts";
import {
  readSampleJournal,
  recordSampleWake,
  runSampleWake,
  type SampleCandidate,
  type SampleJournalRecord,
  type SampleWakePorts,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import {
  readSampleJournalInput,
  withSampleJournalFile,
} from "../../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import { drawKey, identityOf } from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";
import { auditSampling } from "../sampling-audit";
import {
  chooseSamples,
  fixSample,
  type SampleAnswer,
  type SampleItem,
  scoreShadow,
} from "../shadow-sample";

const fixedAt = "2026-01-02T00:10:00Z";
const openedAt = "2026-01-02T00:11:00Z";
const answeredAt = "2026-01-02T00:12:00Z";
const wokeAt = "2026-03-01T10:00:00Z";
const owner = "owner@example.test";
const journalDirectory = temporaryDirectory("round-sample-journal-");
const item: SampleItem = {
  key: "dispatch://EXAMPLE-1/ask/item1",
  kind: "questions",
  revision: "edit-2",
  source: "dispatch",
  arrivedAt: "2026-01-01T23:00:00Z",
  sourceObservedAt: fixedAt,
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

async function skewedWakeJournal() {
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
      sourceObservedAt: wokeAt,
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
  return { journal, candidates };
}

test("a round reads the same evidence from the private JSON Lines journal and its array export", async () => {
  const { journal } = await skewedWakeJournal();
  const exported = join(journalDirectory, "journal.json");
  const native = join(journalDirectory, "journal.jsonl");
  const opening = journal.find((record) => record.type === "opening");
  const outcome = journal.find((record) => record.type === "opened");
  if (!opening || !outcome) throw new Error("Fixture did not open a sample");
  const nativeOutcome = {
    type: "native_outcome",
    key: opening.key,
    authScope: opening.authScope,
    issue: opening.request.issue,
    outcome: { status: "opened", id: outcome.ask.split("/").at(-1) },
  };
  const lines = [...journal, nativeOutcome].map((row) => JSON.stringify(row)).join("\n");
  await Promise.all([
    Bun.write(exported, JSON.stringify(journal)),
    Bun.write(native, `${lines}\n`),
  ]);
  expect(await readSampleJournalInput(exported)).toEqual(journal);
  expect(await readSampleJournalInput(native)).toEqual(journal);
  await Bun.write(native, lines);
  await expect(readSampleJournalInput(native)).rejects.toThrow("Incomplete sample journal record");
  await Bun.write(native, '{"type":"native_outcome","outcome":{"status":"landed"}}\n');
  await expect(readSampleJournalInput(native)).rejects.toThrow("invalid native ask receipt");
  await Bun.write(exported, "");
  await expect(readSampleJournalInput(exported)).rejects.toThrow("Empty sample journal export");
});

test.each(["unknown", "landed"] as const)(
  "a %s native outcome survives a restart without entering agreement",
  async (status) => {
    const { journal } = await skewedWakeJournal();
    const first = journal.find((row) => row.type === "opening");
    if (!first) throw new Error("Fixture did not record an opening");
    const path = join(journalDirectory, `${status}-restart.jsonl`);
    await withSampleJournalFile(path, (store) =>
      store.appendAll(journal.slice(0, journal.indexOf(first) + 1))
    );
    const native = {
      type: "native_outcome",
      key: first.key,
      authScope: first.authScope,
      issue: first.request.issue,
      outcome: { status },
    };
    await Bun.write(path, `${await Bun.file(path).text()}${JSON.stringify(native)}\n`);
    const expectedAudit = { selected: 3, answered: 0, unanswered: 2, unknown: 1 };
    const interrupted = await readSampleJournalInput(path);
    expect(await auditSampling({ journal: interrupted, owner, movedKinds: [] })).toMatchObject(
      expectedAudit
    );
    expect(await Bun.file(path).text()).not.toContain('"type":"unknown"');

    await withSampleJournalFile(path, async (store) => {
      const unknown = {
        draws: new Set([drawKey(first.wakeId, first.identity)]),
        pendingReports: [{ request: first, unconfirmed: false }],
      };
      expect(await store.recoverUnknownRequests()).toEqual(unknown);
      expect(await store.recoverUnknownRequests()).toEqual(unknown);
      expect(await store.nativeOutcome(first.key, first.authScope, first.request.issue)).toEqual({
        status: "unknown",
      });
    });
    const recovered = await readSampleJournalInput(path);
    expect(recovered.filter(({ type }) => type === "unknown")).toEqual([
      {
        type: "unknown",
        key: first.key,
        wakeId: first.wakeId,
        identity: first.identity,
        attempt: 1,
      },
    ]);
    const agree = async () => {
      throw new Error("Agreement needs an attributable ask and owner answer");
    };
    expect(await scoreShadow(recovered, "questions", owner, agree)).toMatchObject({
      sampled: 0,
      answered: 0,
      agreement: null,
    });
    expect(await auditSampling({ journal: recovered, owner, movedKinds: [] })).toMatchObject(
      expectedAudit
    );
  }
);

test("F2 audits the production journal with the worker clock ahead of Dispatch", async () => {
  const { journal, candidates } = await skewedWakeJournal();
  const input = { journal, owner, movedKinds: [] };
  const report = await auditSampling(input);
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

test("F2 refuses a projected audit even when the timestamps appear in order", async () => {
  const { journal } = await skewedWakeJournal();
  const { records, opened, answers } = readSampleJournal(journal);
  const projection = {
    records,
    opened: opened.map(({ wakeId, sample }, index) => ({
      wakeId,
      sample: { ...sample, openedAt: at(2 + 3 * index) },
    })),
    answers,
    owner,
    movedKinds: [],
  };
  await expect(auditSampling(JSON.parse(JSON.stringify(projection)))).rejects.toThrow(
    "sample journal"
  );
});

test("F2 refuses an answer row recorded before its open receipt", async () => {
  const { journal } = await skewedWakeJournal();
  const first = journal.find((row) => row.type === "answer");
  if (!first) throw new Error("sample answer missing");
  const reordered = [first, ...journal.filter((row) => row !== first)];
  await expect(auditSampling({ journal: reordered, owner, movedKinds: [] })).rejects.toThrow(
    "no single opened ask"
  );
});

test.each([
  ["selection", "population"],
  ["fixed", "selection"],
] as const)("F2 refuses a %s row before its %s", async (type, prerequisite) => {
  const { journal } = await skewedWakeJournal();
  const index = journal.findIndex((record) => record.type === type);
  const earlier = journal.findIndex((record) => record.type === prerequisite);
  expect(earlier).toBeGreaterThanOrEqual(0);
  expect(index).toBeGreaterThan(earlier);
  const [record] = journal.splice(index, 1);
  if (!record) throw new Error(`No recorded ${type}`);
  journal.splice(earlier, 0, record);
  await expect(auditSampling({ journal, owner, movedKinds: [] })).rejects.toThrow();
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

test("shadow reporting uses only direct, later owner answers and lists unanswered samples", async () => {
  const names = ["one", "two", "three", "four", "five", "six"];
  const journal: SampleJournalRecord[] = [];
  const wakeId = "score-wake";
  const session = "score-session";
  const issue = "EXAMPLE-1";
  const selected = await recordSampleWake(
    {
      wakeId,
      wokeAt: fixedAt,
      share: 1,
      items: names.map((key) => ({
        ...item,
        key,
        mode: "shadow",
        verdict: { ...item.verdict, category: "act" },
        verdictEntry: `verdict-${key}`,
      })),
    },
    async (record) => {
      journal.push(record);
    }
  );
  const asks = selected.map((sampleItem, index) => {
    const sample = fixSample(sampleItem, fixedAt);
    const identity = identityOf(sampleItem);
    const openedEventId = index + 1;
    const id = String(openedEventId).padStart(12, "0");
    const ask = `dispatch://${issue}/ask/843b4aec-2804-42a5-9459-${id}`;
    journal.push(
      { type: "fixed", wakeId, sample },
      {
        type: "opening",
        wakeId,
        identity,
        attempt: 1,
        hash: sample.hash,
        key: sampleRequestKey(wakeId, identity),
        request: neutralSampleAsk(sampleItem, owner, issue),
        authScope: "fixture-proxy",
        session,
        at: fixedAt,
      },
      { type: "opened", wakeId, identity, hash: sample.hash, ask, session, openedAt, openedEventId }
    );
    return ask;
  });
  const agreements = [answer(asks[0], "keep"), answer(asks[1], "remove")].map(
    (answer): SampleJournalRecord => ({ type: "answer", ask: answer.ask, answer })
  );
  const badAnswers = [
    {
      ...answer(asks[2], "keep"),
      actor: { kind: "user", id: owner, act: { token_name: "cover" } },
    },
    { ...answer(asks[3], "keep"), at: "2026-01-02T00:00:00Z" },
    answer(asks[4], "keep", { kind: "user", id: "cover@example.test" }),
    { ...answer(asks[5], "keep"), user: "cover@example.test" },
  ];
  const agrees = async (sample: { item: SampleItem }, response: SampleAnswer) =>
    sample.item.verdict.choice === response.choice;
  for (const answer of badAnswers) {
    const rows: SampleJournalRecord[] = [...journal, { type: "answer", ask: answer.ask, answer }];
    await expect(scoreShadow(rows, "questions", owner, agrees)).rejects.toThrow(
      "no single opened ask"
    );
  }
  const report = await scoreShadow([...journal, ...agreements], "questions", owner, agrees);
  expect(report).toMatchObject({
    sampled: 6,
    answered: 2,
    matched: 1,
    agreement: 0.5,
    unanswered: 4,
  });
  expect(report.unansweredAsks).toEqual(asks.slice(2));
  expect(report.answeredCases.map((row) => [row.item, row.answeredAt])).toEqual([
    ["one", answeredAt],
    ["two", answeredAt],
  ]);
  expect(report.interval?.lower).toBeCloseTo(1 - Math.sqrt(0.95), 9);
  expect(report.interval?.upper).toBeCloseTo(Math.sqrt(0.95), 9);
  const silent = await scoreShadow(journal, "questions", owner, agrees);
  expect([silent.answered, silent.unanswered, silent.interval]).toEqual([0, 6, null]);
  const otherOwner = await scoreShadow([...journal, ...agreements], "questions", "other", agrees);
  expect([otherOwner.answered, otherOwner.unanswered]).toEqual([0, 6]);
  const first = journal.find((record) => record.type === "fixed")?.sample;
  if (!first) throw new Error("sample missing");
  const tampers = [
    { ...first, item: { ...first.item, revision: "edit-3" } },
    { ...first, item: { ...first.item, verdict: { ...first.item.verdict, text: "Edited." } } },
    { ...first, fixedAt: "2026-01-02T00:09:00Z" },
    { ...first, item: { ...first.item, key: "dispatch://EXAMPLE-1/ask/other" } },
    { ...first, item: { ...first.item, verdict: { ...first.item.verdict, choice: "Remove" } } },
  ];
  for (const tampered of tampers) {
    const changed = journal.map((record) =>
      record.type === "fixed" && record.sample === first ? { ...record, sample: tampered } : record
    );
    await expect(scoreShadow(changed, "questions", owner, agrees)).rejects.toThrow(/commitment/);
  }
});
