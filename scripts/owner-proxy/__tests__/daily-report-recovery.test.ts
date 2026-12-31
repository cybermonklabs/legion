import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const reportCommand = new URL(
  "../../../skills/owner-proxy/scripts/lib/daily-commands.ts",
  import.meta.url
).pathname;
const wakeLimit = new URL(
  "../../../skills/owner-proxy/scripts/lib/wake-report-limit.ts",
  import.meta.url
).pathname;
const reportBudget = new URL(
  "../../../skills/owner-proxy/scripts/lib/report-post-budget.ts",
  import.meta.url
).pathname;
const owner = { email: "owner@example.test", github: "example-owner" };
const destination = "dispatch://TEST-7";
const origin = "http://127.0.0.1:1";
const session = "00000000-0000-0000-0000-000000000001";
const dayMs = 86_400_000;

async function withDailyFixture(
  run: (fixture: {
    invoke(
      command: "wake" | "review" | "report",
      at?: string,
      options?: { publisher?: string; omit?: boolean }
    ): Promise<{ code: number; json: Record<string, unknown>; stderr: string }>;
    ledger: Ledger;
    configPath: string;
    reportsPath: string;
    statePath: string;
  }) => Promise<void>,
  reviewAt = "00:00Z",
  clock?: string
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-report-recovery-"));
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
    async function setClock(at: string) {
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
`
      );
    }
    await writeFile(
      join(directory, "agent-secrets"),
      `#!/bin/sh
case "$1" in
  self) printf '%s\n' '{"grants":[],"pending_requests":[]}' ;;
  DATADOG_HOST_INTAKE=DD_API_KEY) cat >/dev/null ;;
  *)
    for arg do last="$arg"; done
    case "$last" in
      /auth/whoami) printf '%s\n' '{"event_head":"0"}' ;;
      /api/v1/events/log\\?*) printf '%s\n' '[]' ;;
      /api/v1/inbox\\?*)
        if test -f "$OWNER_PROXY_FIXTURE_STATE.inbox"; then
          cat "$OWNER_PROXY_FIXTURE_STATE.inbox"
        else
          printf '%s\n' '[]'
        fi
        ;;
      *) exit 2 ;;
    esac
    ;;
esac
`,
      { mode: 0o700 }
    );
    await writeFile(
      join(directory, "dispatch"),
      String.raw`#!${process.execPath}
