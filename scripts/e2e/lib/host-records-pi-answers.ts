import type { OpenSession } from "./host-records-answers";
import { openDispatchGate } from "./host-records-dispatch-gate";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { endHost, hostRecords, rowText } from "./host-records-runtime";

/** Opens Oh My Pi sessions whose calls of Dispatch each go by a route of their own. */
export function piSessions(scenarios: PiScenarios): OpenSession {
  const { door, model, relay, rig, selection } = scenarios;
  return async ({ dir, asked, asProxy }) => {
    const gate = await openDispatchGate(rig, selection.placement, dir, asProxy);
    const host = scenarios.pi(dir);
    host.reachDispatchBy(gate);
    await host.start();
    return {
      relay,
      id: host.id,
      dir,
      gate,
      asked,
      words: (mark) => (asked === "question" ? `HOST-RECORDS-SIDE:${mark}` : door.command(mark)),
      runs: (mark) => (asked === "question" ? model.asked(mark) : model.ran(mark)),
      hold: (mark) => model.hold(mark),
      release: (mark) => model.release(mark),
      rows: async () => (await scenarios.rows(host, "")).map(rowText),
      records: async () => hostRecords(await host.stored("records")),
      holdRecord: async ({ data }) => {
        const eventId = JSON.parse(data).event_id;
        const from = await scenarios.eventCount(host);
        await host.control("append", "hold", eventId);
        return () => scenarios.boundary(host, "append", from, eventId);
      },
      restart: (between) => scenarios.restart(host, between),
      writer: async () => (await host.state()).pid,
      queuesNotices: false,
      capture: (label) => host.capture(label),
      leave: selection.placement === "pod" ? (hasFailed) => endHost(host, hasFailed) : undefined,
    };
  };
}
