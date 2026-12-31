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
      /api/v1/events/log\\?*|/api/v1/inbox\\?*) printf '%s\n' '[]' ;;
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
const file = process.env.OWNER_PROXY_FIXTURE_STATE;
const state = JSON.parse(readFileSync(file, 'utf8'));
const save = () => writeFileSync(file, JSON.stringify(state));
const flag = (key) => args[args.indexOf(key) + 1];
const path = flag('--path');
const print = (value) => console.log(JSON.stringify(
  args.includes('--keyed-outcome') ? {status:'created',receipt:value} : value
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
  print({ id, kind: 'doc' });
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
  print([]);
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
      ? rows.filter((row) => !row.question.includes('<!-- owner-proxy:daily-review-' + state.hideReviewAskDay + ' -->'))
      : rows);
  } else {
    const input = JSON.parse(await Bun.stdin.text());
    if (path.endsWith('/asks')) {
      state.askWrites ??= [];
      state.askWrites.push({ key: flag('--idempotency-key'), question: input.question });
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
import { sendWakeReportPost, withWakeReportLimit } from ${JSON.stringify(wakeLimit)};
const noop = async () => {};
try {
  const result = await withWakeReportLimit(async () => {
    for (let i = 0; i < 3; i++) await sendWakeReportPost(noop, noop);
    return dailyReportCommand([], ${JSON.stringify(configPath)});
  });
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
        timeout: 12_000,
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
  "the daily wake retries a prior saved report after today completes (posting recorded: %s)",
  (posting) =>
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
          ...(posting ? { failReportDay: yesterday } : { failReportRead: true }),
        })
      );
      expect(await f.invoke("report")).toMatchObject({
        code: 1,
        json: { error: `Could not deliver the report for ${yesterday}` },
      });
      const reports = (await f.ledger.readDays()).filter((row) => row.type === "daily_report");
      expect(reports.filter((row) => row.day === yesterday).map((row) => row.state)).toEqual(
        posting ? ["posting"] : []
      );
      expect(reports.filter((row) => row.state === "sent")).toMatchObject([{ day: today }]);
      const wake = await f.invoke("wake");
      expect(wake.code).toBe(0);
      expect(wake.json.work).toContainEqual(
        expect.objectContaining({
          kind: "proxy",
          reason: "review",
          entry_id: today,
        })
      );
      expect(await f.invoke("report")).toMatchObject({
        code: 0,
        json: { day: today, state: "sent" },
      });
      expect(
        JSON.parse(await readFile(f.statePath, "utf8")).comments.map(
          (row: { body: string }) => row.body
        )
      ).toEqual([
        expect.stringContaining(`<!-- owner-proxy:daily-report-${today} -->`),
        `${body}\n\n<!-- owner-proxy:daily-report-${yesterday} -->`,
      ]);
      expect(await f.invoke("wake")).toMatchObject({ code: 0, json: { work: [] } });
    }),
  30_000
);

test.each([false, true])(
  "an omitted daily report preserves only a previously attempted sender (%p)",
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
      saved.comments.push({
        id: "source-report",
        body: `${body}\n\n${marker}`,
        author: { kind: "session", id: session },
      });
      await writeFile(f.statePath, JSON.stringify(saved));
      await rm(`${f.reportsPath}.ask-delivery.jsonl`);

      const publisher = "00000000-0000-0000-0000-000000000002";
      const reportId = earlierAttempt ? "source-report" : "row-1";
      expect(await f.invoke("report", at, { publisher })).toMatchObject({
        code: 0,
        json: { state: "sent", link: `${destination}/comment/${reportId}` },
      });
      const recovered = JSON.parse(await readFile(f.statePath, "utf8"));
      expect(recovered.comments).toHaveLength(earlierAttempt ? 1 : 2);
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
        (await f.ledger.readDays()).filter((entry) => entry.type === "daily_review");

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
      expect(await f.invoke("review", `${later}T12:01:00Z`)).toMatchObject({ code: 1 });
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
  30_000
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
            ? { code: 1, json: { error: "Run today's owner-proxy review before reporting it" } }
            : { code: 0, json: { due: false } }
        );
        expect(
          (await f.ledger.readDays()).filter(
            (row) => row.type === "daily_report" && row.state === "sent"
          )
        ).toMatchObject([{ day: yesterday }]);
      },
      reviewAt,
      "2026-11-06T08:00:00Z"
    ),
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
