import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const scripts = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const cutoff = "2026-01-02T12:00:00.000Z";
const before = "2026-01-02T11:59:00.000Z";
const after = "2026-01-02T12:01:00.000Z";
const latest = "2026-01-02T12:02:00.000Z";
const item = "https://github.com/sjawhar/legion-smoke/actions/runs/81#environment-2";
const link = "https://github.com/sjawhar/legion-smoke/actions/runs/81/attempts/3#environment-2";
const auditReceipt = "https://api.github.com/orgs/sjawhar/audit-log#SMOKE-297";
const pendingReceipt =
  "https://api.github.com/repos/sjawhar/legion-smoke/actions/runs/81/pending_deployments";
const reviewedReceipt =
  "https://api.github.com/repos/sjawhar/legion-smoke/actions/runs/81/approvals?per_page=100";
const verdictId = "01KD9J2GFY9H0C8E9RX35QBGR8";

function observeDeployments(probe: string) {
  const program = `
    import ${JSON.stringify(new URL("learning-entries.ts", scripts).href)};
    import { observeGitHubLearning } from ${JSON.stringify(new URL("learning-github-answer.ts", scripts).href)};
    import { recordSampleWake } from ${JSON.stringify(new URL("sample-draw.ts", scripts).href)};
    import { withSampleJournal } from ${JSON.stringify(new URL("sample-journal-file.ts", scripts).href)};
    import { stableRevision } from ${JSON.stringify(new URL("wake-state.ts", scripts).href)};
    const config = { path: process.execPath, projects: {}, kinds: { deployments: 'shadow' }, owner: { github: 'owner', email: 'owner@example.test' } };
    const revision = {
      run_id: 81, run_attempt: 3, environment_id: 2, environment: 'SMOKE',
      head: '1111111111111111111111111111111111111111',
    };
    const target = ${JSON.stringify(item)};
    const cut = {
      type: 'cover_cutoff', kind: 'deployments', actor: 'manual_cover', session: 'cover',
      project: 'SMOKE', at: ${JSON.stringify(cutoff)},
    };
    const observed = async (at, evidence, prior = []) => {
      const source = {
        id: '01KD9J2GFY9H0C8E9RX35QBGR9', type: 'decision_observed', kind: 'deployments',
        item: target, revision, project: 'SMOKE',
        decision: {
          kind: 'deployments', item: target, revision, project: 'SMOKE', at,
          reviewer: 'owner', body: 'Report a clean verification before deployment.',
          outcome: 'approved', receipt: ${JSON.stringify(link)}, ...evidence
        },
      };
      const writes = [];
      const records = [cut, ...prior, source];
      const ledger = { async readDays() { return records; }, async append(entry) { writes.push(entry); return entry; } };
      await observeGitHubLearning(config, ledger, records);
      await observeGitHubLearning(config, ledger, records);
      return writes;
    };
    const bounds = (lower, upper) => ({ interval: {
      lower, upper, pending_receipt: ${JSON.stringify(pendingReceipt)},
      reviewed_receipt: ${JSON.stringify(reviewedReceipt)},
      pending_read_at: lower, reviewed_read_at: upper,
    } });
    const exact = { audit_receipt: ${JSON.stringify(auditReceipt)} };
    const bounded = bounds(${JSON.stringify(after)}, ${JSON.stringify(latest)});
    console.log(JSON.stringify(await (async () => { ${probe} })()));
  `;
  const directory = mkdtempSync(join(tmpdir(), "deployment-learning-"));
  try {
    const result = Bun.spawnSync([process.execPath, "-e", program], {
      env: { ...process.env, OMP_SESSION_ID: "fixture-observer", XDG_STATE_HOME: directory },
    });
    if (result.exitCode !== 0) throw new Error(result.stderr.toString());
    return JSON.parse(result.stdout.toString());
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

test("deployment learning uses audit time or a complete post-cover source interval", () => {
  const { exact, full, straddled, boundary, unproved } = observeDeployments(`
    const after = ${JSON.stringify(after)};
    return {
      exact: await observed(after, exact),
      full: await observed(after, bounded),
      straddled: await observed(${JSON.stringify(before)}, bounds(${JSON.stringify(before)}, after)),
      boundary: await observed(${JSON.stringify(before)}, bounds(${JSON.stringify(before)}, ${JSON.stringify(cutoff)})),
      unproved: await observed(after, {}),
    };
  `);
  expect(exact).toMatchObject([
    {
      type: "owner_answer",
      trigger: "direct",
      answered_at: after,
      audit_receipt: auditReceipt,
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
        pending_receipt: pendingReceipt,
        reviewed_receipt: reviewedReceipt,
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
        pending_receipt: pendingReceipt,
        reviewed_receipt: reviewedReceipt,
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

test("journal-selected deployment samples hold approvals and rejections", () => {
  const { held, flagOnly } = observeDeployments(`
    const at = ${JSON.stringify(after)};
    const earlierVerdict = {
      id: ${JSON.stringify(verdictId)}, type: 'verdict', verdict: 'act',
      kind: 'deployments', item: target, revision, project: 'SMOKE', at: ${JSON.stringify(cutoff)},
    };
    const selectDeployment = async (wakeId, sampledRevision) => {
      const candidate = {
        key: target, kind: 'deployments', project: 'SMOKE', revision: stableRevision(sampledRevision),
        source: 'github', mode: 'shadow', arrivedAt: ${JSON.stringify(before)},
        question: 'Approve this deployment?', options: ['Approve', 'Reject'],
        verdict: { category: 'act', choice: 'Approve', text: 'Proceed.' },
      };
      await withSampleJournal(config.path, ({ append }) =>
        recordSampleWake({
          wakeId, wokeAt: ${JSON.stringify(cutoff)}, share: 1, items: [candidate],
        }, append, () => 0)
      );
    };
    await selectDeployment('older-attempt', { ...revision, run_attempt: 2 });
    const flagOnly = await observed(at, exact, [{ ...earlierVerdict, action: 'approve', sample: true }]);
    await selectDeployment('current-attempt', revision);
    const pairs = [
      ['approve', 'approved'], ['approve', 'rejected'],
      ['reject', 'approved'], ['reject', 'rejected'],
    ];
    const held = await Promise.all([exact, bounded].map((evidence) =>
      Promise.all(pairs.map(([action, outcome]) =>
        observed(at, { ...evidence, outcome }, [{ ...earlierVerdict, action }]),
      )),
    ));
    return { held, flagOnly };
  `);
  expect(flagOnly).toMatchObject([
    {
      type: "owner_answer",
      trigger: "direct",
      answered_at: after,
      audit_receipt: auditReceipt,
      link,
    },
  ]);
  expect(held).toEqual([
    [[], [], [], []],
    [[], [], [], []],
  ]);
});

test("deployment learning separates owner prose from the proxy's published act", () => {
  const ownerBody = "I disagree with the owner's proxy. Check both replicas before deployment.";
  const nearMiss = "Proceed.\n\nWritten by the owner's proxy, an agent that acts for the owner!";
  const { owner, current, legacy, reversal, structured, unmarked } = observeDeployments(`
    const at = ${JSON.stringify(after)};
    const body = "Proceed.\\n\\nThe owner's proxy wrote this.\\n\\nOwner proxy act 01KD9J2GFY9H0C8E9RX35QBGR8 (judge SMOKE-297).";
    const current = "Proceed.\\n\\nWritten by the owner's proxy, an agent that acts for the owner.";
    return {
      owner: await observed(at, { ...exact, body: ${JSON.stringify(ownerBody)} }),
      current: await observed(at, { ...bounded, body: current }),
      legacy: await observed(at, { ...bounded, body }),
      unmarked: await observed(at, { ...exact, body: ${JSON.stringify(nearMiss)} }),
      reversal: await observed(at, {
        ...exact, outcome: 'rejected', body: body + "\\n\\nThe owner's proxy rejects this superseded deployment.",
      }),
      structured: await observed(at, { ...exact, proxy_act: true, body: 'Proceed.' }),
    };
  `);
  expect(owner).toMatchObject([
    { type: "owner_answer", trigger: "direct", answer: ownerBody, link },
  ]);
  expect(unmarked).toMatchObject([{ type: "owner_answer", answer: nearMiss, link }]);
  expect(legacy).toEqual([]);
  expect(current).toEqual([]);
  expect(reversal).toEqual([]);
  expect(structured).toEqual([]);
});
