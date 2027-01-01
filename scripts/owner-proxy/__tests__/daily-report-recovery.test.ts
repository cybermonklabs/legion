import { expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { text as readStreamText } from "node:stream/consumers";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const reportCommand = new URL(
  "../../../skills/owner-proxy/scripts/lib/daily-commands.ts",
  import.meta.url
).pathname;
const configSource = new URL("../../../skills/owner-proxy/scripts/lib/config.ts", import.meta.url)
  .pathname;
const r13Budget = new URL("./fixtures/r13-replay-ceiling.ts", import.meta.url).pathname;
const owner = { email: "owner@example.test", github: "example-owner" };
const destination = "dispatch://TEST-7";
const origin = "http://127.0.0.1:1";
const session = "00000000-0000-0000-0000-000000000001";
const dispatchFixture = new URL("./fixtures/daily-recovery-dispatch.ts", import.meta.url).pathname;
const fixtureCommand = `
import { workerData } from "node:worker_threads";
if (workerData.preload) await import(workerData.preload);
await import(workerData.dispatchFixture);
await import(workerData.entry);
`;

async function withDailyFixture(
  run: (fixture: {
    invoke(
      command: "wake" | "review" | "report",
      at?: string,
      options?: {
        publisher?: string;
        refuse?: boolean;
        exhaustBudget?: boolean;
        reverseLedgerIds?: boolean;
      }
    ): Promise<{ code: number; json: Record<string, unknown>; stderr: string }>;
    ledger: Ledger;
    configPath: string;
    reportsPath: string;
    statePath: string;
  }) => Promise<void>,
  reviewAt = "00:00Z",
  clock?: string
) {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-report-recovery-"));
  try {
    const configPath = join(directory, "config.json");
    const ledgerPath = join(directory, "ledger.md");
    const statePath = join(directory, "dispatch.json");
    const attestation = join(directory, "dispatch-origin");
    const reportDirectory = join(directory, "legion", "owner-proxy");
    await mkdir(reportDirectory, { recursive: true, mode: 0o700 });
    await writeFile(attestation, `${origin}\n`, { mode: 0o600 });
    await writeFile(
      configPath,
      JSON.stringify({
        owner,
        model: "example-model",
        ledger: ledgerPath,
        report_to: destination,
        review_at: reviewAt,
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
        credentials: { dispatch: "TEST_READ" },
      })
    );
    await writeFile(statePath, JSON.stringify({ asks: [], comments: [] }));
    const preload = join(directory, "clock.ts");
    async function setClock(at: string, reverseLedgerIds: boolean) {
      await writeFile(
        preload,
        `
const NativeDate = Date;
const now = NativeDate.parse(${JSON.stringify(at)});
globalThis.Date = class extends NativeDate {
  constructor(...args) {
    super(args.length ? new NativeDate(...args).getTime() : now);
  }
  static now() { return now; }
};
${
  reverseLedgerIds
    ? `
import * as crypto from "node:crypto";
import { mock } from "bun:test";
const randomBytes = crypto.randomBytes;
let sequence = 0xffffffff;
mock.module("node:crypto", () => ({
  ...crypto,
  randomBytes(size, ...args) {
    if (size !== 10 || args.length) return randomBytes(size, ...args);
    const bytes = Buffer.alloc(10, 0xff);
    bytes.writeUInt32BE(sequence--, 6);
    return bytes;
  },
}));
`
    : ""
}
`
      );
    }
    for (const executable of ["dispatch", "agent-secrets"]) {
      await writeFile(join(directory, executable), "#!/bin/sh\nexit 74\n", { mode: 0o700 });
    }
    const exhaustedBudget = join(directory, "daily-report-budget.ts");
    await writeFile(
      exhaustedBudget,
      `import { dailyReportCommand } from ${JSON.stringify(reportCommand)};
import { loadConfig } from ${JSON.stringify(configSource)};
import { withFullR13ReplayBudget } from ${JSON.stringify(r13Budget)};
try {
  const configFile = ${JSON.stringify(configPath)};
  const result = await withFullR13ReplayBudget(loadConfig(configFile), () =>
    dailyReportCommand([], configFile)
  );
  console.log(JSON.stringify(result));
} catch (error) {
  console.log(JSON.stringify({ error: error.message }));
  process.exitCode = 1;
}
`
    );
    const invoke = async (
      command: "wake" | "review" | "report",
      at = clock,
      { publisher = session, refuse = false, exhaustBudget = false, reverseLedgerIds = false } = {}
    ) => {
      if (at) await setClock(at, reverseLedgerIds);
      const entry = exhaustBudget ? exhaustedBudget : cli;
      const child = new Worker(fixtureCommand, {
        eval: true,
        argv: [command, "--config", configPath],
        workerData: { entry, dispatchFixture, preload: at ? preload : undefined },
        env: {
          PATH: `${directory}:/usr/bin:/bin`,
          DISPATCH_URL: origin,
          OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
          OWNER_PROXY_FIXTURE_STATE: statePath,
          OWNER_PROXY_FIXTURE_CHANGE_ATTESTATION: refuse ? "1" : undefined,
          OWNER_PROXY_FIXTURE_TIME: at,
          XDG_STATE_HOME: directory,
          OMP_SESSION_ID: publisher,
        },
        stdin: false,
        stdout: true,
        stderr: true,
      });
      const { stdout: output, stderr: errors } = child;
      if (!output || !errors) {
        await child.terminate();
        throw new Error("Recovery fixture worker has no output streams");
      }
      const exited = Promise.withResolvers<number>();
      child.once("exit", exited.resolve);
      child.once("error", exited.reject);
      const timeout = setTimeout(() => {
        void child.terminate().catch(exited.reject);
      }, 25_000);
      const [code, stdout, stderr] = await Promise.all([
        exited.promise,
        readStreamText(output),
        readStreamText(errors),
      ]).finally(() => clearTimeout(timeout));
      if (refuse) await chmod(attestation, 0o600);
      if (!stdout) throw new Error(`${command} exited ${code}: ${stderr}`);
      return { code, json: JSON.parse(stdout), stderr };
    };
    await run({
      invoke,
      ledger: openLedger(ledgerPath),
      configPath,
      reportsPath: join(reportDirectory, "reports.jsonl"),
      statePath,
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

test.concurrent.each([false, true])(
  "the daily wake retries a prior saved report after today's succeeds (committed without receipt: %s)",
  (committed) =>
    withDailyFixture(async (f) => {
      const today = "2026-11-06";
      const yesterday = "2026-11-05";
      const body = "The saved prior-day report.";
      const snapshot = {
        type: "daily_report",
        stream: JSON.stringify([f.configPath, owner.email]),
        day: yesterday,
        at: `${yesterday}T00:01:00Z`,
        owner: owner.github,
        session,
        acts: 0,
        act_keys: [],
        body,
        destination,
      };
      await writeFile(f.reportsPath, `${JSON.stringify(snapshot)}\n`, { mode: 0o600 });
      await f.ledger.append(
        newEntry({
          type: "start",
          kind: "proxy",
          state: "running",
          at: `${yesterday}T00:00:00Z`,
          event_cursor: 0,
          session,
          actor: `agent:${session}`,
          grants: [],
        })
      );
      expect((await f.ledger.readDays()).filter((row) => row.type === "daily_report")).toEqual([]);
      await f.ledger.append(
        newEntry({
          type: "daily_review",
          kind: "proxy",
          day: today,
          state: "empty",
          session,
          actor: `agent:${session}`,
        })
      );
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          ...(committed ? { commitWithoutReportReceipt: yesterday } : { failReportDay: yesterday }),
        })
      );
      const first = await f.invoke("report", `${today}T00:01:00Z`);
      if (committed) expect(first).toMatchObject({ code: 0, json: { day: today, state: "sent" } });
      else
        expect(first).toMatchObject({
          code: 1,
          json: { error: `Could not deliver the report for ${yesterday}` },
        });
      const reports = (await f.ledger.readDays()).filter((row) => row.type === "daily_report");
      expect(reports.filter((row) => row.day === yesterday).map((row) => row.state)).toEqual(
        committed ? ["posting", "post_committed", "unknown"] : ["posting"]
      );
      expect(reports.filter((row) => row.state === "sent")).toMatchObject([{ day: today }]);
      const wake = await f.invoke("wake", `${today}T00:02:00Z`);
      expect(wake.code).toBe(0);
      expect(wake.json.work).toContainEqual(
        expect.objectContaining({
          kind: "proxy",
          reason: "review",
          entry_id: yesterday,
        })
      );
      expect(await f.invoke("report", `${today}T00:06:00Z`)).toMatchObject({
        code: 0,
        json: { day: today, state: "sent" },
      });
      expect(
        JSON.parse(await readFile(f.statePath, "utf8")).comments.map(
          (row: { body: string }) => row.body
        )
      ).toEqual(
        committed
          ? [
              `${body}\n\n<!-- owner-proxy:daily-report-${yesterday} -->`,
              expect.stringContaining(`<!-- owner-proxy:daily-report-${today} -->`),
            ]
          : [
              expect.stringContaining(`<!-- owner-proxy:daily-report-${today} -->`),
              `${body}\n\n<!-- owner-proxy:daily-report-${yesterday} -->`,
            ]
      );
      expect(await f.invoke("wake", `${today}T00:07:00Z`)).toMatchObject({
        code: 0,
        json: { work: [{ kind: "proxy", reason: "review", entry_id: yesterday }] },
      });
    })
);

test.concurrent.each([false, true])(
  "a pre-send refusal keeps only authorized attempts for an old receipt (%p)",
  (earlierAttempt) =>
    withDailyFixture(async (f) => {
      const day = "2026-11-06";
      const at = `${day}T12:01:00Z`;
      const marker = `<!-- owner-proxy:daily-report-${day} -->`;
      const body = "The saved report.";
      await f.ledger.append(
        newEntry({
          type: "start",
          kind: "proxy",
          state: "running",
          at,
          session,
          actor: `agent:${session}`,
          grants: [],
        })
      );
      const snapshot = {
        type: "daily_report",
        stream: JSON.stringify([f.configPath, owner.email]),
        day,
        at,
        owner: owner.github,
        session,
        acts: 0,
        act_keys: [],
        body,
        destination,
      };
      await writeFile(f.reportsPath, `${JSON.stringify(snapshot)}\n`, { mode: 0o600 });
      if (earlierAttempt) {
        await writeFile(
          f.statePath,
          JSON.stringify({ asks: [], comments: [], failReportDay: day })
        );
        expect(await f.invoke("report", at)).toMatchObject({ code: 1 });
      }
      expect(await f.invoke("report", at, { refuse: true })).toMatchObject({
        code: 1,
        json: { error: expect.stringContaining("requires the attested isolated Dispatch origin") },
      });
      const saved = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(saved.comments).toEqual([]);
      expect(saved.reportWrites ?? []).toHaveLength(earlierAttempt ? 1 : 0);
      const sourceComment = {
        id: "source-report",
        issue_key: "TEST-7",
        body: `${body}\n\n${marker}`,
        author: { kind: "session", id: session },
      };
      saved.comments.push(sourceComment);
      if (earlierAttempt) {
        saved.reportReceipts = { [saved.reportWrites[0].key]: sourceComment };
      }
      await writeFile(f.statePath, JSON.stringify(saved));

      const publisher = "00000000-0000-0000-0000-000000000002";
      const reportId = earlierAttempt ? "source-report" : "row-1";
      expect(await f.invoke("report", `${day}T12:06:00Z`, { publisher })).toMatchObject({
        code: 0,
        json: { state: "sent", link: `${destination}/comment/${reportId}` },
      });
      const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(recovered.comments).toHaveLength(earlierAttempt ? 1 : 2);
      expect(recovered.reportWrites).toHaveLength(1);
    })
);

test.concurrent.each([false, true])(
  "a retry publishes the review already saved before publication failed (legacy snapshot: %s)",
  (legacy) =>
    withDailyFixture(async (f) => {
      const today = new Date().toISOString().slice(0, 10);
      const at = new Date(Date.parse(`${today}T00:00:00Z`) - 60_000).toISOString();
      const verdict = newEntry({
        type: "verdict",
        kind: "questions",
        project: "TEST",
        item: "dispatch://TEST-7/ask/fixture",
        revision: null,
        verdict: "act",
        mode: "shadow",
        at,
        session,
        actor: `agent:${session}`,
        act_text: "Use the original answer",
        review: {
          reason: "scope",
          impact: 4,
          confidence: 0.4,
          asker: "Fixture owner",
          situation: "The fixture needs a choice.",
          uncertainty: "The choice affects scope.",
          owner_words: [],
        },
      });
      await f.ledger.append(verdict);
      await writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], failReview: true }));
      expect(await f.invoke("review")).toMatchObject({
        code: 1,
        json: { error: `Cannot read ${destination}/artifact/owner-proxy-review-${today}-md` },
      });
      const before = (await readFile(f.reportsPath, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      if (legacy) {
        delete before[0].stream;
        delete before[0].destination;
        delete before[0].to;
        await writeFile(f.reportsPath, `${JSON.stringify(before[0])}\n`, { mode: 0o600 });
      }
      expect(before).toMatchObject([
        {
          type: "daily_review",
          day: today,
          body: expect.stringContaining("Use the original answer"),
        },
      ]);
      await f.ledger.append(
        newEntry({
          type: "review_withdrawn",
          kind: "proxy",
          entry_id: verdict.id,
          session,
          actor: `agent:${session}`,
        })
      );
      await f.ledger.append(
        newEntry({
          ...verdict,
          id: undefined,
          item: "dispatch://TEST-7/ask/new-fixture",
          act_text: "Use the newer answer",
        })
      );
      const retried = await f.invoke("review");
      const after = (await readFile(f.reportsPath, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(after).toEqual(before);
      expect(retried).toMatchObject({ code: 0, json: { day: today, state: "sent" } });
      expect(JSON.parse(await readFile(f.statePath, "utf8"))).toMatchObject({
        markdown: before[0].body,
        asks: [expect.any(Object)],
      });
    })
);

test("wake and review recover a 503 across UTC midnight and complete each day after scoped ask readback", () =>
  withDailyFixture(async (f) => {
    const earlier = "2026-11-05";
    const later = "2026-11-06";
    const verdict = (day: string, answer: string) =>
      newEntry({
        type: "verdict",
        kind: "questions",
        project: "TEST",
        item: `dispatch://TEST-7/ask/fixture-${day}`,
        revision: null,
        verdict: "act",
        mode: "shadow",
        at: `${day}T11:59:00Z`,
        session,
        actor: `agent:${session}`,
        act_text: answer,
        review: {
          reason: "scope",
          impact: 4,
          confidence: 0.4,
          asker: "Fixture owner",
          situation: "The fixture needs a choice.",
          uncertainty: "The choice affects scope.",
          owner_words: [],
        },
      });
    const reviewRows = async () =>
      (await f.ledger.readDays()).filter(
        (entry) => entry.type === "daily_review" && entry.state === "sent"
      );

    await Promise.all([
      f.ledger.appendBatch([
        newEntry({
          type: "start",
          kind: "proxy",
          state: "running",
          session,
          actor: `agent:${session}`,
          grants: [],
          at: `${earlier}T11:58:00Z`,
        }),
        verdict(earlier, "Use the original answer"),
      ]),
      writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], failReviewAskDay: earlier })),
    ]);
    expect(await f.invoke("review", `${earlier}T12:01:00Z`)).toMatchObject({ code: 1 });
    const saved = JSON.parse((await readFile(f.reportsPath, "utf8")).trim());
    expect(saved).toMatchObject({ type: "daily_review", day: earlier });
    expect(saved.body).toContain("Use the original answer");
    expect(await reviewRows()).toEqual([]);
    const failed = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(failed.asks).toEqual([]);

    const wake = await f.invoke("wake", `${later}T08:00:00Z`);
    expect(wake.code).toBe(0);
    expect(wake.json.work).toContainEqual(
      expect.objectContaining({
        kind: "proxy",
        reason: "review",
        item: "dispatch://owner-proxy/daily-review",
        entry_id: earlier,
      })
    );
    expect(saved).toMatchObject({ destination, to: "2026-11-05T12:00:00.000Z" });

    await Promise.all([
      f.ledger.append(verdict(later, "Use the next day's answer")),
      writeFile(
        f.statePath,
        JSON.stringify({ ...failed, hideReviewAskDay: earlier, lostAskResponse: true })
      ),
    ]);
    expect(await f.invoke("review", `${later}T12:00:20Z`)).toMatchObject({ code: 1 });
    expect(await reviewRows()).toMatchObject([{ day: later, state: "sent" }]);
    const pending = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(pending.asks).toHaveLength(2);
    expect(pending.asks[0].question).toContain("<!-- owner-proxy:daily-review-2026-11-05 -->");
    expect(pending.asks[1].question).toContain("<!-- owner-proxy:daily-review-2026-11-06 -->");
    expect(pending.askWrites).toHaveLength(3);
    expect(pending.askWrites[0]).toEqual(pending.askWrites[1]);
    expect(pending.askWrites[0].key).toBeTruthy();
    expect(pending.askWrites[2].key).not.toBe(pending.askWrites[0].key);

    delete pending.hideReviewAskDay;
    const config = JSON.parse(await readFile(f.configPath, "utf8"));
    await Promise.all([
      writeFile(f.statePath, JSON.stringify(pending)),
      writeFile(f.configPath, JSON.stringify({ ...config, review_at: "13:00Z" })),
    ]);
    const nextWake = await f.invoke("wake", "2026-11-07T08:00:00Z");
    expect(nextWake.code).toBe(0);
    expect(nextWake.json.work).toContainEqual(
      expect.objectContaining({
        item: "dispatch://owner-proxy/daily-review",
        entry_id: earlier,
        arrived: "2026-11-05T12:00:00.000Z",
      })
    );
    expect(await f.invoke("review", "2026-11-07T08:01:00Z")).toMatchObject({ code: 0 });
    expect(await reviewRows()).toMatchObject([
      { day: later, state: "sent" },
      {
        day: earlier,
        state: "sent",
        document: `${destination}/artifact/owner-proxy-review-2026-11-05-md`,
        ask_link: `${destination}/ask/row-0`,
        expires_at: "2026-11-06T12:01:00.000Z",
      },
    ]);
    const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(recovered.askWrites).toHaveLength(3);
    expect(recovered.asks).toEqual(pending.asks);
    expect(recovered.askWrites).toEqual(pending.askWrites);
    expect(recovered.documents["owner-proxy-review-2026-11-05-md"]).toBe(saved.body);
  }, "12:00Z"));

