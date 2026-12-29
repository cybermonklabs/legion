import { expect, test } from "bun:test";
import { createGitHubFollow } from "../../../skills/owner-proxy/scripts/kinds/follow/github.ts";
import type { FollowDecision } from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import { prepareFollowWork } from "../../../skills/owner-proxy/scripts/kinds/follow/wake.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const at = "2026-03-02T20:00:00.000Z";
const decision = (project: string, id: string): FollowDecision => ({
  kind: "questions",
  project,
  item: `dispatch://${project}-4/ask/${id}`,
  revision: null,
  at,
  outcome: "answered",
  receipt: `dispatch://${project}-4/ask/${id}#answer`,
});

test("only the overdue item with no source progress enters the follow-through work list", async () => {
  const answered = [
    decision("EXAMPLE", "progressed"),
    decision("EXAMPLE", "stalled"),
    decision("OFF", "hidden"),
  ];
  const now = new Date("2026-03-03T00:15:00.000Z");
  let id = answered.length;
  const state = new WakeState({
    now,
    records: answered.map((value, index) => ({
      ...value,
      decision: value,
      type: "decision_observed",
      id: `decision-${index}`,
    })),
    sources: [
      {
        kind: "questions",
        mode: (project) => (project === "OFF" ? "off" : "shadow"),
        waiting: async () => ({ ok: true, count: 0, items: [] }),
        full: async () => ({ ok: true, count: 0, items: [] }),
      },
    ],
    append: async (fields) => ({ ...fields, id: `state-${++id}`, at: now.toISOString() }),
    report: async () => {
      throw new Error("Unexpected unreadable source");
    },
    alwaysAsk: [],
  });
  const config = { due: { answer: 4 * 3600000 } } as ProxyConfig;
  const probes: string[] = [];
  const eligible = await prepareFollowWork(state, config, {
    async inspect(pending, _mark, _config, progressOnly?: boolean) {
      if (!progressOnly) throw new Error("The writer identity check is unavailable");
      probes.push(pending.decision.item);
      if (pending.decision.item.endsWith("/progressed")) {
        return {
          progress: { at: "2026-03-02T22:05:00.000Z", ref: "dispatch://EXAMPLE-4/comment/known" },
        };
      }
      return {};
    },
    async discoverGitHub() {
      throw new Error("Unexpected GitHub read");
    },
    async probeDeployment() {
      throw new Error("Unexpected deployment read");
    },
  });
  expect(probes).toEqual([answered[0]?.item, answered[1]?.item]);
  expect(
    state.records.filter((entry) => eligible.has(entry.id)).map((entry) => entry.item)
  ).toEqual([answered[1]?.item]);
  expect(state.records.find((entry) => entry.type === "followed")).toMatchObject({
    item: answered[0]?.item,
    evidence: "dispatch://EXAMPLE-4/comment/known",
    duration_ms: 7500000,
  });
});

test.each(["approved", "rejected"] as const)(
  "a deployment %s during a long observation gap gets the full configured time after read-back",
  async (outcome) => {
    const item = "https://github.com/example/service/actions/runs/42#environment-8";
    const revision = {
      run_id: 42,
      run_attempt: 2,
      environment_id: 8,
      environment: "production",
      head: "a".repeat(40),
    };
    const found = {
      kind: "deployments",
      item,
      project: "EXAMPLE",
      revision,
      type: "found",
      id: "found",
      at,
    };
    const lower = "2026-03-02T20:42:00.000Z";
    const upper = "2026-03-03T06:47:00.000Z";
    const config = { due: { deployment: 7200000 } } as ProxyConfig;
    let id = 0;
    const wake = (records: ConstructorParameters<typeof WakeState>[0]["records"], clock: string) =>
      new WakeState({
        records,
        now: new Date(clock),
        sources: [
          {
            kind: "deployments",
            mode: () => "shadow",
            waiting: async () => ({ ok: true, count: 0, items: [] }),
            full: async () => ({ ok: true, count: 0, items: [] }),
          },
        ],
        append: async (fields) => ({ ...fields, id: `new-${++id}`, at: clock }),
        report: async () => {
          throw new Error("Unexpected source failure");
        },
        alwaysAsk: [],
      });
    const dependencies = {
      async inspect() {
        throw new Error("The future deadline must not inspect progress");
      },
      async discoverGitHub() {
        throw new Error("Unexpected review discovery");
      },
    };
    const first = wake([found], lower);
    await prepareFollowWork(first, config, {
      ...dependencies,
      probeDeployment: async () => ({
        state: "pending",
        observation: { at: lower, receipt: "/runs/42/pending_deployments", reviews: ["prior"] },
      }),
    });
    expect(first.records.some((entry) => entry.type === "next_due")).toBe(false);

    const second = wake(first.records, upper);
    await prepareFollowWork(second, config, {
      ...dependencies,
      async probeDeployment(entry, _config, previous) {
        expect(entry.revision).toEqual(revision);
        expect(previous).toEqual({
          at: lower,
          receipt: "/runs/42/pending_deployments",
          reviews: ["prior"],
        });
        return {
          state: "decided",
          decision: {
            kind: "deployments",
            item,
            project: "EXAMPLE",
            revision,
            outcome,
            at: lower,
            receipt: `${item}&review=2`,
            interval: {
              lower,
              upper,
              pending_receipt: "/runs/42/pending_deployments",
              reviewed_receipt: "/runs/42/approvals",
            },
          },
          audit: { scope: "example", status: 404 },
        };
      },
    });
    expect(second.records.find((entry) => entry.type === "next_due")?.due).toBe(
      "2026-03-03T08:47:00.000Z"
    );
    expect(second.records.find((entry) => entry.type === "next_due")?.decision_window_ms).toBe(
      36_300_000
    );
    expect(second.records.find((entry) => entry.type === "decision_observed")?.audit).toEqual({
      scope: "example",
      status: 404,
    });
  }
);

