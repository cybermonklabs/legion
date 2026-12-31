import { expect, setSystemTime, spyOn, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareReviewPackets } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/packets.ts";
import { applyDeploymentRule } from "../../../skills/owner-proxy/scripts/kinds/deployments/judge-rule.ts";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import type { DeploymentFacts } from "../../../skills/owner-proxy/scripts/kinds/deployments/rule.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { startJudge } from "../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { item as deploymentWork, originalRun, zip } from "./github-deployment-packet-fixture.ts";
import type { Profile } from "./github-wire-matrix-cases.ts";
import { definitiveDeploymentProfile, deploymentCases } from "./github-wire-matrix-deployments.ts";
import { reviewCases } from "./github-wire-matrix-reviews.ts";

const pull = "/repos/example/managed/pulls/24";
const preview = "/repos/example/service/actions/runs/40/artifacts?name=release-diff&per_page=100";
const review = reviewCases.find(({ name }) => name === "review diff");
const deployment = deploymentCases.find(({ url }) => url === preview);
if (!review || !deployment) throw new Error("Missing the required GitHub packet profiles");
const requestTime = "2026-12-01T00:19:00.000Z";
const session = "00000000-0000-4000-8000-000000000001";
const judgeWorker = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url)
  .pathname;

interface Fixture {
  work: WorkItem;
  config: ProxyConfig;
  ledger: Ledger;
}

