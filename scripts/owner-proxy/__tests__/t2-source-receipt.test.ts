import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { readDispatchInbox } from "../../../skills/owner-proxy/scripts/kinds/dispatch/inbox-source.ts";
import { createDispatchKindSources } from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type {
  SourceItem,
  SourceResult,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { runReportPath } from "../../../skills/owner-proxy/scripts/lib/run-report-file.ts";
import { WakeSourceCheckpoints } from "../../../skills/owner-proxy/scripts/lib/wake-checkpoint.ts";
import {
  runWake,
  scopeSource,
  type WakeEntry,
  type WakeResult,
  type WakeRuntime,
  type WakeScope,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";
import { corruptReceipt, savedReceipt, withReceiptConfig } from "./fixtures/t2-source-inputs.ts";

const start = "2026-12-30T08:59:00.000Z";
const at = "2026-12-30T09:00:00.000Z";
const received = "2026-12-30T09:00:01.000Z";
const next = "2026-12-30T09:05:00.000Z";
const later = "2026-12-30T09:10:00.000Z";
const id = "da5d83c6-9b21-4bde-9429-1d4c9310d66a";
const item = `dispatch://PROBE-1/ask/${id}`;
const empty: SourceResult = { ok: true, count: 0, items: [], emptyConfirmed: true };
const receipt = "dispatch://PROBE-2/comment/synthetic-receipt";

interface ReceiptWake {
  records: WakeEntry[];
  plannedNotices: boolean;
  delivered: ProxyFailure[];
  execute(now: string, overrides?: Partial<WakeRuntime>): Promise<WakeResult>;
}

function fixture(config?: ProxyConfig): ReceiptWake {
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at: start, event_cursor: 10 },
    { type: "cursor", kind: "proxy", id: "cursor", at: start, cursor: 10, verified: true },
    { type: "wake", kind: "proxy", id: "prior-wake", at: start, full: true },
  ];
  const delivered: ProxyFailure[] = [];
  const execute = (now: string, overrides: Partial<WakeRuntime> = {}) =>
    runWake({
      now: new Date(now),
      records: [...records],
      config,
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => empty,
          full: async () => empty,
        },
      ],
      dispatch: { head: async () => 10, events: async () => [] },
      append: async (fields) => {
        const entry = { ...fields, id: `record-${records.length}`, at: now } as WakeEntry;
        records.push(entry);
        return entry;
      },
      report: async (failure, previous) => {
        delivered.push(failure);
        return {
          ...previous,
          ownerDelivered: true,
          ownerReceipt: receipt,
          pending: [],
          errors: [],
        };
      },
      alwaysAsk: [],
      ...overrides,
    });
  return { delivered, records, execute, plannedNotices: config !== undefined };
}

