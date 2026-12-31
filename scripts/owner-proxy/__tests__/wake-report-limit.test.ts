import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { queueDailyFailure } from "../../../skills/owner-proxy/scripts/lib/daily-failure-queue.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  deliverFailure,
  reportFields,
} from "../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { pendingReports } from "../../../skills/owner-proxy/scripts/lib/wake-reports.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";

test("a wake caps attempted Dispatch report posts across retries and new failures", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-report-limit-"));
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const postsPath = join(dir, "posts.jsonl");
  const rowsPath = join(dir, "inbox.json");
  try {
    const now = Date.now();
    writeFileSync(
      config,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "example-model",
        ledger: ledgerPath,
        report_to: "dispatch://FIXTURE-9",
        credentials: { dispatch: "EXAMPLE_DISPATCH" },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    writeFileSync(postsPath, "");
    writeFileSync(
      rowsPath,
      JSON.stringify(
        Array.from({ length: 5 }, (_, index) => ({
          id: `ask-${index}`,
          kind: "question",
          issue_key: "FIXTURE-1",
          created_at: new Date(now).toISOString(),
        }))
      )
    );
    const ledger = openLedger(ledgerPath);
    await ledger.append(
      newEntry({
        type: "start",
        kind: "proxy",
        state: "running",
        session,
        actor: session,
        at: new Date(now - 6_000).toISOString(),
        event_cursor: 0,
        grants: [],
      })
    );
    const retries = [
      ["session_only", "prior session retry"],
      ["source_unreadable", "first post will be rejected"],
      ["notice_from_new_kind", "first unknown type"],
      ["missed_event", "earlier missed event"],
      ["another_unrecognized_type", "second unknown type"],
    ];
    for (const [index, [type, message]] of retries.entries()) {
      await ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: index === 0 ? "reported" : "delivery_failed",
          session,
          actor: session,
          at: new Date(now - 5_000 + index).toISOString(),
          failure_type: type,
          message,
          attempted_key: `fixture-retry-${index}`,
          delivery_pending: [index === 0 ? "session" : "owner"],
        })
      );
    }

    writeFileSync(
      join(dir, "agent-secrets"),
      `#!/bin/bash
if [[ "$1" == "self" ]]; then
  printf '%s\\n' '{"grants":[],"pending_requests":[]}'
  exit 0
fi
if [[ "$1" == "DATADOG_HOST_INTAKE=DD_API_KEY" ]]; then
  cat >/dev/null
  exit 0
fi
case "\${!#}" in
  /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
  /api/v1/events/log\\?*) printf '%s\\n' '[]' ;;
  /api/v1/inbox\\?*) cat "$REPORT_LIMIT_INBOX" ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    writeFileSync(join(dir, "envoy"), `#!/bin/sh\nprintf '%s\\n' '${session}'\n`, { mode: 0o700 });
    writeFileSync(
      join(dir, "dispatch"),
      `#!/bin/bash
if [[ "$1" == api && "$3" == /api/v1/issues/FIXTURE-8/events\\?* ]]; then
  printf '%s\\n' '[{"type":"comment.created","issue_key":"FIXTURE-8","actor":{"kind":"session","id":"${session}","proven":true},"payload":{"body":"owner-proxy example-owner route 00000000-0000-0000-0000-000000000002 FIXTURE-9"}}]'
  exit 0
fi
if [[ "$1" != comment || "$2" != --ref || "$3" != dispatch://FIXTURE-9 ]]; then
  exit 2
fi
body=$(cat)
first=0
if [[ ! -s "$REPORT_LIMIT_POSTS" ]]; then first=1; fi
printf '%s\\000' "$body" >> "$REPORT_LIMIT_POSTS"
if [[ "$first" == 1 && "$body" == *"first post will be rejected"* ]]; then exit 1; fi
if [[ "$body" == *omitted* ]]; then exit 1; fi
`,
      { mode: 0o700 }
    );

    const clock = join(dir, "clock.ts");
    const wake = (at = now) => {
      writeFileSync(clock, `Date.now = () => ${at};\n`);
      const result = Bun.spawnSync(
        [process.execPath, "--preload", clock, cli, "wake", "--config", config],
        {
          env: {
            ...process.env,
            PATH: `${dir}:/usr/bin:/bin`,
            XDG_STATE_HOME: dir,
            ...attestDispatchFixture(dir, "http://127.0.0.1:32579"),
            OWNER_PROXY_DOWNTIME_ISSUE: "FIXTURE-8",
            OMP_SESSION_ID: session,
            REPORT_LIMIT_INBOX: rowsPath,
            REPORT_LIMIT_POSTS: postsPath,
          },
        }
      );
      if (result.exitCode !== 0)
        throw new Error(result.stdout.toString() + result.stderr.toString());
      return JSON.parse(result.stdout.toString());
    };
    const posts = () => readFileSync(postsPath, "utf8").split("\0").filter(Boolean);

    expect(wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
    expect(posts()).toEqual([
      expect.stringContaining("first post will be rejected"),
      expect.stringContaining("first unknown type"),
      expect.stringContaining("earlier missed event"),
    ]);
    const records = await ledger.readDays();
    expect(
      records.filter((entry) => entry.type === "report" && typeof entry.failure_item === "string")
    ).toHaveLength(5);
    const unknown = records.findLast((entry) => entry.failure_type === "another_unrecognized_type");
    expect(unknown?.delivery_pending).toEqual([]);
    expect(unknown?.delivery_omitted).toBe(true);
    const journalPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
    const receipts = () =>
      readFileSync(journalPath, "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
    expect(receipts().filter((row) => row.type === "report_post_refused")).toHaveLength(6);

    expect(wake(now + 5 * 60_000)).toMatchObject({
      sources: { questions: { ok: true, count: 5 } },
    });
    expect(
      receipts().filter(
        ({ type }) => type.startsWith("report_omission") || type === "report_posts_omitted"
      )
    ).toEqual([
      expect.objectContaining({ type: "report_posts_omitted", count: 6 }),
      expect.objectContaining({ type: "report_omission_post_failed", count: 6 }),
    ]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}, 90_000);

test("a queued daily notice stays due after the R13 budget omits it", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-daily-notice-limit-"));
  try {
    const ledger = openLedger(join(dir, "ledger.md"));
    const now = new Date();
    await ledger.append(
      newEntry({ type: "start", kind: "proxy", state: "running", session, actor: session })
    );
    await queueDailyFailure(ledger, session, now, {
      key: "daily-report-destination:dispatch://FIXTURE-9:2026-11-06",
      type: "destination_unavailable",
      operation: "daily_report",
      message: "A report could not be delivered to its saved destination.",
    });
    const initial = [...pendingReports(await ledger.readDays())];
    expect(initial).toHaveLength(1);
    const [notice] = initial;
    if (!notice) throw new Error("The daily notice was never queued");
    await ledger.append(
      newEntry({
        ...reportFields(
          notice.failure,
          {
            locallyRecorded: true,
            ownerDelivered: false,
            ownerOmitted: true,
            pending: [],
            errors: [],
          },
          notice.retryOf
        ),
        session,
        actor: session,
      })
    );
    const due = [...pendingReports(await ledger.readDays())];
    expect(due.map(({ retryOf, previous }) => [retryOf, previous.pending])).toEqual([
      [notice.retryOf, ["owner"]],
    ]);
    await ledger.append(
      newEntry({
        ...reportFields(
          notice.failure,
          {
            locallyRecorded: true,
            ownerDelivered: true,
            pending: [],
            errors: [],
          },
          notice.retryOf
        ),
        session,
        actor: session,
      })
    );
    expect([...pendingReports(await ledger.readDays())]).toEqual([]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test.each([undefined, "dispatch://FIXTURE-9"])(
  "a queued daily notice stops after a terminal owner destination outcome (%p)",
  async (reportTo) => {
    const dir = mkdtempSync(join(tmpdir(), "owner-proxy-daily-terminal-notice-"));
    const previousState = process.env.XDG_STATE_HOME;
    process.env.XDG_STATE_HOME = dir;
    try {
      const ledgerPath = join(dir, "ledger.md");
      const ledger = openLedger(ledgerPath);
      await ledger.append(
        newEntry({ type: "start", kind: "proxy", state: "running", session, actor: session })
      );
      await queueDailyFailure(ledger, session, new Date(), {
        key: "daily-owner-notice-terminal-destination",
        type: "destination_unavailable",
        message: "The saved report could not be delivered.",
      });
      const [notice] = [...pendingReports(await ledger.readDays())];
      if (!notice) throw new Error("The daily notice was never queued");
      const attempt = await deliverFailure(
        {
          owner: { email: "owner@example.test", github: "example-owner" },
          ledger: ledgerPath,
          report_to: reportTo,
        },
        notice.failure,
        undefined,
        async () => {
          throw new Error("No POST is expected without an attested destination");
        },
        notice.previous
      );
      expect(attempt.pending).toEqual([]);
      expect(attempt.refusedDestination).toBe(reportTo);
      await ledger.append(
        newEntry({
          ...reportFields(notice.failure, attempt, notice.retryOf),
          session,
          actor: session,
        })
      );
      expect([...pendingReports(await ledger.readDays())]).toEqual([]);
    } finally {
      if (previousState === undefined) delete process.env.XDG_STATE_HOME;
      else process.env.XDG_STATE_HOME = previousState;
      rmSync(dir, { recursive: true, force: true });
    }
  }
);
