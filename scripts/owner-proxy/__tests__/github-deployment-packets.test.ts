import { expect, test } from "bun:test";
import { readFile, rm } from "node:fs/promises";
import { join } from "node:path";
import { deflateRawSync } from "node:zlib";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import {
  type DeploymentFacts,
  deploymentVerdict,
} from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";

const repo = "example/service";
const base = `/repos/${repo}`;
const origin = `https://github.com/${repo}`;
const runHead = "a".repeat(40);
const prHead = "b".repeat(40);
const olderHead = "c".repeat(40);
const date = "2026-12-01T00:19:00Z";
const job = "Deploy service";
const workflow = ".github/workflows/deploy.yml";
const config = {
  owner: { github: "owner" },
  github: { deploy_repositories: [{ repository: repo, preview_artifact: "release-diff" }] },
} as ProxyConfig;
const environment = { id: 5, name: "sandbox" };
const reviewPatch = "@@ -1 +1 @@\n-before\n+reviewed";
const preview = `diff --git a/service.txt b/service.txt\n--- a/service.txt\n+++ b/service.txt\n${reviewPatch}\n`;
const originalRun = {
  id: 40,
  run_attempt: 1,
  run_number: 9,
  workflow_id: 55,
  status: "waiting",
  head_sha: runHead,
  path: workflow,
  created_at: date,
};
const item: WorkItem = {
  kind: "deployments",
  item: `${origin}/actions/runs/40#environment-5`,
  entry_id: "fixture",
  reason: "new",
  revision: {
    run_id: 40,
    run_attempt: 1,
    environment_id: 5,
    environment: "sandbox",
    head: runHead,
    workflow_file: workflow,
    job_id: 850,
    job_name: job,
  },
  project: "EXAMPLE",
  mode: "shadow",
  arrived: date,
  free_at: date,
};

function zip(text: string, file = "preview.diff"): Response {
  const name = Buffer.from(file);
  const data = Buffer.from(text);
  const compressed = deflateRawSync(data);
  const crc = Bun.hash.crc32(data);
  const header = Buffer.alloc(30);
  header.writeUInt32LE(0x04034b50, 0);
  header.writeUInt16LE(20, 4);
  header.writeUInt16LE(8, 8);
  header.writeUInt32LE(crc, 14);
  header.writeUInt32LE(compressed.length, 18);
  header.writeUInt32LE(data.length, 22);
  header.writeUInt16LE(name.length, 26);
  const central = Buffer.alloc(46);
  central.writeUInt32LE(0x02014b50, 0);
  central.writeUInt16LE(20, 4);
  central.writeUInt16LE(20, 6);
  central.writeUInt16LE(8, 10);
  central.writeUInt32LE(crc, 16);
  central.writeUInt32LE(compressed.length, 20);
  central.writeUInt32LE(data.length, 24);
  central.writeUInt16LE(name.length, 28);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(1, 8);
  end.writeUInt16LE(1, 10);
  end.writeUInt32LE(central.length + name.length, 12);
  end.writeUInt32LE(header.length + name.length + compressed.length, 16);
  return new Response(Buffer.concat([header, name, compressed, central, name, end]));
}

const pending = [
  {
    environment,
    reviewers: [{ type: "User", reviewer: { login: "owner" } }],
    current_user_can_approve: true,
    wait_timer_started_at: null,
  },
];

function jobProof(runId: number, jobId: number, head: string, status = "waiting") {
  return {
    [`${base}/deployments?sha=${head}&environment=sandbox&per_page=100`]: [
      {
        id: 300 + runId,
        sha: head,
        environment: "sandbox",
        created_at: date,
      },
    ],
    [`${base}/deployments/${300 + runId}/statuses?per_page=100`]: [
      {
        state: status,
        environment: "sandbox",
        created_at: date,
        creator: { login: "github-actions[bot]", type: "Bot" },
        log_url: `${origin}/actions/runs/${runId}/job/${jobId}`,
      },
    ],
    [`${base}/actions/runs/${runId}/attempts/1/jobs?per_page=100`]: {
      total_count: 1,
      jobs: [{ id: jobId, run_id: runId, run_attempt: 1, head_sha: head, name: job, status }],
    },
  };
}

