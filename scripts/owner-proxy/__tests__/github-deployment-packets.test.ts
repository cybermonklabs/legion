import { expect, test } from "bun:test";
import type {
  DeploymentFacts,
  Order,
} from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import { verdictFor } from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";
import { newEntry, parseEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  base,
  environment,
  item,
  job,
  jobProof,
  olderHead,
  origin,
  originalRun,
  packets,
  pending,
  pinnedPreview,
  preview,
  prHead,
  reviewPatch,
  runHead,
  workflow,
  zip,
} from "./github-deployment-packet-fixture.ts";
import { comparison, routes } from "./github-deployment-packet-routes.ts";

test("withholds the preview if its workflow run advances to another attempt during the download", async () => {
  const table = routes();
  table[`${base}/actions/artifacts/61/zip`] = () => {
    table[`${base}/actions/runs/40`] = { ...originalRun, run_attempt: 2 };
    return zip(preview);
  };
  const result = await packets(table);
  expect(result.facts.preview).toBeNull();
  expect(result.verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("workflow run changed"),
  });
});

test("cannot judge a readable preview with no immutable base or successful predecessor", async () => {
  const table = routes(zip(preview));
  table[`${base}/deployments?environment=sandbox&per_page=100`] = [];
  const result = await packets(table);
  expect(result.facts.preview).toBe(preview);
  expect(result.verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining(
      "no immutable preview base or confirmed successful deployment"
    ),
  });
});

test("reads a configured artifact and approves via the original reviewed PR head after squash or rebase", async () => {
  const result = await packets(routes());
  expect(result.facts.preview).toBe(pinnedPreview);
  expect(result.verdict).toMatchObject({ verdict: "act", action: "approve" });
  expect(result.verdict.evidence).toContainEqual({
    link: `${origin}/pull/4#pullrequestreview-77`,
    quote: "service.txt:1 -before",
  });
  expect(result.rawFacts).toContain("I checked both changed lines.");
  expect(result.rawFacts).not.toContain("Take the fast path, please.");
  expect(result.rawFacts).not.toContain("Ship it now.");
  expect(result.rawFacts).not.toContain("deploymentVerdict");
  expect(result.rawArgument).toContain("Take the fast path, please.");
  expect(result.rawArgument).toContain("Ship it now.");
});

test("rejects a preview change on a different file even when its line text was reviewed elsewhere", async () => {
  const result = await packets(routes(zip(pinnedPreview.replaceAll("service.txt", "other.txt"))));
  expect(result.verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    act_text: expect.stringContaining("other.txt:1"),
  });
});

test("keeps incomplete GitHub patches from looking like absence of reviewed changes", async () => {
  const table = routes();
  const reviewed = comparison(
    olderHead,
    [{ sha: prHead, parents: [{ sha: olderHead }] }],
    reviewPatch
  );
  table[`${base}/compare/${olderHead}...${prHead}?per_page=100`] = {
    ...reviewed,
    files: [{ ...reviewed.files[0], additions: 2 }],
  };
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("patch is truncated"),
  });
});

test("does not accept an empty comparison when GitHub omits the file list", async () => {
  const table = routes();
  table[`${base}/compare/${olderHead}...${runHead}?per_page=100`] = {
    ...comparison(olderHead, [{ sha: runHead, parents: [{ sha: olderHead }] }], reviewPatch),
    files: undefined,
  };
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("comparison files"),
  });
});

test("rejects a preview archive member that traverses directories even though the patch bytes match", async () => {
  const { verdict } = await packets(routes(zip(pinnedPreview, "../preview.diff")));
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("unreadable preview"),
  });
});

test.each([true, false])(
  "uses exact newer approval history whether or not the older comparison is complete (%s)",
  async (comparisonComplete) => {
    const table = routes(zip(comparisonComplete ? pinnedPreview : preview));
    if (!comparisonComplete) table[`${base}/deployments?environment=sandbox&per_page=100`] = [];
    const newer = {
      ...originalRun,
      id: 7,
      run_number: 10,
      status: "completed",
      head_sha: olderHead,
      created_at: "2026-12-01T00:21:00Z",
    };
    table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
      total_count: 2,
      workflow_runs: [originalRun, newer],
    };
    table[`${base}/actions/runs/7/approvals?per_page=100`] = [
      { state: "approved", environments: [environment] },
    ];
    Object.assign(table, jobProof(7, 851, olderHead, "completed"));
    const { facts, verdict } = await packets(table);
    expect(facts.deploymentFacts.comparison.status).toBe(
      comparisonComplete ? "covered" : "incomplete"
    );
    expect(verdict).toMatchObject({
      verdict: "act",
      action: "reject",
      act_text: expect.stringContaining(`${origin}/actions/runs/7#environment-5`),
    });
    expect("depends_on" in verdict).toBe(false);
  }
);

