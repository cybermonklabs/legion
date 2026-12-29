import { expect, test } from "bun:test";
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

test("uses approval history for the same environment and exact newer workflow job", async () => {
  const table = routes();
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
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    act_text: expect.stringContaining(`${origin}/actions/runs/7#environment-5`),
  });
  expect("depends_on" in verdict).toBe(false);
});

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