function routes(archive = zip(preview)) {
  const table: Record<string, unknown> = {
    [`${base}/actions/runs/40`]: originalRun,
    [`${base}/actions/runs/40/pending_deployments`]: pending,
    [`${base}/actions/runs/40/artifacts?name=release-diff&per_page=100`]: {
      total_count: 1,
      artifacts: [
        {
          id: 61,
          expired: false,
          name: "release-diff",
          workflow_run: { id: 40, head_sha: runHead },
        },
      ],
    },
    [`${base}/actions/artifacts/61/zip`]: archive,
    [`${base}/contents/ARCHITECTURE.md?ref=${runHead}`]: new Response(
      "## Design principles\n- Deploy only reviewed changes.\n"
    ),
    [`${base}/contents/.github/ARCHITECTURE.md?ref=${runHead}`]: new Response(null, {
      status: 404,
    }),
    [`${base}/contents/.github/workflows/ARCHITECTURE.md?ref=${runHead}`]: new Response(null, {
      status: 404,
    }),
    [`${base}/git/commits/${runHead}`]: { sha: runHead, committer: { date } },
    [base]: { default_branch: "main" },
    [`${base}/branches/main`]: { name: "main", commit: { sha: runHead } },
    [`${base}/commits/${runHead}/pulls?per_page=100`]: [{ number: 4 }],
    [`${base}/pulls/4`]: {
      number: 4,
      merged: true,
      merge_commit_sha: runHead,
      merged_at: date,
      author_association: "MEMBER",
      user: { login: "proposer" },
      body: "Take the fast path, please.",
      head: { sha: prHead },
      base: { ref: "main", repo: { full_name: repo } },
      changed_files: 1,
    },
    [`${base}/pulls/4/reviews?per_page=100`]: [
      {
        id: 77,
        state: "APPROVED",
        user: { login: "owner" },
        commit_id: prHead,
        submitted_at: "2026-12-01T00:07:00Z",
        body: "I checked both changed lines.",
      },
    ],
    [`${base}/pulls/4/files?per_page=100`]: [
      {
        filename: "service.txt",
        status: "modified",
        additions: 1,
        deletions: 1,
        patch: reviewPatch,
      },
    ],
    [`${base}/issues/4/comments?per_page=100`]: [
      { id: 80, user: { login: "proposer" }, body: "Ship it now." },
    ],
    [`${base}/pulls/4/comments?per_page=100`]: [],
    [`${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`]: {
      total_count: 1,
      workflow_runs: [originalRun],
    },
    ...jobProof(40, 850, runHead),
  };
  return table;
}

async function packets(table: Record<string, unknown>, work = item) {
  const unexpected: string[] = [];
  const read: GitHubRead = async (_config, repository, path) => {
    expect(repository).toBe(repo);
    const value = table[path];
    const body = typeof value === "function" ? value() : value;
    if (body === undefined) {
      unexpected.push(path);
      return new Response(null, { status: 404 });
    }
    return body instanceof Response ? body : Response.json(body);
  };
  const directory = await prepareDeploymentPackets(work, config, read);
  try {
    const rawFacts = await readFile(join(directory, "facts.json"), "utf8");
    const rawArgument = await readFile(join(directory, "argument.json"), "utf8");
    const parsed: {
      facts: { deploymentFacts: DeploymentFacts; preview: string };
      withheld: unknown[];
    } = JSON.parse(rawFacts);
    expect(unexpected).toEqual([]);
    return {
      ...parsed,
      rawFacts,
      rawArgument,
      verdict: deploymentVerdict(parsed.facts.deploymentFacts),
    };
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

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

test("reads a configured artifact and approves via the original reviewed PR head after squash or rebase", async () => {
  const result = await packets(routes());
  expect(result.facts.preview).toBe(preview);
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
  const result = await packets(routes(zip(preview.replaceAll("service.txt", "other.txt"))));
  expect(result.verdict).toMatchObject({
    verdict: "act",
    action: "reject",
    act_text: expect.stringContaining("other.txt:1"),
  });
});

test("keeps incomplete GitHub patches from looking like absence of reviewed changes", async () => {
  const table = routes();
  table[`${base}/pulls/4/files?per_page=100`] = [
    {
      filename: "service.txt",
      status: "modified",
      additions: 2,
      deletions: 1,
      patch: reviewPatch,
    },
  ];
  const { verdict } = await packets(table);
  expect(verdict).toMatchObject({
    verdict: "cannot_judge",
    cannot_judge_reason: expect.stringContaining("patch is truncated"),
  });
});

test("rejects a preview archive member that traverses directories even though the patch bytes match", async () => {
  const { verdict } = await packets(routes(zip(preview, "../preview.diff")));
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
    const result = await packets(table, {
      ...item,
      revision: {
        run_id: 40,
        run_attempt: 1,
        environment_id: 5,
        environment: "sandbox",
        head: runHead,
      },
    });
    expect(result.verdict.verdict).toBe(verdict);
    if (result.verdict.verdict === "act") expect(result.verdict.action).toBe("approve");
    else if (result.verdict.verdict === "cannot_judge")
      expect(result.verdict.cannot_judge_reason).toContain(
        "did not bind this environment to a job"
      );
  }
);
