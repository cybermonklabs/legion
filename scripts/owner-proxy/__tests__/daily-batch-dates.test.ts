import { expect, test } from "bun:test";
import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { recordDailyFeedback } from "../../../skills/owner-proxy/scripts/lib/daily-feedback.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

test("review comments are appended together only within their original ledger day", async () => {
  const owner = "owner@example.test";
  const document = "dispatch://TEST-7/artifact/daily-review";
  const file = openLedger(join(await mkdtemp(join(tmpdir(), "daily-batch-dates-")), "ledger.md"));
  const config = { owner: { email: owner }, ledger: "dispatch://TEST" } as ProxyConfig;
  const days = ["2026-11-04", "2026-11-05", "2026-11-04", "2026-11-05"];
  const common = { actor: "agent:judge", session: "judge", revision: null };
  const targets = days.map((day, index) =>
    newEntry({
      ...common,
      mode: "shadow",
      verdict: "act",
      type: "verdict",
      at: `${day}T04:00:00Z`,
      kind: "questions",
      item: `dispatch://TEST-7/ask/item-${index}`,
    })
  );
  for (const target of targets) await file.append(target);
  await file.append(
    newEntry({
      ...common,
      type: "daily_review",
      kind: "proxy",
      state: "document_sent",
      at: "2026-11-05T04:00:00Z",
      document,
      sections: Object.fromEntries(targets.map(({ id }, index) => [`block-${index}`, id])),
      entry_ids: targets.map(({ id }) => id),
    })
  );
  const batches: unknown[][] = [];
  const ledger: typeof file = {
    ...file,
    async appendBatch(entries) {
      batches.push(entries.map((row) => row.entry_id));
      return file.appendBatch(entries);
    },
  };
  await recordDailyFeedback({
    config,
    ledger,
    now: new Date("2026-11-06T06:00:00Z"),
    session: "reader",
    delivery: {
      async readAsk() {
        return;
      },
      async readComments() {
        return targets.map((_, index) => ({
          id: `comment-${index}`,
          block: `block-${index}`,
          by: owner,
          at: "2026-11-05T05:00:00Z",
          link: `${document}/comment/comment-${index}`,
          body: "This act needs another look.",
        }));
      },
    },
  });
  expect(batches).toEqual([
    [targets[0].id, targets[2].id],
    [targets[1].id, targets[3].id],
  ]);
  for (const day of new Set(days)) {
    const rows = (await file.readDays(day, day)).filter((entry) => entry.type === "review_comment");
    expect(rows.map((row) => row.entry_id)).toEqual(
      targets.filter((_, index) => days[index] === day).map(({ id }) => id)
    );
  }
});
