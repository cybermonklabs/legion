import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { readDispatchInbox } from "../../../skills/owner-proxy/scripts/kinds/dispatch/inbox-source.ts";
import type {
  SourceItem,
  SourceResult,
} from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import {
  runWake,
  type WakeEntry,
  type WakeResult,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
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
      report: async (failure) => {
        delivered.push(failure);
        return { ownerDelivered: true, ownerReceipt: receipt, pending: [], errors: [] };
      },
      alwaysAsk: [],
      ...overrides,
    });
  return { delivered, records, execute };
}

test.each([
  { name: "503", cause: "HTTP 503 from the first Inbox read", partial: false },
  { name: "malformed sibling", cause: "Dispatch returned an invalid ask arrival", partial: true },
])(
  "keeps the original $name notice and any valid sibling across a replay cut",
  async ({ cause, partial }) => {
    const directory = mkdtempSync(join(tmpdir(), "owner-proxy-source-receipt-"));
    const path = join(directory, "owner-proxy.yaml");
    try {
      writeFileSync(
        path,
        `owner: {email: owner@example.org, github: owner}
ledger: dispatch://PROBE
report_to: dispatch://PROBE-2
model: fixture
kinds: {approvals: off, questions: shadow, code_owner_reviews: off, deployments: off}
`
      );
      const config = loadConfig(path);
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
                  async () => {
                    reads++;
                    clock = received;
                    if (!partial) throw new Error(cause);
                    return [{ ...row, created_at: null }, row];
                  },
                  { config },
                  "question",
                  true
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

      const notice = {
        type: "source_unreadable",
        kind: "questions",
        at: received,
        key: `source_unreadable:${at}:${cause}`,
        message: `The questions waiting_read read failed: ${cause}`,
      };
      const otherLedger = fixture({ ...config, ledger: "dispatch://OTHER" });
      const isolated = await otherLedger.execute(next);
      expect(otherLedger.delivered).toEqual([]);
      expect(isolated.work).toEqual([]);

      let beforeReplay: ProxyFailure[] = [];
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
            beforeReplay = [...wake.delivered];
            return [];
          },
        },
      });
      expect(beforeReplay).toMatchObject([notice]);
      expect(recovered.sources.questions).toMatchObject({ ok: true, count: 0 });
      expect(wake.delivered.filter(({ type }) => type === "source_unreadable")).toMatchObject([
        notice,
      ]);
      expect(
        wake.records.filter(({ failure_type }) => failure_type === "source_unreadable")
      ).toMatchObject([
        {
          failure_at: received,
          failure_key: notice.key,
          failure_kind: "questions",
          message: notice.message,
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
      expect(wake.delivered.filter(({ type }) => type === "source_unreadable")).toMatchObject([
        notice,
      ]);
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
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
const scopedSources: WakeRuntime["sources"] = [
  {
    kind: "questions",
    mode: (project) => (project === "OTHER" ? "off" : "shadow"),
    waiting: async () => empty,
    full: async () => empty,
  },
];

async function expectDurableSourceRecovery(
  wake: ReceiptWake,
  expectedKind?: string
) {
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
  expect(
    wake.records.filter(({ failure_type }) => failure_type === "source_checkpoint_unreadable")
  ).toMatchObject([{ failure_key: notices[0]?.key, owner_receipt: receipt }]);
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
    sources: [{ kind: "deployments", mode: () => "shadow", waiting: async () => empty, full: async () => empty }],
  });
  expect(resumed.work).toMatchObject([deployment]);
  expect(wake.delivered).toEqual([]);
});

test("recovers a usable durable source receipt before a malformed receipt of the same wake", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    savedReceipt(config, "questions", at, [valid]);
    const contents = savedReceipt(config, "questions", received, [{ ...valid, item: privateText }], at);
    const original = contents();
    await expectDurableSourceRecovery(wake, "questions");
    expect(contents()).toBe(original);
  });
});

test("isolates a freshly captured malformed source observation", async () => {
  await withReceiptConfig(async (config) => {
    const wake = fixture(config);
    const invalid = { ...valid, item: `${item}-invalid`, arrived: privateText };
    const firstWake = await wake.execute(at, {
      sources: [
        {
          ...scopedSources[0]!,
          waiting: async () => ({ ok: true, count: 3, items: [invalid, offProject, valid] }),
        },
      ],
    }).catch(() => undefined);
    expect(firstWake?.work.map((work) => work.item)).toEqual([valid.item]);
    expect(firstWake?.sources.questions).toMatchObject({ ok: false, count: 1 });
    expect(wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable"))
      .toMatchObject([{ kind: "questions", at }]);
    const recovered = await wake.execute(next, { sources: scopedSources });
    expect(recovered.work.map((work) => work.item)).toEqual([valid.item]);
    expect(wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable"))
      .toHaveLength(1);
    expect(JSON.stringify(wake.records)).not.toContain(privateText);
  });
});

test("isolates a malformed GitHub review event before discovering a saved sibling", async () => {
  const wake = fixture();
  const good = { ...valid, item: "https://github.com/example/project/pull/12" };
  const bad = { ...valid, item: "https://github.com/example/project/pull/13", arrived: privateText };
  wake.records.push({
    type: "source_read",
    kind: "code_owner_reviews",
    id: "saved-review",
    at,
    observations: { path: "event", at, items: [good] },
  });
  const result = await wake.execute(next, {
    githubDelivery: { repository: "example/project", number: 13, at: next, action: "review_requested" },
    sources: [{
      kind: "code_owner_reviews",
      mode: () => "shadow",
      waiting: async () => empty,
      full: async () => empty,
      readGitHubEvent: async () => bad,
    }],
  }).catch(() => undefined);
  expect(result?.work.map((work) => work.item)).toEqual([good.item]);
  expect(wake.delivered.filter(({ type }) => type === "source_checkpoint_unreadable"))
    .toMatchObject([{ kind: "code_owner_reviews", at: next }]);
  expect(JSON.stringify(wake.records)).not.toContain(privateText);
});
