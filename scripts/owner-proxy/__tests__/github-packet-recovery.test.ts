import { afterEach, expect, spyOn, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareReviewPackets } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/packets.ts";
import { createReviewSource } from "../../../skills/owner-proxy/scripts/kinds/code-owner-reviews/source.ts";
import { prepareDeploymentPackets } from "../../../skills/owner-proxy/scripts/kinds/deployments/packets.ts";
import { createDeploymentSource } from "../../../skills/owner-proxy/scripts/kinds/deployments/source.ts";
import { withGitHubPacketReads } from "../../../skills/owner-proxy/scripts/kinds/github/packet-reads.ts";
import type { Source } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  remainingWakeMs,
  withWakeDeadline,
} from "../../../skills/owner-proxy/scripts/lib/wake-deadline.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { base, date, item, originalRun, repo } from "./github-deployment-packet-fixture.ts";
import { routes } from "./github-deployment-packet-routes.ts";
import {
  assertGitHubWireRequests,
  recordGitHubFault,
  recordGitHubRead,
} from "./github-wire-fixture.ts";

afterEach(assertGitHubWireRequests);

const order = `${base}/actions/runs?created=%3E%3D2026-12-01T00%3A19%3A00Z&per_page=100`;
const reviewPath = `${base}/pulls/23`;
const discussion = `${base}/issues/23/comments?per_page=100`;
const head = "a".repeat(40);
const parent = "b".repeat(40);
const dateHeaders = { date: new Date(date).toUTCString() };
const review = {
  ...item,
  kind: "code_owner_reviews",
  item: `https://github.com/${repo}/pull/23`,
  revision: head,
};

async function packetConfig() {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-packet-test-"));
  const path = join(directory, "proxy.yaml");
  await Bun.write(
    path,
    JSON.stringify({
      ledger: "ledger.md",
      report_to: "file:./reports.jsonl",
      owner: { github: "owner", email: "owner@example.com" },
      model: "fixture",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "shadow",
        deployments: "shadow",
      },
      github: {
        orgs: ["example"],
        teams: [],
        deploy_repositories: [{ repository: repo, preview_artifact: "release-diff" }],
      },
    })
  );
  return { config: loadConfig(path), directory };
}

function packetPage(path: string, body: unknown) {
  return Response.json(body, {
    headers: { link: `<https://api.github.com${path}&page=2>; rel="next"` },
  });
}

function packetResponse(table: Record<string, unknown>, path: string) {
  if (!(path in table)) throw new Error(`Unexpected GitHub packet request ${path}`);
  const value = table[path];
  return value instanceof Response ? value.clone() : Response.json(value, { headers: dateHeaders });
}

function reviewResponse(path: string, body = "") {
  if (path.startsWith("/search/issues?")) {
    const items = path.includes("review-requested%3Aowner")
      ? [{ number: 23, pull_request: { html_url: review.item } }]
      : [];
    return Response.json(
      { total_count: items.length, incomplete_results: false, items },
      { headers: dateHeaders }
    );
  }
  const table = {
    [reviewPath]: {
      number: 23,
      html_url: review.item,
      state: "open",
      head: { sha: head },
      base: { sha: parent },
      body,
      user: { login: "author" },
      requested_reviewers: [{ login: "owner" }],
      requested_teams: [],
      changed_files: 1,
      additions: 1,
      deletions: 0,
    },
    [`${base}/compare/${parent}...${head}?per_page=1`]: {
      base_commit: { sha: parent },
      files: [
        {
          filename: "service.txt",
          status: "added",
          additions: 1,
          deletions: 0,
          changes: 1,
          patch: "@@ -0,0 +1 @@\n+service",
        },
      ],
    },
    [`${base}/contents/.github/CODEOWNERS?ref=${parent}`]: new Response("* @owner\n"),
    [`${base}/contents/ARCHITECTURE.md?ref=${parent}`]: new Response("# Architecture\n"),
    [`${base}/git/commits/${parent}`]: { sha: parent, committer: { date } },
    [`${base}/pulls/23/reviews?per_page=100`]: [],
    [`${base}/issues/23/events?per_page=100`]: [
      { event: "review_requested", requested_reviewer: { login: "owner" }, created_at: date },
    ],
    [`${base}/pulls/23/comments?per_page=100`]: [],
    [discussion]: packetPage(discussion, [{ id: 1, body: "First page", user: { login: "owner" } }]),
    [`${discussion}&page=2`]: [{ id: 2, body: "Second page", user: { login: "owner" } }],
  };
  return packetResponse(table, path);
}