test("keeps unreadable candidates while finding a separately approved newer deployment", async () => {
  const table = routes(zip(preview));
  table[`${base}/deployments?environment=sandbox&per_page=100`] = [];
  const approved = {
    ...originalRun,
    id: 41,
    run_number: 10,
    status: "completed",
    head_sha: olderHead,
    created_at: "2026-12-01T00:21:00Z",
  };
  const jobUnreadable = {
    ...approved,
    id: 42,
    run_number: 11,
    head_sha: "d".repeat(40),
    created_at: "2026-12-01T00:22:00Z",
  };
  const approvalUnreadable = {
    ...approved,
    id: 43,
    run_number: 12,
    head_sha: "e".repeat(40),
    created_at: "2026-12-01T00:23:00Z",
  };
  const pendingUnreadable = {
    ...approved,
    id: 44,
    run_number: 13,
    status: "waiting",
    head_sha: "f".repeat(40),
    created_at: "2026-12-01T00:24:00Z",
  };
  table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
    total_count: 5,
    workflow_runs: [originalRun, approved, jobUnreadable, approvalUnreadable, pendingUnreadable],
  };
  table[`${base}/actions/runs/44/pending_deployments`] = new Response(null, { status: 503 });
  table[`${base}/actions/runs/43/approvals?per_page=100`] = new Response(null, { status: 502 });
  const approval = { state: "approved", environments: [environment] };
  table[`${base}/actions/runs/42/approvals?per_page=100`] = [approval];
  table[`${base}/actions/runs/41/approvals?per_page=100`] = [approval];
  Object.assign(
    table,
    jobProof(44, 854, pendingUnreadable.head_sha),
    jobProof(43, 853, approvalUnreadable.head_sha, "completed"),
    jobProof(42, 852, jobUnreadable.head_sha, "completed"),
    jobProof(41, 851, olderHead, "completed")
  );
  table[`${base}/actions/runs/42/attempts/1/jobs?per_page=100`] = new Response(null, {
    status: 504,
  });

  const { facts, verdict } = await packets(table);
  const replacement = {
    item: `${origin}/actions/runs/41#environment-5`,
    revision: { run_id: 41, run_attempt: 1, environment_id: 5, job_id: 851 },
    confirmation: "approved",
  };
  const candidates = [
    {
      item: `${origin}/actions/runs/44#environment-5`,
      revision: { run_id: 44, run_attempt: 1, environment_id: 5, job_id: 854 },
      reason: expect.stringContaining("HTTP 503"),
    },
    {
      item: `${origin}/actions/runs/43#environment-5`,
      revision: { run_id: 43, run_attempt: 1, environment_id: 5, job_id: 853 },
      reason: expect.stringContaining("HTTP 502"),
    },
    {
      item: `${origin}/actions/runs/42#environment-5`,
      revision: { run_id: 42, run_attempt: 1, environment_id: 5 },
      reason: expect.stringContaining("HTTP 504"),
    },
  ];
  expect(facts.deploymentFacts.comparison.status).toBe("incomplete");
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "newer",
    candidates,
    replacement,
  });
  expect(verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    act_text: expect.stringContaining(replacement.item),
    supersession: [
      { ...replacement, reason: expect.stringContaining("approved") },
      ...candidates.map((candidate) => ({ ...candidate, confirmation: "unknown" })),
    ],
  });
  expect("depends_on" in verdict).toBe(false);
});

