import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  dailyWindow,
  scheduledDailyWork,
} from "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const config = { review_at: "03:00Z" } as ProxyConfig;
const now = new Date("2026-11-06T03:05:00Z");

function completed(type: string, day: string, state: string) {
  return newEntry({
    type,
    kind: "proxy",
    day,
    state,
    actor: "agent:test",
    session: "test",
    at: now.toISOString(),
  });
}

test("one review work entry appears at the configured UTC boundary and stays until the report is sent", () => {
  expect(dailyWindow(new Date("2026-11-06T02:59:59.999Z"), config.review_at)).toBeUndefined();
  expect(scheduledDailyWork({ config, now, records: [] })).toMatchObject([
    {
      kind: "proxy",
      reason: "review",
      revision: "2026-11-06",
      arrived: "2026-11-06T03:00:00.000Z",
    },
  ]);
  expect(
    scheduledDailyWork({ config, now, records: [completed("daily_review", "2026-11-06", "empty")] })
  ).toHaveLength(1);
  expect(
    scheduledDailyWork({
      config,
      now,
      records: [
        completed("daily_review", "2026-11-06", "empty"),
        completed("daily_report", "2026-11-05", "sent"),
      ],
    })
  ).toHaveLength(1);
  expect(
    scheduledDailyWork({
      config,
      now,
      records: [
        completed("daily_review", "2026-11-06", "empty"),
        completed("daily_report", "2026-11-06", "sent"),
      ],
    })
  ).toHaveLength(0);
});

const readState = temporaryDirectory("owner-proxy-daily-read");

test("reading daily checkpoints leaves a missing report journal absent", async () => {
  const adapter = new URL(
    "../../../skills/owner-proxy/scripts/lib/daily-run-report-file.ts",
    import.meta.url
  );
  const child = Bun.spawn(
    [
      process.execPath,
      "--no-env-file",
      "-e",
      `const { readDailyRunReports, readDailyRunReviews } = await import(${JSON.stringify(adapter.href)});
console.log(JSON.stringify([await readDailyRunReports("fixture"), await readDailyRunReviews("fixture")]));`,
    ],
    { env: { ...process.env, XDG_STATE_HOME: readState }, stdout: "pipe", stderr: "pipe" }
  );
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stderr).toBe(0);
  expect(JSON.parse(stdout)).toEqual([[], []]);
  expect(await Bun.file(join(readState, "legion/owner-proxy/reports.jsonl")).exists()).toBe(false);
});

test("the public CLI registers both report and review commands", async () => {
  const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
    .pathname;
  const child = Bun.spawn([process.execPath, cli], {
    timeout: 12_000,
    stdin: "ignore",
    stdout: "pipe",
    stderr: "ignore",
  });
  const [code, stdout] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  expect(code).toBe(1);
  const body = JSON.parse(stdout);
  expect(body.error).toMatch(/\breport\b/);
  expect(body.error).toMatch(/\breview\b/);
});