import { readFileSync, writeFileSync } from 'node:fs';
const [command, ...args] = Bun.argv.slice(2);
const flag = (key) => args[args.indexOf(key) + 1];
if (command === 'comment' && flag('--ref') === 'dispatch://TEST-7') {
  await Bun.stdin.text();
  console.log(JSON.stringify({ id: 'failure-comment' }));
  process.exit(0);
}
const file = process.env.OWNER_PROXY_FIXTURE_STATE;
const state = JSON.parse(readFileSync(file, 'utf8'));
const save = () => writeFileSync(file, JSON.stringify(state));
const path = flag('--path');
const print = (value, status = 'created') => console.log(JSON.stringify(
  args.includes('--keyed-outcome') ? {status,receipt:value} : value
));
if ((command === 'artifact' && flag('--issue') === 'TEST-7') ||
    (path === '/api/v1/issues/TEST-7/artifacts' && args.includes('--method'))) {
  const input = await Bun.stdin.text();
  const { name, content } = command === 'artifact'
    ? { name: flag('--name'), content: input }
    : JSON.parse(input);
  const id = name.replace(/\./g, '-');
  state.documents ??= {};
  state.documents[id] = content;
  state.markdown = content;
  save();
  print({ id });
} else if (command === 'api' && path.startsWith('/api/v1/issues/TEST-7/artifacts/')) {
  if (state.failReview) {
    state.failReview = false;
    save();
    console.error('fixture review publication unavailable');
    process.exit(1);
  }
  const id = path.split('/').at(-1);
  if (!state.documents?.[id]) {
    console.log('ARTIFACT_NOT_FOUND: no review exists');
    process.exit(1);
  }
  print({ id, kind: 'doc', created_at: state.reviewPublishedAt });
} else if (command === 'api' && /^\/api\/v1\/artifacts\/[^/]+\/text\?blocks=true$/.test(path)) {
  const markdown = state.documents[path.split('/')[4]];
  const heading = /^## Review .+$/m.exec(markdown);
  if (!heading) process.exit(2);
  const from = Buffer.byteLength(markdown.slice(0, heading.index));
  print({ markdown, token: 'fixture-token', blocks: [
    { id: 'review-heading', type: 'heading', from, to: from + Buffer.byteLength(heading[0]) },
  ] });
} else if (command === 'api' && /^\/api\/v1\/artifacts\/[^/]+\/comments$/.test(path)) {
  if (!state.documents?.[path.split('/')[4]]) process.exit(2);
  print(state.reviewComments ?? []);
} else if (command === 'api' && /^\/api\/v1\/asks\/row-\d+$/.test(path)) {
  const ask = state.asks.find((row) => row.id === path.split('/').at(-1));
  if (!ask) process.exit(2);
  print({ ask });
} else if (command === 'api' && (path === '/api/v1/issues/TEST-7/asks' || path === '/api/v1/issues/TEST-7/comments')) {
  const rows = path.endsWith('/asks') ? state.asks : state.comments;
  if (!args.includes('--method')) {
    if (state.failReportRead && path.endsWith('/comments')) {
      delete state.failReportRead;
      save();
      console.error('fixture could not read comment receipts');
      process.exit(1);
    }
    print(path.endsWith('/asks') && state.hideReviewAskDay
      ? rows.filter((row) => row.id !== 'row-0' || !row.question.includes('<!-- owner-proxy:daily-review-' + state.hideReviewAskDay + ' -->'))
      : rows);
  } else {
    const input = JSON.parse(await Bun.stdin.text());
    if (path.endsWith('/asks')) {
      state.askWrites ??= [];
      state.askWrites.push({ key: flag('--idempotency-key'), question: input.question });
    } else {
      const key = flag('--idempotency-key');
      if (!key || !args.includes('--keyed-outcome')) process.exit(5);
      state.reportWrites ??= [];
      state.reportWrites.push({ key, body: input.body, session: process.env.OMP_SESSION_ID });
      if (state.refuseNextReport) {
        delete state.refuseNextReport;
        save();
        console.log(JSON.stringify({ status: 'refused', code: 'FORBIDDEN' }));
        process.exit(1);
      }
      const previous = state.reportReceipts?.[key];
      if (previous) {
        save();
        print(previous, 'replayed');
        process.exit(0);
      }
    }
    if (path.endsWith('/asks') && state.failReviewAskDay &&
        input.question?.includes('<!-- owner-proxy:daily-review-' + state.failReviewAskDay + ' -->')) {
      delete state.failReviewAskDay;
      save();
      console.error('dispatch: status: 503\nfixture rejected the review ask');
      process.exit(1);
    }
    if (state.failReportDay && input.body?.includes('<!-- owner-proxy:daily-report-' + state.failReportDay + ' -->')) {
      delete state.failReportDay;
      save();
      console.error('fixture rejected the older report');
      process.exit(1);
    }
    if (path.endsWith('/asks') && input.asked_of !== 'owner@example.test') process.exit(3);
    const row = { id: 'row-' + rows.length, author: { kind: 'session', id: process.env.OMP_SESSION_ID }, ...input };
    rows.push(row);
    if (path.endsWith('/comments')) {
      state.reportReceipts ??= {};
      state.reportReceipts[flag('--idempotency-key')] = row;
      const marker = 'owner-proxy:daily-report-';
      if (state.commitWithoutReportReceipt && input.body?.includes(marker + state.commitWithoutReportReceipt)) {
        delete state.commitWithoutReportReceipt;
        state.failReportRead = true;
        save();
        console.log(JSON.stringify({ status: 'committed_no_receipt' }));
        process.exit(0);
      }
      if (state.loseReportDay && input.body?.includes(marker + state.loseReportDay)) {
        delete state.loseReportDay;
        save();
        console.error('dispatch: status: 503\nfixture lost the report receipt');
        process.exit(1);
      }
    }
    save();
    if (path.endsWith('/asks') && state.hideReviewAskDay &&
        row.question.includes('<!-- owner-proxy:daily-review-' + state.hideReviewAskDay + ' -->')) {
      if (args.includes('--keyed-outcome')) {
        console.log(JSON.stringify({ status: 'committed_no_receipt' }));
        process.exit(0);
      }
      console.error('dispatch: status: 503\nfixture lost the review ask receipt');
      process.exit(1);
    }
    print(row);
  }
} else {
  console.error('Unexpected fixture command', command, path);
  process.exit(4);
}
`,
      { mode: 0o700 }
    );
    const omittedReport = join(directory, "omitted-report.ts");
    await writeFile(
      omittedReport,
      `import { dailyReportCommand } from ${JSON.stringify(reportCommand)};