for (const [kind, named, fault] of [
  ["review", false, "deadline"],
  ["review", true, "deadline"],
  ["review", true, "malformed first page"],
  ["deployment", false, "deadline"],
  ["deployment", false, "newer run"],
  ["deployment", false, "expired artifact"],
  ["review", false, "final binding 503"],
  ["review", true, "final binding 503"],
] as const) {
  const entryPoint = named ? "named" : "periodic";
  test(`a ${entryPoint} ${kind} wake resumes packet reads after ${fault}`, async () => {
    const { config, directory } = await packetConfig();
    const paths: string[] = [];
    const packets: string[] = [];
    let elapsed = 0;
    let interrupted = true;
    const firstPage = kind === "review" ? discussion : order;
    const secondPage = `${firstPage}&page=2`;
    const failedPath =
      fault === "final binding 503"
        ? reviewPath
        : fault === "malformed first page"
          ? firstPage
          : secondPage;
    const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
    const table = routes();
    table[`${base}/actions/runs?status=waiting&per_page=100`] = {
      total_count: 1,
      workflow_runs: [originalRun],
    };
    table[order] = packetPage(order, { total_count: 2, workflow_runs: [originalRun] });
    table[`${order}&page=2`] = { total_count: 2, workflow_runs: [originalRun] };
    const read = recordGitHubRead(async (_config, _repository, path) => {
      paths.push(path);
      if (
        fault === "final binding 503" &&
        interrupted &&
        path === reviewPath &&
        paths.includes(secondPage)
      )
        return new Response(null, { status: 503 });
      if (fault === "malformed first page" && path === firstPage && interrupted) {
        recordGitHubFault(path, "malformed");
        return new Response('[{"id":', {
          headers: { link: `<https://api.github.com${secondPage}>; rel="next"` },
        });
      }
      if (fault !== "final binding 503" && path === secondPage && interrupted) {
        recordGitHubFault(path, "cutoff");
        elapsed += 200_001;
        throw new Error("GitHub owner read timed out at the fixture deadline");
      }
      return kind === "review" ? reviewResponse(path) : packetResponse(table, path);
    });
    const target = kind === "review" ? review : item;
    const projectLookup = async () => new Map([[repo, item.project]]);
    const ledger = openLedger(config.ledger);
    const records: WakeEntry[] = [];
    const source: Omit<Source, "kind"> =
      kind === "review"
        ? createReviewSource({ read, projects: projectLookup, records: async () => [] })
        : createDeploymentSource(read, projectLookup);
    const readGitHubEvent = source.readGitHubEvent;
    const scope = { config, projects: [item.project], mode: () => "shadow" as const };
    const session = "00000000-0000-0000-0000-000000000001";
    const previousSession = process.env.OMP_SESSION_ID;
    process.env.OMP_SESSION_ID = session;
    const append = async (fields: Record<string, unknown>) => {
      const record = newEntry({ ...JSON.parse(JSON.stringify(fields)), actor: session, session });
      records.push(record);
      return record;
    };
    const prepare = async (event: boolean) => {
      const wake = await runWake({
        now: new Date(),
        records,
        sources: [
          {
            kind: target.kind,
            mode: scope.mode,
            waiting: (saved) => source.readWaiting(scope, saved),
            full: (saved) => source.readFull(scope, saved),
            ...(readGitHubEvent && {
              readGitHubEvent: (delivery, saved) => readGitHubEvent(scope, delivery, saved),
            }),
          },
        ],
        githubDelivery: event
          ? { repository: repo, number: 23, at: date, action: "review_requested" }
          : undefined,
        alwaysAsk: [],
        append,
        async report() {
          return { ownerDelivered: false, locallyRecorded: true, errors: [], pending: [] };
        },
      });
      const work = wake.work.find((row) => row.item === target.item);
      expect(work).toMatchObject({
        item: target.item,
        revision: target.revision,
        slot: expect.any(Number),
      });
      if (!work) throw new Error("The wake did not return the packet work");
      const packet =
        kind === "review"
          ? await prepareReviewPackets(work, config, { read })
          : await prepareDeploymentPackets(work, config, read);
      packets.push(packet);
      return packet;
    };
    try {
      await append({ kind: "proxy", type: "start" });
      await expect(prepare(named)).rejects.toThrow(
        fault === "final binding 503"
          ? /HTTP 503/
          : fault === "malformed first page"
            ? /JSON/
            : /deadline|resum/i
      );
      expect(paths).toContain(firstPage);
      if (fault === "malformed first page") expect(paths).not.toContain(secondPage);
      else expect(paths).toContain(secondPage);
      const reportRows = (await Bun.file(join(directory, "reports.jsonl")).text())
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line));
      expect(reportRows).toContainEqual(
        expect.objectContaining({
          type: "report",
          failure: expect.objectContaining({
            item: target.item,
            message: expect.stringContaining(failedPath),
          }),
        })
      );
      expect((await ledger.readDays()).at(-1)).toMatchObject({
        type: "report",
        failure_type: "source_unreadable",
        failure_item: target.item,
      });
      interrupted = false;
      if (kind === "review" && fault === "deadline") {
        await expect(
          prepareReviewPackets({ ...review, revision: "e".repeat(40) }, config, { read })
        ).rejects.toThrow(/pull request moved before/);
      }
      paths.length = 0;
      if (fault === "newer run" || fault === "expired artifact") {
        if (fault === "newer run") {
          table[order] = {
            total_count: 2,
            workflow_runs: [{ ...originalRun, id: 41, run_number: 10 }, originalRun],
          };
        } else {
          const artifactList = `${base}/actions/runs/40/artifacts?name=release-diff&per_page=100`;
          const listing = table[artifactList] as { total_count: number; artifacts: object[] };
          table[artifactList] = {
            ...listing,
            artifacts: listing.artifacts.map((artifact) => ({ ...artifact, expired: true })),
          };
        }
        await expect(prepare(false)).rejects.toThrow(/changed after it was saved/);
        expect(paths).toContain(secondPage);
        return;
      }
      const packet = await prepare(false);
      expect(paths).toContain(failedPath);
      if (kind === "deployment") {
        expect(paths.indexOf(firstPage)).toBeGreaterThan(paths.indexOf(secondPage));
      } else if (fault === "malformed first page") {
        expect(paths).toContain(firstPage);
      } else {
        expect(paths).not.toContain(firstPage);
      }
      expect(paths).toContain(kind === "review" ? reviewPath : `${base}/actions/runs/40`);
      const { facts } = await Bun.file(join(packet, "facts.json")).json();
      expect(facts.cannotRead).toBeUndefined();
      if (kind === "review") {
        expect(facts.evidence).toEqual(
          expect.arrayContaining([
            expect.objectContaining({ text: "First page" }),
            expect.objectContaining({ text: "Second page" }),
          ])
        );
      } else {
        expect(facts.deploymentFacts.order.status).toBe("newest");
      }
    } finally {
      clock.mockRestore();
      if (previousSession === undefined) delete process.env.OMP_SESSION_ID;
      else process.env.OMP_SESSION_ID = previousSession;
      await Promise.all(
        [...packets, directory].map((path) => rm(path, { recursive: true, force: true }))
      );
    }
  });
}