async function withFixture(profile: Profile, run: (fixture: Fixture) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-required-read-"));
  const previousPath = process.env.PATH;
  const previousSession = process.env.OMP_SESSION_ID;
  const spawn = Bun.spawn;
  const launch = spyOn(Bun, "spawn").mockImplementation((...args) => {
    const [command, options] = args;
    if (Array.isArray(command) && command[5] === judgeWorker && typeof options === "object") {
      return Reflect.apply(spawn, Bun, [command, { ...options, env: { ...process.env } }]);
    }
    return Reflect.apply(spawn, Bun, args);
  });
  try {
    const state = await fixture(directory, profile);
    process.env.PATH = `${directory}:${previousPath ?? "/usr/bin:/bin"}`;
    process.env.OMP_SESSION_ID = session;
    await run(state);
  } finally {
    launch.mockRestore();
    setSystemTime();
    if (previousPath === undefined) delete process.env.PATH;
    else process.env.PATH = previousPath;
    if (previousSession === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = previousSession;
    await rm(directory, { recursive: true, force: true });
  }
}

async function fixture(directory: string, profile: Profile) {
  const path = join(directory, "proxy.yaml");
  const configGitHub = profile.options.github;
  const owner = profile.options.owner ?? { github: "example-owner", email: "owner@example.test" };
  const project = profile.kind === "deployments" ? deploymentWork.project : "WIRE";
  const repository = new URL(profile.item).pathname.split("/").slice(1, 3).join("/");
  await Promise.all([
    Bun.write(
      path,
      JSON.stringify({
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.md")}`,
        owner,
        model: "fixture",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "shadow",
        },
        github: configGitHub,
      })
    ),
    writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh\nif [ "$*" != 'api --path /api/v1/projects' ]; then exit 77; fi\nprintf '%s\\n' '${JSON.stringify([{ key: project, default_repo: repository }])}'\n`,
      { mode: 0o700 }
    ),
  ]);
  const config = loadConfig(path);
  const work: WorkItem =
    profile.kind === "deployments"
      ? { ...deploymentWork, item: profile.item }
      : {
          kind: profile.kind,
          item: profile.item,
          project,
          revision: "a".repeat(40),
          free_at: requestTime,
          entry_id: "fixture",
          arrived: requestTime,
          mode: "shadow",
          reason: "new",
        };
  return { work, config, ledger: openLedger(config.ledger) };
}

function responses(profile: Profile, failingPath: string, failure: () => Response) {
  const attempts: string[] = [];
  const read: GitHubRead = async (_config, _repository, path) => {
    attempts.push(path);
    if (path === failingPath) return failure();
    let reply = profile.responses.get(path);
    if (reply?.status === 302) {
      const location = new Headers(reply.headers).get("location");
      reply = location ? profile.responses.get(location) : undefined;
    }
    if (!reply) throw new Error(`Unexpected GitHub packet read ${path}`);
    return "json" in reply
      ? Response.json(reply.json, { headers: reply.headers, status: reply.status })
      : new Response(reply.body instanceof Uint8Array ? Buffer.from(reply.body) : reply.body, {
          headers: reply.headers,
          status: reply.status,
        });
  };
  return { read, attempts };
}

for (const [scenario, path] of [
  [review, pull],
  [deployment, preview],
] as const) {
  for (const status of [404, 410]) {
    test(`${scenario.name} HTTP ${status} gives one final cannot_judge and leaves its sibling readable`, async () => {
      const profile = await scenario.profile();
      await withFixture(profile, async ({ work, config, ledger }) => {
        const { read, attempts } = responses(profile, path, () => new Response(null, { status }));
        const prepare = (target: WorkItem) =>
          target.kind === "deployments"
            ? prepareDeploymentPackets(target, config, read)
            : prepareReviewPackets(target, config, { read });
        const packet = await prepare(work);
        try {
          const { facts } = await Bun.file(join(packet, "facts.json")).json();
          expect(facts.cannotRead).toContain(path);
          const judge = await startJudge({ ...work, entry_id: null }, config, async () => packet);
          expect((await judge.completion).exitCode).toBe(0);
        } finally {
          await rm(packet, { recursive: true, force: true });
        }
        const verdicts = (await ledger.readDays()).filter(({ type }) => type === "verdict");
        expect(verdicts).toEqual([
          expect.objectContaining({
            item: work.item,
            state: "final",
            verdict: "cannot_judge",
            cannot_judge_reason: expect.stringContaining(path),
          }),
        ]);
        expect(verdicts[0].cannot_judge_reason).toContain(String(status));
        expect(attempts.filter((attempt) => attempt === path)).toHaveLength(1);

        const sibling = await prepare({ ...work, item: profile.sibling });
        try {
          const {
            item,
            facts,
          }: {
            item: { item: string };
            facts: { cannotRead?: string; deploymentFacts: DeploymentFacts };
          } = await Bun.file(join(sibling, "facts.json")).json();
          expect(item.item).toBe(profile.sibling);
          expect(facts.cannotRead).toBeUndefined();
          if (work.kind === "deployments")
            expect(applyDeploymentRule(facts.deploymentFacts)).toMatchObject({
              verdict: "act",
              action: "approve",
            });
        } finally {
          await rm(sibling, { recursive: true, force: true });
        }
      });
    });
  }
}

test("a required numbered-pull reset retries until 30 minutes after the first failure", async () => {
  const profile = await review.profile();
  await withFixture(profile, async ({ work, config, ledger }) => {
    const { read, attempts } = responses(profile, pull, () => {
      throw new TypeError("fixture connection reset");
    });
    const prepare = () => prepareReviewPackets(work, config, { read });
    const finish = Date.now();
    const start = finish - 30 * 60_000;
    for (const at of [start, finish - 1]) {
      setSystemTime(new Date(at));
      await expect(prepare()).rejects.toThrow("fixture connection reset");
      expect((await ledger.readDays()).filter(({ type }) => type === "verdict")).toEqual([]);
    }
    setSystemTime(new Date(finish));
    const packet = await prepare();
    setSystemTime();
    try {
      const judge = await startJudge({ ...work, entry_id: null }, config, async () => packet);
      expect((await judge.completion).exitCode).toBe(0);
    } finally {
      await rm(packet, { recursive: true, force: true });
    }
    const verdicts = (await ledger.readDays()).filter(({ type }) => type === "verdict");
    expect(verdicts).toEqual([
      expect.objectContaining({ item: work.item, state: "final", verdict: "cannot_judge" }),
    ]);
    expect(verdicts[0].cannot_judge_reason).toContain(pull);
    expect(verdicts[0].cannot_judge_reason).toContain(new Date(start).toISOString());
    expect(verdicts[0].cannot_judge_reason).toContain(new Date(finish).toISOString());
    expect(attempts).toEqual([pull, pull, pull]);
  });
});

for (const status of [400, 401, 403, 408, 409, 422, 429, 500, 503]) {
  test(`required numbered-pull HTTP ${status} is retried before its 30-minute terminal outcome`, async () => {
    const profile = await review.profile();
    await withFixture(profile, async ({ work, config }) => {
      const { read, attempts } = responses(profile, pull, () => new Response(null, { status }));
      const prepare = () => prepareReviewPackets(work, config, { read });
      const first = Date.parse("2026-12-01T00:20:00.000Z");
      setSystemTime(new Date(first));
      await expect(prepare()).rejects.toThrow(`HTTP ${status}`);
      setSystemTime(new Date(first + 30 * 60_000));
      const packet = await prepare();
      try {
        const { facts } = await Bun.file(join(packet, "facts.json")).json();
        expect(facts.cannotRead).toContain(pull);
        expect(facts.cannotRead).toContain("2026-12-01T00:20:00.000Z");
        expect(facts.cannotRead).toContain("2026-12-01T00:50:00.000Z");
        expect(facts.cannotRead).toContain(`HTTP ${status}`);
        expect(attempts).toEqual([pull, pull]);
      } finally {
        await rm(packet, { recursive: true, force: true });
      }
    });
  });
}

test("a deployment preview body cut off after HTTP 200 is retried before its terminal outcome", async () => {
  const profile = await deployment.profile();
  await withFixture(profile, async ({ work, config }) => {
    const { read, attempts } = responses(
      profile,
      preview,
      () =>
        new Response(
          new ReadableStream({
            start(controller) {
              controller.enqueue(new TextEncoder().encode('{"artifacts":'));
              controller.error(new Error("fixture preview body cutoff"));
            },
          })
        )
    );
    const prepare = () => prepareDeploymentPackets(work, config, read);
    setSystemTime(new Date("2026-12-01T00:20:00.000Z"));
    await expect(prepare()).rejects.toThrow("fixture preview body cutoff");
    setSystemTime(new Date("2026-12-01T00:50:00.000Z"));
    const packet = await prepare();
    try {
      const { facts } = await Bun.file(join(packet, "facts.json")).json();
      expect(facts.cannotRead).toContain(preview);
      expect(facts.cannotRead).toContain("2026-12-01T00:20:00.000Z");
      expect(facts.cannotRead).toContain("2026-12-01T00:50:00.000Z");
      expect(attempts.filter((attempt) => attempt === preview)).toHaveLength(2);
    } finally {
      await rm(packet, { recursive: true, force: true });
    }
  });
});

test("a complete empty deployment artifact list gives an immediate terminal reason", async () => {
  const profile = await deployment.profile();
  await withFixture(profile, async ({ work, config }) => {
    const { read, attempts } = responses(profile, preview, () =>
      Response.json({ artifacts: [], total_count: 0 })
    );
    const packet = await prepareDeploymentPackets(work, config, read);
    try {
      const { facts } = await Bun.file(join(packet, "facts.json")).json();
      expect(facts.cannotRead).toContain(preview);
      expect(facts.cannotRead).toContain("no artifact matches");
      expect(attempts.filter((attempt) => attempt === preview)).toHaveLength(1);
    } finally {
      await rm(packet, { recursive: true, force: true });
    }
  });
});

test.each([
  {
    scenario: review,
    path: review.url,
    label: "a review comparison missing its files",
    body: {},
    reason: "did not return files for the bound comparison",
  },
  {
    scenario: deployment,
    path: preview,
    label: "a preview listing missing its artifacts",
    body: { total_count: 0 },
    reason: "did not return artifacts as a list",
  },
  {
    scenario: deployment,
    path: "/repos/example/service/actions/runs/40",
    label: "workflow metadata for another run",
    body: { ...originalRun, id: 41 },
    reason: "returned workflow run 41 for requested run 40",
  },
])(
  "$label gives a terminal reason from its answered read",
  async ({ scenario, path, body, reason }) => {
    const profile = await scenario.profile();
    await withFixture(profile, async ({ work, config }) => {
      const { read, attempts } = responses(profile, path, () => Response.json(body));
      const packet =
        work.kind === "deployments"
          ? await prepareDeploymentPackets(work, config, read)
          : await prepareReviewPackets(work, config, { read });
      try {
        const { facts } = await Bun.file(join(packet, "facts.json")).json();
        expect(facts.cannotRead).toContain(path);
        expect(facts.cannotRead).toContain(reason);
        expect(attempts.filter((attempt) => attempt === path)).toHaveLength(1);
      } finally {
        await rm(packet, { recursive: true, force: true });
      }
    });
  }
);

test("an intact deployment preview archive without readable text is answered", async () => {
  const path = "/repos/example/service/actions/artifacts/61/zip";
  const profile = await deployment.profile();
  await withFixture(profile, async ({ work, config }) => {
    const { read, attempts } = responses(profile, path, () => zip(" \t\n"));
    const packet = await prepareDeploymentPackets(work, config, read);
    try {
      const { facts } = await Bun.file(join(packet, "facts.json")).json();
      expect(facts.cannotRead).toContain(path);
      expect(facts.cannotRead).toContain("preview is not readable text");
      expect(attempts.filter((attempt) => attempt === path)).toHaveLength(1);
    } finally {
      await rm(packet, { recursive: true, force: true });
    }
  });
});

test("a repeated packet failure writes one notice to its configured report file", async () => {
  const profile = await review.profile();
  await withFixture(profile, async ({ work, config, ledger }) => {
    const { read } = responses(profile, pull, () => new Response(null, { status: 503 }));
    for (const at of ["2026-12-01T00:20:00.000Z", "2026-12-01T00:25:00.000Z"]) {
      setSystemTime(new Date(at));
      await expect(prepareReviewPackets(work, config, { read })).rejects.toThrow("HTTP 503");
    }
    const rows = (await Bun.file(config.report_to.slice("file:".length)).text()).trim().split("\n");
    expect(rows.map((row) => JSON.parse(row))).toEqual([
      expect.objectContaining({
        type: "report",
        failure: expect.objectContaining({
          item: work.item,
          message: expect.stringContaining(pull),
        }),
      }),
    ]);
    expect(await ledger.readDays()).toEqual([
      expect.objectContaining({ type: "report", delivery_file_written: true }),
    ]);
  });
});

test("the same comparison failure without an approved replacement retries then gives one final refusal", async () => {
  const profile = await definitiveDeploymentProfile();
  profile.responses.set("/repos/example/service/actions/runs/41/approvals?per_page=100", {
    json: [],
  });
  const path = profile.failedComparison;
  await withFixture(profile, async ({ work, config, ledger }) => {
    const { read, attempts } = responses(profile, path, () => new Response(null, { status: 503 }));
    const prepare = () => prepareDeploymentPackets(work, config, read);
    const job = { ...work, entry_id: null };
    const first = Date.now() - 30 * 60_000;
    for (const at of [first, first + 30 * 60_000 - 1]) {
      setSystemTime(new Date(at));
      await expect(startJudge(job, config, prepare)).rejects.toThrow("HTTP 503");
      expect((await ledger.readDays()).filter(({ type }) => type === "verdict")).toEqual([]);
    }
    const last = first + 30 * 60_000;
    setSystemTime(new Date(last));
    const packet = await prepare();
    setSystemTime();
    try {
      const judge = await startJudge(job, config, async () => packet);
      expect((await judge.completion).exitCode).toBe(0);
    } finally {
      await rm(packet, { recursive: true, force: true });
    }
    const verdicts = (await ledger.readDays()).filter(({ type }) => type === "verdict");
    expect(verdicts).toEqual([
      expect.objectContaining({
        item: work.item,
        state: "final",
        verdict: "cannot_judge",
      }),
    ]);
    expect(verdicts[0].cannot_judge_reason).toContain(path);
    expect(verdicts[0].cannot_judge_reason).toContain("HTTP 503");
    expect(verdicts[0].cannot_judge_reason).toContain(new Date(first).toISOString());
    expect(verdicts[0].cannot_judge_reason).toContain(new Date(last).toISOString());
    expect(attempts.filter((attempt) => attempt === path)).toHaveLength(3);
  });
});
