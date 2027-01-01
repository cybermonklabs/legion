import { expect, spyOn, test } from "bun:test";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { SourceItem, WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { captureKeyedDispatchCreate } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { hashVerdict, newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { ProxyFailure } from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import {
  type Ledger,
  LedgerConflictError,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import * as reportFile from "../../../skills/owner-proxy/scripts/lib/run-report-file.ts";
import {
  fixSample,
  neutralSampleAsk,
  sampleRequestKey,
} from "../../../skills/owner-proxy/scripts/lib/sample-commitment.ts";
import { sampleDispatch } from "../../../skills/owner-proxy/scripts/lib/sample-dispatch-port.ts";
import { readSampleJournal } from "../../../skills/owner-proxy/scripts/lib/sample-journal.ts";
import { withSampleJournalFile } from "../../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import {
  identityOf,
  samplingPopulation,
} from "../../../skills/owner-proxy/scripts/lib/sample-population.ts";
import type { SampleCandidate } from "../../../skills/owner-proxy/scripts/lib/sample-types.ts";
import { createSampleWakeAdapter } from "../../../skills/owner-proxy/scripts/lib/sample-wake-adapter.ts";
import { findSampleDraw } from "../../../skills/owner-proxy/scripts/lib/sample-wake-draw.ts";
import { runWake, type WakeRuntime } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const session = "6f1c4d2e-0000-4000-8000-000000000001";
const owner = "owner@example.test";
const issue = "EXAMPLE-7";
const original = "843b4aec-2804-42a5-9459-000000000001";
const copy = "843b4aec-2804-42a5-9459-000000000002";
const item = `dispatch://${issue}/ask/${original}`;
const asked = `dispatch://${issue}/ask/${copy}`;
const source = {
  item,
  project: "EXAMPLE",
  revision: null,
  arrived: "2026-03-01T09:00:00.000002Z",
  source_observed_at: "2026-03-01T10:00:00.000001Z",
};
const wording = {
  question: "Keep the current cache?",
  options: [{ label: "Keep" }, { label: "Remove" }],
};
const judgeRuntime = new URL(
  "../../../skills/owner-proxy/scripts/lib/judge-run.ts",
  import.meta.url
);
const fixtureRoot = temporaryDirectory("sample-wake-adapter");
let nextFixture = 0;

async function fixture(workerAt: string, sample: number, random: () => number, contend = false) {
  const root = join(fixtureRoot, String(++nextFixture));
  await mkdir(root);
  const ledgerPath = join(root, "records.md");
  const journalPath = join(root, "samples.jsonl");
  const configPath = join(root, "config.yaml");
  await writeFile(
    configPath,
    JSON.stringify({
      owner: { email: owner, github: "example-owner" },
      sample,
      ledger: ledgerPath,
      model: "fixture/model",
      kinds: {
        approvals: "off",
        questions: "shadow",
        code_owner_reviews: "shadow",
        deployments: "off",
      },
      report_to: `dispatch://${issue}`,
    })
  );
  const config = loadConfig(configPath);
  const base = openLedger(ledgerPath);
  const proposals: boolean[] = [];
  const lost: boolean[] = [];
  const bothReady = Promise.withResolvers<void>();
  const ledger: Ledger = {
    ...base,
    async append(entry, options) {
      if (contend && entry.type === "sample_draw") {
        proposals.push(entry.sampled === true);
        if (proposals.length === 2) bothReady.resolve();
        await bothReady.promise;
      }
      try {
        return await base.append(entry, options);
      } catch (error) {
        if (entry.type === "sample_draw" && error instanceof LedgerConflictError)
          lost.push(entry.sampled === true);
        throw error;
      }
    },
  };
  const seen: SourceItem[] = [source];
  let clock = new Date(workerAt);
  let row: unknown;
  let committedWithoutReceipt = false;
  let interruptReceipt = false;
  let interruptRead = false;
  const notices: ProxyFailure[] = [];
  const posts: Array<{ key: string | null; body: unknown }> = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "GET") {
        if (url.pathname === "/auth/whoami")
          return Response.json({ kind: "user", login: "proxy@example.test" });
        if (url.pathname === "/api/v1/whoami") return Response.json({ kind: "agent", session });
        const source = seen.find(
          ({ item }) => url.pathname === `/api/v1/asks/${item.split("/").at(-1)}`
        );
        if (source)
          return Response.json({
            ask: {
              id: source.item.split("/").at(-1),
              issue_key: issue,
              kind: "question",
              created_at: source.arrived,
              ...wording,
              state: "open",
              waiting_on: "human",
              waiting_on_person: owner,
            },
          });
        if (
          url.pathname === `/api/v2/asks/${copy}` &&
          url.searchParams.get("include") === "thread"
        ) {
          const native = (await Bun.file(journalPath).text())
            .trimEnd()
            .split("\n")
            .map((line) => JSON.parse(line))
            .find(({ type }) => type === "native_outcome");
          expect(native).toMatchObject({
            type: "native_outcome",
            issue,
            outcome: { status: "opened", id: copy },
          });
          return Response.json(row);
        }
      }
      if (request.method !== "POST" || url.pathname !== `/api/v1/issues/${issue}/asks`)
        return new Response("Unexpected request", { status: 404 });
      const body = await request.json();
      const key = request.headers.get("Idempotency-Key");
      const durable = (await Bun.file(journalPath).text())
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      if (!posts.length) {
        expect(durable.map(({ type }) => type)).toEqual([
          "population",
          "selection",
          "fixed",
          "opening",
        ]);
      }
      expect(durable.at(-1)).toMatchObject({ type: "opening", key });
      expect(key).toMatch(/^owner-proxy\.[0-9a-f]{64}$/);
      posts.push({ key, body });
      row = {
        ...body,
        kind: "question",
        id: copy,
        ref: asked,
        issue_key: issue,
        author: { kind: "session", id: session },
        opened_event_id: 12,
        created_at: "2026-03-01T10:05:00.000001Z",
        thread: { answers: [] },
      };
      if (committedWithoutReceipt) return Response.json({ status: "committed_no_receipt" });
      return Response.json({ status: "created", receipt: { id: copy } }, { status: 201 });
    },
  });
  const origin = server.url.origin;
  const request = (path: string, init?: RequestInit) => fetch(`${origin}${path}`, init);
  const adapter = (journal = journalPath, draw = random) =>
    createSampleWakeAdapter({
      journalPath: () => journal,
      random: draw,
      readSource: async (_config, path) => (await request(path)).json(),
      dispatch: {
        isolatedReportOrigin: () => origin,
        async captureRead(args) {
          const path = args[args.indexOf("--path") + 1];
          if (interruptRead && path.startsWith(`/api/v2/asks/${copy}?`)) {
            interruptRead = false;
            throw new Error("fixture interrupted after saving the receipt");
          }
          const response = await request(path);
          return {
            code: response.ok ? 0 : 1,
            stdout: await response.text(),
            stderr: "",
            timedOut: false,
          };
        },
        async captureKeyedDispatchCreate(path, key, body) {
          const response = await request(path, {
            method: "POST",
            headers: { "Content-Type": "application/json", "Idempotency-Key": key },
            body: JSON.stringify(body),
          });
          const stdout = await response.text();
          return {
            code: response.ok ? 0 : 1,
            get stdout() {
              if (interruptReceipt) {
                interruptReceipt = false;
                throw new Error(
                  "fixture interrupted after Dispatch returned the committed outcome"
                );
              }
              return stdout;
            },
            stderr: "",
            timedOut: false,
          };
        },
      },
    });
  await ledger.append(
    newEntry({ kind: "proxy", type: "start", session, actor: session, at: clock.toISOString() })
  );
  async function wake(hook = adapter(), timing?: Pick<WakeRuntime, "deadlineMs" | "monotonicNow">) {
    return runWake({
      ...timing,
      now: clock,
      config,
      session,
      records: await ledger.readDays(),
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: seen.length, items: seen }),
          full: async () => ({ ok: true, count: seen.length, items: seen }),
        },
      ],
      beforeWork: async (state) => {
        const refs = await hook.beforeWork({ config, ledger, session, now: clock });
        state.refresh(await ledger.readDays());
        return refs;
      },
      append: (fields) =>
        ledger.append(
          newEntry({
            ...JSON.parse(JSON.stringify(fields)),
            session,
            actor: session,
            at: clock.toISOString(),
          })
        ),
      alwaysAsk: [],
      report: async (failure, previous) => {
        notices.push(failure);
        return { ...previous, ownerDelivered: true, errors: [], pending: [] };
      },
    });
  }
  async function completeSampleVerdict() {
    const {
      work: [work],
    } = await wake();
    if (!work) throw new Error("Wake did not queue the source question");
    await ledger.append(
      newEntry({
        ...work,
        type: "verdict",
        state: "final",
        verdict: "cannot_judge",
        cannot_judge_reason: "The fixture withheld required wording.",
        session,
        actor: session,
        judge_session: session,
        at: clock.toISOString(),
        sample: true,
      })
    );
  }
  async function judge(work: WorkItem) {
    const started = new Date().toISOString();
    const judgeSession = crypto.randomUUID();
    const state = join(root, "state");
    const directory = join(state, "legion", "owner-proxy", "judges", judgeSession);
    await mkdir(directory, { recursive: true });
    const first = {
      verdict: "cannot_judge",
      cannot_judge_reason: "Required wording was unavailable",
      evidence: [],
    };
    await ledger.append(
      newEntry({
        ...work,
        type: "verdict_before",
        state: "judging",
        at: started,
        started,
        session: judgeSession,
        actor: judgeSession,
        judge_session: judgeSession,
        verdict_before: first,
        verdict_before_hash: hashVerdict(first),
        verdict_before_at: started,
      })
    );
    await writeFile(
      join(directory, "job.json"),
      JSON.stringify({
        work,
        session: judgeSession,
        configPath,
        ledger: ledgerPath,
        checkout: root,
        started,
        standalone: false,
      })
    );
    const proof = join(root, "dispatch-origin");
    await writeFile(proof, origin, { mode: 0o600 });
    const child = Bun.spawn([process.execPath, judgeRuntime.pathname, judgeSession], {
      cwd: root,
      env: {
        ...process.env,
        XDG_STATE_HOME: state,
        DISPATCH_URL: origin,
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: proof,
        OWNER_PROXY_OMP: "/bin/false",
      },
      stdout: "ignore",
      stderr: "pipe",
    });
    const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    expect(code, stderr).toBe(0);
    return (await ledger.readDays()).find(
      (entry) => entry.type === "verdict" && entry.judge_session === judgeSession
    );
  }
  return {
    root,
    journalPath,
    adapter,
    ledger,
    wake,
    judge,
    completeSampleVerdict,
    posts,
    notices,
    loseCreateReceipt(interrupt = false) {
      committedWithoutReceipt = true;
      interruptReceipt = interrupt;
    },
    interruptReceiptRead() {
      interruptRead = true;
    },
    server,
    proposals,
    lost,
    includeSampleAsk() {
      seen.push({ ...source, item: asked });
    },
    replaceOriginal(revised: SourceItem) {
      seen[0] = revised;
    },
    nextWake() {
      clock = new Date(clock.valueOf() + 1000);
    },
    readJournal: () =>
      withSampleJournalFile(journalPath, async (journal) =>
        readSampleJournal(await journal.read())
      ),
  };
}

