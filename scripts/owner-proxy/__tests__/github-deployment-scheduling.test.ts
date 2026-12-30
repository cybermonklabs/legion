import { expect, test } from "bun:test";
import { deploymentVerdict } from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const repository = "https://github.com/example/service";
const head = "e".repeat(40);
const baseTime = Date.now();
const time = (offset: number) => new Date(baseTime + offset).toISOString();
const waits = Array.from({ length: 5 }, (_, index) => {
  const id = 41 + index;
  return {
    item: `${repository}/actions/runs/${id}#environment-8`,
    project: "EXAMPLE",
    arrived: time(-60_000 + index * 1000),
    revision: {
      run_id: id,
      run_attempt: 1,
      environment_id: 8,
      environment: "sandbox",
      workflow_file: ".github/workflows/deploy.yml",
      job_name: "Deploy",
      job_id: 500 + index,
      head,
    },
  };
});

const preview =
  "diff --git a/deploy.txt b/deploy.txt\n--- a/deploy.txt\n+++ b/deploy.txt\n@@ -1 +1 @@\n-before\n+after\n";

test("conditional shadow deployment verdicts free all four slots for a fifth run", async () => {
  const records: WakeEntry[] = [
    { type: "start", kind: "proxy", id: "start", at: time(-120_000), session: "fixture" },
  ];
  const source = async () => ({ ok: true as const, count: waits.length, items: waits });
  const wake = (offset: number) =>
    runWake({
      now: new Date(baseTime + offset),
      records,
      alwaysAsk: [],
      judgeRunning: () => true,
      sources: [{ kind: "deployments", mode: () => "shadow", waiting: source, full: source }],
      async append(fields) {
        const entry = { ...fields, id: String(records.length), at: time(offset) } as WakeEntry;
        records.push(entry);
        return entry;
      },
      async report() {
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    });

  const first = await wake(0);
  const started = first.work.filter(({ slot }) => slot !== undefined);
  expect(started.map(({ item }) => item)).toEqual(waits.slice(0, 4).map(({ item }) => item));
  for (const work of started) {
    records.push({
      ...work,
      type: "judging",
      judge_session: work.item,
      id: String(records.length),
      at: time(1),
    });
  }
  const full = await wake(2);
  expect(full.in_flight).toHaveLength(4);
  expect(full.work.every(({ slot }) => slot === undefined)).toBe(true);

  const newest = waits.at(-1);
  if (!newest) throw new Error("Expected a fifth deployment to wait");
  const replacement = { item: newest.item, revision: newest.revision };
  for (const work of started) {
    const verdict = deploymentVerdict({
      subject: work,
      preview: { status: "readable", artifact: "preview", link: work.item, text: preview },
      comparison: { status: "covered", evidence: [] },
      order: { status: "newer", replacement: { ...replacement, confirmation: "waiting" } },
    });
    expect(verdict).toMatchObject({ verdict: "act", action: "reject", depends_on: replacement });
    records.push({
      ...work,
      ...verdict,
      type: "verdict",
      judge_session: work.item,
      id: String(records.length),
      at: time(3),
    });
  }
  const next = await wake(4);
  expect(next.in_flight).toEqual([]);
  expect(next.work.filter(({ slot }) => slot !== undefined)).toMatchObject([replacement]);
  expect(
    records.some(({ type }) => ["intent", "sending", "sent", "confirmed"].includes(type))
  ).toBe(false);
});
