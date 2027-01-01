import { expect, test } from "bun:test";
import {
  type FixedSample,
  fixSample,
  type NeutralSampleAsk,
  readSampleJournal,
  runSampleWake,
  type SampleBlocked,
  type SampleCandidate,
  type SampleJournalRecord,
  type SamplePolicy,
  type SampleRequest,
  type SampleWakePorts,
  sampleDecision,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { samplingPopulation } from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";

type Row = Record<string, unknown>;

const owner = "owner@example.test";
const session = "6f1c4d2e-0000-4000-8000-000000000001";
const restarted = "6f1c4d2e-0000-4000-8000-000000000002";
const issue = "EXAMPLE-7";
const wokeAt = "2026-03-01T10:00:00Z";
const day = 24 * 60 * 60 * 1000;
const scope = "proxy-login@example.test";
const decide: SamplePolicy = { mode: "decide", share: 0.1 };

function candidate(name: string, fields: Partial<SampleCandidate> = {}): SampleCandidate {
  return {
    key: `dispatch://EXAMPLE/ask/${name}`,
    kind: "questions",
    project: "EXAMPLE",
    revision: '"edit-1"',
    source: "dispatch",
    arrivedAt: "2026-03-01T09:30:00Z",
    sourceObservedAt: "2026-03-01T10:00:00Z",
    question: `Which cache policy should ${name} use?`,
    options: ["Keep", "Remove"],
    mode: "decide",
    verdict: { category: "act", choice: "Keep", text: `Private verdict for ${name}.` },
    verdictEntry: `01JN0000000000000000000${name.length}AA`,
    ...fields,
  };
}

function id({ key, kind, revision }: SampleCandidate) {
  return { key, kind, revision };
}

function askId(index: number) {
  return `843b4aec-2804-42a5-9459-${String(index).padStart(12, "0")}`;
}

function askRef(index: number | string) {
  return `dispatch://${issue}/ask/${typeof index === "number" ? askId(index) : index}`;
}

function world(draws: number[] = []) {
  const journal: SampleJournalRecord[] = [];
  const asks = new Map<string, Row>();
  const posts: { ask: NeutralSampleAsk; key: string }[] = [];
  const keys = new Map<string, { id: string; body: string }>();
  const reads: string[] = [];
  const slots: string[] = [];
  const state = { session, committed: false, budget: true };
  let clock = Date.parse(wokeAt);
  const tick = () => {
    clock += 1000;
    return new Date(clock).toISOString();
  };
  const create = (ask: NeutralSampleAsk) => {
    const id = askId(asks.size + 1);
    asks.set(id, {
      id,
      ref: `dispatch://${ask.issue}/ask/${id}`,
      issue_key: ask.issue,
      kind: ask.kind,
      question: ask.question,
      options: ask.options.map(({ label }) => ({ label })),
      multiple: ask.multiple,
      asked_of: ask.asked_of,
      author: { kind: "session", id: state.session },
      created_at: tick(),
      edited_at: null,
      opened_event_id: 40 + asks.size,
      state: "open",
      answer: null,
      thread: { answers: [] },
    });
    return id;
  };
  const ports: SampleWakePorts = {
    journal: {
      read: async () => structuredClone(journal),
      append: async (record) => {
        journal.push(structuredClone(record));
      },
    },
    dispatch: {
      open: async (ask, key) => {
        posts.push({ ask: structuredClone(ask), key });
        if (!state.budget) return { status: "refused", reason: "post budget spent" };
        slots.push(key);
        const body = JSON.stringify(ask);
        const kept = keys.get(key);
        if (kept) {
          if (kept.body !== body) throw new Error("422 KEY_REUSED");
          return state.committed ? { status: "unknown" } : { status: "opened", id: kept.id };
        }
        const id = create(ask);
        keys.set(key, { id, body });
        return state.committed ? { status: "unknown" } : { status: "opened", id };
      },
      read: async (id) => {
        reads.push(id);
        return structuredClone(asks.get(id));
      },
    },
    now: tick,
    random: () => draws.shift() ?? 0.99,
  };
  const advance = (ms: number) => {
    clock += ms;
  };
  return { journal, asks, posts, reads, slots, state, ports, tick, advance, create };
}

function losing(ports: SampleWakePorts, save?: (key: string, id: string) => void): SampleWakePorts {
  return {
    ...ports,
    dispatch: {
      ...ports.dispatch,
      open: async (ask, key) => {
        const result = await ports.dispatch.open(ask, key);
        if (result.status === "opened") save?.(key, result.id);
        throw new Error("response lost");
      },
    },
  };
}

function interruptedAfterSave(ports: SampleWakePorts) {
  const saved = new Map<string, string>();
  ports.journal.nativeOutcome = async (key, authScope) => {
    expect(authScope).toBe(scope);
    const id = saved.get(key);
    return id ? { status: "opened", id } : undefined;
  };
  return losing(ports, (key, id) => saved.set(key, id));
}

function answer(row: Row | undefined, fields: Row) {
  if (!row) throw new Error("sample ask missing");
  const entry = { act: null, selected: [], text: null, ...fields };
  const thread = row.thread;
  if (!thread || typeof thread !== "object" || !("answers" in thread)) throw new Error("no thread");
  if (!Array.isArray(thread.answers)) throw new Error("no thread answers");
  thread.answers.push(entry);
  row.answer = entry;
  row.state = "answered";
}

function reply(rows: readonly SampleJournalRecord[], user: string, when: string) {
  const opened = rows.find((record) => record.type === "opened");
  if (opened?.type !== "opened") throw new Error("opened receipt missing");
  const { ask } = opened;
  const answer = { ask, actor: { kind: "user", id: user }, user, at: when, choice: "Keep" };
  return { type: "answer", ask, answer } satisfies SampleJournalRecord;
}

function wake(wakeId: string, candidates: SampleCandidate[], asker = session, share = 0.1) {
  return { wakeId, wokeAt, share, owner, issue, authScope: scope, session: asker, candidates };
}

function at(seconds: number) {
  return new Date(Date.parse(wokeAt) + seconds * 1000).toISOString();
}

function types(journal: readonly SampleJournalRecord[]) {
  return journal.map((record) => record.type);
}

function outcome(run: Promise<unknown>) {
  return run.then(
    () => "accepted",
    (error: unknown) => String(error)
  );
}

function thrown(run: () => unknown) {
  try {
    run();
    return "accepted";
  } catch (error) {
    return String(error);
  }
}

test("C9 red: the sample wake records its whole eligible population before the first draw", async () => {
  const items = [candidate("one"), candidate("two", { source: "github", kind: "deployments" })];
  const { journal, ports } = world();
  const seen: string[][] = [];
  await runSampleWake(wake("wake-1", items), {
    ...ports,
    random: () => {
      seen.push(types(journal));
      return 0.99;
    },
  });
  expect(seen).toEqual([["population"], ["population"]]);
  const population = journal[0];
  if (population?.type !== "population") throw new Error("population missing");
  expect(population.eligible.map(({ key }) => key)).toEqual(items.map(({ key }) => key));
  expect(JSON.stringify(population)).not.toContain("Private verdict");
  expect(journal[1]).toEqual({ type: "selection", wakeId: "wake-1", selected: [] });
});

test("a drawn verdict is stored and read back before its ask opens; changed text or time is refused", async () => {
  const item = candidate("drawn");
  const { journal, asks, ports } = world([0.05]);
  let atOpen: SampleJournalRecord[] = [];
  await runSampleWake(wake("wake-1", [item]), {
    ...ports,
    dispatch: {
      ...ports.dispatch,
      open: async (ask, key) => {
        atOpen = structuredClone(journal);
        return ports.dispatch.open(ask, key);
      },
    },
  });
  expect(types(atOpen)).toEqual(["population", "selection", "fixed", "opening"]);
  const [, , fixed, opening] = atOpen;
  if (fixed?.type !== "fixed" || opening?.type !== "opening") throw new Error("records missing");
  expect(fixed.sample.item).toMatchObject({
    verdict: { category: "act", choice: "Keep", text: "Private verdict for drawn." },
    verdictEntry: item.verdictEntry,
    samplingWakeId: "wake-1",
  });
  expect(fixed.sample.fixedAt).toBe(at(1));
  expect(fixed.sample.hash).toMatch(/^[0-9a-f]{64}$/);
  expect(journal[2]).toEqual(fixed);
  const opened = journal[4];
  if (opened?.type !== "opened") throw new Error("opened receipt missing");
  expect([opening.hash, opened.hash, opened.session, opening.at, opened.openedAt]).toEqual([
    fixed.sample.hash,
    fixed.sample.hash,
    session,
    at(2),
    at(3),
  ]);
  expect(asks.get(askId(1))?.created_at).toBe(at(3));

  const tampers: [string, (sample: FixedSample) => void][] = [
    [
      "verdict text",
      (sample) => {
        sample.item.verdict.text = "Edited verdict.";
      },
    ],
    [
      "verdict choice",
      (sample) => {
        sample.item.verdict.choice = "Remove";
      },
    ],
    [
      "commitment time",
      (sample) => {
        sample.fixedAt = new Date(Date.parse(sample.fixedAt) - 500).toISOString();
      },
    ],
    [
      "item revision",
      (sample) => {
        sample.item.revision = '"edit-2"';
      },
    ],
    [
      "item key",
      (sample) => {
        sample.item.key = "dispatch://EXAMPLE/ask/other";
      },
    ],
  ];
  for (const [label, change] of tampers) {
    const t = world([0.05]);
    const run = runSampleWake(wake("wake-1", [item]), {
      ...t.ports,
      journal: {
        ...t.ports.journal,
        read: async () =>
          (await t.ports.journal.read()).map((record) => {
            if (record.type === "fixed") change(record.sample);
            return record;
          }),
      },
    });
    expect([label, await outcome(run), t.posts.length]).toEqual([
      label,
      expect.stringContaining("commitment"),
      0,
    ]);
  }
});

test("a failed private commitment append sends no Dispatch request", async () => {
  const { journal, posts, ports } = world([0.01]);
  await expect(
    runSampleWake(wake("wake-1", [candidate("drawn")]), {
      ...ports,
      journal: {
        ...ports.journal,
        append: async (record) => {
          if (record.type === "fixed") throw new Error("disk full");
          await ports.journal.append(record);
        },
      },
    })
  ).rejects.toThrow("disk full");
  expect(types(journal)).toEqual(["population", "selection"]);
  expect(posts).toEqual([]);
});

test("the Dispatch ask carries the item's question and option labels alone", async () => {
  const item = candidate("neutral", { multiple: true });
  const { posts, ports, journal } = world([0.01]);
  await runSampleWake(wake("wake-1", [item]), ports);
  expect(posts.map(({ ask }) => ask)).toEqual([
    {
      issue,
      kind: "question",
      asked_of: owner,
      question: item.question,
      options: [{ label: "Keep" }, { label: "Remove" }],
      multiple: true,
    },
  ]);
  const fixed = journal.find((record) => record.type === "fixed");
  if (fixed?.type !== "fixed") throw new Error("commitment missing");
  const opening = journal.find((record) => record.type === "opening");
  if (opening?.type !== "opening") throw new Error("request record missing");
  expect([opening.request, opening.key]).toEqual([posts[0]?.ask, posts[0]?.key]);
  expect(opening.key).toMatch(/^[A-Za-z0-9._:-]{1,128}$/);
  const sent = JSON.stringify(posts);
  for (const secret of ["Private verdict", fixed.sample.hash, "wake-1", item.key]) {
    expect(sent).not.toContain(secret);
  }
});

test("an invalid or contradictory journal is refused before any write and before the decide gate", async () => {
  const a = candidate("a");
  const b = candidate("b");
  const base = world([0.01, 0.99]);
  await runSampleWake(wake("wake-1", [a, b]), base.ports);
  expect(types(base.journal)).toEqual(["population", "selection", "fixed", "opening", "opened"]);
  const policy = { mode: "decide", share: 0.1 } as const;
  expect(sampleDecision(base.journal, id(b), policy)).toBe("unselected");
  const sent = base.journal[3];
  const opened = base.journal[4];
  if (sent?.type !== "opening" || opened?.type !== "opened") throw new Error("records missing");
  const { wakeId, identity, key } = sent;
  const refusal: SampleJournalRecord = {
    type: "refused",
    wakeId,
    identity,
    key,
    attempt: 1,
    reason: "spent",
  };
  const second = (fields: Partial<SampleRequest> = {}): SampleRequest => ({
    ...structuredClone(sent),
    attempt: 2,
    at: at(5),
    ...fields,
  });
  const row = (name: string, age: "under_1h" | "24h_or_more" = "under_1h") => ({
    ...id(candidate(name)),
    project: "EXAMPLE",
    mode: "decide" as const,
    source: "dispatch" as const,
    arrivedAt: "2026-03-01T09:30:00Z",
    sourceObservedAt: "2026-03-01T10:00:00Z",
    age,
    verdict: "act" as const,
  });
  const edits: [string, (rows: SampleJournalRecord[]) => void][] = [
    [
      "share 1 with an empty selection",
      ([population, selection]) => {
        if (population?.type === "population") population.share = 1;
        if (selection?.type === "selection") selection.selected = [];
      },
    ],
    [
      "share 1 that leaves an eligible item out",
      ([population]) => {
        if (population?.type === "population") population.share = 1;
      },
    ],
    ["two selections for one wake", (rows) => rows.push(structuredClone(rows[1] ?? rows[0]))],
    [
      "a second population for one wake",
      (rows) =>
        rows.push({
          type: "population",
          wakeId: "wake-1",
          wokeAt,
          share: 0.1,
          eligible: [row("c")],
        }),
    ],
    [
      "a selection of an ineligible item",
      ([, selection]) => {
        if (selection?.type === "selection") selection.selected = [id(a), id(candidate("z"))];
      },
    ],
    [
      "a selected item listed twice",
      ([, selection]) => {
        if (selection?.type === "selection") selection.selected = [id(a), id(a)];
      },
    ],
    [
      "one item drawn twice under one policy",
      (rows) =>
        rows.push(
          { type: "population", wakeId: "wake-0", wokeAt, share: 0.1, eligible: [row("b")] },
          { type: "selection", wakeId: "wake-0", selected: [] }
        ),
    ],
    [
      "one item selected in two wakes",
      (rows) =>
        rows.push(
          { type: "population", wakeId: "wake-0", wokeAt, share: 1, eligible: [row("a")] },
          { type: "selection", wakeId: "wake-0", selected: [id(a)] }
        ),
    ],
    [
      "an undrawn population with invalid strata",
      (rows) =>
        rows.push({
          type: "population",
          wakeId: "wake-0",
          wokeAt,
          share: 0.1,
          eligible: [row("c", "24h_or_more")],
        }),
    ],
    [
      "a commitment without its verdict entry",
      ([, , fixed]) => {
        if (fixed?.type !== "fixed") return;
        fixed.sample.item.verdictEntry = undefined;
        fixed.sample.hash = fixSample(fixed.sample.item, fixed.sample.fixedAt).hash;
      },
    ],
    [
      "a commitment with changed verdict text",
      ([, , fixed]) => {
        if (fixed?.type === "fixed") fixed.sample.item.verdict.text = "Edited verdict.";
      },
    ],
    [
      "a commitment whose mode left its population",
      ([, , fixed]) => {
        if (fixed?.type !== "fixed") return;
        fixed.sample.item.mode = "shadow";
        fixed.sample.hash = fixSample(fixed.sample.item, fixed.sample.fixedAt).hash;
      },
    ],
    [
      "a commitment for a revision its wake did not select",
      ([, , fixed]) => {
        if (fixed?.type !== "fixed") return;
        fixed.sample.item.revision = '"edit-2"';
        fixed.sample.hash = fixSample(fixed.sample.item, fixed.sample.fixedAt).hash;
      },
    ],
    [
      "a retried request with another recipient",
      (rows) => rows.push(second({ request: { ...sent.request, asked_of: "cover@example.test" } })),
    ],
    [
      "a retried request under another auth scope",
      (rows) => rows.push(second({ authScope: "other-login@example.test" })),
    ],
    [
      "an opened receipt for another revision",
      ([, , , , opened]) => {
        if (opened?.type === "opened") opened.identity.revision = '"edit-2"';
      },
    ],
    [
      "an opened receipt with an unreadable opening time",
      ([, , , , opened]) => {
        if (opened?.type === "opened") opened.openedAt = "not-a-date";
      },
    ],
    [
      "an opened receipt recorded before its only attempt",
      (rows) => rows.splice(3, 2, opened, sent),
    ],
    [
      "an answer from someone other than the stored owner",
      (rows) => rows.push(reply(rows, "cover@example.test", at(3600))),
    ],
    ["an answer dated before its ask opened", (rows) => rows.push(reply(rows, owner, wokeAt))],
    [
      "two answers to one ask",
      (rows) => rows.push(reply(rows, owner, at(3600)), reply(rows, owner, at(3601))),
    ],
    [
      "an answered ask that is also voided",
      (rows) =>
        rows.push(reply(rows, owner, at(3600)), {
          type: "voided",
          ask: askRef(1),
          reason: "edited",
        }),
    ],
    ["a refusal with no recorded attempt", (rows) => rows.push({ ...refusal, attempt: 9 })],
    [
      "a landed write from an attempt the budget refused",
      (rows) => rows.splice(4, 1, refusal, { type: "landed", wakeId, identity, key, attempt: 1 }),
    ],
    [
      "a landed write followed by another attempt",
      (rows) => rows.splice(4, 1, second(), { type: "landed", wakeId, identity, key, attempt: 1 }),
    ],
    [
      "an opened receipt from the session of a refused attempt",
      (rows) => rows.splice(4, 0, refusal, second({ session: restarted })),
    ],
    [
      "a receipt recorded before its writer's only sent attempt",
      (rows) =>
        rows.splice(
          4,
          1,
          refusal,
          { ...opened, session: restarted },
          second({ session: restarted })
        ),
    ],
    [
      "a receipt recorded between its writer's refused and sent attempts",
      (rows) => rows.splice(4, 1, refusal, opened, second()),
    ],
    ["two attempts with one number", (rows) => rows.push(second({ attempt: 1 }))],
    ["an attempt number with a gap", (rows) => rows.push(second({ attempt: 3 }))],
    [
      "an unknown record",
      (rows) => rows.push(JSON.parse('{"type":"drawn"}') as SampleJournalRecord),
    ],
  ];
  for (const [label, edit] of edits) {
    const w = world([0.01]);
    w.journal.push(...structuredClone(base.journal));
    edit(w.journal);
    const before = structuredClone(w.journal);
    const run = await outcome(runSampleWake(wake("wake-2", [candidate("fresh")]), w.ports));
    expect([
      label,
      run.startsWith("accepted"),
      w.journal,
      w.posts.length,
      thrown(() => sampleDecision(w.journal, id(b), policy)),
    ]).toEqual([label, false, before, 0, expect.stringContaining("Error")]);
  }
  const control = [...base.journal, reply(base.journal, owner, at(3600))];
  expect(readSampleJournal(control).answers.map(({ user, at: when }) => [user, when])).toEqual([
    [owner, at(3600)],
  ]);
  const held = [...base.journal.slice(0, 4), refusal];
  const later = { ...opened, openedAt: at(6) };
  const read = (rows: SampleJournalRecord[]) => {
    const { refusals, unknown, opened } = readSampleJournal(rows);
    return [refusals.size, unknown.size, opened.map(({ session }) => session)];
  };
  expect([
    read(held),
    read([...base.journal, second()]),
    read([...held, second({ session: restarted }), { ...later, session: restarted }]),
    read([...held, second(), later]),
    read([...held, second(), opened]),
    read([
      ...held,
      second({ session: restarted }),
      { type: "landed", wakeId, identity, key, attempt: 2 },
    ]),
  ]).toEqual([
    [1, 0, []],
    [0, 0, [session]],
    [1, 0, [restarted]],
    [1, 0, [session]],
    [1, 0, [session]],
    [1, 1, []],
  ]);
  const other = [
    ...base.journal,
    { type: "population", wakeId: "wake-0", wokeAt, share: 0.5, eligible: [row("b")] },
    { type: "selection", wakeId: "wake-0", selected: [] },
  ] satisfies SampleJournalRecord[];
  expect(
    [
      policy,
      { mode: "decide", share: 0.5 },
      { mode: "decide", share: 0.2 },
      { mode: "shadow", share: 0.1 },
    ].map((rule) => sampleDecision(other, id(b), rule as SamplePolicy))
  ).toEqual(["unselected", "unselected", "undrawn", "undrawn"]);
});

test("a retried wake ID that brings a new item is refused before any write; a new wake ID draws it", async () => {
  const a = candidate("a");
  const b = candidate("b");
  const w = world([0.99, 0.01]);
  await runSampleWake(wake("wake-1", [a]), w.ports);
  const before = structuredClone(w.journal);
  await runSampleWake(wake("wake-1", [a]), w.ports);
  expect(w.journal).toEqual(before);
  const retried = await outcome(runSampleWake(wake("wake-1", [a, b]), w.ports));
  expect([retried, w.journal, w.posts.length, sampleDecision(w.journal, id(b), decide)]).toEqual([
    expect.stringContaining("wake-1"),
    before,
    0,
    "undrawn",
  ]);
  const control = await runSampleWake(wake("wake-2", [a, b]), w.ports);
  expect([
    control.selected,
    w.posts.length,
    sampleDecision(w.journal, id(a), decide),
    sampleDecision(w.journal, id(b), decide),
  ]).toEqual([[id(b)], 1, "unselected", "selected"]);
});

test("the first request's body, recipient and issue govern receipt and answer capture", async () => {
  const moved = { issue: "EXAMPLE-8", owner: "next-owner@example.test" };
  const w = world([0.01]);
  await runSampleWake(wake("wake-1", [candidate("c")]), w.ports);
  answer(w.asks.get(askId(1)), { user: moved.owner, selected: ["Keep"], at: w.tick() });
  answer(w.asks.get(askId(1)), { user: owner, selected: ["Remove"], at: w.tick() });
  const captured = await runSampleWake({ ...wake("wake-2", []), ...moved }, w.ports);
  expect(captured.answers.map(({ choice, user }) => [choice, user])).toEqual([["Remove", owner]]);

  const r = world([0.01]);
  await expect(
    runSampleWake(wake("wake-1", [candidate("r")]), interruptedAfterSave(r.ports))
  ).rejects.toThrow("response lost");
  const recovery = await runSampleWake({ ...wake("wake-2", []), ...moved }, r.ports);
  expect([r.asks.size, r.posts.length, recovery.opened.map(({ ask }) => ask)]).toEqual([
    1,
    1,
    [askRef(1)],
  ]);
});

test("a source ask changed after it opened is voided once, and a moved ask counts only the owner's own answer", async () => {
  const w = world([0.01]);
  await runSampleWake(wake("wake-1", [candidate("v")]), w.ports);
  const row = w.asks.get(askId(1)) ?? {};
  row.edited_at = w.tick();
  answer(row, { user: owner, selected: ["Keep"], at: w.tick() });
  const voided = await runSampleWake(wake("wake-2", []), w.ports);
  const reads = w.reads.length;
  const later = await runSampleWake(wake("wake-3", []), w.ports);
  expect([voided.voided, voided.answers, types(w.journal).slice(-1)]).toEqual([
    [askRef(1)],
    [],
    ["voided"],
  ]);
  expect([later.voided, w.reads.length - reads]).toEqual([[], 0]);

  const d = world([0.01]);
  await runSampleWake(wake("wake-1", [candidate("d")]), d.ports);
  const opened = d.journal.length;
  const delegated = d.asks.get(askId(1)) ?? {};
  delegated.asked_of = "cover@example.test";
  answer(delegated, { user: "cover@example.test", selected: ["Keep"], at: d.tick() });
  const waiting = await runSampleWake(wake("wake-2", []), d.ports);
  expect([waiting.voided, waiting.answers, d.journal.length]).toEqual([[], [], opened]);
  answer(delegated, { user: owner, selected: ["Remove"], at: d.tick() });
  const own = await runSampleWake(wake("wake-3", []), d.ports);
  expect(own.answers.map(({ choice, user }) => [choice, user])).toEqual([["Remove", owner]]);
});

test("a withdrawn ask or a token answer stays open for the owner's own earliest answer", async () => {
  type Step = (row: Row, at: () => string) => void;
  const none: Step = () => undefined;
  const token = { user: owner, act: { token_name: "cover" }, selected: ["Keep"] };
  const scenarios: [string, Step, Step, string[], string[]][] = [
    [
      "withdrawn, then restored and answered",
      (row) => {
        row.state = "resolved";
      },
      (row, at) => {
        row.state = "open";
        answer(row, { user: owner, selected: ["Keep"], at: at() });
      },
      [],
      ["Keep"],
    ],
    [
      "a token answer, then the owner's own",
      (row, at) => answer(row, { ...token, at: at() }),
      (row, at) => answer(row, { user: owner, selected: ["Remove"], at: at() }),
      [],
      ["Remove"],
    ],
    [
      "the owner's own answer, then a token's",
      (row, at) => {
        answer(row, { user: owner, selected: ["Remove"], at: at() });
        answer(row, { ...token, at: at() });
      },
      none,
      ["Remove"],
      [],
    ],
    [
      "two answers by the owner",
      (row, at) => {
        answer(row, { user: owner, selected: ["Keep"], at: at() });
        answer(row, { user: owner, selected: ["Remove"], at: at() });
      },
      none,
      ["Keep"],
      [],
    ],
    [
      "another person",
      (row, at) => answer(row, { user: "cover@example.test", selected: ["Keep"], at: at() }),
      none,
      [],
      [],
    ],
    [
      "an answer dated before the ask opened",
      (row) => answer(row, { user: owner, selected: ["Keep"], at: "2026-03-01T09:00:00Z" }),
      none,
      [],
      [],
    ],
  ];
  for (const [label, first, second, early, late] of scenarios) {
    const w = world([0.01]);
    await runSampleWake(wake("wake-1", [candidate("answered")]), w.ports);
    const row = w.asks.get(askId(1)) ?? {};
    first(row, w.tick);
    const before = await outcome(runSampleWake(wake("wake-2", []), w.ports));
    const between = readSampleJournal(w.journal).answers.map(({ choice }) => choice);
    second(row, w.tick);
    const after = await runSampleWake(wake("wake-3", []), w.ports);
    const reads = w.reads.length;
    await runSampleWake(wake("wake-4", []), w.ports);
    expect([
      label,
      before,
      between,
      after.answers.map(({ choice }) => choice),
      readSampleJournal(w.journal).answers.map(({ choice }) => choice),
      w.reads.length - reads,
    ]).toEqual([
      label,
      "accepted",
      early,
      late,
      [...early, ...late],
      early.length + late.length ? 0 : 1,
    ]);
  }
});

test("a lost outcome stays unknown even when the write did not reach the server", async () => {
  const item = candidate("lost");
  const w = world([0.01]);
  await expect(runSampleWake(wake("wake-1", [item]), losing(w.ports))).rejects.toThrow(
    "response lost"
  );
  const result = await runSampleWake(wake("wake-2", [item]), w.ports);
  expect(w.asks.size).toBe(1);
  expect(w.posts).toHaveLength(1);
  expect(types(w.journal)).toEqual(["population", "selection", "fixed", "opening", "unknown"]);
  expect(result.opened).toEqual([]);
  expect(w.journal.at(-1)).toMatchObject({ type: "unknown", unconfirmed: true, attempt: 1 });

  const never = world([0.01]);
  await expect(
    runSampleWake(wake("wake-1", [item]), {
      ...never.ports,
      dispatch: {
        ...never.ports.dispatch,
        open: async () => {
          throw new Error("refused before the write");
        },
      },
    })
  ).rejects.toThrow("refused before the write");
  await runSampleWake(wake("wake-2", [item]), never.ports);
  expect(never.asks.size).toBe(0);
  expect(never.posts).toHaveLength(0);
  expect(never.journal.at(-1)).toMatchObject({ type: "unknown", unconfirmed: true, attempt: 1 });
});

test("a committed write without a receipt stays pending and opens nothing new", async () => {
  const item = candidate("committed");
  const w = world([0.01]);
  w.state.committed = true;
  const initial = await runSampleWake(wake("wake-1", [item]), w.ports);
  const first = await runSampleWake(wake("wake-2", []), w.ports);
  const second = await runSampleWake(wake("wake-3", []), w.ports);
  w.advance(day);
  const expired = await runSampleWake(wake("wake-4", []), w.ports);
  const blocked: SampleBlocked[] = [
    { wakeId: "wake-1", identity: id(item), ask: null, needs: "dispatch_ask_by_request_key" },
  ];
  expect(
    [initial, first, second, expired].map(({ pending, blocked }) => [pending, blocked])
  ).toEqual([
    [[id(item)], blocked],
    [[id(item)], blocked],
    [[id(item)], blocked],
    [[id(item)], blocked],
  ]);
  expect([w.asks.size, w.posts.length]).toEqual([1, 1]);
  const kinds = new Set(types(w.journal));
  expect([kinds, readSampleJournal(w.journal).opened]).toEqual([
    new Set(["population", "selection", "fixed", "opening", "unknown"]),
    [],
  ]);

  expect(w.journal.at(-1)).not.toHaveProperty("unconfirmed");
});

test("a refused post slot keeps the first request, and a later wake sends the same key and body", async () => {
  const item = candidate("budget");
  const w = world([0.01]);
  w.state.budget = false;
  const refused = await runSampleWake(wake("wake-1", [item]), w.ports);
  expect([refused.pending, refused.blocked, types(w.journal)]).toEqual([
    [id(item)],
    [],
    ["population", "selection", "fixed", "opening", "refused"],
  ]);
  expect([w.posts.length, w.slots.length, w.asks.size]).toEqual([1, 0, 0]);
  expect(w.journal.at(-1)).toEqual({
    type: "refused",
    wakeId: "wake-1",
    identity: id(item),
    key: w.posts[0]?.key,
    attempt: 1,
    reason: "post budget spent",
  });
  expect(readSampleJournal(w.journal).unknown.size).toBe(0);

  w.advance(2 * day);
  w.state.budget = true;
  const moved = { issue: "EXAMPLE-8", owner: "next-owner@example.test" };
  const sent = await runSampleWake({ ...wake("wake-2", []), ...moved }, w.ports);
  expect([sent.opened.map(({ ask }) => ask), sent.pending, sent.blocked]).toEqual([
    [askRef(1)],
    [],
    [],
  ]);
  expect([w.posts.length, w.slots, w.asks.size, w.posts[1]]).toEqual([
    2,
    [w.posts[0]?.key],
    1,
    w.posts[0],
  ]);
  expect(w.posts[0]?.ask).toMatchObject({ asked_of: owner, issue: "EXAMPLE-7" });
  expect(types(w.journal).slice(3)).toEqual(["opening", "refused", "opening", "opened"]);

  const r = world([0.01]);
  await expect(
    runSampleWake(wake("wake-1", [item]), interruptedAfterSave(r.ports))
  ).rejects.toThrow("response lost");
  expect(r.slots.length).toBe(1);
  r.state.budget = false;
  const held = await runSampleWake({ ...wake("wake-2", []), ...moved }, r.ports);
  expect([held.pending, held.blocked, r.slots.length, r.asks.size]).toEqual([[], [], 1, 1]);
  expect(held.opened.map(({ ask }) => ask)).toEqual([askRef(1)]);
  expect(types(r.journal).slice(3)).toEqual(["opening", "opened"]);
  r.state.budget = true;
  const next = await runSampleWake({ ...wake("wake-3", []), ...moved }, r.ports);
  expect([next.opened, r.posts.length, r.slots.length]).toEqual([[], 1, 1]);
});

test("a saved receipt is verified only under the auth scope that first sent its key", async () => {
  const item = candidate("scope");
  const w = world([0.01]);
  await expect(
    runSampleWake(wake("wake-1", [item]), interruptedAfterSave(w.ports))
  ).rejects.toThrow("response lost");
  const other = await runSampleWake(
    { ...wake("wake-2", []), authScope: "other-login@example.test" },
    w.ports
  );
  expect([other.pending, other.blocked, w.posts.length, w.slots.length]).toEqual([
    [id(item)],
    [{ wakeId: "wake-1", identity: id(item), ask: null, needs: "original_auth_scope" }],
    1,
    1,
  ]);
  const back = await runSampleWake(wake("wake-3", []), w.ports);
  expect([back.opened.map(({ ask }) => ask), back.blocked, w.asks.size, w.posts.length]).toEqual([
    [askRef(1)],
    [],
    1,
    1,
  ]);
});

test("an answer read without the ask's thread history stays pending and names that read", async () => {
  const item = candidate("history");
  const w = world([0.01]);
  await runSampleWake(wake("wake-1", [item]), w.ports);
  const row = w.asks.get(askId(1)) ?? {};
  answer(row, { user: owner, selected: ["Keep"], at: w.tick() });
  const { thread } = row;
  row.thread = undefined;
  const length = w.journal.length;
  const waiting = await runSampleWake(wake("wake-2", []), w.ports);
  expect([waiting.answers, waiting.blocked, w.journal.length]).toEqual([
    [],
    [{ wakeId: "wake-1", identity: id(item), ask: askRef(1), needs: "ask_answer_history" }],
    length,
  ]);
  row.thread = thread;
  const captured = await runSampleWake(wake("wake-3", []), w.ports);
  expect([captured.answers.map(({ choice }) => choice), captured.blocked]).toEqual([["Keep"], []]);
});

test("an ask edited before its receipt is recorded is voided once, with no replay or failure later", async () => {
  const w = world([0.01]);
  const edited = await runSampleWake(wake("wake-1", [candidate("edited")]), {
    ...w.ports,
    dispatch: {
      ...w.ports.dispatch,
      read: async (ask) => {
        const row = w.asks.get(ask);
        if (row) row.edited_at = w.tick();
        return w.ports.dispatch.read(ask);
      },
    },
  });
  expect([edited.opened.map(({ ask }) => ask), edited.voided, types(w.journal).slice(-2)]).toEqual([
    [askRef(1)],
    [askRef(1)],
    ["opened", "voided"],
  ]);
  const [posts, reads] = [w.posts.length, w.reads.length];
  const later = await runSampleWake(wake("wake-2", []), w.ports);
  expect([later.voided, later.pending, w.posts.length - posts, w.reads.length - reads]).toEqual([
    [],
    [],
    0,
    0,
  ]);
});

test("a rerun draws no recorded item again and draws a population left without its draw under its stored share", async () => {
  const items = [candidate("a"), candidate("b")];
  const { journal, ports } = world([0.5, 0.5]);
  await runSampleWake(wake("wake-1", items), ports);
  await runSampleWake(wake("wake-2", [...items, candidate("c")]), ports);
  expect(
    journal.flatMap((record) =>
      record.type === "population" ? [record.eligible.map(({ key }) => key)] : []
    )
  ).toEqual([[items[0].key, items[1].key], [candidate("c").key]]);

  const broken = world([0.99, 0.99, 0.3, 0.99]);
  await expect(
    runSampleWake(wake("wake-1", items, session, 0.5), {
      ...broken.ports,
      journal: {
        read: broken.ports.journal.read,
        append: async (record) => {
          if (record.type === "selection") throw new Error("ledger unavailable");
          await broken.ports.journal.append(record);
        },
      },
    })
  ).rejects.toThrow("ledger unavailable");
  const seenAgain = items.map((item) => ({
    ...item,
    sourceObservedAt: "2026-03-01T10:00:10Z",
  }));
  await runSampleWake(wake("wake-2", seenAgain, session, 0.1), broken.ports);
  expect(
    broken.journal.map((record) => [record.type, "wakeId" in record ? record.wakeId : null])
  ).toEqual([
    ["population", "wake-1"],
    ["selection", "wake-1"],
    ["fixed", "wake-1"],
    ["opening", "wake-1"],
    ["opened", "wake-1"],
  ]);
  const fixed = broken.journal[2];
  if (fixed?.type !== "fixed") throw new Error("commitment missing");
  expect([fixed.sample.item.key, fixed.sample.item.samplingWakeId]).toEqual([
    items[0].key,
    "wake-1",
  ]);
  expect(fixed.sample.item.sourceObservedAt).toBe(items[0].sourceObservedAt);
});

test("delivery of a ledger-backed draw leaves older uncommitted populations undrawn", async () => {
  const current = candidate("ledger-selected");
  const w = world();
  const older = [candidate("interrupted")];
  w.journal.push(
    samplingPopulation({ wakeId: "older", wokeAt, share: 0.1, items: older }),
    samplingPopulation({ wakeId: "recorded", wokeAt, share: 0.1, items: [current] }),
    { type: "selection", wakeId: "recorded", selected: [id(current)] }
  );
  const resumed = { ...wake("resume", [current], session, 0.2), recordedOnly: true as const };
  const result = await runSampleWake(resumed, {
    ...w.ports,
    random() {
      throw new Error("delivery cannot draw");
    },
  });
  expect(result.opened.map(({ item }) => item.key)).toEqual([current.key]);
  expect([...readSampleJournal(w.journal).selections.keys()]).toEqual(["recorded"]);
});

test("a selected revision gone before its commitment lapses, and its new revision is drawn on its own", async () => {
  const old = candidate("l");
  const next = candidate("l", { revision: '"edit-2"' });
  const w = world([0.01, 0.01]);
  await expect(
    runSampleWake(wake("wake-1", [old]), {
      ...w.ports,
      journal: {
        read: w.ports.journal.read,
        append: async (record) => {
          if (record.type === "fixed") throw new Error("ledger unavailable");
          await w.ports.journal.append(record);
        },
      },
    })
  ).rejects.toThrow("ledger unavailable");
  const result = await runSampleWake(wake("wake-2", [next]), w.ports);
  expect([result.lapsed, result.selected, types(w.journal)]).toEqual([
    [id(old)],
    [id(next)],
    ["population", "selection", "population", "selection", "fixed", "opening", "opened"],
  ]);
});

test("the decide gate releases an act only for an item drawn and not selected", async () => {
  const items = [candidate("kept"), candidate("sent")];
  const { journal, ports } = world([0.9, 0.01]);
  expect(sampleDecision(journal, id(items[0]), decide)).toBe("undrawn");
  await runSampleWake(wake("wake-1", items), ports);
  expect(sampleDecision(journal, id(items[0]), decide)).toBe("unselected");
  expect(sampleDecision(journal, id(items[1]), decide)).toBe("selected");
  expect(sampleDecision(journal, { ...id(items[0]), revision: '"edit-2"' }, decide)).toBe(
    "undrawn"
  );
  expect(sampleDecision(journal.slice(0, 1), id(items[0]), decide)).toBe("undrawn");
});

test("the journal reads back as the audit's population, opened draws and direct answers", async () => {
  const items = [candidate("x"), candidate("y")];
  const { journal, asks, ports, tick } = world([0.01, 0.01]);
  await runSampleWake(wake("wake-1", items), ports);
  const at = tick();
  answer(asks.get(askId(1)), { user: owner, selected: ["Keep"], at });
  await runSampleWake(wake("wake-2", []), ports);
  const [population, selection, ...rest] = journal;
  if (!population || !selection) throw new Error("wake records missing");
  const read = readSampleJournal([selection, population, ...rest]);
  expect(read.records.map(({ type }) => type)).toEqual(["population", "selection"]);
  expect(read.opened.map(({ wakeId, sample }) => [wakeId, sample.item.key, sample.ask])).toEqual([
    ["wake-1", items[0].key, askRef(1)],
    ["wake-1", items[1].key, askRef(2)],
  ]);
  expect(read.opened[0]?.sample.item.verdict.text).toBe("Private verdict for x.");
  expect(read.answers).toEqual([
    {
      ask: askRef(1),
      actor: { kind: "user", id: owner },
      user: owner,
      at,
      choice: "Keep",
      selected: ["Keep"],
      text: null,
    },
  ]);
  const tampered: [string, (record: SampleJournalRecord) => SampleJournalRecord][] = [
    ["no commitment", (record) => record],
    [
      "foreign request key",
      (record) => (record.type === "opening" ? { ...record, key: "owner-proxy.other" } : record),
    ],
    [
      "asker without a request",
      (record) => (record.type === "opened" ? { ...record, session: restarted } : record),
    ],
    [
      "request that left its commitment",
      (record) =>
        record.type === "opening"
          ? { ...record, request: { ...record.request, question: "Which policy?" } }
          : record,
    ],
  ];
  for (const [label, change] of tampered) {
    const rows = journal
      .filter(({ type }) => label !== "no commitment" || type !== "fixed")
      .map(change);
    expect([label, thrown(() => readSampleJournal(rows))]).toEqual([
      label,
      expect.stringContaining("commitment"),
    ]);
  }
});

test("C9 control: a direct answer to an ask an earlier session opened is captured after a restart", async () => {
  const { journal, asks, ports, state, tick } = world([0.01]);
  await runSampleWake(wake("wake-1", [candidate("restart")]), ports);
  answer(asks.get(askId(1)), { user: owner, selected: ["Remove"], at: tick() });
  state.session = restarted;
  const result = await runSampleWake(wake("wake-2", [], restarted), ports);
  expect(result.answers.map(({ choice }) => choice)).toEqual(["Remove"]);
  expect(readSampleJournal(journal).answers.map(({ ask }) => ask)).toEqual([askRef(1)]);
});

test("an ask read back under a session that sent no attempt is not taken as the draw's receipt", async () => {
  const w = world([0.01]);
  w.state.session = restarted;
  const run = await outcome(runSampleWake(wake("wake-1", [candidate("foreign")]), w.ports));
  expect([run.startsWith("accepted"), types(w.journal), w.asks.size]).toEqual([
    false,
    ["population", "selection", "fixed", "opening"],
    1,
  ]);
});

test("C9 control: saved receipts recover by each draw's own key despite same-text asks", async () => {
  const twin = {
    question: "Which cache policy should the twins use?",
    options: ["Keep", "Remove"],
  };
  const items = [candidate("p", twin), candidate("q", twin)];
  const w = world([0.01, 0.01]);
  await expect(runSampleWake(wake("wake-1", items), interruptedAfterSave(w.ports))).rejects.toThrow(
    "response lost"
  );
  const decoy = w.create({
    issue,
    kind: "question",
    asked_of: owner,
    question: twin.question,
    options: twin.options.map((label) => ({ label })),
    multiple: false,
  });
  w.state.session = restarted;
  await runSampleWake(wake("wake-2", [], restarted), w.ports);
  expect([w.posts.length, w.asks.size]).toEqual([2, 3]);
  expect(
    w.journal.flatMap((record) =>
      record.type === "opened" ? [[record.identity.key, record.ask, record.session]] : []
    )
  ).toEqual([
    [items[0].key, askRef(1), session],
    [items[1].key, askRef(2), session],
  ]);
  expect(JSON.stringify(w.journal)).not.toContain(decoy);
});

test("two refused attempts at one clock tick keep the journal readable, and a later wake opens one ask", async () => {
  const item = candidate("tick");
  const w = world([0.01]);
  w.state.budget = false;
  const frozen = { ...w.ports, now: () => at(1) };
  const one = await runSampleWake(wake("wake-1", [item]), frozen);
  const two = await runSampleWake(wake("wake-2", []), frozen);
  const attempts = w.journal.flatMap((record) =>
    record.type === "opening" ? [[record.attempt, record.at]] : []
  );
  expect([one.pending, two.pending, attempts, w.slots.length]).toEqual([
    [id(item)],
    [id(item)],
    [
      [1, at(1)],
      [2, at(1)],
    ],
    0,
  ]);
  expect(sampleDecision(w.journal, id(item), decide)).toBe("selected");
  w.state.budget = true;
  const sent = await runSampleWake(wake("wake-3", []), w.ports);
  expect([sent.opened.map(({ ask }) => ask), w.asks.size, w.slots.length, w.posts[2]]).toEqual([
    [askRef(1)],
    1,
    1,
    w.posts[0],
  ]);
});

test("an unresolved send followed by an old refusal stays unknown regardless of opening order", async () => {
  const item = candidate("old-refusal");
  const w = world([0.01]);
  await expect(runSampleWake(wake("wake-1", [item]), losing(w.ports))).rejects.toThrow(
    "response lost"
  );
  const first = w.journal.find((record) => record.type === "opening");
  if (!first) throw new Error("Missing fixture opening");
  w.journal.push(
    { ...first, attempt: 2, at: w.tick() },
    {
      type: "refused",
      key: first.key,
      wakeId: first.wakeId,
      identity: first.identity,
      attempt: 2,
      reason: "post budget spent",
    }
  );
  const openings = w.journal.filter((record) => record.type === "opening");
  const rest = w.journal.filter((record) => record.type !== "opening");
  w.journal.splice(0, w.journal.length, ...rest, ...openings.reverse());
  expect(
    w.journal.flatMap((record) => (record.type === "opening" ? [record.attempt] : []))
  ).toEqual([2, 1]);
  w.advance(day);
  const late = await runSampleWake(wake("wake-3", []), w.ports);
  expect([late.pending, late.blocked, w.posts.length, w.asks.size]).toEqual([
    [id(item)],
    [{ wakeId: "wake-1", identity: id(item), ask: null, needs: "dispatch_ask_by_request_key" }],
    1,
    1,
  ]);
  expect(w.journal.at(-1)).toMatchObject({ type: "unknown", unconfirmed: true, attempt: 1 });
});

test("a receipt that Dispatch's clock dates before the local commitment is still the draw's receipt", async () => {
  const skewed = (shift: number, author = session) => {
    const w = world([0.01]);
    const open: SampleWakePorts["dispatch"]["open"] = async (ask, key) => {
      const sent = w.journal.at(-1);
      const opened = await w.ports.dispatch.open(ask, key);
      const row = opened.status === "opened" ? w.asks.get(opened.id) : undefined;
      if (row && sent?.type === "opening") {
        row.created_at = new Date(Date.parse(sent.at) + shift).toISOString();
        row.author = { kind: "session", id: author };
      }
      return opened;
    };
    return { w, ports: { ...w.ports, dispatch: { ...w.ports.dispatch, open } } };
  };
  for (const shift of [5 - 50, -500, -1500]) {
    const { w, ports } = skewed(shift);
    const first = await outcome(runSampleWake(wake("wake-1", [candidate("skew")]), ports));
    answer(w.asks.get(askId(1)), { user: owner, selected: ["Keep"], at: w.tick() });
    const second = await outcome(runSampleWake(wake("wake-2", []), w.ports));
    expect([
      shift,
      first,
      second,
      types(w.journal),
      w.journal.flatMap((record) => (record.type === "fixed" ? [record.sample.fixedAt] : [])),
      w.journal.flatMap((record) => (record.type === "opened" ? [record.openedAt] : [])),
      readSampleJournal(w.journal).answers.map(({ choice }) => choice),
    ]).toEqual([
      shift,
      "accepted",
      "accepted",
      ["population", "selection", "fixed", "opening", "opened", "answer"],
      [at(1)],
      [new Date(Date.parse(at(2)) + shift).toISOString()],
      ["Keep"],
    ]);
  }
  const foreign = skewed(5 - 50, restarted);
  const unbound = await outcome(runSampleWake(wake("wake-1", [candidate("skew")]), foreign.ports));
  expect([unbound.startsWith("accepted"), types(foreign.w.journal)]).toEqual([
    false,
    ["population", "selection", "fixed", "opening"],
  ]);
});

test("a source arrival ahead of the worker clock remains eligible for a commitment", async () => {
  const arrivedAt = "2026-03-01T10:00:01.050Z";
  const sourceObservedAt = "2026-03-01T10:00:01.051Z";
  const item = candidate("source-ahead", { arrivedAt, sourceObservedAt });
  const { journal, ports } = world([0.01]);
  const result = await runSampleWake(wake("wake-1", [item]), ports);
  const recorded = readSampleJournal(journal);
  expect(recorded.populations.get("wake-1")?.record.eligible).toMatchObject([
    { key: item.key, arrivedAt, sourceObservedAt, age: "under_1h" },
  ]);
  expect(result.opened).toMatchObject([{ item: { arrivedAt, sourceObservedAt }, fixedAt: at(1) }]);
  expect(types(journal)).toEqual(["population", "selection", "fixed", "opening", "opened"]);
});

test("sample age uses the source read at the one-hour and 24-hour boundaries", async () => {
  const sourceObservedAt = "2026-03-02T11:00:00.000001Z";
  const ages = [
    ["2026-03-02T10:00:00.000002Z", "under_1h"],
    ["2026-03-02T10:00:00.000001Z", "1h_to_24h"],
    ["2026-03-02T10:00:00.000000Z", "1h_to_24h"],
    ["2026-03-01T11:00:00.000002Z", "1h_to_24h"],
    ["2026-03-01T11:00:00.000001Z", "24h_or_more"],
    ["2026-03-01T11:00:00.000000Z", "24h_or_more"],
  ] as const;
  const items = ages.map(([arrivedAt], index) =>
    candidate(`age-${index}`, { arrivedAt, sourceObservedAt })
  );
  const { journal, ports } = world();
  await runSampleWake(wake("wake-1", items, session, 0), ports);
  const population = readSampleJournal(journal).populations.get("wake-1")?.record;
  expect(population?.eligible.map(({ age }) => age)).toEqual(ages.map(([, expected]) => expected));
  const unseen = candidate("unseen", {
    arrivedAt: "2026-03-02T11:00:00.000002Z",
    sourceObservedAt,
  });
  await expect(runSampleWake(wake("wake-2", [unseen]), ports)).rejects.toThrow(
    /source observation/
  );
  expect(journal.map(({ type }) => type)).toEqual(["population", "selection"]);
});

test("a revision drawn under one sampling policy is drawn again under the next; a selected one keeps its ask", async () => {
  const shadow = candidate("policy", { mode: "shadow" });
  const decided = candidate("policy", { mode: "decide" });
  const populations = () => types(w.journal).filter((type) => type === "population").length;
  const w = world([0.5, 0.5, 0.5]);
  const first = await runSampleWake(wake("wake-1", [shadow], session, 0), w.ports);
  expect([
    first.selected,
    sampleDecision(w.journal, id(shadow), { mode: "shadow", share: 0 }),
    sampleDecision(w.journal, id(decided), { mode: "decide", share: 1 }),
  ]).toEqual([[], "unselected", "undrawn"]);
  const second = await runSampleWake(wake("wake-2", [decided], session, 1), w.ports);
  expect([
    second.selected,
    second.opened.map(({ ask }) => ask),
    w.asks.size,
    sampleDecision(w.journal, id(decided), { mode: "decide", share: 1 }),
  ]).toEqual([[id(decided)], [askRef(1)], 1, "selected"]);
  const third = await runSampleWake(wake("wake-3", [decided], session, 0.5), w.ports);
  await runSampleWake(wake("wake-4", [shadow], session, 0), w.ports);
  expect([
    third.selected,
    w.asks.size,
    populations(),
    sampleDecision(w.journal, id(decided), { mode: "decide", share: 0.5 }),
  ]).toEqual([[], 1, 2, "selected"]);
});

test("a saved receipt after a refused attempt remains recoverable days later", async () => {
  const item = candidate("refused-first");
  const w = world([0.01]);
  w.state.budget = false;
  await runSampleWake(wake("wake-1", [item]), w.ports);
  w.advance(2 * day);
  w.state.budget = true;
  await expect(runSampleWake(wake("wake-2", []), interruptedAfterSave(w.ports))).rejects.toThrow(
    "response lost"
  );
  w.advance(2 * day);
  const resumed = await runSampleWake(wake("wake-3", []), w.ports);
  expect([
    resumed.opened.map(({ ask }) => ask),
    resumed.blocked,
    w.asks.size,
    w.slots.length,
  ]).toEqual([[askRef(1)], [], 1, 1]);
  expect(w.posts).toHaveLength(2);
  expect(w.posts[1]).toEqual(w.posts[0]);
});