test.each(["deadline", "HTTP 503"])(
  "a completed waiting page survives a second page stopped by %s",
  async (stop) => {
    await withReceiptConfig(async (config) => {
      const wake = fixture(config);
      const route = "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200";
      const requests: string[] = [];
      let elapsed = 0;
      let clock = at;
      let savedBeforeSuccessor = false;
      const waiting = {
        id,
        kind: "question",
        project: "PROBE",
        issue_key: "PROBE-1",
        state: "open",
        waiting_on: "human",
        created_at: start,
        last_reply: null,
      };
      const off = {
        ...waiting,
        id: "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa",
        project: "OTHER",
        issue_key: "OTHER-1",
      };
      const [, questions] = createDispatchKindSources(async (_config, path, asOf, observe) => {
        requests.push(path);
        expect(asOf).toBeUndefined();
        if (requests.length === 1) {
          clock = received;
          observe?.(received);
          return { items: [waiting, ...Array(199).fill(off)], total: 201, limit: 200, offset: 0 };
        }
        savedBeforeSuccessor = wake.records.some(({ type }) => type === "source_read");
        if (stop === "HTTP 503") throw new Error("HTTP 503 on the second waiting page");
        elapsed = 235_000;
        return { items: [off], total: 201, limit: 200, offset: 200 };
      });
      const scope = scopeSource(
        questions,
        config,
        () => [],
        async () => new Set<string>(),
        undefined
      );
      if (!scope) throw new Error("Missing questions scope");
      const first = await wake.execute(at, {
        clock: () => new Date(clock),
        monotonicNow: () => elapsed,
        deadlineMs: 235_000,
        sources: [scope],
      });
      const checkpoint = wake.records.find(({ type }) => type === "source_read");
      expect(checkpoint, "the first page must be durable before its successor").toMatchObject({
        kind: "questions",
        observations: {
          path: "waiting_read",
          at: received,
          startedAt: at,
          items: [{ item, source_observed_at: received }],
        },
      });
      expect(savedBeforeSuccessor).toBe(true);
      expect(requests).toEqual([route, `${route}&offset=200`]);
      if (stop === "HTTP 503") {
        expect(first.sources.questions).toMatchObject({ ok: false, count: 1 });
        expect(first.sources.questions?.emptyConfirmed).toBeUndefined();
        expect(first.work.map((work) => work.item)).toEqual([item]);
        return;
      }
      expect(first).toMatchObject({ deadline_exceeded: true, wake: null, sources: {}, work: [] });
      expect(wake.records.filter(({ type }) => type === "wake").map(({ id }) => id)).toEqual([
        "prior-wake",
      ]);
      expect(wake.records.some(({ type }) => type === "found")).toBe(false);

      const [, coldQuestions] = createDispatchKindSources(async (_config, path) => {
        expect(path).toBe(route);
        return { items: [], total: 0, limit: 200, offset: 0 };
      });
      const coldScope = scopeSource(
        coldQuestions,
        config,
        () => [],
        async () => new Set<string>(),
        undefined
      );
      if (!coldScope) throw new Error("Missing cold questions scope");
      const recovered = await wake.execute(next, { sources: [coldScope] });
      expect(recovered.sources.questions).toMatchObject({ ok: true, count: 0 });
      expect(recovered.work.map((work) => work.item)).toEqual([item]);
      expect(wake.records.find(({ type }) => type === "found")).toMatchObject({
        item,
        found_by: "waiting_read",
        source_observed_at: received,
      });
      expect(wake.records.find(({ id }) => id === recovered.wake)?.source_checkpoints).toContain(
        checkpoint?.id
      );
    });
  }
);

test("the wake reports an unknown kind query with no unfiltered retry or off kind request", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    const requests: string[] = [];
    const sources = createDispatchKindSources(async (_, path) => {
      requests.push(path);
      throw new Error("HTTP 400 QUERY_KEY_UNKNOWN: kind");
    }).map((source) =>
      scopeSource(
        source,
        config,
        () => [],
        async () => new Set(),
        undefined
      )
    );
    const result = await wake.execute(at, {
      sources: sources.filter((source): source is WakeScope => source !== undefined),
    });
    expect(requests).toEqual(["/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200"]);
    expect(result.sources.questions).toMatchObject({
      ok: false,
      error: expect.stringContaining("HTTP 400 QUERY_KEY_UNKNOWN"),
    });
    expect(result.sources.approvals).toBeUndefined();
    expect(result.work).toEqual([]);
  });
});

test("a concurrent gap page can persist an observation after the waiting checkpoint fails", async () => {
  const scope: WakeScope = {
    kind: "questions",
    mode: () => "shadow",
    waiting: async () => empty,
    full: async () => empty,
  };
  const { promise: firstWrite, reject } = Promise.withResolvers<WakeEntry>();
  const { promise: writeStarted, resolve: startWrite } = Promise.withResolvers<void>();
  const records: WakeEntry[] = [];
  let writes = 0;
  const state = new WakeState({
    now: new Date(at),
    records,
    sources: [scope],
    alwaysAsk: [],
    append: async (fields) => {
      writes++;
      if (writes === 1) {
        startWrite();
        return firstWrite;
      }
      const stored = { ...fields, id: "saved-gap", at };
      records.push(stored);
      return stored;
    },
    report: async () => {
      throw new Error("Unexpected report");
    },
  });
  const checkpoints = new WakeSourceCheckpoints(state);
  const rows = [{ item, project: "PROBE", revision: 1, arrived: start }];
  const waiting = checkpoints
    .save(scope, "waiting_read", at, rows)
    .catch((error: unknown) => error);
  await writeStarted;
  const gap = checkpoints.save(scope, "gap", received, rows);
  reject(new Error("The waiting checkpoint append failed"));
  expect(await waiting).toMatchObject({ message: "The waiting checkpoint append failed" });
  await gap;
  expect(checkpoints.ids).toEqual(["saved-gap"]);
  expect(records).toMatchObject([{ observations: { path: "gap", items: rows } }]);
});