test.concurrent.each(["00:00Z", "12:00Z"])(
  "a prior saved report is delivered when today's review is absent (cutoff: %s)",
  (reviewAt) =>
    withDailyFixture(
      async (f) => {
        const today = "2026-11-06";
        const yesterday = "2026-11-05";
        const body = "The saved report can be delivered before today's review.";
        const snapshot = {
          type: "daily_report",
          stream: JSON.stringify([f.configPath, owner.email]),
          day: yesterday,
          at: `${yesterday}T12:01:00Z`,
          owner: owner.github,
          session,
          acts: 0,
          act_keys: [],
          body,
          destination,
        };
        await writeFile(f.reportsPath, `${JSON.stringify(snapshot)}\n`, { mode: 0o600 });
        await f.ledger.append(
          newEntry({
            type: "start",
            kind: "proxy",
            state: "running",
            session,
            actor: `agent:${session}`,
            grants: [],
            at: `${today}T07:59:00Z`,
          })
        );
        const wake = await f.invoke("wake");
        expect(wake.code).toBe(0);
        const report = await f.invoke("report");
        expect(JSON.parse(await readFile(f.statePath, "utf8")).comments).toMatchObject([
          { body: `${body}\n\n<!-- owner-proxy:daily-report-${yesterday} -->` },
          ...(reviewAt === "00:00Z"
            ? [{ body: expect.stringContaining("No daily review was written.") }]
            : []),
        ]);
        expect(wake.json.work).toContainEqual(
          expect.objectContaining({
            kind: "proxy",
            reason: "review",
            entry_id: reviewAt === "00:00Z" ? today : yesterday,
          })
        );
        expect(report).toMatchObject(
          reviewAt === "00:00Z"
            ? { code: 0, json: { day: today, state: "sent" } }
            : { code: 0, json: { due: false } }
        );
        expect(
          (await f.ledger.readDays()).filter(
            (row) => row.type === "daily_report" && row.state === "sent"
          )
        ).toMatchObject(
          reviewAt === "00:00Z" ? [{ day: yesterday }, { day: today }] : [{ day: yesterday }]
        );
      },
      reviewAt,
      "2026-11-06T08:00:00Z"
    )
);

