import { describe, expect, test } from "bun:test";
import type {
  EventIndexRow,
  SourceEvent,
  SourceResult,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { withReceiptConfig } from "./fixtures/t2-source-inputs.ts";

const at = "2026-12-29T10:00:00.000Z";
const waited = "2026-12-29T09:58:00.000Z";
const first = {
  item: "dispatch://SAMPLE-1/ask/first",
  project: "SAMPLE",
  arrived: waited,
  revision: 1,
};
const second = {
  item: "dispatch://SAMPLE-1/ask/second",
  project: "SAMPLE",
  arrived: waited,
  revision: 1,
};
const start: WakeEntry = { type: "start", kind: "proxy", id: "start", at };
const fakeRecords: WakeEntry[] = [
  start,
  { type: "cursor", kind: "proxy", id: "initial", at, cursor: 10 },
  { type: "wake", kind: "proxy", id: "wake", at, full: true },
];

function fixture(
  options: {
    records?: WakeEntry[];
    events?: EventIndexRow[];
    eventError?: string;
    pageSize?: number;
    prefetch?: boolean;
    details?: SourceEvent[];
    waiting?: SourceResult[];
    full?: SourceResult;
    active?: boolean;
    now?: string;
    clock?: WakeRuntime["clock"];
    alwaysAsk?: string[];
    judgeRunning?(session: string): boolean;
    source?: Partial<WakeScope>;
    config?: WakeRuntime["config"];
    otherSources?: WakeScope[];
    sendReport?: WakeRuntime["report"];
    reportActiveGrants?: WakeRuntime["reportActiveGrants"];
    beforeWork?: WakeRuntime["beforeWork"];
    githubDelivery?: WakeRuntime["githubDelivery"];
    overdueWork?: WakeRuntime["overdueWork"];
  } = {}
) {
  const records = [...(options.records ?? fakeRecords)];
  const calls: string[] = [];
  const notices: string[] = [];
  const scope: WakeScope = {
    kind: "questions",
    mode: (project) => (project === "OTHER" ? "off" : "shadow"),
    waiting: async () => {
      calls.push("waiting");
      return options.waiting?.shift() ?? { ok: true, count: 0, items: [] };
    },
    full: async () => {
      calls.push("full");
      return options.full ?? { ok: true, count: 0, items: [] };
    },
    fromEvent: async (row) => {
      calls.push(`event:${row.id}`);
      return options.details?.find((detail) => detail.id === row.id) ?? null;
    },
    ...options.source,
  };
  const execute = (now = options.now ?? at) =>
    runWake({
      now: new Date(now),
      clock: options.clock,
      config: options.config,
      records: [...records],
      sources: options.active === false ? [] : [scope, ...(options.otherSources ?? [])],
      dispatch: {
        pageSize: options.pageSize,
        prefetch: options.prefetch,
        head: async () => {
          calls.push("head");
          return 10;
        },
        events: async (cursor) => {
          calls.push(`events:${cursor}`);
          if (options.eventError) throw new Error(options.eventError);
          const rows = options.events ?? [];
          if (options.pageSize === undefined) return rows;
          if (!records.some((entry) => entry.type === "cursor" && entry.cursor === cursor)) {
            throw new Error(`Event page ${cursor} was requested before its cursor was saved`);
          }
          return rows.filter(({ id }) => id > cursor).slice(0, options.pageSize);
        },
      },
      append: async (fields) => {
        const entry = { ...fields, id: String(records.length), at: now } as WakeEntry;
        records.push(entry);
        return entry;
      },
      report: async (report, previous) => {
        notices.push(report.type);
        return (
          (await options.sendReport?.(report, previous)) ?? {
            ownerDelivered: true,
            errors: [],
            pending: [],
          }
        );
      },
      alwaysAsk: options.alwaysAsk ?? [],
      beforeWork: options.beforeWork,
      reportActiveGrants: options.reportActiveGrants,
      judgeRunning: options.judgeRunning,
      githubDelivery: options.githubDelivery,
      overdueWork: options.overdueWork,
    });
  return { records, calls, notices, execute };
}

test.each([
  ["projected", true, ["events:10"]],
  ["legacy", false, []],
] as const)("starts %s replay at its admitted time", async (_, prefetch, earlyReads) => {
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const run = fixture({
    prefetch,
    events: [{ id: 11, type: "ask.opened", kind: "question", project: "SAMPLE" }],
    details: [{ id: 11, at, item: first, state: "waiting" }],
    reportActiveGrants: async (state) => {
      entered.resolve();
      await release.promise;
      await state.append({ kind: "proxy", type: "grant_status" });
    },
  });
  const wake = run.execute();
  try {
    await Promise.race([entered.promise, wake]);
    expect(run.calls.filter((call) => call.startsWith("event"))).toEqual([...earlyReads]);
    expect(run.records.filter(({ type }) => type === "cursor")).toMatchObject([{ cursor: 10 }]);
  } finally {
    release.resolve();
    await wake;
  }
  expect(run.calls.filter((call) => call.startsWith("event"))).toEqual(["events:10", "event:11"]);
  expect((await wake).cursor).toBe(11);
  expect(run.records.find(({ type }) => type === "found")).toMatchObject({
    item: first.item,
    event_id: 11,
  });
});

test.each([
  ["different precision for one instant", "2026-12-29T10:00:00Z", at],
  ["different instants within one millisecond", at, "2026-12-29T10:00:00.000001Z"],
] as const)("selects the newest wake state with %s", async (_, priorAt, currentAt) => {
  const found = { ...first, kind: "questions", type: "found", id: "first", at: priorAt };
  const later = { ...found, id: "second", type: "retry", at: currentAt };
  const run = fixture({
    records: [...fakeRecords, found, later],
    beforeWork: async ({ latest }) => {
      expect(latest.get(JSON.stringify([found.kind, found.item]))?.id).toBe(later.id);
    },
  });
  await run.execute();
});

test("a beforeWork receipt excludes only its exact question reference", async () => {
  const sameIdElsewhere = { ...first, item: "dispatch://SAMPLE-2/ask/first" };
  const run = fixture({
    waiting: [{ ok: true, count: 2, items: [first, sameIdElsewhere] }],
    beforeWork: async ({ records }) => {
      const found = records.filter(({ type }) => type === "found").map(({ item }) => item);
      expect(found).toEqual([first.item, sameIdElsewhere.item]);
      return [first.item];
    },
  });
  expect((await run.execute()).work.map(({ item }) => item)).toEqual([sameIdElsewhere.item]);
});

test("a learning approval hold is confined to its kind and exact reference", async () => {
  const held = { ...first, item: "dispatch://SAMPLE-1/ask/learning-approval" };
  const independent = { ...second, item: "dispatch://SAMPLE-1/ask/independent-approval" };
  const run = fixture({
    waiting: [{ ok: true, count: 1, items: [held] }],
    otherSources: [
      {
        kind: "approvals",
        mode: () => "shadow",
        waiting: async () => ({ ok: true, count: 2, items: [held, independent] }),
        full: async () => ({ ok: true, count: 2, items: [held, independent] }),
      },
    ],
    beforeWork: async (state) => {
      state.ownerHolds?.push((kind, item) => kind === "approvals" && item === held.item);
    },
  });
  const work = (await run.execute()).work.map(({ kind, item }) => `${kind} ${item}`).sort();
  expect(work).toEqual([`approvals ${independent.item}`, `questions ${held.item}`]);
  expect(
    run.records.some(
      ({ type, kind, item }) => type === "verdict" && kind === "approvals" && item === held.item
    )
  ).toBe(false);
});

test("a configured sample waits for the durable draw for this revision", async () => {
  const verdict = {
    ...first,
    id: "verdict-1",
    at,
    type: "verdict",
    kind: "questions",
    mode: "decide",
    verdict: "act",
  };
  const unselected = {
    ...first,
    id: "draw-1",
    at,
    type: "sample_draw",
    kind: "questions",
    sampled: false,
    rate: 0.1,
  };
  await withReceiptConfig(async (config) => {
    const run = fixture({
      records: [...fakeRecords, verdict, { ...unselected, id: "prior-draw", revision: 0 }],
      config,
      source: { mode: () => "decide" },
    });
    expect((await run.execute()).work).toEqual([]);
    expect(run.records.at(-1)).toMatchObject({
      type: "wake",
      sample_pending: [
        {
          kind: "questions",
          item: first.item,
          revision: 1,
          reason: expect.stringContaining("draw"),
        },
      ],
    });
    expect(run.records.filter(({ type }) => type === "sample_draw")).toHaveLength(1);
    run.records.push(unselected);
    expect((await run.execute()).work).toMatchObject([
      { item: first.item, entry_id: verdict.id, revision: 1, reason: "intent", mode: "decide" },
    ]);
  });
});

test("a durable selected sample keeps the final verdict out of the action queue", async () => {
  await withReceiptConfig(async (config) => {
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          ...first,
          id: "draw",
          at,
          type: "sample_draw",
          kind: "questions",
          rate: 0.1,
          sampled: true,
        },
        {
          ...first,
          id: "verdict",
          at,
          type: "verdict",
          kind: "questions",
          mode: "decide",
          verdict: "act",
        },
      ],
      config,
      source: { mode: () => "decide" },
    });
    expect((await run.execute()).work).toEqual([]);
    expect(run.records.at(-1)?.sample_pending).toBeUndefined();
  });
});