test("sends one closure notice and records all 18 items under the original source outage", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture({ ...config, report_ceiling: 20 });
    const restoredAt = "2026-12-30T09:15:00.000Z";
    const recovered: SourceItem[] = Array.from({ length: 18 }, (_, index) => ({
      item: `dispatch://PROBE-${index + 1}/ask/${id}`,
      project: "PROBE",
      revision: 1,
      arrived: received,
    }));
    const error = "The question source credential was rejected";
    const changedError = `${error} (request synthetic-3)`;
    const sources = (result: SourceResult): WakeRuntime["sources"] => [
      {
        kind: "questions",
        mode: () => "shadow",
        waiting: async () => result,
        full: async () => empty,
        fromEvent: async () => null,
      },
    ];
    for (const [index, time] of [at, next, later].entries()) {
      await wake.execute(time, {
        sources: sources({ ok: false, error: index === 2 ? changedError : error }),
      });
      expect(wake.delivered.map(({ type }) => type)).toEqual(
        index === 0 ? ["source_unreadable"] : ["source_unreadable", "source_unreadable_twice"]
      );
    }
    const failures = wake.records.filter(
      ({ failure_type, state }) => failure_type === "source_unreadable" && state === "observed"
    );
    expect(failures.map(({ failure_at }) => failure_at)).toEqual([at, next, later]);
    expect(new Set(failures.map(({ report_notice_key }) => report_notice_key)).size).toBe(1);
    expect(failures[2]?.message).toContain(changedError);
    await wake.execute(restoredAt, {
      sources: sources({ ok: true, count: recovered.length, items: recovered }),
    });
    const outage = wake.records.find(
      ({ failure_type, state }) => failure_type === "source_unreadable" && state === "observed"
    );
    expect(outage?.report_cause).toBeString();
    expect(outage?.report_notice_key).toBeString();
    const misses = wake.records.filter(
      ({ failure_type, state }) => failure_type === "missed_event" && state === "observed"
    );
    expect(
      misses.map(({ failure_item, failure_at, report_cause, report_notice_key }) => ({
        item: failure_item,
        at: failure_at,
        cause: report_cause,
        notice: report_notice_key,
      }))
    ).toEqual(
      recovered.map(({ item }) => ({
        item,
        at: restoredAt,
        cause: outage?.report_cause,
        notice: outage?.report_notice_key,
      }))
    );
    expect(wake.delivered.map(({ type }) => type)).toEqual([
      "source_unreadable",
      "source_unreadable_twice",
      "source_recovered",
    ]);
    const closure = wake.delivered[2];
    expect(closure?.key).not.toBe(outage?.report_notice_key);
    for (const { item } of recovered) expect(closure?.message).toContain(item);
    await wake.execute("2026-12-30T09:20:00.000Z", {
      sources: sources({ ok: true, count: recovered.length, items: recovered }),
    });
    expect(wake.delivered).toHaveLength(3);
  });
});