const roundSixDay = "2026-11-05";
const roundSixBoundary = `${roundSixDay}T12:00:00.000Z`;
const roundSixMarker = `<!-- owner-proxy:daily-review-${roundSixDay} -->`;
const roundSixNextDay = "2026-11-06";
const roundSixReviewTime = `${roundSixDay}T12:03:00Z`;
const roundSixNextWake = `${roundSixNextDay}T08:00:00Z`;

async function roundSixStart(ledger: Ledger) {
  await ledger.append(
    newEntry({
      type: "start",
      kind: "proxy",
      state: "running",
      at: `${roundSixDay}T11:57:00Z`,
      event_cursor: 0,
      session,
      actor: `agent:${session}`,
      grants: [],
    })
  );
}

async function roundSixVerdict(
  ledger: Ledger,
  {
    id,
    item = "dispatch://TEST-7/ask/round-six-fixture",
    situation = "The fixture needs a choice.",
  }: { id?: string; item?: string; situation?: string } = {}
) {
  return ledger.append(
    newEntry({
      type: "verdict",
      id,
      kind: "questions",
      project: "TEST",
      item,
      revision: null,
      verdict: "act",
      mode: "shadow",
      at: `${roundSixDay}T11:59:00Z`,
      session,
      actor: `agent:${session}`,
      act_text: "Keep the original decision",
      review: {
        reason: "scope",
        impact: 4,
        confidence: 0.4,
        asker: "Fixture owner",
        situation,
        uncertainty: "The choice affects scope.",
        owner_words: [],
      },
    })
  );
}

function expectSameInstantWithReverseIds(first?: ProxyEntry, second?: ProxyEntry) {
  if (!first || !second) throw new Error("Both ordering checkpoints must be present");
  expect(first.at).toBe(second.at);
  expect(first.id > second.id).toBe(true);
}

test.concurrent.each([false, true])(
  "round 6 reports once while the day's review is pending or failed (%p)",
  (failed) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await roundSixVerdict(f.ledger);
      if (failed) {
        await writeFile(
          f.statePath,
          JSON.stringify({ asks: [], comments: [], failReviewAskDay: roundSixDay })
        );
        expect(
          await f.invoke("review", roundSixReviewTime, { reverseLedgerIds: true })
        ).toMatchObject({ code: 1 });
        const checkpoints = (await f.ledger.readDays()).filter(
          (row) => row.type === "daily_review" && row.day === roundSixDay
        );
        expectSameInstantWithReverseIds(
          checkpoints.find((row) => row.state === "document_sent"),
          checkpoints.find((row) => row.state === "failed")
        );
      }
      const report = await f.invoke("report", roundSixReviewTime);
      expect(report).toMatchObject({ code: 0, json: { day: roundSixDay, state: "sent" } });
      expect(await f.invoke("report", roundSixReviewTime)).toMatchObject({ json: report.json });
      const { comments } = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(comments).toHaveLength(1);
      expect(comments[0].body).toContain(
        failed
          ? "Daily review failed. Cannot confirm daily proxy ask"
          : "Daily review is pending. The scheduled review has not finished."
      );
    }, "12:00Z")
);

test.each([false, true])(
  "a typed daily report refusal sends one owner notice and reopens only after a destination change (%p)",
  (move) =>
    withDailyFixture(async (f) => {
      await Promise.all([
        roundSixStart(f.ledger),
        writeFile(f.statePath, JSON.stringify({ asks: [], comments: [], refuseNextReport: true })),
      ]);
      const first = await f.invoke("report", roundSixReviewTime, { reverseLedgerIds: true });
      const accepted = { code: 0, json: { state: "refused" } };
      expect(first).toMatchObject(accepted);
      const checkpoints = (await f.ledger.readDays()).filter(
        (row) => row.type === "daily_report" && row.day === roundSixDay
      );
      expectSameInstantWithReverseIds(
        checkpoints.find((row) => row.state === "posting"),
        checkpoints.find((row) => row.state === "refused")
      );
      expect(await f.invoke("report", `${roundSixDay}T12:06:00Z`)).toMatchObject(accepted);
      await f.invoke("wake", `${roundSixDay}T12:07:00Z`);
      await f.invoke("wake", `${roundSixDay}T12:08:00Z`);
      const initial = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(initial.reportWrites).toHaveLength(1);
      expect(initial.comments).toEqual([]);
      expect(initial.failures).toHaveLength(1);
      expect(await f.ledger.readDays()).toContainEqual(
        expect.objectContaining({
          type: "report",
          state: "observed",
          failure_type: "write_refused",
        })
      );
      if (move) {
        const config = JSON.parse(await readFile(f.configPath, "utf8"));
        await writeFile(
          f.configPath,
          JSON.stringify({ ...config, report_to: "dispatch://TEST-8" })
        );
        expect(await f.invoke("report", `${roundSixDay}T12:09:00Z`)).toMatchObject({
          code: 0,
          json: { state: "sent", link: "dispatch://TEST-8/comment/row-0" },
        });
        const final = JSON.parse(await readFile(f.statePath, "utf8"));
        expect(final.reportWrites).toHaveLength(2);
        expect(final.reportWrites[1].key).not.toBe(initial.reportWrites[0].key);
        expect(final.failures).toHaveLength(1);
      }
    }, "12:00Z")
);

test.concurrent("a scheduled report passes an exhausted R13 notice budget", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    expect(await f.invoke("report", roundSixReviewTime, { exhaustBudget: true })).toMatchObject({
      code: 0,
      json: { state: "sent" },
    });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.reportWrites).toHaveLength(1);
    expect(state.failures ?? []).toHaveLength(0);
  }, "12:00Z"));

