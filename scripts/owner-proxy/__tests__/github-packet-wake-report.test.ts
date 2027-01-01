import { afterEach, expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import {
  type DeploymentFacts,
  deploymentVerdict,
} from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import { retainLateJudgedJob } from "../../../skills/owner-proxy/scripts/kinds/github/judge-policy.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  judgeInStages,
  LateStageUnavailable,
} from "../../../skills/owner-proxy/scripts/lib/judge-stages.ts";
import {
  base,
  date,
  environment,
  item,
  jobProof,
  olderHead,
  originalRun,
} from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const order = `${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`;
const second = `${order}&page=2`;

async function withPacket(
  table: Record<string, unknown>,
  check: (facts: DeploymentFacts, argument: string, reportFile: string) => Promise<void>
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-packet-report-test-"));
  const reportFile = join(directory, "reports.jsonl");
  const config = {
    path: join(directory, "proxy.yaml"),
    ledger: join(directory, "ledger.md"),
    report_to: `file:${reportFile}`,
    changed_at: date,
    owner: { github: "owner", email: "owner@example.com" },
    github: {
      deploy_repositories: [{ repository: "example/service", preview_artifact: "release-diff" }],
    },
  } as ProxyConfig;
  const unexpected: string[] = [];
  const read = recordGitHubRead(async (_config, _repo, path) => {
    if (!(path in table)) {
      unexpected.push(path);
      throw new Error(`Unexpected GitHub packet request ${path}`);
    }
    const value = table[path];
    return value instanceof Response ? value.clone() : Response.json(value);
  });
  const previous = process.env.OMP_SESSION_ID;
  process.env.OMP_SESSION_ID = "00000000-0000-0000-0000-000000000001";
  let packet: string | undefined;
  try {
    packet = await prepareDeploymentPackets(item, config, read);
    const { facts } = await Bun.file(join(packet, "facts.json")).json();
    const { argument } = await Bun.file(join(packet, "argument.json")).json();
    expect(unexpected).toEqual([]);
    await check(facts.deploymentFacts, argument, reportFile);
  } finally {
    if (previous === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = previous;
    await Promise.all(
      [directory, ...(packet ? [packet] : [])].map((path) =>
        rm(path, { recursive: true, force: true })
      )
    );
  }
}

function lateTimeout(facts: DeploymentFacts, argument: string) {
  return judgeInStages({
    initial: async () => deploymentVerdict(facts),
    persistBefore: async () => {},
    skipEmptyLateArgument: true,
    unreadableLateVerdict: retainLateJudgedJob,
    readArgument: async () => argument,
    final: async () => {
      throw new LateStageUnavailable("The fixture late model timed out");
    },
    verifyNewFact: async () => null,
  });
}

test("readable empty deployment argument keeps the fixed approval despite a late model timeout", async () => {
  const table = routes();
  const pull = `${base}/pulls/4`;
  table[pull] = { ...(table[pull] as object), body: " \n\t" };
  table[`${base}/issues/4/comments?per_page=100`] = [];
  await withPacket(table, async (facts, argument) => {
    expect(argument.trim()).toBe("");
    const verdict = await lateTimeout(facts, argument);
    expect(verdict.verdict_before).toMatchObject({ verdict: "act", action: "approve" });
    expect(verdict.verdict).toMatchObject({ verdict: "act", action: "approve" });
  });
});

test("a real late deployment refusal retains the exact judged job", async () => {
  await withPacket(routes(), async (facts, argument) => {
    expect(argument).toContain("Ship it now.");
    const verdict = await lateTimeout(facts, argument);
    expect(verdict.verdict).toMatchObject({
      verdict: "cannot_judge",
      cannot_judge_reason: "The fixture late model timed out",
      judged_job: {
        job_id: 850,
        job_name: "Deploy service",
        environment_id: 5,
        environment: "sandbox",
        workflow_file: ".github/workflows/deploy.yml",
      },
    });
  });
});

test("the order-page 503 is reported during preparation and the proved rejection stands", async () => {
  const table = routes();
  const approved = {
    ...originalRun,
    id: 41,
    run_number: 10,
    status: "completed",
    head_sha: olderHead,
    created_at: "2026-12-01T00:21:00Z",
  };
  table[order] = Response.json(
    { total_count: 2, workflow_runs: [approved] },
    {
      headers: { link: `<https://api.github.com${second}>; rel="next"` },
    }
  );
  table[second] = new Response(null, { status: 503 });
  table[`${base}/actions/runs/41/approvals?per_page=100`] = [
    {
      state: "approved",
      environments: [environment],
      user: { login: "approver" },
      submitted_at: approved.created_at,
    },
  ];
  Object.assign(table, jobProof(41, 851, olderHead, "completed"));
  await withPacket(table, async (facts, _argument, reportFile) => {
    const verdict = deploymentVerdict(facts);
    expect(verdict).toMatchObject({ verdict: "act", action: "reject" });
    expect(verdict).toHaveProperty("reason", expect.stringContaining(second));
    expect(verdict).toHaveProperty("reason", expect.stringContaining("HTTP 503"));
    expect(verdict).toHaveProperty("reason", expect.stringContaining("did not use"));
    expect(facts.order).toMatchObject({
      status: "newer",
      replacement: { confirmation: "approved" },
      unread: [expect.stringContaining("HTTP 503")],
    });
    const reports = (await Bun.file(reportFile).text())
      .split("\n")
      .filter(Boolean)
      .map((row) => JSON.parse(row));
    expect(reports).toContainEqual(
      expect.objectContaining({
        type: "report",
        failure: expect.objectContaining({
          type: "source_unreadable",
          item: item.item,
          message: expect.stringContaining("HTTP 503"),
        }),
      })
    );
  });
});