test.each([
  { name: "503", cause: "HTTP 503 from the first Inbox read", partial: false },
  { name: "malformed sibling", cause: "Dispatch returned an invalid ask arrival", partial: true },
])(
  "keeps the original $name notice and any valid sibling across a replay cut",
  async ({ cause, partial }) => {
    await withReceiptConfig(async (config) => {
      const wake = fixture(config);
      let elapsed = 0;
      let clock = at;
      let reads = 0;
      let replayed = false;
      const row = {
        id,
        kind: "question",
        project: "PROBE",
        issue_key: "PROBE-1",
        created_at: start,
        edited_at: start,
        last_reply: null,
      };
      let cutFailure: unknown;
      const interrupted = await wake
        .execute(at, {
          clock: () => new Date(clock),
          monotonicNow: () => elapsed,
          deadlineMs: 235_000,
          sources: [
            {
              kind: "questions",
              mode: () => "shadow",
              full: async () => empty,
              fromEvent: async () => null,
              waiting: () =>
                readDispatchInbox(
                  async (_config, path) => {
                    expect(path).toBe(
                      "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200"
                    );
                    reads++;
                    clock = received;
                    if (!partial) throw new Error(cause);
                    return {
                      items: [{ ...row, created_at: null }, row],
                      total: 2,
                      limit: 200,
                      offset: 0,
                    };
                  },
                  { config },
                  "question"
                ),
            },
          ],
          dispatch: {
            head: async () => 10,
            events: async () => {
              const { promise, resolve } = Promise.withResolvers<void>();
              setImmediate(resolve);
              await promise;
              replayed = true;
              elapsed = 235_000;
              return [];
            },
          },
          append: async (fields) => {
            throw new Error(`The ledger cannot complete ${fields.type} before the cut`);
          },
          report: async () => ({
            ownerDelivered: false,
            pending: ["owner"],
            errors: ["The cut prevented delivery"],
          }),
        })
        .catch((error: unknown) => {
          cutFailure = error;
          return undefined;
        });

      const sourceFailure = partial
        ? cause
        : `/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200: ${cause}`;
      const notice = {
        type: "source_unreadable",
        kind: "questions",
        at: received,
        sourceFailure,
        message: `The questions waiting_read read failed: ${sourceFailure}`,
      };
      const otherLedger = fixture({ ...config, ledger: "dispatch://OTHER" });
      const isolated = await otherLedger.execute(next);
      expect(otherLedger.delivered).toEqual([]);
      expect(isolated.work).toEqual([]);

      const originalKey = `source_unreadable:${at}:${sourceFailure}`;
      let beforeReplay: Array<{ failure?: ProxyFailure }> = [];
      let deliveredBeforeReplay = -1;
      const recovered = await wake.execute(next, {
        sources: [
          {
            kind: "questions",
            mode: () => "shadow",
            waiting: async () => empty,
            full: async () => empty,
            fromEvent: async () => null,
          },
        ],
        dispatch: {
          head: async () => 10,
          events: async () => {
            deliveredBeforeReplay = wake.delivered.length;
            beforeReplay = readFileSync(runReportPath(), "utf8")
              .trim()
              .split("\n")
              .map((line) => JSON.parse(line));
            return [];
          },
        },
      });
      expect(deliveredBeforeReplay).toBe(0);
      expect(
        beforeReplay.filter(({ failure }) => failure?.type === "source_unreadable")
      ).toMatchObject([{ failure: { ...notice, key: originalKey }, delivery_queued_at: next }]);
      expect(recovered.sources.questions).toMatchObject({ ok: true, count: 0 });
      const sent = wake.delivered.filter(({ type }) => type === "source_unreadable");
      expect(sent).toMatchObject([notice]);
      const deliveryKey = sent[0]?.key;
      expect(deliveryKey).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
      expect(
        wake.records.filter(({ failure_type }) => failure_type === "source_unreadable")
      ).toMatchObject([
        {
          state: "observed",
          failure_at: received,
          failure_key: originalKey,
          failure_kind: "questions",
          message: notice.message,
          report_notice_key: deliveryKey,
        },
        {
          state: "reported",
          failure_at: received,
          delivery_key: deliveryKey,
          owner_receipt: receipt,
        },
      ]);
      expect(recovered.work.map((work) => work.item)).toEqual(partial ? [item] : []);
      expect(cutFailure, "the first wake must reach replay before cutting").toBeUndefined();
      expect(reads).toBe(1);
      expect(replayed).toBe(true);
      expect(interrupted).toMatchObject({ deadline_exceeded: true, wake: null });
      if (partial) {
        expect(wake.records.filter(({ type }) => type === "found")).toMatchObject([
          { item, found_at: received, found_by: "waiting_read" },
        ]);
      }
      await wake.execute(later);
      expect(wake.delivered.filter(({ type }) => type === "source_unreadable")).toEqual(sent);
    });
  }
);