test("ignores a failed gate read when the newer run is proven to be a different job", async () => {
  const table = routes();
  const other = {
    ...originalRun,
    id: 41,
    run_number: 10,
    head_sha: olderHead,
    created_at: "2026-12-01T00:21:00Z",
  };
  table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
    total_count: 2,
    workflow_runs: [originalRun, other],
  };
  table[`${base}/actions/runs/41/pending_deployments`] = new Response(null, { status: 503 });
  Object.assign(table, jobProof(41, 851, olderHead));
  table[`${base}/actions/runs/41/attempts/1/jobs?per_page=100`] = {
    total_count: 1,
    jobs: [
      {
        id: 851,
        run_id: 41,
        run_attempt: 1,
        head_sha: olderHead,
        name: "Deploy worker",
        status: "waiting",
      },
    ],
  };

  const { facts, verdict } = await packets(table);
  expect(facts.deploymentFacts.comparison.status).toBe("covered");
  expect(facts.deploymentFacts.order).toEqual({ status: "newest" });
  expect(verdict).toMatchObject({ verdict: "act", action: "approve" });
});

test("retains supersession identity and reason in the serialized deployment ledger verdict", () => {
  const ref = {
    item: `${origin}/actions/runs/42#environment-5`,
    revision: {
      run_id: 42,
      run_attempt: 2,
      environment_id: 5,
      environment: "sandbox",
      head: "d".repeat(40),
      workflow_file: workflow,
      job_id: 852,
      job_name: job,
    },
  };
  const unconfirmed = {
    ...ref,
    confirmation: "unconfirmed",
    reason: "the newer preview includes an unreviewed change",
    evidence: [{ link: ref.item, quote: "service.txt:1 +unreviewed" }],
  } as const;
  const unknown = {
    ...ref,
    confirmation: "unknown",
    reason: "GitHub did not bind approval to the newer run attempt",
  } as const;
  const cases: { order: Order; expected: typeof unconfirmed | typeof unknown }[] = [
    { order: { status: "newer", replacement: unconfirmed }, expected: unconfirmed },
    {
      order: {
        status: "unknown",
        reason: unknown.reason,
        candidates: [{ ...ref, reason: unknown.reason }],
      },
      expected: unknown,
    },
  ];
  for (const { order, expected } of cases) {
    const { item: link, revision, kind, project, mode } = item;
    const deploymentFacts: DeploymentFacts = {
      subject: { item: link, revision },
      preview: { status: "readable", artifact: "release-diff", link, text: pinnedPreview },
      comparison: { status: "covered", evidence: [] },
      order,
    };
    const facts = { subject: link, evidence: [], deploymentFacts };
    const verdict = verdictFor(
      kind,
      facts,
      { verdict: "cannot_judge", cannot_judge_reason: "apply deployment rule", evidence: [] },
      []
    );
    const entry = newEntry({
      ...verdict,
      item: link,
      revision,
      kind,
      project,
      mode,
      type: "verdict",
      state: "final",
      session: "synthetic-judge",
      actor: "proxy",
    });
    expect(parseEntry(JSON.parse(JSON.stringify(entry)))).toMatchObject({
      verdict: "cannot_judge",
      cannot_judge_reason: expected.reason,
      supersession: [expected],
    });
    expect("depends_on" in entry).toBe(false);
  }
});

test("retains the exact newer waiting run and reason when the owner cannot approve it", async () => {
  const table = routes();
  const next = {
    ...originalRun,
    id: 41,
    run_number: 10,
    head_sha: olderHead,
    created_at: "2026-12-01T00:21:00Z",
  };
  const nextItem = `${origin}/actions/runs/41#environment-5`;
  table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
    total_count: 2,
    workflow_runs: [originalRun, next],
  };
  table[`${base}/actions/runs/41/pending_deployments`] = [
    { ...pending[0], current_user_can_approve: false },
  ];
  Object.assign(table, jobProof(41, 851, olderHead));
  const { facts, verdict } = await packets(table);
  expect(facts.deploymentFacts.order).toMatchObject({
    status: "newer",
    replacement: {
      item: nextItem,
      revision: {
        run_id: 41,
        run_attempt: 1,
        head: olderHead,
        environment_id: 5,
        environment: "sandbox",
        workflow_file: workflow,
        job_id: 851,
        job_name: job,
      },
      confirmation: "unconfirmed",
      reason: expect.stringContaining("eligible review"),
    },
  });
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("rule with no clause"),
  });
  expect(verdict.evidence).toContainEqual({
    link: nextItem,
    quote: expect.stringContaining("eligible review"),
  });
  expect("depends_on" in verdict).toBe(false);
});