describe("one owner-proxy wake", () => {
  test("performs no source read or record write when all kinds are off", async () => {
    const run = fixture({ active: false });
    const count = run.records.length;
    expect((await run.execute()).work).toEqual([]);
    expect(run.calls).toEqual([]);
    expect(run.records).toHaveLength(count);
  });

  test("opens only the pull request named in a GitHub event without polling sources", async () => {
    const delivery = { repository: "example/release", number: 7, at, action: "review_requested" };
    const item = { ...first, item: "https://github.com/example/release/pull/7", revision: "a23b" };
    const calls: unknown[] = [];
    const run = fixture({
      githubDelivery: delivery,
      source: {
        kind: "code_owner_reviews",
        namedRead: (event) => ({
          item: item.item,
          read: async () => {
            calls.push(event);
            return { item };
          },
        }),
      },
    });
    const result = await run.execute();
    expect(calls).toEqual([delivery]);
    expect(run.calls).toEqual([]);
    expect(result.cursor).toBe(10);
    expect(result.work.map((work) => work.item)).toEqual([item.item]);
    expect(run.records.find((record) => record.type === "found")?.found_by).toBe("event");
  });

  test("hands off only overdue items that the follow-through preflight found pending", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "next_due", id: "pending", kind: "questions", at, due: waited, ...first },
        { type: "next_due", id: "already-advanced", kind: "questions", at, due: waited, ...second },
        { type: "verdict", id: "late-judge", kind: "questions", at, ...first },
      ],
      overdueWork: async () => new Set(["pending"]),
    });
    const result = await run.execute();
    expect(result.work.map(({ item, reason, slot }) => [item, reason, slot])).toEqual([
      [first.item, "overdue", undefined],
    ]);
  });

  test("returns the exact sending claim selected by follow-through preflight after a late verdict", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "next_due", id: "old-due", kind: "questions", at, due: waited, ...first },
        {
          type: "follow_claim",
          state: "sending",
          id: "sent-claim",
          kind: "questions",
          at,
          ...first,
        },
        {
          type: "follow_claim",
          state: "sending",
          id: "still-running",
          kind: "questions",
          at,
          ...second,
        },
        { type: "verdict", id: "late-verdict", kind: "questions", at, ...first },
      ],
      overdueWork: async () => new Set(["sent-claim"]),
    });
    expect((await run.execute()).work).toMatchObject([
      { item: first.item, entry_id: "sent-claim", reason: "overdue" },
    ]);
  });

  test.each([
    ["approvals", "approval", "question"],
    ["questions", "question", "approval"],
  ] as const)(
    "routes event metadata to %s without opening the other kind or an off project",
    async (kind, included, excluded) => {
      const run = fixture({
        events: [
          { id: 11, type: "ask.opened", kind: excluded, project: "SAMPLE" },
          { id: 12, type: "ask.opened", kind: included, project: "OTHER" },
          { id: 13, type: "ask.opened", kind: included, project: "SAMPLE" },
        ],
        source: { kind },
      });
      await run.execute();
      expect(run.calls.filter((call) => call.startsWith("event:"))).toEqual(["event:13"]);
    }
  );

  test("a deployment with only a confirmed observation still gets an immediate slot", async () => {
    const deployment = {
      item: "https://github.com/example/service/actions/runs/5",
      project: "SAMPLE",
      revision: 1,
      arrived: null,
      observed_at: waited,
      observation_source: "/actions/runs/5/pending_deployments",
    };
    const run = fixture({
      source: { kind: "deployments", fromEvent: undefined },
      waiting: [{ ok: true, count: 1, items: [deployment] }],
    });
    expect((await run.execute()).work).toMatchObject([{ ...deployment, slot: 0 }]);
    expect(run.records.find(({ type }) => type === "found")).toMatchObject(deployment);
    expect(run.notices).toEqual([]);
  });

  test("reports a final cannot-judge verdict and ignores a notice already sent", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          type: "verdict",
          kind: "questions",
          id: "missing",
          at,
          ...first,
          verdict: "cannot_judge",
          cannot_judge_reason: "The document is unreadable",
        },
        {
          type: "verdict",
          kind: "questions",
          id: "reported",
          at,
          ...second,
          verdict: "cannot_judge",
          cannot_judge_reason: "The preview is unreadable",
        },
        { type: "report", kind: "proxy", id: "notice", at, failure_key: "cannot_judge:reported" },
      ],
    });
    const result = await run.execute();
    expect(result.reports.map(({ type, item, message }) => ({ type, item, message }))).toEqual([
      { type: "cannot_judge", item: first.item, message: "The document is unreadable" },
    ]);
  });

  test.each([true, false])(
    "applies current repository scope to saved GitHub work (%s)",
    async (allowed) => {
      const entry = {
        type: "found",
        kind: "code_owner_reviews",
        id: "old-review",
        at,
        item: "https://github.com/example/service/pull/1",
        project: "github:example/service",
        arrived: waited,
        revision: 1,
      };
      const checked: string[][] = [];
      const run = fixture({
        records: [...fakeRecords, entry],
        source: {
          kind: "code_owner_reviews",
          namedRead: () => ({ item: entry.item, read: async () => ({ item: null }) }),
          allowsWork: async (item, project) => {
            checked.push([item, project]);
            return allowed;
          },
        },
        githubDelivery: {
          repository: "example/service",
          number: 1,
          at,
          action: "review_requested",
        },
      });
      const result = await run.execute();
      expect(result.work.map(({ entry_id }) => entry_id)).toEqual(allowed ? [entry.id] : []);
      expect(checked).toEqual([[entry.item, entry.project]]);
      expect(run.records.some(({ type }) => type === "slot_free")).toBe(allowed);
    }
  );

  test("a GitHub item discovered under a new binding gets fresh work", async () => {
    const item = {
      item: "https://github.com/example/service/pull/1",
      project: "SAMPLE",
      arrived: waited,
      revision: 1,
    };
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          ...item,
          project: "github:example/service",
          type: "retry",
          kind: "code_owner_reviews",
          id: "old-review",
          at,
          judge_session: "old-judge",
        },
      ],
      source: {
        kind: "code_owner_reviews",
        namedRead: () => ({ item: item.item, read: async () => ({ item }) }),
        allowsWork: async (_, project) => project === item.project,
      },
      githubDelivery: { repository: "example/service", number: 1, at, action: "review_requested" },
    });
    expect((await run.execute()).work).toMatchObject([
      { item: item.item, project: "SAMPLE", reason: "changed", judge_session: undefined },
    ]);
  });

  test("a late verdict for an old revision does not requeue the judged current revision", async () => {
    const current = { ...first, revision: 2 };
    const records: WakeEntry[] = [
      ...fakeRecords,
      { ...first, type: "found", kind: "questions", id: "found-old", at },
      { ...first, type: "judging", kind: "questions", id: "judging-old", at },
      { ...current, type: "found", kind: "questions", id: "found-current", at },
      { ...current, type: "verdict", kind: "questions", id: "verdict-current", at },
      {
        ...first,
        type: "verdict",
        kind: "questions",
        id: "verdict-old",
        at: new Date(Date.parse(at) + 1).toISOString(),
      },
    ];
    const run = fixture({ records, waiting: [{ ok: true, count: 1, items: [current] }] });
    expect((await run.execute()).work).toEqual([]);
    expect(
      run.records.filter(({ type }) => type === "found").map(({ revision }) => revision)
    ).toEqual([1, 2]);
  });

  test.each([
    {
      kind: "questions",
      previous: { revision_arrived: "2026-12-29T09:59:00.000001Z" },
      renewed: { revision_arrived: "2026-12-29T09:59:00.000002Z" },
    },
    {
      kind: "approvals",
      previous: { revision_arrived: "2026-12-29T09:59:00.000001Z", request_seq: 41 },
      renewed: { revision_arrived: "2026-12-29T09:59:00.000001Z", request_seq: 42 },
    },
  ])(
    "one normal wake queues a renewed $kind request without changing its native revision",
    async ({ kind, previous, renewed }) => {
      const original = { ...first, ...previous, kind };
      const current = { ...first, ...renewed };
      const run = fixture({
        records: [
          ...fakeRecords,
          { ...original, type: "found", id: "found-previous-request", at },
          { ...original, type: "verdict", id: "verdict-previous-request", at },
        ],
        source: { kind },
        waiting: [{ ok: true, count: 1, items: [current] }],
      });
      expect((await run.execute()).work).toMatchObject([
        {
          ...renewed,
          kind,
          item: first.item,
          arrived: first.arrived,
          revision: first.revision,
          reason: "changed",
        },
      ]);
      expect(run.records.findLast(({ type }) => type === "found")).toMatchObject({
        ...renewed,
        kind,
        arrived: first.arrived,
        revision: first.revision,
      });
    }
  );

  test.each(["questions", "approvals"] as const)(
    "queues the retained request binding when a $kind retry follows a legacy found row",
    async (kind) => {
      const request = {
        revision_arrived: "2026-12-29T09:59:00.000001Z",
        ...(kind === "approvals" && { request_seq: 42 }),
      };
      const run = fixture({
        records: [
          ...fakeRecords,
          { ...first, type: "found", kind, id: "found-legacy", at },
          { ...first, ...request, type: "retry", kind, id: "retry-bound", at },
        ],
        source: { kind },
        waiting: [{ ok: true, count: 1, items: [{ ...first, ...request }] }],
      });
      expect((await run.execute()).work).toMatchObject([
        { ...request, kind, item: first.item, arrived: first.arrived, reason: "resume" },
      ]);
      expect(run.records.filter(({ type }) => type === "found")).toHaveLength(1);
    }
  );

  test.each(["found", "verdict"] as const)(
    "binds an older %s approval only while it waits for a judge",
    async (type) => {
      const original = {
        ...first,
        revision: { documents: [{ artifact_id: "document", version: 1 }] },
      };
      const request = { revision_arrived: original.arrived, request_seq: 42 };
      const current = { ...original, ...request };
      const run = fixture({
        records: [...fakeRecords, { ...original, type, kind: "approvals", id: "old-request", at }],
        source: { kind: "approvals" },
        waiting: [{ ok: true, count: 1, items: [current] }],
      });
      const result = await run.execute();
      if (type === "verdict") {
        expect(result.work).toEqual([]);
        expect(run.records.filter(({ type }) => type === "found")).toEqual([]);
        return;
      }
      expect(result.work).toMatchObject([
        { ...request, item: original.item, arrived: original.arrived },
      ]);
      expect(run.records.findLast(({ type }) => type === "found")).toMatchObject(request);
    }
  );

  test("leaves durable administrative questions with the owner while judging other questions", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "daily_review", kind: "proxy", state: "sent", id: "review", at, ask_id: "first" },
      ],
      alwaysAsk: [first.item],
      waiting: [{ ok: true, count: 2, items: [first, second] }],
    });
    const result = await run.execute();
    expect(result.work.map((work) => work.item)).toEqual([second.item]);
    expect(run.records.some((entry) => entry.type === "verdict" && entry.item === first.item)).toBe(
      false
    );
  });

  test("leaves a failure report ask with the owner and still queues an ordinary question", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "report", kind: "proxy", state: "reported", id: "report", at, ask_id: "first" },
      ],
      waiting: [{ ok: true, count: 2, items: [first, second] }],
    });
    expect((await run.execute()).work.map(({ item }) => item)).toEqual([second.item]);
  });

  test("stores an event's found state before advancing its cursor and deduplicates on replay", async () => {
    const run = fixture({
      events: [{ id: 11, type: "ask.opened", kind: "question", project: "SAMPLE" }],
      details: [{ id: 11, at: waited, item: first, state: "waiting" }],
      waiting: [{ ok: true, count: 1, items: [first] }],
    });
    const outcome = await run.execute();
    expect(outcome.work.map(({ item }) => item)).toEqual([first.item]);
    expect(outcome.work[0]?.slot).toBe(0);
    const found = run.records.findIndex((record) => record.type === "found");
    const saved = run.records.findIndex(
      (record) => record.type === "cursor" && record.cursor === 11
    );
    expect(found).toBeGreaterThanOrEqual(fakeRecords.length);
    expect(saved).toBeGreaterThan(found);
    run.records.splice(saved, 1);
    expect((await run.execute()).work.map(({ item, reason }) => [item, reason])).toEqual([
      [first.item, "new"],
    ]);
    expect(run.records.filter((record) => record.type === "found")).toHaveLength(1);
  });

  test("continues across a full event page after durably handling that page", async () => {
    const run = fixture({
      pageSize: 1,
      events: [
        { id: 11, type: "issue.updated" },
        { id: 12, type: "ask.opened", kind: "question", project: "SAMPLE" },
      ],
      details: [{ id: 12, at: waited, item: first, state: "waiting" }],
    });
    const outcome = await run.execute();
    expect(outcome.cursor).toBe(12);
    expect(outcome.work.map(({ item }) => item)).toEqual([first.item]);
    expect(run.calls).toEqual(["waiting", "events:10", "events:11", "event:12", "events:12"]);
  });

  test("rereads a gapped source in the wake and reports the item recovered by that read", async () => {
    const run = fixture({
      events: [{ id: 12, type: "ask.opened", kind: "approval", project: "OTHER" }],
      waiting: [
        { ok: true, count: 1, items: [first] },
        { ok: true, count: 2, items: [first, second] },
      ],
    });
    expect((await run.execute()).work.map(({ item }) => item)).toEqual([first.item, second.item]);
    expect(run.calls).toEqual(["waiting", "events:10", "waiting"]);
    expect(
      run.records.find((entry) => entry.type === "found" && entry.item === second.item)?.found_by
    ).toBe("gap");
    expect(run.notices.filter((type) => type === "missed_event")).toHaveLength(2);
  });

  test("records a closed item and its owner answer without issuing a verdict or starting it", async () => {
    const run = fixture({
      alwaysAsk: [first.item],
      events: [
        { id: 11, type: "ask.opened", kind: "question", project: "SAMPLE" },
        { id: 12, type: "ask.answered", kind: "question", project: "SAMPLE" },
      ],
      details: [
        { id: 11, at: waited, item: first, state: "waiting" },
        { id: 12, at, item: first, state: "closed", ownerAnswer: { text: "Proceed" } },
      ],
    });
    expect((await run.execute()).work).toEqual([]);
    expect(run.records.find((record) => record.type === "owner_answer")?.owner_answer).toEqual({
      text: "Proceed",
    });
    expect(run.records.some((record) => record.type === "verdict")).toBe(false);
  });

  test("retains open work when a previously populated read now returns empty", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          type: "wake",
          id: "positive",
          kind: "proxy",
          at,
          sources: { questions: { ok: true, count: 1 } },
        },
        { type: "found", id: "found", kind: "questions", at, ...first, found_by: "event" },
      ],
    });
    const outcome = await run.execute();
    expect(outcome.sources.questions?.ok).toBe(false);
    expect(outcome.work.map(({ item }) => item)).toEqual([first.item]);
    expect(run.notices).toContain("source_unreadable");
  });

  test("reports a common Dispatch read failure once with the failed read count", async () => {
    const error = "The configured owner credential was rejected";
    const failedAt = "2026-12-29T10:01:00.000Z";
    const run = fixture({
      records: [
        { ...start, event_cursor: 10 },
        { ...first, type: "found", kind: "questions", id: "found", at },
      ],
      clock: () => new Date(failedAt),
      eventError: error,
      waiting: [{ ok: false, error }],
      full: { ok: false, error },
    });
    const result = await run.execute();
    expect(result.sources.questions).toMatchObject({
      ok: false,
      count: 0,
      error,
      at: failedAt,
      reconcile: { ok: false, count: 0, error, at: failedAt },
    });
    expect(result.work.map(({ item }) => item)).toEqual([first.item]);
    expect(run.notices).toEqual(["source_unreadable"]);
    expect(result.reports[0]?.at).toBe(failedAt);
    expect(result.reports[0]?.message).toContain(error);
    expect(result.reports[0]?.message).toMatch(/\b3\b/);
    expect(run.records.filter(({ type }) => type === "report")).toMatchObject([
      { failure_at: failedAt },
    ]);
  });

  test("reports a distinct read failure separately from a common Dispatch failure", async () => {
    const error = "The configured owner credential was rejected";
    const other = "The stored waiting-source cursor is invalid";
    const run = fixture({
      records: [{ ...start, event_cursor: 10 }],
      eventError: error,
      waiting: [{ ok: false, error }],
      full: { ok: false, error: other },
    });
    const result = await run.execute();
    expect(run.notices).toEqual(["source_unreadable", "source_unreadable"]);
    expect(result.reports[0]?.message).toContain(error);
    expect(result.reports[0]?.message).toMatch(/\b2\b/);
    expect(result.reports[1]?.message).toContain(other);
  });

  test("reports a source failing on consecutive wakes as a separate cause", async () => {
    const error = "The configured owner credential was rejected";
    const secondError = "The owner credential expired";
    const run = fixture({
      waiting: [
        { ok: false, error },
        { ok: false, error: secondError },
      ],
    });
    await run.execute();
    expect(run.notices).toEqual(["source_unreadable"]);
    const result = await run.execute("2026-12-29T10:05:00.000Z");
    expect(run.notices).toEqual([
      "source_unreadable",
      "source_unreadable",
      "source_unreadable_twice",
    ]);
    expect(result.reports.map(({ message }) => message)).toEqual([
      expect.stringContaining(secondError),
      expect.stringContaining(secondError),
    ]);
  });

  test("a source that confirms no waiting items recovers across consecutive wakes", async () => {
    const none: SourceResult = { ok: true, count: 0, items: [], emptyConfirmed: true };
    const events: EventIndexRow[] = [
      { id: 11, type: "ask.opened", kind: "question", project: "SAMPLE" },
    ];
    const details: SourceEvent[] = [{ id: 11, at: waited, item: first, state: "waiting" }];
    const run = fixture({
      events,
      details,
      pageSize: 10,
      waiting: [
        { ok: true, count: 1, items: [first] },
        { ok: true, count: 0, items: [] },
        none,
        none,
      ],
    });
    expect((await run.execute()).sources.questions).toMatchObject({ ok: true, count: 1 });
    events.push({ id: 12, type: "ask.answered", kind: "question", project: "SAMPLE" });
    details.push({ id: 12, at, item: first, state: "closed" });
    expect((await run.execute()).sources.questions).toMatchObject({ ok: false });
    expect((await run.execute()).sources.questions).toMatchObject({ ok: true, count: 0 });
    expect((await run.execute()).sources.questions).toMatchObject({ ok: true, count: 0 });
    expect(run.notices).toEqual(["source_unreadable"]);
  });

  test("a failed delivery survives the wake and is retried once after another source is read", async () => {
    const observed: string[] = [];
    const approved = { ...second, item: "dispatch://SAMPLE-7/ask/approval" };
    const run = fixture({
      waiting: [{ ok: false, error: "Questions returned 503" }],
      otherSources: [
        {
          kind: "approvals",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 1, items: [approved] }),
          full: async () => ({ ok: true, count: 1, items: [approved] }),
        },
      ],
      async sendReport({ message }) {
        observed.push(message);
        if (observed.length === 1) throw new Error("Envoy could not deliver");
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    });

    const firstWake = await run.execute();
    expect(firstWake.wake).toBeString();
    expect(firstWake.work.map(({ item }) => item)).toEqual([approved.item]);
    expect(run.records).toContainEqual(
      expect.objectContaining({
        type: "report",
        state: "delivery_failed",
        delivery_errors: [expect.stringContaining("Envoy could not deliver")],
      })
    );
    await run.execute();
    await run.execute();
    expect(observed).toEqual([expect.stringContaining("Questions returned 503"), observed[0]]);
  });

  test("runs the full reconcile on startup and reports an item hidden from both faster paths", async () => {
    const late = { ...first, arrived: "2026-12-29T07:00:00.000Z" };
    const run = fixture({
      records: [{ ...start, event_cursor: 10 }],
      waiting: [{ ok: false, error: "503" }],
      full: { ok: true, count: 1, items: [late] },
    });
    expect((await run.execute()).work.map(({ item }) => item)).toEqual([first.item]);
    expect(run.calls[0]).toBe("waiting");
    expect(run.calls.slice(1).sort()).toEqual(["events:10", "full"]);
    expect(run.notices).toEqual([
      "source_unreadable",
      "missed_event",
      "late_discovery",
      "queue_wait",
    ]);
    expect(run.records.find((entry) => entry.type === "found")?.found_by).toBe("reconcile");
  });

  test("includes an interrupted judge and leaves a running one in flight", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "found", kind: "questions", id: "first-found", at, ...first },
        { type: "found", kind: "questions", id: "second-found", at, ...second },
        {
          type: "judging",
          kind: "questions",
          id: "first-judging",
          at,
          ...first,
          judge_session: "interrupted",
          slot: 0,
        },
        {
          type: "judging",
          kind: "questions",
          id: "second-judging",
          at,
          ...second,
          judge_session: "still-running",
          slot: 1,
        },
      ],
      judgeRunning: (session) => session === "still-running",
    });
    const result = await run.execute();
    expect(result.running).toBe(1);
    expect(
      result.work.map(({ item, reason, judge_session }) => [item, reason, judge_session])
    ).toEqual([[first.item, "resume", "interrupted"]]);
  });

  test("reports the verdict deadline of a still running judge", async () => {
    const run = fixture({
      records: [
        ...fakeRecords,
        { type: "found", kind: "questions", id: "found", at, ...first, free_at: waited },
        {
          type: "judging",
          kind: "questions",
          id: "judging",
          at,
          ...first,
          judge_session: "still-running",
          slot: 0,
        },
      ],
      now: "2026-12-29T10:29:00.000Z",
      judgeRunning: () => true,
    });
    expect((await run.execute()).running).toBe(1);
    expect(run.notices).toContain("verdict_late");
  });

  test("finishes an exact hold when a restart left only its found entry", async () => {
    const run = fixture({
      records: [...fakeRecords, { type: "found", kind: "questions", id: "found", at, ...first }],
      waiting: [{ ok: true, count: 1, items: [first] }],
      alwaysAsk: [first.item],
    });
    expect((await run.execute()).work).toEqual([]);
    expect(
      run.records
        .filter((entry) => entry.type === "verdict")
        .map(({ item, verdict }) => [item, verdict])
    ).toEqual([[first.item, "hold"]]);
  });
});

