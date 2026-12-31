import { expect, test } from "bun:test";
import { DEFAULT_HEARTBEAT_MS } from "@legion/envoy-client/envoy-settings";
import {
  mockScheduledFileSystem,
  mockScheduledTimers,
} from "@legion/envoy-client/test/harness-scheduler";
import { createListenerModel } from "@legion/envoy-client/test/listener-model";
import type { EnvoyModule } from "../test/envoy-module";
import { useExtensionHarness } from "../test/extension-harness";
import {
  act,
  dispatchRemoval,
  opened,
  savedIn,
  takeDueTimers,
  takeFrame,
  useSimProcesses,
} from "../test/process-scope";

mockScheduledFileSystem();
mockScheduledTimers();
const entry: EnvoyModule = await import("./envoy.ts?reviewer-late-older");
useExtensionHarness();

for (const removalComes of [true, false]) {
  test(`older request: a follow asked for ${removalComes ? "after a person's removal" : "with no removal (control)"}, behind a follow that is still open, stays`, async () => {
    const sessionID = `ses_rev_older_${removalComes}`;
    const topic = "notifications.dispatch.issue.INFRA-77";
    const listener = createListenerModel();
    const processes = useSimProcesses(listener, entry, { seed: 91 });
    const { scheduler } = processes;
    const entries: unknown[] = [];
    const host = await opened(processes, processes.start("p1", { offset: 1_000 }), {
      sessionID,
      entries,
    });
    const follow = () => host.tool("envoy_subscribe", { topics: [topic] });
    const held = listener.holdNext(
      ({ op, topics }) => op === "subscribe" && topics.includes(topic),
      "before-apply"
    );
    try {
      const { pending: first } = await act(scheduler, host, "follow", follow);
      await held.reached;
      await scheduler.advance(500);
      if (removalComes) {
        await scheduler.inject("p1:removal", () =>
          dispatchRemoval(host, "rev-late", 9, host.process.now(), [topic])
        );
        await takeFrame(scheduler, host);
      }
      const dropped = !(savedIn(entries).state?.topics.includes(topic) ?? false);
      await scheduler.advance(3_000);
      const olderRequest = host.process.now() - 2_900;
      const { pending: second } = await act(scheduler, host, "follow-again", follow);
      if (removalComes) {
        await scheduler.inject("p1:older-removal", () =>
          dispatchRemoval(host, "rev-late-older", 10, olderRequest, [topic])
        );
        await takeFrame(scheduler, host);
      }
      held.release();
      const [, late] = await scheduler.settled("p1's calls", Promise.all([first, second]));
      await scheduler.advance(DEFAULT_HEARTBEAT_MS);
      await takeDueTimers(scheduler, "p1");
      const followed = await scheduler.settled("p1's followed topics", host.followed());
      console.log(
        JSON.stringify(
          {
            removalComes,
            dropped,
            late: late.details,
            saved: savedIn(entries).state,
            log: listener
              .log()
              .map(
                ({ op, topics, status }) =>
                  `${op} ${topics.length} ${topics.includes(topic)} ${status}`
              ),
          },
          null,
          1
        )
      );
      expect({
        followed: followed.includes(topic),
        row: listener.row(sessionID)?.topics.includes(topic) ?? false,
        saved: savedIn(entries).state?.topics.includes(topic) ?? false,
      }).toEqual({ followed: true, row: true, saved: true });
    } finally {
      await scheduler.settled("p1's shutdown", host.shutdown());
    }
  });
}