test.each([
  { workerAt: "2026-03-01T09:59:59.950Z", resumePopulation: false },
  { workerAt: "2026-03-01T10:00:00.050Z", resumePopulation: true },
])(
  "a real wake and judge preserve source age and the committed draw at worker time $workerAt",
  async ({ workerAt, resumePopulation }) => {
    let calls = 0;
    const f = await fixture(workerAt, 0.25, () => {
      calls++;
      return 0.249999;
    });
    try {
      const first = await f.wake();
      const draw = findSampleDraw(await f.ledger.readDays(), source, "questions");
      expect(draw).toMatchObject({ rate: 0.25, sampled: true });
      const samplingWakeId = draw?.sampling_wake_id;
      if (!draw || !samplingWakeId) throw new Error("The draw did not bind its sampling wake");
      const [work] = first.work;
      if (!work) throw new Error("Wake did not queue the sampled question");
      expect(work).toMatchObject({ item, source_observed_at: source.source_observed_at });
      expect(f.posts).toEqual([]);
      const verdict = await f.judge(work);
      expect(verdict).toMatchObject({ verdict: "cannot_judge", sample: true });
      expect(verdict).not.toHaveProperty("sample_draw");
      if (resumePopulation) {
        await withSampleJournalFile(f.journalPath, (journal) =>
          journal.append({
            type: "population",
            wakeId: samplingWakeId,
            wokeAt: draw.at,
            share: 0.25,
            eligible: [
              {
                key: item,
                kind: "questions",
                project: "EXAMPLE",
                revision: "null",
                source: "dispatch",
                mode: "shadow",
                arrivedAt: source.arrived,
                sourceObservedAt: source.source_observed_at,
                age: "under_1h",
                verdict: "cannot_judge",
              },
            ],
          })
        );
      }
      f.nextWake();
      await f.wake(f.adapter());
      const journal = await f.readJournal();
      expect(
        [...journal.populations.values()].flatMap(({ record }) => record.eligible)
      ).toMatchObject([
        { key: item, age: "under_1h", sourceObservedAt: source.source_observed_at },
      ]);
      expect(journal.opened.map(({ sample }) => sample.ask)).toEqual([asked]);
      expect(f.posts.map(({ body }) => body)).toEqual([
        { asked_of: owner, ...wording, multiple: false },
      ]);
      f.includeSampleAsk();
      const restarted = await f.wake(f.adapter());
      expect(restarted.work.some((entry) => entry.item === asked)).toBe(false);
      expect(f.posts).toHaveLength(1);
      expect(calls).toBe(1);
    } finally {
      await f.server.stop(true);
    }
  }
);