describe("source contract", () => {
  const delivery = { repository: "example/source", number: 7, at, action: "review_requested" };
  const review = { ...first, item: "https://github.com/example/source/pull/7", revision: "r7" };
  const nextAt = "2026-12-29T10:01:00.000Z";

  test("keeps readable siblings and resumes a partial waiting read", async () => {
    const scans: unknown[] = [];
    const run = fixture({
      source: {
        waiting: async (continuation) => {
          scans.push(continuation);
          return scans.length === 1
            ? {
                ok: true,
                count: 1,
                items: [first],
                partial: {
                  unread: ["north"],
                  failures: ["north was unavailable"],
                  continuation: { page: 2 },
                },
              }
            : { ok: true, count: 1, items: [second] };
        },
      },
    });
    const partial = await run.execute();
    expect(partial.work.map(({ item }) => item)).toEqual([first.item]);
    expect(partial.sources.questions.partial).toEqual({
      unread: ["north"],
      failures: ["north was unavailable"],
      continuation: { page: 2 },
    });
    expect(partial.reports.some(({ message }) => message.includes("north was unavailable"))).toBe(
      true
    );
    expect((await run.execute(nextAt)).work.map(({ item }) => item)).toContain(second.item);
    expect(scans).toEqual([undefined, { page: 2 }]);
  });

  test("resumes an incomplete full scan even after a recent full scan", async () => {
    const scans: unknown[] = [];
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          type: "wake",
          kind: "proxy",
          id: "partial-full",
          at,
          full: false,
          sources: {
            questions: {
              ok: true,
              count: 0,
              reconcile: {
                ok: true,
                count: 0,
                partial: { unread: ["north"], continuation: 2 },
              },
            },
          },
        },
      ],
      source: {
        full: async (continuation) => {
          scans.push(continuation);
          return { ok: true, count: 1, items: [second] };
        },
      },
    });
    expect((await run.execute(nextAt)).work.map(({ item }) => item)).toEqual([second.item]);
    expect(scans).toEqual([2]);
    expect(run.records.at(-1)?.full_sources).toEqual(["questions"]);
  });

  test("uses the same waiting read for a full scan and marks only complete results full", async () => {
    let waiting = 0;
    const run = fixture({
      records: fakeRecords.slice(0, 2),
      source: {
        fullFromWaiting: true,
        waiting: async () =>
          ++waiting === 1
            ? { ok: true, count: 0, items: [], partial: { unread: ["north"] } }
            : { ok: true, count: 0, items: [], emptyConfirmed: true },
        full: async () => {
          throw new Error("The shared full scan started another read");
        },
      },
    });
    await run.execute();
    expect(run.records.at(-1)?.full_sources).toEqual([]);
    await run.execute(nextAt);
    expect(run.records.at(-1)?.full_sources).toEqual(["questions"]);
    expect(waiting).toBe(2);
  });

  test("passes named history separately from a periodic scan token", async () => {
    const received: unknown[] = [];
    const run = fixture({
      records: [
        ...fakeRecords,
        {
          type: "wake",
          kind: "proxy",
          id: "scan",
          at,
          sources: { code_owner_reviews: { ok: true, count: 1 } },
        },
        {
          type: "wake",
          kind: "proxy",
          id: "absorbed-named",
          at,
          source_named_history: { kind: "code_owner_reviews", item: second.item, continuation: 4 },
        },
        {
          type: "wake",
          kind: "proxy",
          id: "partial-scan",
          at,
          sources: {
            code_owner_reviews: {
              ok: true,
              count: 0,
              partial: { unread: ["north"], continuation: "scan-page" },
            },
          },
        },
        {
          type: "wake",
          kind: "proxy",
          id: "new-named",
          at,
          source_named_history: {
            kind: "code_owner_reviews",
            item: review.item,
            revision: review.revision,
            continuation: { page: 2 },
          },
        },
      ],
      source: {
        kind: "code_owner_reviews",
        waiting: async (scan, _observe, named) => {
          received.push([scan, named]);
          return { ok: true, count: 1, items: [review] };
        },
      },
    });
    await run.execute(nextAt);
    expect(received[0]).toEqual(["scan-page", { [review.item]: { page: 2 } }]);
    expect(run.records.find(({ type }) => type === "found")).toMatchObject({
      item: review.item,
      found_by: "event",
    });
    expect(run.notices).not.toContain("missed_event");
  });

  test("restores a named continuation and promotes the same revision to its known arrival", async () => {
    const received: unknown[] = [];
    const sourceItem = review.item.replace("/example/source/", "/Example/Source/");
    const run = fixture({
      githubDelivery: delivery,
      source: {
        kind: "code_owner_reviews",
        namedRead: () => ({
          item: review.item,
          matchesItem: (item) => item.toLowerCase() === review.item,
          projectScope: "example/source",
          read: async (continuation) => {
            received.push(continuation);
            return received.length === 1
              ? {
                  item: {
                    ...review,
                    item: sourceItem,
                    arrived: null,
                    observed_at: at,
                    observation_source: "event",
                  },
                  projectAmbiguity: ["SAMPLE", "SECOND"],
                  continuation: { page: 2 },
                }
              : { item: { ...review, item: sourceItem } };
          },
        }),
      },
    });
    await run.execute();
    expect(run.records.at(-1)).toMatchObject({
      project_ambiguities: { "example/source": ["SAMPLE", "SECOND"] },
      source_named_history: { item: review.item, revision: "r7", continuation: { page: 2 } },
    });
    await run.execute(nextAt);
    expect(received).toEqual([undefined, { page: 2 }]);
    expect(run.records.filter(({ type }) => type === "found")).toMatchObject([
      { item: sourceItem, arrived: null, reason: "new", found_by: "event" },
      { item: sourceItem, arrived: waited, reason: "new", found_by: "event" },
    ]);
    expect(run.records.at(-1)?.source_named_history).toMatchObject({ continuation: null });
  });

  test("keeps an exact failed read open until receipt and only reopens it after exact recovery", async () => {
    let phase: "failed" | "other succeeded" | "recovered" = "failed";
    const sent: string[] = [];
    const request = "GET /items?page=2";
    const run = fixture({
      source: {
        waiting: async (_continuation, observe) => {
          if (phase === "failed") {
            observe?.({ request, item: first.item, error: "page is unavailable" });
            observe?.({ request, item: first.item });
          } else {
            observe?.({ request, item: phase === "recovered" ? first.item : second.item });
          }
          return { ok: true, count: 0, items: [], emptyConfirmed: true };
        },
      },
      sendReport: async ({ type, key }) => {
        if (type === "source_unreadable" && key) sent.push(key);
        return {
          ownerDelivered: sent.length > 1,
          ownerReceipt: sent.length > 1 ? `receipt-${sent.length}` : undefined,
          pending: [],
          errors: [],
        };
      },
    });
    await run.execute();
    expect(sent).toHaveLength(1);
    expect(run.records.at(-1)?.source_read_recoveries).toBeUndefined();
    await run.execute(nextAt);
    expect(sent).toEqual([sent[0], sent[0]]);
    phase = "other succeeded";
    await run.execute();
    phase = "failed";
    await run.execute(nextAt);
    expect(sent).toHaveLength(2);
    phase = "recovered";
    await run.execute();
    expect(run.records.at(-1)?.source_read_recoveries).toHaveLength(1);
    phase = "failed";
    await run.execute(nextAt);
    expect(sent).toHaveLength(3);
    expect(sent[2]).not.toBe(sent[0]);
  });

  test("retries the saved source notice when a failed read changes its error", async () => {
    const sent: { key?: string; at: string; message: string; retry: boolean }[] = [];
    let error = "HTTP 503";
    const run = fixture({
      githubDelivery: delivery,
      source: {
        kind: "code_owner_reviews",
        namedRead: () => ({
          item: review.item,
          read: async () => ({ item: null, failure: error }),
        }),
      },
      sendReport: async ({ key, at, message }, previous) => {
        sent.push({ key, at, message, retry: previous !== undefined });
        return {
          ownerDelivered: previous !== undefined,
          ownerReceipt: previous && "receipt",
          deliveryKey: key,
          pending: previous ? [] : ["owner"],
          errors: previous ? [] : ["No confirmed receipt"],
        };
      },
    });
    await run.execute();
    error = "Unreadable history";
    await run.execute(nextAt);
    expect(sent).toEqual([sent[0], { ...sent[0], retry: true }]);
    expect(sent[0]?.message).toContain("HTTP 503");
  });

  test("separate failed requests for one item get separate notices", async () => {
    await withReceiptConfig(async (config) => {
      const sent: string[] = [];
      let request = "GET /first";
      const run = fixture({
        config,
        githubDelivery: delivery,
        source: {
          kind: "code_owner_reviews",
          namedRead: () => ({
            item: review.item,
            read: async (_continuation, observe) => {
              observe?.({ request, error: "Unavailable" });
              return { item: null, failure: "Unavailable" };
            },
          }),
        },
        sendReport: async ({ message }, previous) => {
          sent.push(message);
          return {
            ownerDelivered: true,
            ownerReceipt: `receipt-${sent.length}`,
            deliveryKey: previous?.deliveryKey,
            pending: [],
            errors: [],
          };
        },
      });
      await run.execute();
      request = "GET /second";
      await run.execute(nextAt);
      expect(sent).toEqual([
        expect.stringContaining("GET /first"),
        expect.stringContaining("GET /second"),
      ]);
      expect(sent[1]).not.toContain("GET /first");
    });
  });

  test("a confirmed batch closes only the named report occurrence", async () => {
    const run = fixture({
      source: {
        waiting: async (_continuation, observe) => {
          observe?.({ request: "GET /items", error: "the listing is unavailable" });
          return { ok: false, error: "the listing is unavailable" };
        },
      },
      sendReport: async () => ({ ownerDelivered: false, pending: [], errors: [] }),
    });
    const firstWake = await run.execute();
    expect(firstWake.reports).toHaveLength(1);
    const attempt = run.records.find(({ type }) => type === "report");
    expect(attempt?.attempted_key).toBe(firstWake.reports[0]?.key);
    const batch = { type: "report", kind: "proxy", at, owner_receipt: "confirmed-batch" };
    run.records.push({ ...batch, id: "other-batch", report_batch_members: ["other-report"] });
    expect((await run.execute(nextAt)).reports).toHaveLength(1);
    run.records.push({ ...batch, id: "matching-batch", report_batch_members: [attempt?.id] });
    expect((await run.execute(nextAt)).reports).toEqual([]);
  });

  test("keeps named progress when a later wake starts no request", async () => {
    const tokens: unknown[] = [];
    const run = fixture({
      githubDelivery: delivery,
      source: {
        kind: "code_owner_reviews",
        namedRead: () => ({
          item: review.item,
          read: async (token) => {
            tokens.push(token);
            if (tokens.length === 1) return { item: null, continuation: { page: 3 } };
            if (tokens.length === 2) return undefined;
            return { item: review };
          },
        }),
      },
    });
    await run.execute();
    expect((await run.execute(nextAt)).reports).toEqual([]);
    expect(run.records.at(-1)?.source_named_history).toBeUndefined();
    expect((await run.execute(nextAt)).work.map(({ item }) => item)).toEqual([review.item]);
    expect(tokens).toEqual([undefined, { page: 3 }, { page: 3 }]);
  });

  test.each([
    ["the same item", review.item, 2, 1],
    ["another item", second.item, 3, 2],
  ] as const)(
    "suppresses a named fallback only for a matching observed failure on %s",
    async (_, observedItem, total, historyCount) => {
      const run = fixture({
        githubDelivery: delivery,
        source: {
          kind: "code_owner_reviews",
          namedRead: () => ({
            item: review.item,
            read: async (_continuation, observe) => {
              observe?.({
                request: "GET /history?page=2",
                item: observedItem,
                error: "history is unavailable",
              });
              observe?.({ request: "GET /check", error: "check is unavailable" });
              return { item: null, failure: "history is unavailable", continuation: { page: 2 } };
            },
          }),
        },
      });
      const result = await run.execute();
      const messages = result.reports
        .filter(({ type }) => type === "source_unreadable")
        .map(({ message }) => message);
      expect(messages).toHaveLength(total);
      expect(messages.filter((message) => message.includes("history is unavailable"))).toHaveLength(
        historyCount
      );
      expect(messages.filter((message) => message.includes("check is unavailable"))).toHaveLength(
        1
      );
    }
  );
});