test("wakes record distinct reviews at the same head once per review ID", async () => {
  const item = "https://github.com/example/service/pull/23";
  const head = "a".repeat(40);
  const project = "EXAMPLE";
  const kind = "code_owner_reviews";
  const found = {
    type: "found",
    id: "found",
    at,
    arrived: at,
    item,
    revision: head,
    project,
    kind,
  };
  const config = {
    owner: { github: "reviewer", email: "reviewer@example.test" },
    github: { orgs: ["example"], teams: [], deploy_repositories: [] },
    kinds: { approvals: "off", questions: "off", [kind]: "shadow", deployments: "off" },
    projects: {},
    due: {
      approval: 14_400_000,
      answer: 14_400_000,
      code_owner_review: 21_600_000,
      deployment: 7_200_000,
    },
  } as Partial<ProxyConfig> as ProxyConfig;
  const reviews = [
    {
      id: 301,
      state: "APPROVED",
      commit_id: head,
      user: { login: "reviewer" },
      submitted_at: "2026-03-02T20:01:00.000Z",
      body: "Approved by the owner's proxy.",
    },
  ];
  const adapter = createGitHubFollow(
    async (_config, repo, route) => {
      expect([repo, route]).toEqual([
        "example/service",
        "/repos/example/service/pulls/23/reviews?per_page=100",
      ]);
      return Response.json(reviews);
    },
    undefined,
    undefined,
    async () => new Map([["example/service", project]])
  );
  let id = 0;
  const wake = async (records: WakeState["records"], now: Date) => {
    const state = new WakeState({
      records,
      now,
      sources: [
        {
          kind,
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 0, items: [] }),
          full: async () => ({ ok: true, count: 0, items: [] }),
        },
      ],
      append: async (fields) => ({ ...fields, id: `entry-${++id}`, at: now.toISOString() }),
      report: async () => {
        throw new Error("Unexpected source failure");
      },
      alwaysAsk: [],
    });
    await prepareFollowWork(state, config, {
      discoverGitHub: adapter.discoverGitHubReviews,
      inspect: async () => ({}),
      probeDeployment: async () => {
        throw new Error("Unexpected deployment read");
      },
    });
    return state.records;
  };
  const receiptSuffixes = (records: WakeState["records"]) =>
    records.flatMap((entry) =>
      entry.type === "decision_observed"
        ? [(entry.decision as FollowDecision).receipt.split("#")[1]]
        : []
    );
  const first = await wake([found], new Date("2026-03-02T20:02:00.000Z"));
  expect(receiptSuffixes(first)).toEqual(["pullrequestreview-301"]);
  reviews.push({
    id: 305,
    state: "CHANGES_REQUESTED",
    commit_id: head,
    user: { login: "reviewer" },
    submitted_at: "2026-03-02T20:03:00.000Z",
    body: "Please update the patch.",
  });
  const second = await wake(first, new Date("2026-03-02T20:04:00.000Z"));
  expect(receiptSuffixes(second)).toEqual(["pullrequestreview-301", "pullrequestreview-305"]);
  const replayed = await wake(second, new Date("2026-03-02T20:05:00.000Z"));
  expect(receiptSuffixes(replayed)).toEqual(["pullrequestreview-301", "pullrequestreview-305"]);
  expect(replayed.filter((entry) => entry.type === "next_due")).toHaveLength(2);
});