test("a late waiting response cannot reopen a revision superseded and closed during replay", async () => {
  const wake = fixture();
  const snapshot = Promise.withResolvers<SourceResult>();
  const old: SourceItem = { item, project: "PROBE", revision: 1, arrived: start };
  wake.records.push({
    ...old,
    id: "original",
    at: start,
    found_at: start,
    kind: "questions",
    type: "found",
  });
  const closedAt = "2026-12-30T09:00:02.000Z";
  const deliveredAt = "2026-12-30T09:00:03.000Z";
  let clock = at;
  const result = await wake.execute(at, {
    clock: () => new Date(clock),
    sources: [
      {
        kind: "questions",
        mode: () => "shadow",
        waiting: () => snapshot.promise,
        full: async () => empty,
        fromEvent: async () => ({
          id: 11,
          at: closedAt,
          item: { ...old, revision: 2 },
          state: "closed",
        }),
      },
    ],
    dispatch: {
      head: async () => 10,
      events: async () => [{ id: 11, kind: "question", type: "ask.answered", project: "PROBE" }],
    },
    append: async (fields) => {
      const entry = { ...fields, id: `record-${wake.records.length}`, at: clock } as WakeEntry;
      wake.records.push(entry);
      if (entry.type === "handled") {
        clock = deliveredAt;
        snapshot.resolve({ ok: true, count: 1, items: [old] });
      }
      return entry;
    },
  });
  expect(wake.records.filter(({ type }) => type === "handled")).toMatchObject([
    { item, revision: 2, state: "closed", event_at: closedAt },
  ]);
  expect(wake.delivered).toEqual([]);
  expect(
    wake.records.filter(({ type }) => type === "found").map(({ revision }) => revision)
  ).toEqual([1]);
  expect(result.work).toEqual([]);
});

const privateText = "fixture-private-malformed-row";
const valid: SourceItem = { item, project: "PROBE", revision: 1, arrived: start };
const offProject = { ...valid, item: `${item}-off`, project: "OTHER", arrived: privateText };
const questionSource: WakeScope = {
  kind: "questions",
  mode: (project) => (project === "OTHER" ? "off" : "shadow"),
  waiting: async () => empty,
  full: async () => empty,
};
const scopedSources = [questionSource];

async function expectDurableSourceRecovery(wake: ReceiptWake, expectedKind?: string) {
  const inputCount = wake.records.length;
  let blocked: unknown;
  const resumed = await wake.execute(next, { sources: scopedSources }).catch((error: unknown) => {
    blocked = error;
    return undefined;
  });
  expect(
    resumed?.work.map(({ item }) => item),
    "durable source valid sibling was blocked"
  ).toEqual([valid.item]);
  expect(blocked).toBeUndefined();
  let notices = wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable");
  expect(notices, "durable source diagnostic is missing").toHaveLength(1);
  expect(notices[0]?.kind).toBe(expectedKind);
  expect(notices[0]?.key).toBeTruthy();
  const reports = wake.records.filter(
    ({ failure_type }) => failure_type === "source_checkpoint_unreadable"
  );
  if (wake.plannedNotices) {
    expect(notices[0]?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
    expect(reports).toMatchObject([
      {
        state: "observed",
        report_notice_key: notices[0]?.key,
        report_occurrence: expect.any(String),
      },
      {
        state: "reported",
        delivery_key: notices[0]?.key,
        owner_receipt: receipt,
        report_batch_members: [reports[0]?.report_occurrence],
      },
    ]);
  } else {
    expect(reports).toMatchObject([{ failure_key: notices[0]?.key, owner_receipt: receipt }]);
  }
  const writes = wake.records.slice(inputCount);
  expect(JSON.stringify(writes)).not.toContain(privateText);
  expect(writes.filter(({ type }) => type === "found")).toMatchObject([
    { item: valid.item, project: "PROBE", arrived: valid.arrived },
  ]);
  await wake.execute(later, { sources: scopedSources });
  notices = wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable");
  expect(notices).toHaveLength(1);
}

test.each([
  { name: "invalid item", row: { ...valid, item: { marker: privateText } } },
  { name: "missing arrival or observation", row: { ...valid, arrived: null, marker: privateText } },
])("isolates a durable source row with $name", async ({ row }) => {
  const wake = fixture();
  wake.records.push({
    type: "source_read",
    kind: "questions",
    id: "old-observations",
    at,
    observations: { path: "waiting_read", at, items: [row, offProject, valid] },
  });
  await expectDurableSourceRecovery(wake, "questions");
  expect(wake.records.find(({ id }) => id === "old-observations")?.observations).toEqual({
    path: "waiting_read",
    at,
    items: [row, offProject, valid],
  });
});

test.each(["corrupt", "unsafe"] as const)(
  "isolates a %s durable source receipt",
  async (damage) => {
    await withReceiptConfig(async (config) => {
      const wake = fixture(config);
      const bad = corruptReceipt(config, damage, privateText);
      savedReceipt(config, "questions", at, [offProject, valid]);
      savedReceipt(config, "approvals", at, [{ ...valid, item: `${item}-off-kind` }]);
      await expectDurableSourceRecovery(wake);
      expect(bad()).toBe(privateText);
    });
  }
);

test("preserves a durable source receipt containing a malformed row after recovering its sibling", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    const contents = savedReceipt(config, "questions", at, [
      { ...valid, item: privateText },
      offProject,
      valid,
    ]);
    const original = contents();
    await expectDurableSourceRecovery(wake, "questions");
    expect(contents()).toBe(original);
  });
});

