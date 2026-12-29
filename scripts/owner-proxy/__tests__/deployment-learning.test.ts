import { expect, test } from "bun:test";

const scripts = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const cutoff = "2026-01-02T12:00:00.000Z";
const before = "2026-01-02T11:59:00.000Z";
const after = "2026-01-02T12:01:00.000Z";
const latest = "2026-01-02T12:02:00.000Z";
const item = "https://github.com/example/service/actions/runs/81#environment-2";

test("deployment learning uses audit time or a complete post-cover source interval", () => {
  const program = `
    import ${JSON.stringify(new URL("learning-entries.ts", scripts).href)};
    import { observeGitHubLearning } from ${JSON.stringify(new URL("learning-github-answer.ts", scripts).href)};
    const config = { projects: {}, kinds: { deployments: 'shadow' }, owner: { github: 'owner', email: 'owner@example.test' } };
    const revision = { run_id: 81, run_attempt: 3, environment_id: 2, head: 'source-sha' };
    const target = ${JSON.stringify(item)};
    const cut = {
      type: 'cover_cutoff', kind: 'deployments', actor: 'manual_cover', session: 'cover',
      project: 'CASE', at: ${JSON.stringify(cutoff)},
    };
    const observed = async (at, evidence) => {
      const source = {
        id: '01KD9J2GFY9H0C8E9RX35QBGR9', type: 'decision_observed', kind: 'deployments',
        item: target, revision, project: 'CASE',
        decision: {
          kind: 'deployments', item: target, revision, project: 'CASE', at,
          reviewer: 'owner', body: 'Report a clean verification before deployment.',
          outcome: 'approved', receipt: target, ...evidence
        },
      };
      const writes = [];
      const records = [cut, source];
      const ledger = { async readDays() { return records; }, async append(entry) { writes.push(entry); return entry; } };
      await observeGitHubLearning(config, ledger, records);
      await observeGitHubLearning(config, ledger, records);
      return writes;
    };
    const bounds = (lower, upper) => ({ interval: {
      lower, upper, pending_receipt: 'pending-source-read', reviewed_receipt: 'approved-source-read',
      pending_read_at: lower, reviewed_read_at: upper,
    } });
    console.log(JSON.stringify({
      exact: await observed(${JSON.stringify(after)}, { audit_receipt: 'audit-source-event' }),
      full: await observed(${JSON.stringify(after)}, bounds(${JSON.stringify(after)}, ${JSON.stringify(latest)})),
      straddled: await observed(${JSON.stringify(before)}, bounds(${JSON.stringify(before)}, ${JSON.stringify(after)})),
      boundary: await observed(${JSON.stringify(before)}, bounds(${JSON.stringify(before)}, ${JSON.stringify(cutoff)})),
      unproved: await observed(${JSON.stringify(after)}, {}),
    }));
  `;
  const result = Bun.spawnSync([process.execPath, "-e", program], {
    env: { ...process.env, OMP_SESSION_ID: "fixture-observer" },
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  const { exact, full, straddled, boundary, unproved } = JSON.parse(result.stdout.toString());
  expect(exact).toMatchObject([
    {
      type: "owner_answer",
      trigger: "direct",
      answered_at: after,
      audit_receipt: "audit-source-event",
      cover_cutoff_at: cutoff,
    },
  ]);
  expect(full).toMatchObject([
    {
      type: "owner_answer",
      trigger: "direct",
      observed_at: latest,
      cover_cutoff_at: cutoff,
      decision_interval: {
        lower: after,
        upper: latest,
        pending_receipt: "pending-source-read",
        reviewed_receipt: "approved-source-read",
        pending_read_at: after,
        reviewed_read_at: latest,
      },
    },
  ]);
  expect(full[0]).not.toHaveProperty("answered_at");
  expect(straddled).toMatchObject([
    {
      type: "learning_attribution",
      reason: "cover_cutoff_straddled",
      cover_cutoff_at: cutoff,
      decision_interval: {
        lower: before,
        upper: after,
        pending_receipt: "pending-source-read",
        reviewed_receipt: "approved-source-read",
        pending_read_at: before,
        reviewed_read_at: after,
      },
    },
  ]);
  expect(boundary).toMatchObject([
    {
      type: "learning_attribution",
      reason: "cover_cutoff_straddled",
      decision_interval: { upper: cutoff },
    },
  ]);
  expect(unproved).toEqual([]);
});
