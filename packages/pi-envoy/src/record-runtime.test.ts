import { afterEach, expect, jest, test } from "bun:test";
import { recordsOutage } from "@legion/envoy-client/host/records-outage";
import type { SessionContext } from "@legion/pi-shared/pi-types";
import { turn } from "@legion/test-fixtures/fake-clock";
import { ConfirmedJournal } from "../test/confirmed-host";
import { createEntryRuntime } from "./record-runtime";

const UNAVAILABLE = expect.stringContaining("Envoy inbound unavailable");
const RESTORED = expect.stringContaining("Envoy inbound restored");

afterEach(() => {
  jest.useRealTimers();
});

const seconds = async (count: number): Promise<void> => {
  for (let passed = 0; passed < count; passed += 1) {
    jest.advanceTimersByTime(1_000);
    await turn();
  }
};

test("a save that waited behind an outage and is refused as it ends is told only after a minute of its own", async () => {
  jest.useFakeTimers();
  const journal = new ConfirmedJournal();
  const told: string[] = [];
  let answers = 1;
  const manager = {
    ensureOnDisk: async () => undefined,
    async flushSyncThenConfirm() {
      if (answers === 0) throw new Error("EIO: the session store does not answer");
      answers -= 1;
    },
    getEntries: () => [...journal.rows],
    getLeafId: () => journal.rows.at(-1)?.id ?? null,
    getSessionId: () => journal.sessionId,
  } as unknown as SessionContext["sessionManager"];
  const runtime = createEntryRuntime({
    host: {
      appendEntry: (customType, data) => void journal.append("custom", { customType, data }),
    },
    manager,
    log: () => undefined,
    outage: recordsOutage({ show: (text) => told.push(text), stopping: () => false }),
    lastAskAt: () => undefined,
  });
  await runtime.begin();

  runtime.waits(Promise.withResolvers<void>().promise);
  const saves = [1, 2].map((sequence) =>
    runtime.save("relay-position", { consumer: "consumer", sequence })
  );
  await turn();
  await seconds(61);
  expect(told).toEqual([UNAVAILABLE]);

  answers = 1;
  await seconds(1);
  expect(told).toEqual([UNAVAILABLE, RESTORED]);
  await seconds(60);
  expect(told).toEqual([UNAVAILABLE, RESTORED]);
  await seconds(1);
  expect(told).toEqual([UNAVAILABLE, RESTORED, UNAVAILABLE]);

  answers = 1;
  await seconds(1);
  await Promise.all(saves);
  expect(told).toEqual([UNAVAILABLE, RESTORED, UNAVAILABLE, RESTORED]);
  runtime.close();
});
