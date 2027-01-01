import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { recoverReportJournal } from "../../../skills/owner-proxy/scripts/lib/failure-report-recovery.ts";
import { pendingReports } from "../../../skills/owner-proxy/scripts/lib/report-pending.ts";
import { queueFailureForWake } from "../../../skills/owner-proxy/scripts/lib/report-wake-queue.ts";

const at = "2026-11-06T12:00:00.000Z";
const destination = "dispatch://FIXTURE-9";
const failure = {
  type: "destination_unavailable",
  message: "A daily report could not be delivered.",
  at,
  key: "daily-report-destination:2026-11-06",
  session: "proxy-fixture",
};

test.each([
  { outcome: "a refused destination", reportTo: destination, queued: true, refused: destination },
  { outcome: "no destination", reportTo: undefined, queued: false, refused: undefined },
])("a daily notice stops after $outcome", async ({ reportTo, queued, refused }) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-daily-notice-"));
  const previousState = process.env.XDG_STATE_HOME;
  process.env.XDG_STATE_HOME = directory;
  try {
    const config = {
      report_to: reportTo,
      ledger: join(directory, "ledger.md"),
      owner: { email: "owner@example.test", github: "example-owner" },
    };
    expect(await queueFailureForWake(config, failure)).toBe(queued);
    const initial = await recoverReportJournal(config, []);
    expect(initial.reports).toHaveLength(queued ? 1 : 0);
    const key = initial.reports[0]?.retryOf;
    const terminal = newEntry({
      type: "report",
      kind: "proxy",
      state: "delivery_failed",
      at,
      session: failure.session,
      actor: failure.session,
      failure_type: failure.type,
      failure_key: failure.key,
      owner_delivered: false,
      delivery_destination: reportTo,
      delivery_key: key,
      delivery_pending: [],
      destination_refused: refused,
    });
    const recovered = await recoverReportJournal(config, [terminal]);
    expect(recovered.reports).toEqual([]);
    expect([...pendingReports([terminal])]).toEqual([]);
  } finally {
    if (previousState === undefined) delete process.env.XDG_STATE_HOME;
    else process.env.XDG_STATE_HOME = previousState;
    await rm(directory, { recursive: true, force: true });
  }
});

test("an older daily notice omitted by the R13 limit remains pending", () => {
  const omitted = newEntry({
    type: "report",
    kind: "proxy",
    state: "reported",
    at,
    session: failure.session,
    actor: failure.session,
    failure_type: failure.type,
    failure_key: failure.key,
    message: failure.message,
    owner_delivered: false,
    delivery_destination: destination,
    delivery_omitted: true,
    delivery_pending: [],
  });
  expect([...pendingReports([omitted])]).toMatchObject([
    { failure: { type: failure.type, message: failure.message }, previous: { pending: ["owner"] } },
  ]);
});
