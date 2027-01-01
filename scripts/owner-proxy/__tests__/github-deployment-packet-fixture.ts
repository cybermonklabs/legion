import { expect } from "bun:test";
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
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

export const repo = "example/service";
export const base = `/repos/${repo}`;
export const origin = `https://github.com/${repo}`;
export const runHead = "a".repeat(40);
export const prHead = "b".repeat(40);
export const olderHead = "c".repeat(40);
export const date = "2026-12-01T00:19:00Z";
export const job = "Deploy service";
export const workflow = ".github/workflows/deploy.yml";
const config = {
  owner: { github: "owner" },
  github: { deploy_repositories: [{ repository: repo, preview_artifact: "release-diff" }] },
} as ProxyConfig;
export const environment = { id: 5, name: "sandbox" };
export const reviewPatch = "@@ -1 +1 @@\n-before\n+reviewed";
export const preview = `diff --git a/service.txt b/service.txt\n--- a/service.txt\n+++ b/service.txt\n${reviewPatch}\n`;
export const pinnedPreview = `base-commit: ${olderHead}\n${preview}`;
export const originalRun = {
  id: 40,
  run_attempt: 1,
  run_number: 9,
  workflow_id: 55,
  status: "waiting",
  head_sha: runHead,
  path: workflow,
  created_at: date,
};
export const item: WorkItem = {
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

export function zip(text: string, file = "preview.diff"): Response {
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

export const pending = [
  {
    environment,
    reviewers: [{ type: "User", reviewer: { login: "owner" } }],
    current_user_can_approve: true,
    wait_timer_started_at: null,
  },
];

export function jobProof(runId: number, jobId: number, head: string, status = "waiting") {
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

export async function packets(table: Record<string, unknown>, work = item) {
  const unexpected: string[] = [];
  const read: GitHubRead = recordGitHubRead(async (_config, repository, path) => {
    expect(repository).toBe(repo);
    const value = table[path];
    const body = typeof value === "function" ? value(path) : value;
    if (body === undefined) {
      unexpected.push(path);
      return new Response(null, { status: 404 });
    }
    return body instanceof Response ? body.clone() : Response.json(body);
  });
  let directory: string | undefined;
  try {
    directory = await prepareDeploymentPackets(work, config, read);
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
    if (directory) await rm(directory, { recursive: true, force: true });
    assertGitHubWireRequests();
  }
}