try {
  let result;
  if (await Bun.file(${JSON.stringify(reportBudget)}).exists()) {
    const { claimReportPost } = await import(${JSON.stringify(reportBudget)});
    for (let i = 0; i < 3; i++) await claimReportPost({ destination: ${JSON.stringify(destination)} });
    result = await dailyReportCommand([], ${JSON.stringify(configPath)});
  } else {
    const { sendWakeReportPost, withWakeReportLimit } = await import(${JSON.stringify(wakeLimit)});
    const noop = async () => {};
    result = await withWakeReportLimit(async () => {
      for (let i = 0; i < 3; i++) await sendWakeReportPost(noop, noop);
      return dailyReportCommand([], ${JSON.stringify(configPath)});
    });
  }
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
      { publisher = session, omit = false } = {}
    ) => {
      if (at) await setClock(at);
      const args = [
        ...(at ? ["--preload", preload] : []),
        ...(omit ? [omittedReport] : [cli, command, "--config", configPath]),
      ];
      const child = Bun.spawn([process.execPath, ...args], {
        env: {
          PATH: `${directory}:/usr/bin:/bin`,
          DISPATCH_URL: origin,
          OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation,
          OWNER_PROXY_FIXTURE_STATE: statePath,
          XDG_STATE_HOME: directory,
          OMP_SESSION_ID: publisher,
        },
        timeout: 25_000,
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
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

test.each([false, true])(
  "the daily wake retries a prior saved report after today's succeeds (committed without receipt: %s)",
  (committed) =>
    withDailyFixture(async (f) => {
      const today = new Date().toISOString().slice(0, 10);
      const yesterday = new Date(Date.parse(`${today}T00:00:00Z`) - dayMs)
        .toISOString()
        .slice(0, 10);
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
      expect(await f.invoke("report", `${today}T00:01:00Z`)).toMatchObject({
        code: 1,
        json: { error: `Could not deliver the report for ${yesterday}` },
      });
      const reports = (await f.ledger.readDays()).filter((row) => row.type === "daily_report");
      expect(reports.filter((row) => row.day === yesterday).map((row) => row.state)).toEqual(
        committed ? ["posting", "post_committed"] : ["posting"]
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
        json: { work: [] },
      });
    }),
  30_000
);

test.each([false, true])(
  "an omitted daily report keeps only authorized attempts for an old receipt (%p)",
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
      expect(await f.invoke("report", at, { omit: true })).toMatchObject({
        code: 1,
        json: { error: expect.stringContaining("wake limit") },
      });
      const saved = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(saved.comments).toEqual([]);
      expect(saved.reportWrites ?? []).toHaveLength(earlierAttempt ? 1 : 0);
      const sourceComment = {
        id: "source-report",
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
      expect(recovered.reportWrites).toHaveLength(earlierAttempt ? 2 : 1);
    }),
  30_000
);

test.each([false, true])(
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
    }),
  25_000
);