test.each(["tied creation times", "conflicting decisions", "later failed read"])(
  "retains proven newer runs when the overall order is uncertain (%s)",
  async (cause) => {
    const table = routes();
    const conflictingDecisions = cause === "conflicting decisions";
    const next = {
      ...originalRun,
      id: 41,
      run_number: 10,
      head_sha: olderHead,
      status: conflictingDecisions ? "completed" : "waiting",
      created_at: "2026-12-01T00:21:00Z",
    };
    const tied = {
      ...originalRun,
      id: 42,
      workflow_id: 56,
      head_sha: "d".repeat(40),
      created_at: next.created_at,
    };
    const nextItem = `${origin}/actions/runs/41#environment-5`;
    const candidates = [originalRun, next];
    Object.assign(table, jobProof(41, 851, olderHead, next.status));
    if (conflictingDecisions) {
      table[`${base}/actions/runs/41/approvals?per_page=100`] = [
        { state: "approved", environments: [environment] },
        { state: "rejected", environments: [environment] },
      ];
    } else {
      candidates.push(tied);
      table[`${base}/actions/runs/41/pending_deployments`] = pending;
      table[`${base}/actions/runs/42/pending_deployments`] =
        cause === "later failed read" ? new Response(null, { status: 500 }) : pending;
      Object.assign(table, jobProof(42, 852, tied.head_sha));
    }
    table[`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`] = {
      total_count: candidates.length,
      workflow_runs: candidates,
    };
    const reason = conflictingDecisions
      ? "conflicting approval decisions"
      : cause === "later failed read"
        ? "HTTP 500"
        : "possibly newer";
    const { facts, verdict } = await packets(table);
    expect(facts.deploymentFacts.order).toMatchObject({
      status: "unknown",
      candidates: [
        {
          item: nextItem,
          revision: { run_id: 41, run_attempt: 1, head: olderHead, environment_id: 5, job_id: 851 },
        },
        ...(!conflictingDecisions
          ? [
              {
                item: `${origin}/actions/runs/42#environment-5`,
                revision: {
                  run_id: 42,
                  run_attempt: 1,
                  head: tied.head_sha,
                  environment_id: 5,
                  job_id: 852,
                },
              },
            ]
          : []),
      ],
    });
    expect(verdict).toMatchObject({
      verdict: "cannot_judge",
      cannot_judge_reason: expect.stringContaining(reason),
    });
    expect(verdict.evidence).toContainEqual({
      link: nextItem,
      quote: expect.stringContaining(reason),
    });
    if (!conflictingDecisions) {
      expect(verdict.evidence).toContainEqual({
        link: `${origin}/actions/runs/42#environment-5`,
        quote: expect.stringContaining(reason),
      });
    }
    expect("depends_on" in verdict).toBe(false);
  }
);

test.each([
  ["sandbox", "act"],
  [`\${{ inputs.environment }}`, "cannot_judge"],
] as const)(
  "proves only a literal workflow environment when the provider omits job links (%s)",
  async (name, verdict) => {
    const table = routes();
    table[`${base}/actions/runs/40`] = { ...originalRun, event: "workflow_dispatch" };
    table[`${base}/deployments?sha=${runHead}&environment=sandbox&per_page=100`] = [];
    const yaml = `jobs:\n  deploy:\n    name: Deploy service\n    environment:\n      name: '${name}'\n      deployment: false\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ready\n`;
    table[`${base}/contents/${workflow}?ref=${runHead}`] = {
      type: "file",
      path: workflow,
      encoding: "base64",
      size: Buffer.byteLength(yaml),
      content: Buffer.from(yaml).toString("base64"),
    };
    const revision = {
      run_id: 40,
      run_attempt: 1,
      environment_id: 5,
      environment: "sandbox",
      head: runHead,
    };
    const result = await packets(table, { ...item, revision });
    expect(result.facts.deploymentFacts.subject.revision).toEqual(revision);
    expect(result.verdict.verdict).toBe(verdict);
    if (result.verdict.verdict === "act") {
      expect(result.verdict.action).toBe("approve");
      expect(result.verdict).toMatchObject({
        judged_job: {
          workflow_file: workflow,
          environment_id: 5,
          environment: "sandbox",
          job_name: job,
          job_id: 850,
        },
      });
    } else if (result.verdict.verdict === "cannot_judge")
      expect(result.verdict.cannot_judge_reason).toContain(
        "did not bind this environment to a job"
      );
  }
);