test("the wake reports a committed sample with no receipt once across replay", async () => {
  const at = "2026-03-01T23:59:59.500Z";
  const f = await fixture(at, 0.25, () => 0.1);
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = join(f.root, "report-state");
  try {
    await f.completeSampleVerdict();
    f.loseCreateReceipt();
    f.nextWake();
    await f.wake();
    const [{ key }] = f.posts;
    expect(key).toMatch(/^owner-proxy\.[0-9a-f]{64}$/);
    const { openings, opened } = await f.readJournal();
    const [opening] = [...openings.values()].flat();
    if (!opening) throw new Error("The sample create had no checkpoint");
    expect(opening).toMatchObject({ key, identity: { key: item } });
    expect(opened).toEqual([]);

    const committedReports = async () =>
      (await Bun.file(reportFile.runReportPath()).text())
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter(({ state }) => state === "committed_unattributed");
    const expected = [
      {
        type: "report",
        kind: "proxy",
        state: "committed_unattributed",
        failure_type: "dispatch_committed_unattributed",
        failure_key: key,
        failure_item: item,
        sampling_wake_id: opening.wakeId,
        write_operation: "sample_ask_create",
      },
    ];
    expect(await committedReports()).toMatchObject(expected);
    const readOutcomeRows = async () =>
      (await Bun.file(f.journalPath).text())
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter(({ type }) => type === "landed" || type === "unknown");
    expect(await readOutcomeRows()).toMatchObject([
      { type: "unknown", key, wakeId: opening.wakeId, attempt: 1 },
    ]);
    const notices = () =>
      f.notices.filter(({ type }) => type === "dispatch_committed_unattributed");
    expect(notices()).toHaveLength(1);
    const [notice] = notices();
    expect(notice.key).toMatch(/^owner-proxy:[0-9a-f]{64}$/);
    expect(notice.key).not.toBe(key);
    expect(notice.message).not.toContain(item);
    expect(notice.message).not.toContain(opening.wakeId);
    expect(notice.message).not.toContain(opening.key);
    const [report] = await committedReports();
    expect(report.sampling_draw_id).toMatch(/^[0-9a-f]{64}$/);
    expect(report.sampling_draw_date).toBe("2026-03-01");
    expect(notice.item).toBe(`sample draw ${report.sampling_draw_id} on 2026-03-01`);
    expect(notice.message).toBe(
      `Dispatch committed the ask for sample draw ${report.sampling_draw_id} on 2026-03-01 without a verifiable receipt.`
    );

    f.nextWake();
    await f.wake(f.adapter());
    expect(f.posts).toHaveLength(1);
    expect(await committedReports()).toMatchObject(expected);
    expect(await readOutcomeRows()).toHaveLength(1);
    const records = await f.ledger.readDays();
    expect(records.filter(({ type }) => type === "sample_draw")).toHaveLength(1);
    expect(
      records.filter(
        ({ failure_type, owner_delivered }) =>
          failure_type === "dispatch_committed_unattributed" && owner_delivered === true
      )
    ).toMatchObject([{ delivery_destination: `dispatch://${issue}`, delivery_key: notice.key }]);
    expect(notices()).toHaveLength(1);
  } finally {
    restore();
    await f.server.stop(true);
  }
});

