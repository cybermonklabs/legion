import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { SourceResult } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  runWake,
  type WakeEntry,
  type WakeRuntime,
} from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const createSourceDirectory = temporaryDirectories("owner-proxy-source-reports", {
  root: memoryRoot(),
});

test("ten CLI wakes report a stuck source once per report type", async () => {
  const dir = createSourceDirectory();
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const posts = join(dir, "posts");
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
  writeFileSync(posts, "");
  const { append, readDays } = openLedger(ledgerPath);
  await append(
    newEntry({
      type: "start",
      kind: "proxy",
      state: "running",
      session,
      actor: session,
      at: new Date(Date.now() - 5_000).toISOString(),
      event_cursor: 0,
      grants: [],
    })
  );
  writeFileSync(
    join(dir, "agent-secrets"),
    `#!/bin/bash
if [[ "$1" == self ]]; then
  printf '%s\\n' '{"grants":[],"pending_requests":[]}'
  exit 0
fi
if [[ "$1" == DATADOG_HOST_INTAKE=DD_API_KEY ]]; then
  cat >/dev/null
  exit 0
fi
case "\${!#}" in
  /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
  /api/v1/events/log\\?*) printf '%s\\n' '[]' ;;
  /api/v1/inbox\\?*)
    if [[ "$FIXTURE_SOURCE" == healthy ]]; then
      printf '%s\\n' '[]'
    else
      printf '%s\\n' "$FIXTURE_SOURCE" >&2
      exit 1
    fi
    ;;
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
if [[ "$1" != comment || "$2" != --ref || "$3" != dispatch://FIXTURE-9 || "$4" != --body-file || "$5" != - ]]; then
  exit 2
fi
body=$(cat)
printf '%s\\000' "$body" >> "$FIXTURE_POSTS"
`,
    { mode: 0o700 }
  );
  const env = {
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    PATH: `${dir}:/usr/bin:/bin`,
    HOME: dir,
    TMPDIR: dir,
    XDG_CONFIG_HOME: dir,
    XDG_STATE_HOME: dir,
    ...attestDispatchFixture(dir, "http://127.0.0.1:32579"),
    OWNER_PROXY_DOWNTIME_ISSUE: "FIXTURE-8",
    OMP_SESSION_ID: session,
    FIXTURE_POSTS: posts,
  };
  const wake = async (source: string) => {
    const child = Bun.spawn(
      [process.execPath, "--no-install", "--no-env-file", cli, "wake", "--config", config],
      {
        env: { ...env, FIXTURE_SOURCE: source },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) throw new Error(`Wake exited ${code} in ${dir}\n${stdout}${stderr}`);
    return JSON.parse(stdout);
  };
  const delivered = () =>
    readFileSync(posts, "utf8")
      .split("\0")
      .filter(Boolean)
      .map((body) => /^Owner proxy reported (\S+?) at /.exec(body)?.[1] ?? body);

  const down = "Inbox transport unavailable";
  for (let count = 0; count < 10; count++) {
    const wakeResult = await wake(count === 2 ? "Other error from the same Inbox" : down);
    expect(wakeResult.sources.questions).toMatchObject({ ok: false });
  }
  const duringOutage = delivered();
  expect((await wake("healthy")).sources.questions).toMatchObject({ ok: true, count: 0 });
  const afterRecovery = delivered();
  expect((await wake(down)).sources.questions).toMatchObject({ ok: false });
  const afterNewFailure = delivered();
  const reportRows = (await readDays()).filter((row) => row.type === "report");
  console.log(JSON.stringify({ duringOutage, afterRecovery, afterNewFailure }));
  expect(duringOutage).toEqual(["source_unreadable", "source_unreadable_twice"]);
  expect(afterRecovery).toEqual(duringOutage);
  expect(afterNewFailure).toEqual([...duringOutage, "source_unreadable"]);
  expect(reportRows.map(({ owner_delivered }) => owner_delivered)).toEqual([true, true, true]);
});

const at = "2026-12-29T10:00:00.000Z";
const down = "Fixture source unavailable";
const healthy: SourceResult = { ok: true, count: 0, items: [] };
const failure: SourceResult = { ok: false, error: down };

function sourceWake(rejectFirst = false) {
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", at, id: "start", event_cursor: 0 },
    { type: "wake", kind: "proxy", at, id: "reconciled", full: true },
  ];
  const sends: string[] = [];
  let minute = 0;
  let rejects = rejectFirst;
  const wake = (options: { eventFails?: boolean; waitingFails?: boolean } = {}) => {
    const now = new Date(Date.parse(at) + ++minute * 60_000);
    return runWake({
      now,
      records,
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => (options.waitingFails === false ? healthy : failure),
          full: async () => healthy,
          fromEvent: async () => null,
        },
      ],
      dispatch: {
        head: async () => 0,
        events: async () => {
          if (options.eventFails) throw new Error(down);
          return [];
        },
      },
      alwaysAsk: [],
      append: async (fields) => {
        const entry = { ...fields, at: now.toISOString(), id: String(records.length) };
        records.push(entry);
        return entry;
      },
      report: async ({ type }, previous) => {
        sends.push(`${previous ? "retry" : "new"} ${type}`);
        if (rejects && type === "source_unreadable") {
          rejects = false;
          return { ownerDelivered: false, errors: ["fixture rejected"], pending: ["owner"] };
        }
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    } satisfies WakeRuntime);
  };
  return { records, sends, wake };
}