test("linked decisions share the packet deadline and resume at the unread ask", async () => {
  const { config, directory } = await packetConfig();
  const packets: string[] = [];
  const requests: string[] = [];
  const first = "00000000-0000-0000-0000-000000000001";
  const second = "00000000-0000-0000-0000-000000000002";
  const body = `dispatch://EXAMPLE-2/ask/${first} dispatch://EXAMPLE-2/ask/${second}`;
  const read = recordGitHubRead(async (_config, _repo, path) => reviewResponse(path, body));
  let elapsed = 0;
  let cut = true;
  const clock = spyOn(performance, "now").mockImplementation(() => elapsed);
  const previousSession = process.env.OMP_SESSION_ID;
  process.env.OMP_SESSION_ID = first;
  const prepare = async () => {
    const packet = await prepareReviewPackets(review, config, {
      read,
      async dispatch(_config, path) {
        expect(remainingWakeMs()).toBeGreaterThan(0);
        const id = path.split("/").at(-1);
        requests.push(path);
        if (id === second && cut) elapsed = 200_001;
        return { ask: { id, issue_key: "EXAMPLE-2", question: `Question ${id}` } };
      },
    });
    packets.push(packet);
    return packet;
  };
  try {
    await expect(prepare()).rejects.toThrow(/packet read deadline/);
    expect(requests).toEqual([`/api/v1/asks/${first}`, `/api/v1/asks/${second}`]);
    expect(await Bun.file(join(directory, "reports.jsonl")).text()).toContain(
      `/api/v1/asks/${second}`
    );
    cut = false;
    requests.length = 0;
    const packet = await prepare();
    expect(requests).toEqual([`/api/v1/asks/${second}`]);
    expect((await Bun.file(join(packet, "argument.json")).json()).argument).toContain(
      `Question ${first}`
    );
  } finally {
    clock.mockRestore();
    if (previousSession === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = previousSession;
    await Promise.all(
      [...packets, directory].map((path) => rm(path, { recursive: true, force: true }))
    );
  }
});

test("packet preparation inside a wake uses its remaining budget and leaves time for the notice", async () => {
  const { config, directory } = await packetConfig();
  const session = process.env.OMP_SESSION_ID;
  process.env.OMP_SESSION_ID = "00000000-0000-0000-0000-000000000001";
  const timeouts: (number | undefined)[] = [];
  const read = recordGitHubRead(async (_config, _owner, path, _accept, remaining) => {
    expect(path).toBe(reviewPath);
    expect(remaining).toBe(20);
    timeouts.push(remaining);
    return new Promise<Response>(() => {});
  });
  try {
    await withWakeDeadline({ deadlineMs: 35_020, monotonicNow: () => 0 }, async () => {
      await expect(
        withGitHubPacketReads(review, config, read, async ({ live }) => {
          await live(config, repo, reviewPath);
          return "unexpected packet";
        })
      ).rejects.toThrow(`GitHub packet read deadline at ${reviewPath}`);
      expect(remainingWakeMs()).toBe(35_020);
    });
    expect(timeouts).toEqual([20]);
    expect(
      (await openLedger(config.ledger).readDays()).some(
        (row) => row.failure_type === "source_unreadable" && row.failure_item === review.item
      )
    ).toBe(true);
  } finally {
    if (session === undefined) delete process.env.OMP_SESSION_ID;
    else process.env.OMP_SESSION_ID = session;
    await rm(directory, { recursive: true, force: true });
  }
});