test("two unknown draws on successive wakes each get their own opaque notice", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.1);
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = join(f.root, "report-state");
  try {
    await f.completeSampleVerdict();
    f.loseCreateReceipt();
    f.nextWake();
    await f.wake();

    const second = `dispatch://${issue}/ask/843b4aec-2804-42a5-9459-000000000003`;
    f.replaceOriginal({ ...source, item: second });
    f.nextWake();
    await f.completeSampleVerdict();
    f.nextWake();
    await f.wake();

    expect(f.posts).toHaveLength(2);
    expect((await f.readJournal()).reportedUnknown.size).toBe(2);
    const notices = f.notices.filter(({ type }) => type === "dispatch_committed_unattributed");
    expect(notices).toHaveLength(2);
    expect(new Set(notices.map(({ item }) => item)).size).toBe(2);
    for (const notice of notices) {
      expect(notice.item).toMatch(/^sample draw [0-9a-f]{64} on 2026-03-01$/);
      expect(notice.message).not.toContain(item);
      expect(notice.message).not.toContain(second);
    }
  } finally {
    restore();
    await f.server.stop(true);
  }
});

test("a restart with only a durable opening never re-POSTs the sample ask", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.1);
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = join(f.root, "report-state");
  try {
    await f.completeSampleVerdict();
    f.loseCreateReceipt(true);
    f.nextWake();
    await f.wake();
    expect(f.posts).toHaveLength(1);
    const interrupted = await f.readJournal();
    expect(interrupted.openings.size).toBe(1);
    expect(interrupted.unknown.size).toBe(0);
    expect(await Bun.file(f.journalPath).text()).not.toContain('"type":"native_outcome"');

    f.nextWake();
    await f.wake(f.adapter());
    expect(f.posts).toHaveLength(1);
    expect((await f.readJournal()).unknown.size).toBe(1);
    expect(f.notices.filter(({ type }) => type === "dispatch_committed_unattributed")).toEqual([]);
    expect(f.notices.filter(({ type }) => type === "dispatch_create_unknown")).toHaveLength(1);
    f.nextWake();
    await f.wake(f.adapter());
    expect(f.posts).toHaveLength(1);
    expect((await f.readJournal()).unknown.size).toBe(1);
    expect(f.notices.filter(({ type }) => type === "dispatch_create_unknown")).toHaveLength(1);
  } finally {
    restore();
    await f.server.stop(true);
  }
});