test("recovers a durable source observation when a deployment has no arrival time", async () => {
  const wake = fixture();
  const deployment = {
    item: "https://github.com/example/project/actions/runs/5",
    project: "PROBE",
    revision: 5,
    arrived: null,
    observed_at: at,
    observation_source: "/actions/runs/5/pending_deployments",
  };
  wake.records.push({
    type: "source_read",
    kind: "deployments",
    id: "old-deployment-observation",
    at,
    observations: { path: "waiting_read", at, items: [deployment] },
  });
  const resumed = await wake.execute(next, {
    sources: [
      {
        kind: "deployments",
        mode: () => "shadow",
        waiting: async () => empty,
        full: async () => empty,
      },
    ],
  });
  expect(resumed.work).toMatchObject([deployment]);
  expect(wake.delivered).toEqual([]);
});

test("recovers a usable durable source receipt before a malformed receipt of the same wake", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    savedReceipt(config, "questions", at, [valid]);
    const contents = savedReceipt(
      config,
      "questions",
      received,
      [{ ...valid, item: privateText }],
      at
    );
    const original = contents();
    await expectDurableSourceRecovery(wake, "questions");
    expect(contents()).toBe(original);
  });
});

test("isolates a freshly captured malformed source observation", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    const invalid = { ...valid, item: `${item}-invalid`, arrived: privateText };
    const firstWake = await wake
      .execute(at, {
        sources: [
          {
            ...questionSource,
            waiting: async () => ({ ok: true, count: 3, items: [invalid, offProject, valid] }),
          },
        ],
      })
      .catch(() => undefined);
    expect(firstWake?.work.map((work) => work.item)).toEqual([valid.item]);
    expect(firstWake?.sources.questions).toMatchObject({ ok: false, count: 1 });
    expect(
      wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable")
    ).toMatchObject([{ kind: "questions", at }]);
    const recovered = await wake.execute(next, { sources: scopedSources });
    expect(recovered.work.map((work) => work.item)).toEqual([valid.item]);
    expect(
      wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable")
    ).toHaveLength(1);
    expect(JSON.stringify(wake.records)).not.toContain(privateText);
  });
});

test("isolates a malformed GitHub review event before discovering a saved sibling", async () => {
  const wake = fixture();
  const good = { ...valid, item: "https://github.com/example/project/pull/12" };
  const bad = {
    ...valid,
    item: "https://github.com/example/project/pull/13",
    arrived: privateText,
  };
  wake.records.push({
    type: "source_read",
    kind: "code_owner_reviews",
    id: "saved-review",
    at,
    observations: { path: "event", at, items: [good] },
  });
  const result = await wake
    .execute(next, {
      githubDelivery: {
        repository: "example/project",
        number: 13,
        at: next,
        action: "review_requested",
      },
      sources: [
        {
          kind: "code_owner_reviews",
          mode: () => "shadow",
          waiting: async () => empty,
          full: async () => empty,
          namedRead: () => ({ item: bad.item, read: async () => ({ item: bad }) }),
        },
      ],
    })
    .catch(() => undefined);
  expect(result?.work.map((work) => work.item)).toEqual([good.item]);
  expect(
    wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable")
  ).toMatchObject([{ kind: "code_owner_reviews", at: next }]);
  expect(JSON.stringify(wake.records)).not.toContain(privateText);
});