test.concurrent("round 6 wake schedules missing reports from the recorded start across midnight", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const afterTwoBoundaries = "2026-11-07T08:00:00Z";
    const wake = await f.invoke("wake", afterTwoBoundaries);
    expect(wake.json.work).toContainEqual(
      expect.objectContaining({
        item: "dispatch://owner-proxy/daily-review",
        entry_id: roundSixDay,
      })
    );
    expect(await f.invoke("report", afterTwoBoundaries)).toMatchObject({ code: 0 });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.comments.map((row: { body: string }) => row.body)).toEqual([
      expect.stringContaining(`Owner proxy report for ${roundSixDay}`),
      expect.stringContaining(`Owner proxy report for ${roundSixNextDay}`),
    ]);
    expect(await f.invoke("report", afterTwoBoundaries)).toMatchObject({ code: 0 });
    expect(JSON.parse(await readFile(f.statePath, "utf8")).comments).toEqual(state.comments);
  }, "12:00Z"));

test.concurrent("round 6 recovers a source comment during receipt loss and a legacy snapshot expiry", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const verdict = await roundSixVerdict(f.ledger);
    const publishedAt = `${roundSixDay}T12:01:00Z`;
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        hideReviewAskDay: roundSixDay,
        lostAskResponse: true,
        reviewPublishedAt: publishedAt,
      })
    );
    expect(await f.invoke("review", roundSixReviewTime)).toMatchObject({ code: 1 });
    const [checkpoint, ...otherRows] = (await readFile(f.reportsPath, "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    delete checkpoint.to;
    await writeFile(
      f.reportsPath,
      [checkpoint, ...otherRows].map((row) => `${JSON.stringify(row)}\n`).join("")
    );
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    delete state.hideReviewAskDay;
    expect(state.askWrites).toHaveLength(1);
    state.reviewComments = [
      { id: "before-publication", created_at: `${roundSixDay}T12:00:30Z` },
      { id: "before-ledger", created_at: `${roundSixDay}T12:02:00Z` },
    ].map((row) => ({
      ...row,
      author: { kind: "user", id: owner.email },
      body: "Correct this conclusion.",
      block_id: "review-heading",
    }));
    await writeFile(f.statePath, JSON.stringify(state));
    const config = JSON.parse(await readFile(f.configPath, "utf8"));
    await writeFile(f.configPath, JSON.stringify({ ...config, review_at: "13:00Z" }));
    expect((await f.invoke("wake", roundSixNextWake)).json.work).toContainEqual(
      expect.objectContaining({ entry_id: roundSixDay, arrived: roundSixBoundary })
    );
    expect(await f.invoke("review", roundSixNextWake)).toMatchObject({ code: 0 });
    const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(recovered.askWrites).toHaveLength(1);
    expect(recovered.askWrites).toEqual(state.askWrites);
    await f.invoke("wake", `${roundSixNextDay}T08:01:00Z`);
    const rows = await f.ledger.readDays();
    expect(rows.find((row) => row.type === "daily_review" && row.state === "sent")).toMatchObject({
      day: roundSixDay,
      expires_at: `${roundSixNextDay}T12:03:00.000Z`,
    });
    expect(rows.filter((row) => row.type === "review_comment")).toMatchObject([
      { entry_id: verdict.id, answer_event_id: "before-ledger" },
    ]);
  }, "12:00Z"));

test.concurrent("the Inbox keeps an exact marker with an unverified writer separate from an ordinary question", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await roundSixVerdict(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({ asks: [], comments: [], hideReviewAskDay: roundSixDay })
    );
    await f.invoke("review", roundSixReviewTime);
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    const [actual] = state.asks;
    expect(actual.question).toContain(roundSixMarker);
    state.asks = [
      actual,
      { ...actual, id: "row-1", question: `Ordinary request\n${roundSixMarker}x` },
      { ...actual, id: "row-2", author: { kind: "session", id: "different-session" } },
    ].map((row) => ({
      ...row,
      issue_key: "TEST-7",
      kind: "question",
      state: "open",
      waiting_on: "human",
      created_at: `${roundSixDay}T12:01:00Z`,
    }));
    await writeFile(f.statePath, JSON.stringify(state));
    await writeFile(`${f.statePath}.inbox`, JSON.stringify(state.asks));
    const wake = await f.invoke("wake", `${roundSixDay}T12:04:00Z`);
    expect(wake.code).toBe(0);
    const after = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(ownerNotices(after, /Could not check pending owner proxy ask row-2/)).toHaveLength(1);
    expect(
      (wake.json.work as { kind: string; item: string }[])
        .filter(({ kind }) => kind === "questions")
        .map(({ item }) => item)
        .sort()
    ).toEqual([`${destination}/ask/row-1`]);
  }, "12:00Z"));

test.concurrent("round 6 reads back an old ambiguous report after its transport key has expired", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        loseReportDay: roundSixDay,
        hideLostReportOnce: true,
      })
    );
    expect(await f.invoke("report", roundSixReviewTime)).toMatchObject({ code: 1 });
    const source = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(source.comments).toHaveLength(1);
    source.reportReceipts = {};
    await writeFile(f.statePath, JSON.stringify(source));
    const publisher = "00000000-0000-0000-0000-000000000002";
    const result = await f.invoke("report", `${roundSixNextDay}T12:06:00Z`, { publisher });
    expect(result).toMatchObject({ code: 0, json: { state: "sent", day: roundSixNextDay } });
    const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(
      recovered.reportWrites.filter((row: { body: string }) =>
        row.body.includes(`Owner proxy report for ${roundSixDay}`)
      )
    ).toHaveLength(1);
    expect(recovered.comments).toMatchObject([
      source.comments[0],
      { body: expect.stringContaining(`Owner proxy report for ${roundSixNextDay}`) },
    ]);
  }, "12:00Z"));

test.concurrent.each(["parent", "personal token"])(
  "round 6 reports an unknown committed ask once when only a %s impostor is visible",
  (impostor) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await roundSixVerdict(f.ledger);
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          hideReviewAskDay: roundSixDay,
          askImpostor: impostor,
        })
      );
      const publisher = "00000000-0000-0000-0000-000000000002";
      await f.invoke("review", roundSixReviewTime, { publisher });
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(state.asks).toHaveLength(2);
      const retry = () => f.invoke("review", `${roundSixDay}T12:04:00Z`);
      expect(await retry()).toMatchObject({ code: 0, json: { state: "unknown" } });
      expect(await retry()).toMatchObject({ code: 0, json: { state: "unknown" } });
      const rows = await f.ledger.readDays();
      expect(rows.filter((row) => row.type === "daily_review" && row.state === "sent")).toEqual([]);
      const reports = (await readFile(f.reportsPath, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(
        reports.filter(({ failure }) => failure?.type === "dispatch_publication_unknown")
      ).toMatchObject([
        {
          type: "report",
          destination,
          failure: {
            type: "dispatch_publication_unknown",
            item: `${destination}/artifact/owner-proxy-review-${roundSixDay}-md`,
            key: expect.stringMatching(/^owner-proxy:dispatch-unknown:daily-review-ask:/),
          },
        },
      ]);
      const [queued] = reports.filter(
        ({ failure }) => failure?.type === "dispatch_publication_unknown"
      );
      expect(Date.parse(queued.delivery_queued_at)).toBe(Date.parse(roundSixReviewTime));
      expect(JSON.parse(await readFile(f.statePath, "utf8")).askWrites).toHaveLength(1);
    }, "12:00Z")
);

