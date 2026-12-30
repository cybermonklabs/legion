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
    otherSources?: WakeScope[];
    sendReport?: WakeRuntime["report"];
    reportActiveGrants?: WakeRuntime["reportActiveGrants"];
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
        readGitHubEvent: async (event) => {
          calls.push(event);
          return item;
        },
      },
    });
    const result = await run.execute();
    expect(calls).toEqual([delivery]);
    expect(run.calls).toEqual([]);
    expect(result.cursor).toBe(10);
    expect(result.work.map((work) => work.item)).toEqual([item.item]);
    expect(run.records.find((record) => record.type === "found")?.found_by).toBe("event");
  });

  test("coalesces direct review failures per pull request and starts a new condition after recovery", async () => {
    const delivery = { repository: "example/release", number: 7, at, action: "review_requested" };
    let error: string | undefined = "Review read refused";
    let completedAt = at;
    const options: Parameters<typeof fixture>[0] = {
      githubDelivery: delivery,
      clock: () => new Date(completedAt),
      source: {
        kind: "code_owner_reviews",
        async readGitHubEvent(event) {
          if (
            event.repository.toLowerCase() === delivery.repository &&
            event.number === delivery.number &&
            error
          )
            throw new Error(error);
          return null;
        },
      },
      sendReport: async (_report, previous) =>
        previous || completedAt !== "2026-12-29T10:01:00.250Z"
          ? { ownerDelivered: true, errors: [], pending: [] }
          : { ownerDelivered: false, errors: ["Fixture refused delivery"], pending: ["owner"] },
    };
    const run = fixture(options);
    const wake = (minute: number) => {
      const now = Date.parse(at) + minute * 60_000;
      completedAt = new Date(now + 250).toISOString();
      return run.execute(new Date(now).toISOString());
    };

    const initial = await wake(1);
    options.githubDelivery = { ...delivery, number: 8 };
    const otherPull = await wake(2);
    options.githubDelivery = { ...delivery, repository: "example/another" };
    const otherRepository = await wake(3);
    options.githubDelivery = { ...delivery, repository: "Example/Release", action: "synchronize" };
    error = "Review timed out instead";
    const repeated = await wake(4);
    options.githubDelivery = undefined;
    const unobserved = await wake(5);
    options.githubDelivery = delivery;
    const stillFailing = await wake(6);
    error = undefined;
    const recovered = await wake(7);
    error = "Review read refused";
    const renewed = await wake(8);

    expect(
      [
        initial,
        otherPull,
        otherRepository,
        repeated,
        unobserved,
        stillFailing,
        recovered,
        renewed,
      ].map(({ reports }) => reports.map(({ type }) => type))
    ).toEqual([
      ["source_unreadable"],
      ["source_unreadable"],
      [],
      ["source_unreadable_twice"],
      [],
      [],
      [],
      ["source_unreadable"],
    ]);
    const firstFailure = initial.reports[0];
    const firstAttempt = run.records.find(({ type }) => type === "report");
    expect(firstFailure).toMatchObject({ at: "2026-12-29T10:01:00.250Z", key: expect.any(String) });
    expect(otherPull.reports[0]).toEqual(firstFailure);
    expect(
      run.records.find(({ report_retry_of }) => report_retry_of === firstAttempt?.id)
    ).toMatchObject({ attempted_key: firstFailure?.key, owner_delivered: true });
    expect(repeated.reports[0]?.message).toContain("Review timed out instead");
    expect(renewed.reports[0]?.key).not.toBe(firstFailure?.key);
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
          readGitHubEvent: async () => null,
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

  test("coalesces queue scope failures per kind until all attempted reads succeed", async () => {
    let failedItem: string | undefined = second.item;
    let enabled = true;
    const checked: string[] = [];
    const run = fixture({
      records: [
        ...fakeRecords,
        { ...first, type: "found", id: "first", kind: "questions", at },
        { ...second, type: "found", id: "second", kind: "questions", at },
      ],
      waiting: [{ ok: false, error: "Waiting read unavailable" }],
      source: {
        mode: () => (enabled ? "shadow" : "off"),
        async allowsWork(item) {
          checked.push(item);
          if (item === failedItem) throw new Error(`Scope unavailable for ${item}`);
          return false;
        },
      },
    });
    const wake = (minute: number) =>
      run.execute(new Date(Date.parse(at) + minute * 60_000).toISOString());

    const initial = await wake(1);
    enabled = false;
    const unobserved = await wake(2);
    enabled = true;
    failedItem = first.item;
    const repeated = await wake(3);
    expect(checked).toEqual([first.item, second.item, first.item]);
    failedItem = second.item;
    const stillFailing = await wake(4);
    failedItem = undefined;
    const recovered = await wake(5);
    failedItem = first.item;
    const renewed = await wake(6);

    expect(
      [initial, unobserved, repeated, stillFailing, recovered, renewed].map(({ reports }) =>
        reports.map(({ type }) => type)
      )
    ).toEqual([
      ["source_unreadable", "source_unreadable"],
      [],
      ["source_unreadable_twice"],
      [],
      [],
      ["source_unreadable"],
    ]);
    expect(initial.reports.map(({ message }) => message)).toEqual([
      expect.stringContaining("Waiting read unavailable"),
      expect.stringContaining(second.item),
    ]);
    expect(repeated.reports[0]?.message).toContain(first.item);
    expect(renewed.reports[0]?.key).not.toBe(initial.reports[1]?.key);
  });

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
        readGitHubEvent: async () => item,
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

  test("escalates a source failing on consecutive wakes even when its error changes", async () => {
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
    expect(run.notices).toEqual(["source_unreadable", "source_unreadable_twice"]);
    expect(result.reports.map(({ message }) => message)).toEqual([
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
