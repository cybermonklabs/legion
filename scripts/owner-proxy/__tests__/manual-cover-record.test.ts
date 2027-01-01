import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;

test("manual cover records an observed act once and the daily report compares its verdict", async () => {
  const directory = await mkdtemp(join(memoryRoot(), "owner-proxy-cover-record-"));
  try {
    const path = join(directory, "ledger.md");
    const ledger = openLedger(path);
    const item = "dispatch://TEST-7/ask/manual-cover-item";
    const link = "dispatch://TEST-7/ask/manual-cover-receipt";
    const actedAt = "2026-11-05T14:00:00Z";
    const verdict = await ledger.append(
      newEntry({
        type: "verdict",
        kind: "questions",
        item,
        revision: null,
        mode: "shadow",
        verdict: "act",
        act_text: "Keep the policy",
        at: "2026-11-05T13:58:00Z",
        session: "fixture-judge",
        actor: "agent:fixture-judge",
      })
    );
    const recorded = [];
    for (let index = 0; index < 2; index++) {
      const child = Bun.spawn(
        [process.execPath, cli, "record-cover-act", "--entry-json", "-", "--ledger", path],
        {
          env: { ...process.env, OMP_SESSION_ID: "fixture-manual-cover" },
          stdin: new Blob([
            JSON.stringify({
              kind: "questions",
              item,
              revision: null,
              acted_at: actedAt,
              answer: "Change the policy",
              link,
            }),
          ]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(code, stdout || stderr).toBe(0);
      recorded.push(JSON.parse(stdout).entry);
    }
    expect(recorded[0]).toMatchObject({
      type: "cover_act",
      actor: "manual_cover",
      session: "fixture-manual-cover",
      acted_at: actedAt,
      link,
    });
    expect(recorded[1]).toEqual(recorded[0]);
    const records = await ledger.readDays();
    expect(records.filter((entry) => entry.type === "cover_act")).toHaveLength(1);
    const handled = newEntry({ ...verdict, id: undefined, type: "handled", state: "final" });
    expect(await ledger.append(handled, { ifLatest: verdict.id })).toEqual(handled);
    const report = await renderDailyReport({
      records,
      config: { owner: { email: "owner@example.test", github: "example-owner" } } as ProxyConfig,
      from: new Date("2026-11-05T03:00:00Z"),
      to: new Date("2026-11-06T03:00:00Z"),
      reviewWritten: true,
    });
    expect(report.acts).toBe(0);
    expect(report.body).toContain(
      `Manual cover on [${item}](${link}): Change the policy. Proxy verdict: Keep the policy.`
    );
  } finally {
    await rm(directory, { recursive: true });
  }
});