const reportInput = {
  config: { owner } as ProxyConfig,
  from: new Date("2026-11-05T03:00:00Z"),
  to: new Date("2026-11-06T03:00:00Z"),
  reviewWritten: false,
};
const item = "https://github.com/example/service/pull/19";
const link = `${item}#pullrequestreview-581`;
function sourceAct(fields: Record<string, unknown> = {}) {
  return newEntry({
    type: "confirmed",
    kind: "code_owner_reviews",
    mode: "decide",
    item,
    link,
    revision: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    at: "2026-11-05T14:01:00Z",
    acted_at: "2026-11-05T14:00:00Z",
    source_id: "581",
    source_id_kind: "native",
    intent_id: "intent-581",
    action: "approve",
    session,
    actor: `agent:${session}`,
    read_back: {
      review: { id: 581, state: "APPROVED", submitted_at: "2026-11-05T14:00:00Z", html_url: link },
      pull: { head: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" },
    },
    ...fields,
  });
}

test.concurrent("a first daily report includes an earlier retained act once", async () => {
  const first = sourceAct({ at: "2026-11-01T11:01:00Z", acted_at: "2026-11-01T11:00:00Z" });
  const records = [first, newEntry({ ...first, id: undefined })];
  const rendered = await renderDailyReport({ ...reportInput, records });
  expect(rendered.acts).toBe(1);
  expect(rendered.body).toContain(`Verdict: approve. [Act receipt](${link})`);
  const completed = newEntry({
    type: "daily_report",
    kind: "proxy",
    day: "2026-11-06",
    at: "2026-11-06T03:01:00Z",
    state: "local",
    acts: 1,
    act_keys: rendered.actKeys,
    session,
    actor: `agent:${session}`,
  });
  const next = await renderDailyReport({
    ...reportInput,
    from: reportInput.to,
    to: new Date("2026-11-07T03:00:00Z"),
    records: [...records, completed],
  });
  expect(next.acts).toBe(0);
});

test.concurrent("the daily report includes a source-accepted stale act with its verdict and receipt once", async () => {
  const accepted = sourceAct({
    type: "stale_caught",
    state: "undo_pending",
    undo_state: "pending",
  });
  const reversed = newEntry({ ...accepted, id: undefined, state: "retry", undo_state: "reversed" });
  const rejectedItem = "https://github.com/example/service/pull/20";
  const rejected = sourceAct({
    type: "stale_caught",
    state: "final",
    undo_state: "unavailable",
    item: rejectedItem,
    source_id: undefined,
    source_id_kind: undefined,
    acted_at: undefined,
    read_back: undefined,
    link: rejectedItem,
    intent_id: "unconfirmed-intent",
  });
  const rendered = await renderDailyReport({
    ...reportInput,
    records: [accepted, reversed, rejected],
  });
  expect(rendered.acts).toBe(1);
  expect(rendered.body).toContain(`Verdict: approve. [Act receipt](${link})`);
  expect(rendered.body).not.toContain(rejectedItem);
});

test.concurrent("a keyless legacy report leaves a source-accepted stale act and a late confirmation unreported", async () => {
  const covered = sourceAct({ at: "2026-11-04T13:01:00Z", acted_at: "2026-11-04T13:00:00Z" });
  const staleLink = `${item}#pullrequestreview-582`;
  const stale = sourceAct({
    type: "stale_caught",
    at: "2026-11-04T14:01:00Z",
    acted_at: "2026-11-04T14:00:00Z",
    state: "retry",
    undo_state: "reversed",
    link: staleLink,
    source_id: "582",
    intent_id: "intent-582",
    read_back: { review: { id: 582, state: "APPROVED", html_url: staleLink } },
  });
  const lateLink = `${item}#pullrequestreview-583`;
  const late = sourceAct({
    at: "2026-11-05T03:02:00Z",
    acted_at: "2026-11-04T15:00:00Z",
    link: lateLink,
    source_id: "583",
    intent_id: "intent-583",
    read_back: { review: { id: 583, state: "APPROVED", html_url: lateLink } },
  });
  const legacy = newEntry({
    type: "daily_report",
    kind: "proxy",
    day: "2026-11-05",
    at: "2026-11-05T03:01:00Z",
    state: "local",
    acts: 1,
    session,
    actor: `agent:${session}`,
  });
  const report = await renderDailyReport({
    ...reportInput,
    records: [covered, stale, legacy, late],
  });
  expect(report.acts).toBe(2);
  expect(report.body).not.toContain(link);
  expect(report.body).toContain(`Verdict: approve. [Act receipt](${staleLink})`);
  expect(report.body).toContain(`Verdict: approve. [Act receipt](${lateLink})`);
});

test.concurrent("the report prefers a native owner answer over its correction label and keeps distinct events", async () => {
  const ask = "dispatch://FIX-10/ask/4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
  const answeredAt = "2026-11-05T15:00:00Z";
  const native = newEntry({
    type: "owner_answer",
    kind: "questions",
    mode: "decide",
    item: ask,
    project: "FIX",
    revision: null,
    at: "2026-11-05T15:00:01Z",
    session,
    actor: `agent:${session}`,
    event_id: 620,
    event_at: answeredAt,
    owner_answer: { user: owner.email, at: answeredAt, selected: ["Green"], text: "Proceed" },
  });
  const label = newEntry({
    type: "owner_answer",
    kind: native.kind,
    mode: native.mode,
    item: ask,
    project: native.project,
    revision: native.revision,
    at: "2026-11-05T15:01:00Z",
    session,
    actor: `person:${owner.email}`,
    trigger: "correction",
    source: "dispatch",
    answer_event_id: "620",
    answered_at: answeredAt,
    answer: "Proceed",
    link: ask,
    feedback: "disagree",
  });
  const other = newEntry({ ...native, id: undefined, event_id: 621 });
  const legacy = newEntry({ ...label, id: undefined, answer_event_id: "619", answer: "Hold" });
  const report = await renderDailyReport({
    ...reportInput,
    records: [label, native, other, legacy],
  });
  expect(
    report.body
      .split("\n")
      .filter((line) => line.startsWith("- Owner on "))
      .map((line) => line.split("): ")[1])
  ).toEqual([
    "Green, Proceed. Proxy verdict: unavailable.",
    "Green, Proceed. Proxy verdict: unavailable.",
    "Hold. Proxy verdict: unavailable.",
  ]);
});

test.concurrent("the daily report names unattributed Inbox answers alongside valid counts", async () => {
  const feedbackCounts = { agreements: 2, disagreements: 1, unattributed: 3 };
  const rendered = await renderDailyReport({ ...reportInput, records: [], feedbackCounts });
  expect(rendered.body).toContain("2 agreements, 1 disagreements");
  expect(rendered.body).toMatch(/3 unattributed Inbox answers/i);
  const zero = await renderDailyReport({
    ...reportInput,
    records: [],
    feedbackCounts: { ...feedbackCounts, unattributed: 0 },
  });
  expect(zero.body).not.toContain("unattributed");
});

test.concurrent("round 8 finds a saved sender's legacy report before posting without a key or checkpoint", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const body = "A saved prior-day report";
    const accepted = {
      id: "accepted-old-report",
      issue_key: "TEST-7",
      author: { kind: "session", id: session },
      body: `${body}\n\n<!-- owner-proxy:daily-report-${roundSixDay} -->`,
    };
    await writeFile(
      f.reportsPath,
      `${JSON.stringify({
        type: "daily_report",
        stream: JSON.stringify([f.configPath, owner.email]),
        day: roundSixDay,
        at: roundSixReviewTime,
        body,
        destination,
        owner: owner.github,
        session,
        acts: 0,
        act_keys: [],
      })}\n`
    );
    await writeFile(f.statePath, JSON.stringify({ asks: [], comments: [accepted] }));
    expect(
      await f.invoke("report", `${roundSixNextDay}T08:00:00Z`, {
        publisher: "00000000-0000-0000-0000-000000000002",
      })
    ).toMatchObject({ code: 0 });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.comments).toEqual([accepted]);
    expect(state.reportWrites ?? []).toEqual([]);
  }, "12:00Z"));

test.concurrent.each([false, true])(
  "scheduled report settles in the first readback after a lost response that can see it (hidden once: %p)",
  (hiddenOnce) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          loseReportDay: roundSixDay,
          hideLostReportOnce: hiddenOnce,
          reportWire: [],
        })
      );
      const first = await f.invoke("report", roundSixReviewTime);
      const initial = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(initial.reportWire).toEqual(["POST", "GET"]);
      expect(initial.comments).toHaveLength(1);
      const sent = { code: 0, json: { state: "sent", link: `${destination}/comment/row-0` } };
      expect(first).toMatchObject(hiddenOnce ? { code: 1 } : sent);
      const retry = await f.invoke("report", `${roundSixDay}T12:07:00Z`, {
        publisher: "00000000-0000-0000-0000-000000000002",
      });
      expect(retry).toMatchObject(sent);
      const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(recovered.reportWire).toEqual(hiddenOnce ? ["POST", "GET", "GET"] : ["POST", "GET"]);
      expect(recovered.comments).toEqual(initial.comments);
    }, "12:00Z")
);

test.concurrent("scheduled report settles unknown when Dispatch cannot read after an uncertain report", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        loseReportDay: roundSixDay,
        failReportRead: true,
        reportWire: [],
      })
    );
    expect(await f.invoke("report", roundSixReviewTime)).toMatchObject({
      code: 0,
      json: { state: "unknown" },
    });
    expect(await f.invoke("wake", `${roundSixDay}T12:07:00Z`)).toMatchObject({ code: 0 });
    expect(await f.invoke("report", `${roundSixDay}T12:08:00Z`)).toMatchObject({
      code: 0,
      json: { state: "unknown" },
    });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.reportWire).toEqual(["POST", "GET"]);
    expect(state.comments).toHaveLength(1);
    expect(ownerNotices(state, /delivery of the daily report.*unknown/i)).toHaveLength(1);
  }, "12:00Z"));

test.concurrent.each([false, true, "edited with a readable writer"] as const)(
  "a marked report with an incomplete receipt stays unknown after its key expires (edit: %p)",
  (edited) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      const marker = `<!-- owner-proxy:daily-report-${roundSixDay} -->`;
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          loseReportDay: roundSixDay,
          hidePublicationWriter: typeof edited === "boolean" ? marker : undefined,
          editReadbackReport: edited ? marker : undefined,
          reportWire: [],
        })
      );
      const first = await f.invoke("report", roundSixReviewTime);
      const stored = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(stored.comments).toHaveLength(1);
      expect(stored.comments[0]).toMatchObject({ author: { kind: "session", id: session } });
      expect(stored.reportWire).toEqual(["POST", "GET"]);
      delete stored.reportReceipts;
      await writeFile(f.statePath, JSON.stringify(stored));

      expect((await f.invoke("report", `${roundSixNextDay}T12:17:00Z`)).code).toBe(0);
      expect((await f.invoke("wake", `${roundSixNextDay}T12:18:00Z`)).code).toBe(0);
      const final = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(
        final.reportWrites.filter(({ body }: { body: string }) => body.includes(marker))
      ).toHaveLength(1);
      expect(final.comments.filter(({ body }: { body: string }) => body.includes(marker))).toEqual(
        stored.comments
      );
      expect(first).toMatchObject({ code: 0, json: { day: roundSixDay, state: "unknown" } });
      expect(ownerNotices(final, /delivery of the daily report.*unknown/i)).toHaveLength(1);
    }, "12:00Z")
);

