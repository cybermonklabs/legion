import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import { deploymentVerdict } from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import { withGitHubPacketReads } from "../../../skills/owner-proxy/scripts/kinds/github/packet-reads.ts";
import { PacketBindingChanged } from "../../../skills/owner-proxy/scripts/kinds/github/packet-snapshot.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  base,
  date,
  environment,
  item,
  originalRun,
  repo,
} from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";
import {
  assertGitHubWireRequests,
  recordGitHubFault,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const order = `${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`;
const orderPage2 = `${order}&page=2`;
const reviewPath = `${base}/pulls/4/reviews?per_page=100`;

async function fixture(
  use: (config: ProxyConfig, setElapsed: (ms: number) => void) => Promise<void>
) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-packet-revalidation-"));
  const previousSession = process.env.OMP_SESSION_ID;
  const previousState = process.env.XDG_STATE_HOME;
  process.env.OMP_SESSION_ID = "00000000-0000-0000-0000-000000000001";
  process.env.XDG_STATE_HOME = directory;
  let elapsed = 0;
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
  const config = {
    path: join(directory, "proxy.yaml"),
    ledger: join(directory, "ledger.md"),
    report_to: `file:${join(directory, "reports.jsonl")}`,
    changed_at: date,
    owner: { github: "owner", email: "owner@example.com" },
    github: { deploy_repositories: [{ repository: repo, preview_artifact: "release-diff" }] },
  } as ProxyConfig;
  try {
    await use(config, (ms) => {
      elapsed = ms;
    });
  } finally {
    clock.mockRestore();
    if (previousSession === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = previousSession;
    if (previousState === undefined) delete process.env.XDG_STATE_HOME;
    else process.env.XDG_STATE_HOME = previousState;
    await rm(directory, { recursive: true, force: true });
  }
}

const approvals = Array.from(
  { length: 37 },
  (_, i) => `${base}/actions/runs/${100 + i}/approvals?per_page=100`
);

function approvalResponse(state = "approved") {
  return Response.json([
    { state, environments: [environment], user: { login: "owner" }, submitted_at: date },
  ]);
}

test("approval validation resumes after the shared read cutoff without rereading the confirmed prefix", async () => {
  await fixture(async (config, setElapsed) => {
    let warm = true;
    let time = 0;
    const batch: (() => void)[] = [];
    const validatedRequests: string[] = [];
    const transport = recordGitHubRead(async (_config, _repo, path) => {
      if (path === orderPage2) {
        if (warm) {
          recordGitHubFault(path, "cutoff");
          setElapsed(200_001);
        }
        return Response.json({ total_count: 1, workflow_runs: [originalRun] });
      }
      if (!approvals.includes(path)) throw new Error(`Unexpected GitHub request ${path}`);
      if (warm) return approvalResponse();
      validatedRequests.push(path);
      if (!batch.length)
        setImmediate(() => {
          time += 34_000;
          setElapsed(time);
          for (const finish of batch.splice(0).reverse()) finish();
        });
      const { promise, resolve } = Promise.withResolvers<Response>();
      batch.push(() => resolve(approvalResponse()));
      return promise;
    });
    const attempt = () =>
      withGitHubPacketReads(item, config, transport, async (packet) => {
        await packet.bind();
        for (const path of approvals) await (await packet.read(config, repo, path)).json();
        await (await packet.live(config, repo, orderPage2)).json();
        await packet.recheck();
        return "verified";
      });

    await expect(attempt()).rejects.toThrow(/packet read deadline/);
    warm = false;
    setElapsed(0);
    await expect(attempt()).rejects.toThrow(/packet read deadline/);
    expect(validatedRequests).toEqual(approvals.slice(0, 36));
    expect(time).toBe(204_000);

    validatedRequests.length = 0;
    time = 0;
    setElapsed(0);
    const resumed = await Promise.allSettled([attempt()]);
    expect(validatedRequests).toEqual(approvals.slice(30));
    expect(resumed).toEqual([{ status: "fulfilled", value: "verified" }]);
  });
});

test("a mixed validation batch preserves its matches through a timeout and 503 until a mismatch", async () => {
  await fixture(async (config, setElapsed) => {
    const selected = approvals.slice(0, 4);
    const requests: string[] = [];
    let phase: "warm" | "timeout" | "unavailable" | "mismatch" | "fresh" = "warm";
    const transport = recordGitHubRead(async (_config, _repo, path) => {
      if (path === orderPage2) {
        if (phase === "warm") setElapsed(200_001);
        return Response.json({ total_count: 1, workflow_runs: [originalRun] });
      }
      if (!selected.includes(path)) throw new Error(`Unexpected GitHub request ${path}`);
      requests.push(path);
      if (path === selected[0]) {
        if (phase === "timeout" || phase === "unavailable")
          return new Response(null, { status: 503 });
        if (phase === "mismatch") return approvalResponse("rejected");
      }
      if (path === selected[2] && phase === "timeout") {
        const { promise, resolve } = Promise.withResolvers<Response>();
        setImmediate(() => {
          setElapsed(200_001);
          recordGitHubFault(path, "cutoff");
          resolve(approvalResponse());
        });
        return promise;
      }
      return approvalResponse();
    });
    const attempt = () =>
      withGitHubPacketReads(item, config, transport, async (packet) => {
        await packet.bind();
        for (const path of selected) await (await packet.read(config, repo, path)).json();
        await (await packet.live(config, repo, orderPage2)).json();
        await packet.recheck();
        return "verified";
      });

    await expect(attempt()).rejects.toThrow(/packet read deadline/);
    phase = "timeout";
    setElapsed(0);
    requests.length = 0;
    await expect(attempt()).rejects.toThrow(/packet read deadline/);
    expect(requests).toEqual(selected);

    phase = "unavailable";
    setElapsed(0);
    requests.length = 0;
    await expect(attempt()).rejects.toThrow(/HTTP 503/);
    expect(requests).toEqual([selected[0], selected[2]]);

    phase = "mismatch";
    requests.length = 0;
    await expect(attempt()).rejects.toThrow(PacketBindingChanged);
    expect(requests).toEqual([selected[0]]);

    phase = "fresh";
    requests.length = 0;
    await expect(attempt()).resolves.toBe("verified");
    expect(requests).toEqual(selected);
  });
});

test("dismissing pull request 4's approval after an order-page cutoff prevents deployment approval", async () => {
  await fixture(async (config, setElapsed) => {
    const table = routes();
    table[order] = Response.json(
      { total_count: 2, workflow_runs: [originalRun] },
      { headers: { link: `<https://api.github.com${orderPage2}>; rel="next"` } }
    );
    table[orderPage2] = { total_count: 2, workflow_runs: [originalRun] };
    const paths: string[] = [];
    let pause = false;
    const transport = recordGitHubRead(async (_config, _repo, path) => {
      paths.push(path);
      if (pause && path === orderPage2) {
        recordGitHubFault(path, "cutoff");
        setElapsed(200_001);
      }
      if (!(path in table)) throw new Error(`Unexpected GitHub request ${path}`);
      const value = table[path];
      return value instanceof Response ? value.clone() : Response.json(value);
    });
    const verdict = async () => {
      const packet = await prepareDeploymentPackets(item, config, transport);
      try {
        const { facts } = await Bun.file(join(packet, "facts.json")).json();
        return deploymentVerdict(facts.deploymentFacts);
      } finally {
        await rm(packet, { recursive: true, force: true });
      }
    };

    expect(await verdict()).toMatchObject({ verdict: "act", action: "approve" });
    pause = true;
    paths.length = 0;
    await expect(verdict()).rejects.toThrow(/packet read deadline/);
    expect(paths.indexOf(reviewPath)).toBeGreaterThanOrEqual(0);
    expect(paths.indexOf(orderPage2)).toBeGreaterThan(paths.indexOf(reviewPath));
    const [approval] = table[reviewPath] as { state: string }[];
    expect(approval.state).toBe("APPROVED");
    table[reviewPath] = [{ ...approval, state: "DISMISSED" }];
    pause = false;
    paths.length = 0;
    setElapsed(0);

    const resumed = await verdict().catch((error: unknown) => {
      if (!(error instanceof PacketBindingChanged)) throw error;
      return verdict();
    });
    expect(resumed).toMatchObject({ verdict: "act", action: "reject" });
    expect(paths.indexOf(orderPage2)).toBeGreaterThanOrEqual(0);
    expect(paths.indexOf(order)).toBeGreaterThan(paths.indexOf(orderPage2));
    expect(paths.indexOf(reviewPath)).toBeGreaterThan(paths.indexOf(orderPage2));
  });
});

for (const fault of ["503", "malformed"] as const) {
  test(`a deployment packet retries the ${fault} artifact page before refreshing its saved prefix`, async () => {
    await fixture(async (config) => {
      const first = `${base}/actions/runs/40/artifacts?name=release-diff&per_page=100`;
      const second = `${first}&page=2`;
      const table = routes();
      const { artifacts } = table[first] as { artifacts: unknown[] };
      table[first] = Response.json(
        { total_count: 1, artifacts: [] },
        { headers: { link: `<https://api.github.com${second}>; rel="next"` } }
      );
      table[second] = { total_count: 1, artifacts };
      const paths: string[] = [];
      let interrupted = true;
      const transport = recordGitHubRead(async (_config, _repo, path) => {
        paths.push(path);
        if (path === second && interrupted) {
          return fault === "503"
            ? new Response(null, { status: 503 })
            : new Response('{"artifacts": [', { headers: { "content-type": "application/json" } });
        }
        if (!(path in table)) throw new Error(`Unexpected GitHub request ${path}`);
        const value = table[path];
        return value instanceof Response ? value.clone() : Response.json(value);
      });
      const attempt = async () => {
        const packet = await prepareDeploymentPackets(item, config, transport);
        try {
          const { facts } = await Bun.file(join(packet, "facts.json")).json();
          return deploymentVerdict(facts.deploymentFacts);
        } finally {
          await rm(packet, { recursive: true, force: true });
        }
      };

      await expect(attempt()).rejects.toThrow(second);
      expect(paths.indexOf(second)).toBeGreaterThan(paths.indexOf(first));
      const reports = (await openLedger(config.ledger).readDays()).filter(
        (row) => row.type === "report" && row.failure_item === item.item
      );
      expect(reports).toHaveLength(1);
      const localReports = (await Bun.file(config.report_to.slice("file:".length)).text())
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));
      expect(localReports).toContainEqual(
        expect.objectContaining({
          type: "report",
          failure: expect.objectContaining({
            item: item.item,
            message: expect.stringContaining(second),
          }),
        })
      );

      interrupted = false;
      paths.length = 0;
      expect(await attempt()).toMatchObject({ verdict: "act", action: "approve" });
      expect(paths.indexOf(second)).toBeGreaterThanOrEqual(0);
      expect(paths.indexOf(first)).toBeGreaterThan(paths.indexOf(second));
    });
  });
}