test(
  "wake and review recover a 503 across UTC midnight and complete each day after scoped ask readback",
  () =>
    withDailyFixture(async (f) => {
      const earlier = "2026-11-05";
      const later = "2026-11-06";
      const appendVerdict = async (day: string, answer: string) => {
        await f.ledger.append(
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
          })
        );
      };
      const reviewRows = async () =>
        (await f.ledger.readDays()).filter(
          (entry) => entry.type === "daily_review" && entry.state === "sent"
        );

      await f.ledger.append(
        newEntry({
          type: "start",
          kind: "proxy",
          state: "running",
          session,
          actor: `agent:${session}`,
          grants: [],
          at: `${earlier}T11:58:00Z`,
        })
      );
      await appendVerdict(earlier, "Use the original answer");
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], failReviewAskDay: earlier })
      );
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

      await appendVerdict(later, "Use the next day's answer");
      await writeFile(f.statePath, JSON.stringify({ ...failed, hideReviewAskDay: earlier }));
      expect(await f.invoke("review", `${later}T12:00:20Z`)).toMatchObject({ code: 0 });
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
      await writeFile(f.statePath, JSON.stringify(pending));
      const config = JSON.parse(await readFile(f.configPath, "utf8"));
      await writeFile(f.configPath, JSON.stringify({ ...config, review_at: "13:00Z" }));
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
          expires_at: "2026-11-06T12:00:00.000Z",
        },
      ]);
      const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(recovered.asks).toEqual(pending.asks);
      expect(recovered.askWrites).toEqual(pending.askWrites);
      expect(recovered.documents["owner-proxy-review-2026-11-05-md"]).toBe(saved.body);
    }, "12:00Z"),
  65_000
);

test.each(["00:00Z", "12:00Z"])(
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
    ),
  30_000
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
      session,
      actor: `agent:${session}`,
      grants: [],
    })
  );
}

async function roundSixVerdict(ledger: Ledger) {
  return ledger.append(
    newEntry({
      type: "verdict",
      kind: "questions",
      project: "TEST",
      item: "dispatch://TEST-7/ask/round-six-fixture",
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
        situation: "The fixture needs a choice.",
        uncertainty: "The choice affects scope.",
        owner_words: [],
      },
    })
  );
}

test.each([false, true])(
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
        expect(await f.invoke("review", roundSixReviewTime)).toMatchObject({ code: 1 });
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
    }, "12:00Z"),
  30_000
);

test("a typed refusal of the daily report prevents a replacement publisher from resending", () =>
  withDailyFixture(async (f) => {
    await roundSixStart(f.ledger);
    await writeFile(
      f.statePath,
      JSON.stringify({ asks: [], comments: [], refuseNextReport: true })
    );
    const first = await f.invoke("report", roundSixReviewTime);
    const retry = await f.invoke("report", `${roundSixDay}T12:06:00Z`, {
      publisher: "00000000-0000-0000-0000-000000000002",
    });
    const { comments, reportWrites } = JSON.parse(await readFile(f.statePath, "utf8"));
    expect(reportWrites).toHaveLength(1);
    expect(comments).toEqual([]);
    expect(first).toMatchObject({ code: 1, json: { error: expect.stringContaining("FORBIDDEN") } });
    expect(retry).toMatchObject({ code: 1, json: first.json });
  }, "12:00Z"));

test(
  "round 6 wake schedules missing reports from the recorded start across midnight",
  () =>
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
    }, "12:00Z"),
  30_000
);