test("a matching review ask with an unreadable writer sends one owner notice", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await roundSixVerdict(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        lostAskResponse: true,
        hidePublicationWriter: roundSixMarker,
      })
    );
    const first = await f.invoke("review", roundSixReviewTime);
    const stored = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(stored.asks).toMatchObject([{ author: { kind: "session", id: session } }]);
    expect((await f.invoke("review", `${roundSixDay}T12:07:00Z`)).code).toBe(0);
    expect((await f.invoke("wake", `${roundSixDay}T12:08:00Z`)).code).toBe(0);
    expect((await f.invoke("wake", `${roundSixDay}T12:09:00Z`)).code).toBe(0);
    const final = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(final.askWrites).toHaveLength(1);
    expect(final.asks).toEqual(stored.asks);
    expect(first).toMatchObject({ code: 0, json: { day: roundSixDay, state: "unknown" } });
    expect(ownerNotices(final, /delivery of the review ask is unknown/i)).toHaveLength(1);
  }, "12:00Z"));

test.concurrent.each([
  "same key",
  "new key",
  "unknown while active",
  "unknown after expiry",
] as const)("round 8 reads before retrying an unconfirmed report (%s)", (outcome) =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        failReportDay: roundSixDay,
        reportWire: [],
      })
    );
    const unknown = outcome.startsWith("unknown");
    const sameDay = outcome === "same key" || outcome === "unknown while active";
    expect((await f.invoke("report", roundSixReviewTime)).code).toBe(1);
    const before = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(before.comments).toEqual([]);
    expect(before.reportWrites).toHaveLength(1);
    if (unknown) {
      await writeFile(f.statePath, JSON.stringify({ ...before, failReportRead: true }));
    }
    const dayOfRetry = sameDay ? roundSixDay : roundSixNextDay;
    const retryAt = `${dayOfRetry}T12:11:00Z`;
    const recovered = await f.invoke("report", retryAt);
    const firstKey = before.reportWrites[0].key;
    expect(firstKey).toBeTruthy();
    const after = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(after.reportWire.slice(0, 4)).toEqual(
      unknown && sameDay ? ["POST", "GET", "GET"] : ["POST", "GET", "GET", "POST"]
    );
    if (unknown) {
      expect(recovered.code).toBe(0);
      expect(await f.invoke("wake", `${dayOfRetry}T12:12:00Z`)).toMatchObject({ code: 0 });
      expect(await f.invoke("report", `${dayOfRetry}T12:13:00Z`)).toMatchObject({ code: 0 });
    }
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    const dayPosts = state.reportWrites.filter(({ body }: { body: string }) =>
      body.includes(`<!-- owner-proxy:daily-report-${roundSixDay} -->`)
    );
    if (unknown) {
      expect(dayPosts).toHaveLength(1);
      expect(
        (await f.ledger.readDays()).filter(
          (row) => row.type === "daily_report" && row.day === roundSixDay && row.state === "unknown"
        )
      ).toHaveLength(1);
      expect(ownerNotices(state, /unknown/i)).toHaveLength(1);
    } else {
      expect(dayPosts).toHaveLength(2);
      if (outcome === "same key") {
        expect(dayPosts.slice(1).map(({ key }: { key: string }) => key)).toEqual([firstKey]);
      } else {
        expect(dayPosts[1].key).not.toBe(firstKey);
      }
      expect(
        state.comments.filter(({ body }: { body: string }) =>
          body.includes(`<!-- owner-proxy:daily-report-${roundSixDay} -->`)
        )
      ).toHaveLength(1);
    }
  }, "12:00Z")
);

function ownerNotices(
  state: {
    failures?: { body: string; issue: string }[];
    comments?: { body: string; issue_key: string }[];
  },
  message: RegExp
) {
  return [
    ...(state.failures ?? []),
    ...(state.comments ?? []).map(({ body, issue_key }) => ({
      body,
      issue: `dispatch://${issue_key}`,
    })),
  ].filter(({ body }) => message.test(body));
}

test.concurrent("round 8 tells the owner about the unconfirmed ask and reads its document correction", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const verdict = await roundSixVerdict(f.ledger);
    const at = `${roundSixDay}T12:11:00Z`;
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        hideReviewAskDay: roundSixDay,
        reviewPublishedAt: at,
        reviewComments: [
          {
            id: "correction-without-ask-receipt",
            created_at: `${roundSixDay}T12:12:00Z`,
            author: { kind: "user", id: owner.email },
            body: "Correct this conclusion.",
            block_id: "review-heading",
          },
        ],
      })
    );
    expect(await f.invoke("report", roundSixReviewTime)).toMatchObject({
      json: { state: "sent" },
    });
    expect(await f.invoke("review", at)).toMatchObject({
      json: { state: "committed_unattributed" },
    });
    const before = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(ownerNotices(before, /accepted the review ask/i)).toEqual([]);
    expect(await f.invoke("wake", `${roundSixDay}T12:13:00Z`)).toMatchObject({ code: 0 });
    expect(await f.invoke("wake", `${roundSixDay}T12:14:00Z`)).toMatchObject({ code: 0 });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.askWrites).toHaveLength(1);
    expect(ownerNotices(state, /accepted the review ask/i)).toHaveLength(1);
    expect(
      (await f.ledger.readDays()).filter((row) => row.type === "review_comment")
    ).toMatchObject([{ entry_id: verdict.id, answer_event_id: "correction-without-ask-receipt" }]);
  }, "12:00Z"));

test.concurrent.each([false, true])(
  "round 8 honors the original report destination or tells the owner where it failed (%p)",
  (unavailable) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], failReportDay: roundSixDay })
      );
      expect((await f.invoke("report", roundSixReviewTime)).code).toBe(1);
      const before = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(before.comments).toEqual([]);
      const config = JSON.parse(await readFile(f.configPath, "utf8"));
      await writeFile(f.configPath, JSON.stringify({ ...config, report_to: "dispatch://TEST-8" }));
      if (unavailable) {
        await writeFile(f.statePath, JSON.stringify({ ...before, unavailableIssue: "TEST-7" }));
      }
      await f.invoke("report", `${roundSixDay}T12:11:00Z`);
      if (unavailable) {
        expect(await f.invoke("wake", `${roundSixDay}T12:12:00Z`)).toMatchObject({ code: 0 });
        expect(await f.invoke("wake", `${roundSixDay}T12:13:00Z`)).toMatchObject({ code: 0 });
      }
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      const notices = ownerNotices(state, /report .*could not be delivered/i);
      if (unavailable) {
        expect(
          state.comments.filter(({ issue_key }: { issue_key: string }) => issue_key === "TEST-7")
        ).toEqual([]);
        expect(notices).toMatchObject([
          {
            issue: "dispatch://TEST-8",
            body: expect.stringContaining(`# Owner proxy report for ${roundSixDay}`),
          },
        ]);
      } else {
        expect(notices).toEqual([]);
        expect(state.comments).toMatchObject([{ issue_key: "TEST-7" }]);
      }
    }, "12:00Z")
);

test.concurrent("replaces an expired report key at the current destination after reading the old one", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({ asks: [], comments: [], failReportDay: roundSixDay, reportRoutes: [] })
    );
    expect((await f.invoke("report", roundSixReviewTime)).code).toBe(1);
    const before = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(before.comments).toEqual([]);
    expect(before.reportWrites).toHaveLength(1);
    const originalKey = before.reportWrites[0].key;

    const config = JSON.parse(await readFile(f.configPath, "utf8"));
    await writeFile(f.configPath, JSON.stringify({ ...config, report_to: "dispatch://TEST-8" }));
    expect(await f.invoke("report", `${roundSixNextDay}T12:03:00.001Z`)).toMatchObject({
      code: 0,
    });

    const after = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(
      after.reportRoutes.slice(before.reportRoutes.length, before.reportRoutes.length + 2)
    ).toEqual([
      ["GET", "/api/v1/issues/TEST-7/comments"],
      ["POST", "/api/v1/issues/TEST-8/comments"],
    ]);
    const { key } = after.reportWrites[1];
    expect(key).not.toBe(originalKey);
    expect(
      (await f.ledger.readDays()).filter(
        (row) => row.day === roundSixDay && row.state === "posting"
      )
    ).toMatchObject([
      { type: "daily_report", destination: "dispatch://TEST-7", key: originalKey },
      { type: "daily_report", destination: "dispatch://TEST-8", key },
    ]);
  }, "12:00Z"));