test("a restart reads a saved sample receipt without posting again", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.1);
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = join(f.root, "report-state");
  try {
    await f.completeSampleVerdict();
    f.interruptReceiptRead();
    f.nextWake();
    await f.wake();
    expect(f.posts).toHaveLength(1);
    expect((await f.readJournal()).opened).toEqual([]);
    expect(await Bun.file(f.journalPath).text()).toContain('"type":"native_outcome"');

    f.includeSampleAsk();
    f.nextWake();
    const woke = await f.wake(f.adapter());
    const recovered = await f.readJournal();
    expect(f.posts).toHaveLength(1);
    expect(recovered.openings.size).toBe(1);
    expect(recovered.opened.map(({ sample }) => sample.ask)).toEqual([asked]);
    expect(recovered.unknown.size).toBe(0);
    expect(woke.work.map(({ item }) => item)).not.toContain(asked);
  } finally {
    restore();
    await f.server.stop(true);
  }
});

test("a contended sampler report defers the notice and still returns live work", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.1);
  const restore = captureEnvironment(["XDG_STATE_HOME"]);
  process.env.XDG_STATE_HOME = join(f.root, "report-state");
  try {
    const wakeId = "contended-sample-report";
    const wokeAt = "2026-03-01T10:00:00Z";
    const candidate: SampleCandidate = {
      key: item,
      kind: "questions",
      project: source.project,
      revision: "sampled-revision",
      source: "dispatch",
      arrivedAt: source.arrived,
      sourceObservedAt: source.source_observed_at,
      mode: "shadow",
      question: wording.question,
      options: wording.options.map(({ label }) => label),
      verdict: { category: "cannot_judge", choice: "", text: "" },
      verdictEntry: "sampled-verdict",
      samplingWakeId: wakeId,
    };
    const sample = fixSample(candidate, wokeAt);
    const identity = identityOf(candidate);
    const key = sampleRequestKey(wakeId, identity);
    const authScope = JSON.stringify([f.server.url.origin, "proxy@example.test"]);
    await withSampleJournalFile(f.journalPath, async (journal) => {
      await journal.appendAll([
        samplingPopulation({ wakeId, wokeAt, share: 0.25, items: [candidate] }),
        { type: "selection", wakeId, selected: [identity] },
        { type: "fixed", wakeId, sample },
        {
          type: "opening",
          wakeId,
          identity,
          attempt: 1,
          hash: sample.hash,
          key,
          request: neutralSampleAsk(candidate, owner, issue),
          authScope,
          session,
          at: wokeAt,
        },
      ]);
      await journal.saveOutcome(key, authScope, issue, { status: "unknown" });
    });
    const live = `dispatch://${issue}/ask/843b4aec-2804-42a5-9459-000000000003`;
    f.replaceOriginal({ ...source, item: live });
    f.nextWake();
    const adapter = f.adapter();
    const deadlineMs = 3_500;
    let clock = 0;
    const timing = { deadlineMs, monotonicNow: () => clock };
    let reportAttempts = 0;
    const timedWaits: number[] = [];
    const contended = {
      async beforeWork(input: Parameters<typeof adapter.beforeWork>[0]) {
        return reportFile.withRunReport(true, async () => {
          clock = deadlineMs - 100;
          const append = reportFile.appendRunReportOnce;
          const reportProbe = spyOn(reportFile, "appendRunReportOnce").mockImplementation(
            (...args) => {
              reportAttempts++;
              return append(...args);
            }
          );
          const spawn = Bun.spawn;
          const probe = spyOn(Bun, "spawn").mockImplementation(((
            ...args: Parameters<typeof spawn>
          ) => {
            const [command] = args;
            const timeout = Array.isArray(command) ? command.indexOf("--timeout") : -1;
            const child = spawn(...args);
            if (Array.isArray(command) && command[0] === "flock" && timeout !== -1) {
              timedWaits.push(Number(command[timeout + 1]));
              void child.exited.then(() => {
                clock = deadlineMs;
              });
            }
            return child;
          }) as typeof spawn);
          try {
            return await adapter.beforeWork(input);
          } finally {
            reportProbe.mockRestore();
            probe.mockRestore();
          }
        });
      },
    };

    const woke = await f.wake(contended, timing);
    expect(woke.deadline_exceeded).toBeUndefined();
    expect(woke.work.map(({ item }) => item)).toContain(live);
    expect(timedWaits).toEqual([]);
    expect(reportAttempts).toBe(1);
    expect((await f.readJournal()).reportedUnknown.size).toBe(0);
    expect(f.notices.filter(({ type }) => type === "dispatch_committed_unattributed")).toHaveLength(
      0
    );

    f.nextWake();
    await f.wake();
    expect(f.notices.filter(({ type }) => type === "dispatch_committed_unattributed")).toHaveLength(
      1
    );
    expect((await f.readJournal()).reportedUnknown.size).toBe(1);

    clock = 0;
    f.nextWake();
    const next = await f.wake(contended, timing);
    expect(next.work.map(({ item }) => item)).toContain(live);
    expect(reportAttempts).toBe(1);
  } finally {
    restore();
    await f.server.stop(true);
  }
});