test(
  "round 6 recovers a source comment during receipt loss and a legacy snapshot expiry",
  () =>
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
          reviewPublishedAt: publishedAt,
        })
      );
      await f.invoke("review", roundSixReviewTime);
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
      await f.invoke("wake", `${roundSixNextDay}T08:01:00Z`);
      const rows = await f.ledger.readDays();
      expect(rows.find((row) => row.type === "daily_review" && row.state === "sent")).toMatchObject(
        {
          day: roundSixDay,
          expires_at: `${roundSixNextDay}T12:00:00.000Z`,
        }
      );
      expect(rows.filter((row) => row.type === "review_comment")).toMatchObject([
        { entry_id: verdict.id, answer_event_id: "before-ledger" },
      ]);
    }, "12:00Z"),
  30_000
);

test(
  "round 6 pending review asks stay with the owner when the marker and writer match",
  () =>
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
      expect(wake.json.reports).not.toContainEqual(
        expect.objectContaining({ key: expect.stringContaining("daily-review-ask-read:") })
      );
      expect(
        (wake.json.work as { kind: string; item: string }[])
          .filter(({ kind }) => kind === "questions")
          .map(({ item }) => item)
          .sort()
      ).toEqual([`${destination}/ask/row-1`, `${destination}/ask/row-2`]);
    }, "12:00Z"),
  30_000
);

test(
  "round 6 reads back an old ambiguous report after its transport key has expired",
  () =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], loseReportDay: roundSixDay })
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
    }, "12:00Z"),
  30_000
);

test.each(["parent", "personal token"])(
  "round 6 reports an unattributed committed ask once and refuses a %s impostor",
  (impostor) =>
    withDailyFixture(async (f) => {
      await roundSixStart(f.ledger);
      await roundSixVerdict(f.ledger);
      await writeFile(
        f.statePath,
        JSON.stringify({ asks: [], comments: [], hideReviewAskDay: roundSixDay })
      );
      const publisher = "00000000-0000-0000-0000-000000000002";
      await f.invoke("review", roundSixReviewTime, { publisher });
      const state = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(state.asks).toHaveLength(1);
      state.asks.push({
        ...state.asks[0],
        id: "row-1",
        author:
          impostor === "parent"
            ? { kind: "session", id: session }
            : {
                kind: "user",
                id: owner.email,
                act: { session: publisher, session_proven: true, token_id: "personal-token" },
              },
      });
      await writeFile(f.statePath, JSON.stringify(state));
      const retry = () => f.invoke("review", `${roundSixDay}T12:04:00Z`);
      expect(await retry()).toMatchObject({ code: 0, json: { state: "pending" } });
      expect(await retry()).toMatchObject({ code: 0, json: { state: "pending" } });
      const rows = await f.ledger.readDays();
      expect(rows.filter((row) => row.type === "daily_review" && row.state === "sent")).toEqual([]);
      const failures = rows.filter((row) => row.state === "committed_unattributed");
      expect(failures).toMatchObject([
        {
          type: "report",
          kind: "proxy",
          failure_type: "dispatch_committed_unattributed",
          failure_item: `${destination}/artifact/owner-proxy-review-${roundSixDay}-md`,
          failure_key: expect.any(String),
          write_operation: "daily_review_ask",
        },
      ]);
      const reports = (await readFile(f.reportsPath, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(reports.filter((row) => row.type === "report")).toMatchObject([
        { failure_key: failures[0]?.failure_key },
      ]);
      expect(JSON.parse(await readFile(f.statePath, "utf8")).askWrites).toHaveLength(1);
    }, "12:00Z"),
  30_000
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

test("a first daily report includes an earlier retained act once", async () => {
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

test("the daily report includes a source-accepted stale act with its verdict and receipt once", async () => {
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

test("a keyless legacy report leaves a source-accepted stale act and a late confirmation unreported", async () => {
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

test("the report prefers a native owner answer over its correction label and keeps distinct events", async () => {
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

test("the daily report names unattributed Inbox answers alongside valid counts", async () => {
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