test.concurrent("round 8 stops an ambiguous review ask after its key expires", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await f.ledger.append(
      newEntry({
        type: "daily_report",
        kind: "proxy",
        day: roundSixDay,
        state: "local",
        session,
        actor: `agent:${session}`,
      })
    );
    await roundSixVerdict(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        lostAskResponse: true,
        hideReviewAskDay: roundSixDay,
      })
    );
    expect((await f.invoke("review", roundSixReviewTime)).code).toBe(1);
    const before = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(before.asks).toHaveLength(1);
    delete before.askReceipts;
    await writeFile(f.statePath, JSON.stringify(before));
    expect((await f.invoke("review", "2026-11-07T08:00:00Z")).code).toBe(0);
    for (const at of ["2026-11-07T08:01:00Z", "2026-11-07T08:02:00Z"]) {
      const wake = await f.invoke("wake", at);
      expect(wake.code).toBe(0);
      expect(wake.json.work).not.toContainEqual(
        expect.objectContaining({ reason: "review", entry_id: roundSixDay })
      );
    }
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.asks).toHaveLength(1);
    expect(state.askWrites).toHaveLength(1);
    expect(ownerNotices(state, /review ask.*unknown/i)).toHaveLength(1);
    expect(
      (await f.ledger.readDays()).filter(
        (row) => row.type === "daily_review" && row.day === roundSixDay
      )
    ).toContainEqual(expect.objectContaining({ state: "unknown" }));
  }, "12:00Z"));

test.concurrent("round 8 recovers a missed review day with no prior snapshot", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await roundSixVerdict(f.ledger);
    expect(await f.invoke("review", `${roundSixNextDay}T12:06:00Z`)).toMatchObject({ code: 0 });
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(Object.keys(state.documents ?? {})).toEqual([`owner-proxy-review-${roundSixDay}-md`]);
    expect(state.asks).toMatchObject([{ question: expect.stringContaining(roundSixMarker) }]);
    const published = (await f.ledger.readDays()).find(
      (row) => row.type === "daily_review" && row.day === roundSixDay && row.state === "sent"
    );
    expect(published?.expires_at).toBe("2026-11-07T12:06:00.000Z");
  }, "12:00Z"));

test.concurrent("round 8 excludes its pending old-destination ask and recovers the original review", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await roundSixVerdict(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        hideReviewAskDay: roundSixDay,
        lostAskResponse: true,
      })
    );
    expect((await f.invoke("review", roundSixReviewTime)).code).toBe(1);
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    const [savedAsk] = state.asks;
    expect(state.asks).toHaveLength(1);
    const actual = {
      ...savedAsk,
      issue_key: "TEST-7",
      kind: "question",
      state: "open",
      waiting_on: "human",
      created_at: `${roundSixDay}T12:01:00Z`,
    };
    const lookalike = { ...actual, id: "row-1", author: { kind: "user", id: owner.email } };
    await writeFile(f.statePath, JSON.stringify({ ...state, asks: [actual, lookalike] }));
    await writeFile(`${f.statePath}.inbox`, JSON.stringify([actual, lookalike]));
    await writeFile(
      `${f.reportsPath}.ask-delivery.jsonl`,
      `${await readFile(`${f.reportsPath}.ask-delivery.jsonl`, "utf8")}${JSON.stringify({
        type: "daily_ask_attempt",
        identity: "unreadable identity",
        sender: session,
      })}\n`
    );
    const config = JSON.parse(await readFile(f.configPath, "utf8"));
    await writeFile(f.configPath, JSON.stringify({ ...config, report_to: "dispatch://TEST-8" }));
    const wake = await f.invoke("wake", `${roundSixDay}T12:07:00Z`);
    expect(wake.code).toBe(0);
    expect(wake.json.work).not.toContainEqual(
      expect.objectContaining({ kind: "questions", item: `${destination}/ask/${actual.id}` })
    );
    expect(wake.json.work).not.toContainEqual(
      expect.objectContaining({ kind: "questions", item: `${destination}/ask/${lookalike.id}` })
    );
    const visible = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(ownerNotices(visible, /Could not check pending owner proxy ask row-1/)).toHaveLength(1);
    delete visible.hideReviewAskDay;
    await writeFile(f.statePath, JSON.stringify(visible));
    expect(await f.invoke("review", `${roundSixDay}T12:08:00Z`)).toMatchObject({
      code: 0,
      json: { state: "sent", ask: `${destination}/ask/${actual.id}` },
    });
    expect(JSON.parse(await readFile(f.statePath, "utf8")).askWrites).toHaveLength(1);
  }, "12:00Z"));

test.concurrent("incomplete and foreign exact Inbox markers stay with the owner while an inline mention goes to the proxy", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await roundSixVerdict(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        hideReviewAskDay: roundSixDay,
        lostAskResponse: true,
      })
    );
    expect((await f.invoke("review", roundSixReviewTime)).code).toBe(1);
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    const [savedAsk] = state.asks;
    const pending = {
      ...savedAsk,
      author: undefined,
      kind: "question",
      state: "open",
      waiting_on: "human",
      created_at: `${roundSixDay}T12:01:00Z`,
    };
    const lookalike = { ...pending, id: "row-1", author: { kind: "user", id: owner.email } };
    const ordinary = { ...lookalike, id: "row-2", question: `Please explain ${roundSixMarker}` };
    const asks = [pending, lookalike, ordinary];
    await writeFile(f.statePath, JSON.stringify({ ...state, asks }));
    await writeFile(`${f.statePath}.inbox`, JSON.stringify(asks));
    const wake = await f.invoke("wake", `${roundSixDay}T12:07:00Z`);
    expect(wake.code).toBe(0);
    expect(wake.json.work).toContainEqual(
      expect.objectContaining({ item: `${destination}/ask/${ordinary.id}` })
    );
    expect(wake.json.work).not.toContainEqual(
      expect.objectContaining({ item: `${destination}/ask/${pending.id}` })
    );
    expect(wake.json.work).not.toContainEqual(
      expect.objectContaining({ item: `${destination}/ask/${lookalike.id}` })
    );
    expect((await f.invoke("wake", `${roundSixDay}T12:08:00Z`)).code).toBe(0);
    const latest = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(latest.askWrites).toHaveLength(1);
    expect(ownerNotices(latest, /Could not check pending owner proxy ask/)).toHaveLength(1);
  }, "12:00Z"));

test.concurrent("an unknown hold retries once with its original key after a complete absence read", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const hold = await f.ledger.append(
      newEntry({
        type: "mode_hold",
        kind: "questions",
        scope: "owner",
        state: "shadow",
        at: `${roundSixDay}T11:59:00Z`,
        session,
        actor: `agent:${session}`,
      })
    );
    const marker = `<!-- owner-proxy:mode-hold-${hold.id} -->`;
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        holdFault: { marker, outcome: "lost_before_create" },
      })
    );
    expect((await f.invoke("wake", roundSixReviewTime)).code).toBe(0);
    expect((await f.invoke("wake", `${roundSixDay}T12:07:00Z`)).code).toBe(0);
    const before = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(before.asks).toEqual([]);
    expect(before.askWrites).toHaveLength(1);
    expect(ownerNotices(before, /Delivery of the mode hold ask is unknown/)).toHaveLength(1);
    await writeFile(f.statePath, JSON.stringify({ ...before, holdAskReadback: "absent" }));
    const config = JSON.parse(await readFile(f.configPath, "utf8"));
    await writeFile(f.configPath, JSON.stringify({ ...config, report_to: "dispatch://TEST-8" }));
    expect((await f.invoke("wake", `${roundSixDay}T12:08:00Z`)).code).toBe(0);
    expect((await f.invoke("wake", `${roundSixDay}T12:09:00Z`)).code).toBe(0);
    const after = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(after.holdAskReads).toEqual(["TEST-7"]);
    expect(after.askWrites).toEqual([before.askWrites[0], before.askWrites[0]]);
    expect(after.asks).toMatchObject([
      { issue_key: "TEST-7", question: expect.stringContaining(marker) },
    ]);
    expect(after.asks).toHaveLength(1);
    expect(ownerNotices(after, /Delivery of the mode hold ask is unknown/)).toHaveLength(1);
  }, "12:00Z"));

test.concurrent("a mode hold ask with a mismatched readback recipient sends one owner notice", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const hold = await f.ledger.append(
      newEntry({
        type: "mode_hold",
        kind: "questions",
        scope: "owner",
        state: "shadow",
        at: `${roundSixDay}T11:59:00Z`,
        session,
        actor: `agent:${session}`,
      })
    );
    const marker = `<!-- owner-proxy:mode-hold-${hold.id} -->`;
    await writeFile(
      f.statePath,
      JSON.stringify({ asks: [], comments: [], lostAskResponse: true, wrongAskRecipient: marker })
    );
    expect((await f.invoke("wake", roundSixReviewTime)).code).toBe(0);
    expect((await f.invoke("wake", `${roundSixDay}T12:07:00Z`)).code).toBe(0);
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.askWrites).toHaveLength(1);
    expect(state.asks).toMatchObject([{ asked_of: owner.email }]);
    expect(ownerNotices(state, /Delivery of the mode hold ask is unknown/)).toHaveLength(1);
    expect(await f.ledger.readDays()).toContainEqual(
      expect.objectContaining({ type: "mode_hold_ask", hold_id: hold.id, state: "unknown" })
    );
  }, "12:00Z"));

