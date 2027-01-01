import { afterEach, expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import type { GitHubRead } from "../../../skills/owner-proxy/scripts/kinds/github/transport.ts";
import { sourceScopeForMode } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import {
  effectiveMode,
  loadConfig,
  type Mode,
} from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { githubWakeReads } from "./fixtures/github-wake-reads.ts";
import { assertGitHubWireRequests, recordGitHubRead } from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const repository = process.env.OWNER_PROXY_TEST_SHARED_REPOSITORY ?? "example/machcsl-riscv";
const organization = repository.split("/")[0];
const url = `https://github.com/${repository}/pull/5`;
const head = "a".repeat(40);
const requested = "2026-01-04T10:05:00Z";
const now = new Date("2026-01-04T10:06:00Z");
const projects = new Map([[repository, ["LINUX", "VLX"]]]);
const delivery = { repository, number: 5, action: "review_requested", at: requested };

function configFor(linux: Mode, vlx: Mode | null, owner: Mode) {
  const directory = mkdtempSync(join(tmpdir(), "owner-proxy-projects-"));
  try {
    const path = join(directory, "proxy.yaml");
    writeFileSync(
      path,
      JSON.stringify({
        owner: { github: "reviewer", email: "reviewer@example.test" },
        ledger: join(directory, "ledger.md"),
        report_to: "file:./reports.jsonl",
        model: "fixture",
        credentials: { github: "FIXTURE_GITHUB_GRANT" },
        github: { orgs: [organization] },
        kinds: {
          code_owner_reviews: owner,
          deployments: "off",
          approvals: "off",
          questions: "off",
        },
        projects: {
          LINUX: { kinds: { code_owner_reviews: linux } },
          ...(vlx && { VLX: { kinds: { code_owner_reviews: vlx } } }),
        },
      })
    );
    return loadConfig(path);
  } finally {
    rmSync(directory, { recursive: true });
  }
}

function fixture(linux: Mode, vlx: Mode | null = "decide", owner: Mode = "shadow") {
  const config = configFor(linux, vlx, owner);
  const at = new Date(Date.parse(config.changed_at) - 1_000).toISOString();
  const actor = { session: "fixture", actor: "fixture" };
  const start = newEntry({ ...actor, type: "start", kind: "proxy", at: requested });
  const measurements = [undefined, ...Object.keys(config.projects)].flatMap((project) => {
    const report = `dispatch://WORK/artifact/${project?.toLowerCase() ?? "owner"}-report`;
    const round = newEntry({
      ...actor,
      type: "round",
      kind: "code_owner_reviews",
      project,
      at,
      state: "met",
      measurement: "shadow",
      report,
      owner_answers: config.shadow_minimum_answers.code_owner_reviews,
    });
    return [
      round,
      newEntry({
        ...actor,
        type: "shadow_report",
        kind: "code_owner_reviews",
        project,
        at,
        answered_at: at,
        round_id: round.id,
        report,
      }),
    ];
  });
  const authority = [
    start,
    ...measurements,
    newEntry({
      ...actor,
      type: "grant_status",
      kind: "proxy",
      at: config.changed_at,
      start_id: start.id,
      config_at: config.changed_at,
      github_project_repositories: { LINUX: repository, VLX: repository },
      read_grants: { FIXTURE_GITHUB_GRANT: "fixture-read" },
      read_grant_expiries: { FIXTURE_GITHUB_GRANT: null },
      write_grants: { FIXTURE_GITHUB_GRANT: "fixture-write" },
      write_grant_expiries: { FIXTURE_GITHUB_GRANT: null },
      write_holds: {},
    }),
  ];
  const mode = (project?: string) =>
    effectiveMode(config, authority, "code_owner_reviews", project);
  const scope = () => sourceScopeForMode(config, mode);
  const calls: string[] = [];
  const records: WakeEntry[] = [start];
  const read: GitHubRead = recordGitHubRead(async (_config, _repo, path) => {
    calls.push(path);
    if (path.startsWith("/search/issues?")) {
      const excluded = new URL(path, "https://api.github.com").searchParams
        .get("q")
        ?.includes(`-repo:${repository}`);
      return Response.json({
        total_count: excluded ? 0 : 1,
        incomplete_results: false,
        items: excluded ? [] : [{ number: 5, pull_request: { html_url: url } }],
      });
    }
    if (path === `/repos/${repository}/pulls/5`) {
      return Response.json({
        number: 5,
        html_url: url,
        state: "open",
        head: { sha: head },
        requested_reviewers: [{ login: "reviewer" }],
        requested_teams: [],
      });
    }
    if (path === `/repos/${repository}/issues/5/events?per_page=100`) {
      return Response.json([
        {
          event: "review_requested",
          requested_reviewer: { login: "reviewer" },
          created_at: requested,
        },
      ]);
    }
    throw new Error(`Unexpected GitHub call ${path}`);
  });
  const source = createReviewSource({
    read,
    projects: async () => projects,
    records: async () => [],
  });
  const execute = (event?: typeof delivery) =>
    runWake({
      now,
      githubDelivery: event,
      alwaysAsk: [],
      records,
      sources: [
        {
          kind: "code_owner_reviews",
          mode,
          fullFromWaiting: source.fullFromWaiting,
          ...githubWakeReads(source, scope()),
          allowsWork: source.scopeWork(scope()),
        },
      ],
      async append(fields) {
        const entry = { ...fields, id: String(records.length), at: now.toISOString() } as WakeEntry;
        records.push(entry);
        return entry;
      },
      async report(failure) {
        if (failure.type !== "missed_event")
          throw new Error(`Unexpected wake failure ${failure.type}`);
        return { ownerDelivered: true, errors: [], pending: [] };
      },
    });
  return {
    calls,
    records,
    execute,
    mode,
    queuedInScope: (item: string, project: string) => source.scopeWork(scope())(item, project),
    recordAuthority: (fields: Record<string, unknown>) =>
      authority.push(
        newEntry({
          kind: "code_owner_reviews",
          ...fields,
          session: "fixture",
          actor: "fixture",
        })
      ),
  };
}

test("LINUX off excludes the shared repository despite the live VLX mapping", async () => {
  const trial = fixture("off");
  expect(await trial.queuedInScope(url, `github:${repository}`)).toBe(false);
  expect((await trial.execute(delivery)).work).toEqual([]);
  expect(trial.calls).toEqual([]);
  expect((await trial.execute()).work).toEqual([]);
  expect(trial.calls.length).toBeGreaterThan(0);
  for (const call of trial.calls) {
    const query = new URL(call, "https://api.github.com");
    expect(query.pathname).toBe("/search/issues");
    expect(query.searchParams.get("q")).toContain(`-repo:${repository}`);
  }
});

test.each([false, true])(
  "wake records both aliases without reading a repository excluded by one alias (event %s)",
  async (event) => {
    const trial = fixture("off", "shadow", "off");
    expect(trial.mode("VLX")).toBe("shadow");
    expect((await trial.execute(event ? delivery : undefined)).work).toEqual([]);
    expect(trial.calls).toEqual([]);
    const wake = trial.records.findLast(({ type }) => type === "wake");
    const expected = { project_ambiguities: { [repository]: ["LINUX", "VLX"] } };
    if (event) expect(wake).toMatchObject(expected);
    else expect(wake?.sources).toMatchObject({ code_owner_reviews: expected });
  }
);

test.each([false, true])(
  "two shadow projects limit a deciding owner and report both mappings (event %s)",
  async (event) => {
    const trial = fixture("shadow", "shadow", "decide");
    expect(trial.mode()).toBe("decide");
    expect(await trial.queuedInScope(url, "LINUX")).toBe(true);
    expect(await trial.queuedInScope(url, "VLX")).toBe(false);
    const result = await trial.execute(event ? delivery : undefined);
    expect(result.work).toMatchObject([
      { item: url, revision: head, mode: "shadow", project: "LINUX" },
    ]);
    const wake = trial.records.findLast(({ type }) => type === "wake");
    const expected = { project_ambiguities: { [repository]: ["LINUX", "VLX"] } };
    if (event) expect(wake).toMatchObject(expected);
    else expect(wake?.sources).toMatchObject({ code_owner_reviews: expected });
  }
);

test("a shadow mapping supplies scope even when the owner and the other mapping can decide", async () => {
  const trial = fixture("decide", "shadow", "decide");
  expect(trial.mode("LINUX")).toBe("decide");
  expect(trial.mode("VLX")).toBe("shadow");
  const event = await trial.execute(delivery);
  expect(event.work).toMatchObject([{ item: url, mode: "shadow", project: "VLX" }]);
});

test("a project mode hold lowers the repository mode and invalidates previously queued scope", async () => {
  const trial = fixture("decide", "decide", "decide");
  const before = await trial.execute(delivery);
  expect(before.work).toMatchObject([{ item: url, mode: "decide", project: "LINUX" }]);
  trial.recordAuthority({ type: "mode_hold", project: "VLX" });
  expect(await trial.queuedInScope(url, "LINUX")).toBe(false);
  expect(await trial.queuedInScope(url, "VLX")).toBe(true);
  const after = await trial.execute(delivery);
  expect(after.work).toMatchObject([{ item: url, mode: "shadow", project: "VLX" }]);
  expect(after.work).toHaveLength(1);
});

test("an unmet project round limits the repository despite the owner's measured round", async () => {
  const trial = fixture("decide", "decide", "decide");
  trial.recordAuthority({ type: "round", project: "VLX", state: "unmet", measurement: "shadow" });
  expect(trial.mode()).toBe("decide");
  expect(trial.mode("VLX")).toBe("shadow");
  const event = await trial.execute(delivery);
  expect(event.work).toMatchObject([{ item: url, mode: "shadow", project: "VLX" }]);
});

test("an unconfigured alias still contributes the owner mode", async () => {
  const trial = fixture("decide", null);
  expect(await trial.queuedInScope(url, "VLX")).toBe(true);
  const event = await trial.execute(delivery);
  expect(event.work).toMatchObject([{ item: url, mode: "shadow", project: "VLX" }]);
});