test("source report retry reuses its receipt even when the first wake was interrupted", async () => {
  const fixture = sourceWake(true);
  await fixture.wake();
  expect(fixture.records.pop()?.type).toBe("wake");
  await fixture.wake();
  await fixture.wake();
  expect(fixture.sends).toEqual([
    "new source_unreadable",
    "retry source_unreadable",
    "new source_unreadable_twice",
  ]);
  const attempts = fixture.records.filter(
    ({ type, failure_type }) => type === "report" && failure_type === "source_unreadable"
  );
  expect(attempts).toHaveLength(2);
  expect(attempts[1]?.report_retry_of).toBe(attempts[0]?.id);
  expect(attempts[1]?.attempted_key).toBe(attempts[0]?.attempted_key);
});

test("source reports distinguish event replay recovery from a still-failing waiting read", async () => {
  const fixture = sourceWake();
  await fixture.wake({ eventFails: true });
  await fixture.wake({ eventFails: true });
  await fixture.wake();
  const newEventFailure = await fixture.wake({ eventFails: true });
  expect(newEventFailure.reports.map(({ type }) => type)).toEqual(["source_unreadable"]);
  expect(newEventFailure.reports[0]?.message).toContain("Dispatch event log");
  expect(fixture.sends).toEqual([
    "new source_unreadable",
    "new source_unreadable_twice",
    "new source_unreadable",
  ]);
});

test.each(["cause-keyed", "path-keyed"])(
  "source reports read %s legacy receipts",
  async (format) => {
    const fixture = sourceWake();
    for (const [index, type] of ["source_unreadable", "source_unreadable_twice"].entries()) {
      const timestamp = new Date(Date.parse(at) + index * 1_000).toISOString();
      const firstKey =
        format === "cause-keyed"
          ? `source_unreadable:${timestamp}:${down}`
          : `source_unreadable:questions:waiting_read:${timestamp}`;
      fixture.records.push(
        {
          type: "report",
          kind: "proxy",
          id: `report-${index}`,
          at: timestamp,
          failure_type: type,
          failure_at: timestamp,
          failure_kind: "questions",
          owner_delivered: true,
          delivery_pending: [],
          attempted_key: index === 0 ? firstKey : `${type}:questions:${timestamp}`,
        },
        {
          type: "wake",
          kind: "proxy",
          id: `wake-${index}`,
          at: timestamp,
          sources: { questions: { ok: false, count: 0, error: down, at: timestamp } },
        }
      );
    }
    await fixture.wake();
    expect(fixture.sends).toEqual([]);
    await fixture.wake({ waitingFails: false });
    await fixture.wake();
    expect(fixture.sends).toEqual(["new source_unreadable"]);
  }
);