test("the sample port returns a definite refusal when Dispatch attestation is absent", async () => {
  const directory = join(fixtureRoot, String(++nextFixture));
  await mkdir(directory);
  await withSampleJournalFile(join(directory, "samples.jsonl"), async (journal) => {
    const { dispatch } = await sampleDispatch(session, journal, async () => {}, {
      env: {},
      isolatedReportOrigin: () => "http://127.0.0.1:1",
      captureKeyedDispatchCreate,
      async captureRead(args) {
        const path = args[args.indexOf("--path") + 1];
        const identity =
          path === "/auth/whoami"
            ? { kind: "user", login: "proxy@example.test" }
            : { kind: "agent", session };
        return { code: 0, stdout: JSON.stringify(identity), stderr: "", timedOut: false };
      },
    });
    await expect(
      dispatch.open(
        { issue, ...wording, kind: "question", asked_of: owner, multiple: false },
        "sample-attestation-test-key"
      )
    ).resolves.toEqual({
      status: "refused",
      reason: expect.stringContaining("requires the attested isolated Dispatch origin"),
    });
  });
});

test("a draw equal to the configured rate is unselected for its exact revision", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.25);
  try {
    const {
      work: [work],
    } = await f.wake();
    const first = await f.ledger.readDays();
    expect(findSampleDraw(first, source, "questions")).toMatchObject({
      rate: 0.25,
      sampled: false,
    });
    if (!work) throw new Error("Wake did not queue the unselected question");
    expect(await f.judge(work)).toMatchObject({ verdict: "cannot_judge", sample: false });
    const revised = { ...source, revision: "2026-03-01T10:00:00.100Z" };
    expect(findSampleDraw(first, revised, "questions")).toBeUndefined();
    f.replaceOriginal({ ...revised, source_observed_at: "2026-03-01T10:00:00.200Z" });
    f.nextWake();
    await f.wake();
    const records = await f.ledger.readDays();
    expect(findSampleDraw(records, revised, "questions")).toMatchObject({
      rate: 0.25,
      sampled: false,
    });
    expect(records.filter(({ type }) => type === "sample_draw")).toHaveLength(2);
    expect(f.posts).toEqual([]);
  } finally {
    await f.server.stop(true);
  }
});

