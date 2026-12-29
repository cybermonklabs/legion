import { expect, test } from "bun:test";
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