test.concurrent.each(["refused", "committed"] as const)(
  "round 8 delivers one hold ask failure and still notifies for the later hold (%s)",
  (outcome) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      const hold = async (project?: string) =>
        f.ledger.append(
          newEntry({
            type: "mode_hold",
            kind: "questions",
            project,
            scope: project ? "project" : "owner",
            state: "shadow",
            at: `${roundSixDay}T11:59:00Z`,
            session,
            actor: `agent:${session}`,
          })
        );
      const ownerHold = await hold();
      const projectHold = await hold("OTHER");
      const marker = `<!-- owner-proxy:mode-hold-${ownerHold.id} -->`;
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          holdFault: { marker, outcome },
        })
      );
      expect(await f.invoke("wake", roundSixReviewTime, { reverseLedgerIds: true })).toMatchObject({
        code: 0,
      });
      const opening = (await f.ledger.readDays()).filter(
        (row) => row.type === "mode_hold_ask" && row.hold_id === projectHold.id
      );
      expectSameInstantWithReverseIds(
        opening.find((row) => row.state === "attempting"),
        opening.find((row) => typeof row.ask_id === "string")
      );
      expect(await f.invoke("wake", `${roundSixDay}T12:07:00Z`)).toMatchObject({ code: 0 });
      expect(await f.invoke("wake", `${roundSixDay}T12:08:00Z`)).toMatchObject({ code: 0 });
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(
        state.askWrites.filter(({ question }: { question: string }) => question.includes(marker))
      ).toHaveLength(1);
      const rows = await f.ledger.readDays();
      const details = rows.filter((row) => row.type === "report" || row.hold_id === ownerHold.id);
      const failures = ownerNotices(
        state,
        outcome === "refused" ? /FORBIDDEN/ : /receipt could not be (?:attributed|confirmed)/i
      );
      expect(
        failures,
        JSON.stringify({ failureDelivery: state.failures, records: details })
      ).toHaveLength(1);
      expect(
        rows.filter((row) => row.type === "mode_hold_ask" && typeof row.ask_id === "string")
      ).toMatchObject([{ hold_id: projectHold.id }]);
      expect(
        rows.filter(
          (row) => row.type === "mode_hold_notice" && row.hold_id === projectHold.id && row.link
        )
      ).toHaveLength(1);
    }, "12:00Z")
);

test.concurrent.each([false, true])(
  "round 8 respects the expired hold notice key when readback is incomplete (%p)",
  (unreadable) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      const hold = await f.ledger.append(
        newEntry({
          type: "mode_hold",
          kind: "questions",
          scope: "owner",
          state: "shadow",
          at: `${roundSixDay}T11:59:00Z`,
          session,
          actor: `agent:${session}`,
        })
      );
      const marker = `<!-- owner-proxy:mode-hold-${hold.id} -->`;
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], failNoticeMarker: marker })
      );
      expect(await f.invoke("wake", roundSixReviewTime)).toMatchObject({ code: 0 });
      const before = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(before.comments).toEqual([]);
      expect(before.reportWrites).toHaveLength(1);
      if (unreadable) {
        await writeFile(f.statePath, JSON.stringify({ ...before, failReportRead: true }));
      }
      expect(await f.invoke("wake", "2026-11-07T08:00:00Z")).toMatchObject({ code: 0 });
      expect(await f.invoke("wake", "2026-11-07T08:07:00Z")).toMatchObject({ code: 0 });
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(state.asks).toHaveLength(1);
      if (unreadable) {
        expect(state.reportWrites).toHaveLength(1);
        expect(ownerNotices(state, /mode hold notice.*unknown/i)).toHaveLength(1);
      } else {
        expect(state.reportWrites).toHaveLength(2);
        expect(state.reportWrites[1].key).not.toBe(state.reportWrites[0].key);
        expect(state.comments).toHaveLength(1);
      }
    }, "12:00Z")
);

test.concurrent.each(["refused", "committed"] as const)(
  "a settled hold notice with an unsuccessful receipt sends one failure through the real route (%s)",
  (outcome) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      const hold = await f.ledger.append(
        newEntry({
          type: "mode_hold",
          kind: "questions",
          scope: "owner",
          state: "shadow",
          session,
          at: `${roundSixDay}T11:59:00Z`,
          actor: `agent:${session}`,
        })
      );
      const marker = `<!-- owner-proxy:mode-hold-${hold.id} -->`;
      await writeFile(
        f.statePath,
        JSON.stringify({
          asks: [],
          comments: [],
          ...(outcome === "refused" ? { refuseNextReport: true } : { commitHoldNotice: marker }),
        })
      );
      expect((await f.invoke("wake", roundSixReviewTime)).code).toBe(0);
      expect((await f.invoke("wake", `${roundSixDay}T12:07:00Z`)).code).toBe(0);
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(state.reportWrites).toHaveLength(1);
      expect(state.comments).toHaveLength(outcome === "refused" ? 0 : 1);
      expect(state.failures).toMatchObject([
        {
          issue: destination,
          body: expect.stringContaining(
            outcome === "refused"
              ? "Dispatch refused the mode hold notice"
              : "Dispatch committed the mode hold notice but its receipt could not be attributed"
          ),
        },
      ]);
      const failureType =
        outcome === "refused" ? "write_refused" : "dispatch_committed_unattributed";
      const key = `owner-proxy:${failureType}:mode_hold_notice:${state.reportWrites[0].key}`;
      const rows = await f.ledger.readDays();
      expect(rows.filter((row) => row.type === "report" && row.failure_key === key)).toMatchObject([
        { state: "observed", failure_type: failureType },
      ]);
    }, "12:00Z")
);

test.concurrent.each(["canonical", "edited"] as const)(
  "a scheduled review verifies the %s Markdown against Dispatch's native rendering",
  (storedForm) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      const verdict = await roundSixVerdict(f.ledger, {
        id: "01MB6A1W3HSWK11XWRZVSXW97S",
        item: "dispatch://TEST-7/ask/native-review",
        situation: "Use owner_proxy for PR #7 with [x] from <bot>.",
      });
      const [input, canonical] = await Promise.all([
        Bun.file(new URL("./fixtures/daily-review-native-input.md", import.meta.url)).text(),
        Bun.file(new URL("./fixtures/daily-review-native-canonical.md", import.meta.url)).text(),
      ]);
      expect(input).not.toBe(canonical);
      const stored =
        storedForm === "canonical"
          ? canonical
          : canonical.replace("Keep the original decision", "Replace the original decision");
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], reviewRendering: { input, canonical, stored } })
      );
      const result = await f.invoke("review", roundSixReviewTime);
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      const document = `${destination}/artifact/owner-proxy-review-${roundSixDay}-md`;
      expect(state.uploadedReviewMarkdown).toBe(input);
      expect(state.markdown).toBe(stored);
      expect(state.reviewRoundTrips).toBe(1);
      if (storedForm === "canonical") {
        expect(result).toMatchObject({
          code: 0,
          json: { day: roundSixDay, state: "sent", document },
        });
        expect(state.asks).toHaveLength(1);
        expect(state.askWrites).toHaveLength(1);
        expect(state.asks[0].question).toContain(document);
        expect(await f.ledger.readDays()).toContainEqual(
          expect.objectContaining({
            type: "daily_review",
            state: "sent",
            sections: { "review-heading": verdict.id },
          })
        );
      } else {
        expect(result).toMatchObject({
          code: 0,
          json: { day: roundSixDay, state: "committed_unattributed" },
        });
        expect(state.asks).toHaveLength(0);
      }
    }, "12:00Z")
);

test.concurrent("a scheduled review refuses an existing document made by a different writer", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    const verdict = await roundSixVerdict(f.ledger);
    const artifact = `owner-proxy-review-${roundSixDay}-md`;
    await writeFile(
      f.statePath,
      JSON.stringify({
        asks: [],
        comments: [],
        documents: { [artifact]: `## Review ${verdict.id}\n\nA document from another writer.` },
        documentAuthors: { [artifact]: { kind: "user", id: "someone-else@example.test" } },
        reviewPublishedAt: roundSixReviewTime,
      })
    );
    expect((await f.invoke("review", roundSixReviewTime)).code).toBe(1);
    const state = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(state.asks).toHaveLength(0);
    expect(
      (await f.ledger.readDays()).filter(
        (row) => row.type === "daily_review" && row.state === "document_sent"
      )
    ).toHaveLength(0);
  }, "12:00Z"));