test("a GitHub review without a source-clock observation stays undrawn", async () => {
  const at = "2026-03-01T10:00:00Z";
  const f = await fixture(at, 0.25, () => 0.1);
  try {
    const review = await f.ledger.append(
      newEntry({
        type: "found",
        kind: "code_owner_reviews",
        item: "https://github.com/example/cache/pull/4",
        project: "EXAMPLE",
        revision: "a".repeat(40),
        arrived: source.arrived,
        observed_at: at,
        mode: "shadow",
        at,
        session,
        actor: session,
      })
    );
    await f.wake();
    const records = await f.ledger.readDays();
    expect(records.find(({ id }) => id === review.id)).toMatchObject({ observed_at: at });
    expect(findSampleDraw(records, review, review.kind)).toBeUndefined();
    expect(findSampleDraw(records, source, "questions")).toMatchObject({ sampled: true });
  } finally {
    await f.server.stop(true);
  }
});

test("concurrent wakes on separate journals preserve the ledger's first choice through restart", async () => {
  const f = await fixture("2026-03-01T10:00:00Z", 0.25, () => 0.1, true);
  try {
    const another = f.adapter(join(f.root, "second.jsonl"), () => 0.9);
    await Promise.all([f.wake(), f.wake(another)]);
    expect(f.proposals.toSorted()).toEqual([false, true]);
    expect(f.lost).toHaveLength(1);
    const winner = findSampleDraw(await f.ledger.readDays(), source, "questions");
    if (!winner) throw new Error("The concurrent wakes did not persist a winning draw");
    expect(winner.sampled).toBe(!f.lost[0]);
    await f.wake(another);
    expect((await f.ledger.readDays()).filter(({ type }) => type === "sample_draw")).toEqual([
      winner,
    ]);
    expect(f.posts).toHaveLength(0);
  } finally {
    await f.server.stop(true);
  }
});

test("a completed ledger cohort cannot duplicate an older population for the same revision", async () => {
  const at = "2026-03-01T10:00:00Z";
  const f = await fixture(at, 0.25, () => 0.1);
  try {
    const {
      work: [work],
    } = await f.wake();
    if (!work) throw new Error("Wake did not queue the source question");
    await f.ledger.append(
      newEntry({
        ...work,
        type: "verdict",
        state: "final",
        verdict: "cannot_judge",
        cannot_judge_reason: "The fixture withheld required wording.",
        session,
        actor: session,
        judge_session: session,
        at,
        sample: true,
      })
    );
    await withSampleJournalFile(f.journalPath, (journal) =>
      journal.appendAll([
        {
          type: "population",
          wakeId: "legacy",
          wokeAt: at,
          share: 0.25,
          eligible: [
            {
              key: source.item,
              kind: "questions",
              project: source.project,
              revision: "null",
              mode: "shadow",
              source: "dispatch",
              arrivedAt: source.arrived,
              sourceObservedAt: source.source_observed_at,
              age: "under_1h",
              verdict: "cannot_judge",
            },
          ],
        },
        { type: "selection", wakeId: "legacy", selected: [] },
      ])
    );
    f.nextWake();
    await f.wake(f.adapter());
    expect([...(await f.readJournal()).populations.keys()]).toEqual(["legacy"]);
    expect(f.posts).toEqual([]);
  } finally {
    await f.server.stop(true);
  }
});
