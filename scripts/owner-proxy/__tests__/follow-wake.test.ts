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
    async inspect(pending) {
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
