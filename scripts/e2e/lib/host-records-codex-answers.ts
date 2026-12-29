import type { OpenSession } from "./host-records-answers";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { openDispatchGate } from "./host-records-dispatch-gate";

/** Opens Codex sessions whose calls of Dispatch each go by a route of their own. Codex runs no command of a person. */
export function codexSessions(scenarios: CodexScenarios): OpenSession {
  const { model, relay, rig } = scenarios;
  return async ({ dir, asProxy }) => {
    const gate = await openDispatchGate(rig, "local", dir, asProxy);
    const host = scenarios.host(dir);
    host.reachDispatchBy(gate);
    await host.start();
    return {
      relay,
      id: host.id,
      dir,
      gate,
      asked: "question",
      words: (mark) => `HOST-RECORDS-SIDE:${mark}`,
      runs: (mark) =>
        model.requests.filter(
          ({ latest }) =>
            latest.includes(`HOST-RECORDS-SIDE:${mark}`) &&
            !latest.includes(`HOST-RECORDS-SIDE-ANSWER-${mark}`)
        ).length,
      hold: (mark) => model.hold(mark),
      release: (mark) => model.release(mark),
      rows: async () => host.shown("").map(({ text }) => text),
      records: async () => host.records(),
      holdRecord: async (delivery) => {
        const from = host.events().length;
        host.control("append", "hold", JSON.parse(delivery.data).event_id);
        return () => scenarios.boundary(host, "append", from, delivery);
      },
      restart: async (between) => {
        await host.kill();
        host.clearControl();
        await between?.();
        await host.resume();
      },
      writer: async () => host.engine(),
      queuesNotices: true,
      handedOver: ({ data }) =>
        host
          .events()
          .some(
            ({ operation, identity }) =>
              operation === "hand-over" && identity.eventId === JSON.parse(data).event_id
          ),
      ownTurnsMs: 45_000,
      capture: (label) => host.capture(label),
    };
  };
}
