import { expect, test } from "bun:test";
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
