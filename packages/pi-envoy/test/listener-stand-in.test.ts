// The NATS stand-in's own contract with the rows that use it (`./listener-stand-in`): a call that
// a session makes after its row has ended takes nothing the running row armed.
import { expect, jest, test } from "bun:test";
import {
  advanceRowGeneration,
  natsStandInConnect,
  natsState,
  pushNatsStatus,
  resetNatsStandIn,
  rowGeneration,
  runInRow,
} from "./listener-stand-in";

const servers = ["nats://stand-in"];

/** Runs `call` as the work of a row that has ended, as a session that row booted does
 *  (`runInRow`), and answers "ok", or the message of the error it threw. */
async function lateCall(endedRow: number, call: () => unknown): Promise<string> {
  return runInRow(endedRow, async () => {
    try {
      await call();
      return "ok";
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
  });
}

test("an ended row's late subscribe leaves the failure the next row armed to that row's own subscribe", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  try {
    const endedRow = rowGeneration;
    const ended = await natsStandInConnect({ name: "ended-row", servers });

    // The next row starts, and arms one failure for its own subscribe.
    advanceRowGeneration();
    natsState.failSubscribes = 1;

    expect(await lateCall(endedRow, () => ended.subscribe("ended.late"))).toBe("ok");
    const current = await natsStandInConnect({ name: "current-row", servers });
    expect(() => current.subscribe("current.own")).toThrow("SUBSCRIBE_FAILED");
    expect(natsState.failSubscribes).toBe(0);
    expect(natsState.timeline).toEqual(["subscribe current.own"]);
  } finally {
    resetNatsStandIn();
    advanceRowGeneration();
  }
});

test("an ended row's late connect leaves the refusal the next row armed to that row's own connect", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  try {
    const endedRow = rowGeneration;

    // The next row starts, and arms one refusal for its own connect.
    advanceRowGeneration();
    natsState.failConnects = 1;

    expect(await lateCall(endedRow, () => natsStandInConnect({ name: "ended-row", servers }))).toBe(
      "ok"
    );
    await expect(natsStandInConnect({ name: "current-row", servers })).rejects.toThrow();
    expect(natsState.failConnects).toBe(0);
    expect(natsState.connectedNames).toEqual([]);
  } finally {
    resetNatsStandIn();
    advanceRowGeneration();
  }
});

test("an ended row's late flush leaves the failure the next row armed to that row's own flush", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  try {
    const endedRow = rowGeneration;
    const ended = await natsStandInConnect({ name: "ended-row", servers });

    // The next row starts, subscribes, and arms one failure for its own flush of that subject.
    advanceRowGeneration();
    const current = await natsStandInConnect({ name: "current-row", servers });
    current.subscribe("current.own");
    natsState.failFlushOnSubject = "current.own";

    expect(await lateCall(endedRow, () => ended.flush())).toBe("ok");
    await expect(current.flush()).rejects.toThrow("FLUSH_FAILED current.own");
    expect(natsState.failFlushOnSubject).toBeUndefined();
    expect(natsState.flushes).toEqual([["current.own"]]);
  } finally {
    resetNatsStandIn();
    advanceRowGeneration();
  }
});

test("a flush parked before its row ended leaves the failure the next row armed to that row's own flush", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  const parked = Promise.withResolvers<void>();
  try {
    const endedRow = rowGeneration;
    const ended = await natsStandInConnect({ name: "ended-row", servers });

    // The flush starts while its row is the current one, and parks inside the stand-in.
    natsState.heldFlush = parked.promise;
    const parkedFlush = runInRow(endedRow, () => ended.flush());

    // The next row starts, subscribes, and arms one failure for its own flush of that subject.
    advanceRowGeneration();
    natsState.heldFlush = undefined;
    const current = await natsStandInConnect({ name: "current-row", servers });
    current.subscribe("current.own");
    natsState.failFlushOnSubject = "current.own";

    // The parked flush comes back after the row that started it has ended.
    parked.resolve();
    await expect(parkedFlush).resolves.toBeUndefined();
    await expect(current.flush()).rejects.toThrow("FLUSH_FAILED current.own");
    expect(natsState.failFlushOnSubject).toBeUndefined();
  } finally {
    parked.resolve();
    resetNatsStandIn();
    advanceRowGeneration();
  }
});

test("an ended row's connection publishes nothing into the next row, with or without that row's scope", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  try {
    // Dialled with no row scope around it, as a session that `extensions/envoy.test.ts` boots.
    const ended = await natsStandInConnect({ name: "ended-row", servers });

    advanceRowGeneration();
    const current = rowGeneration;
    const heard: string[] = [];
    natsState.onPublish = (subject) => heard.push(subject);

    ended.publish("ended.unscoped");
    runInRow(current, () => ended.publish("ended.in-the-current-row"));
    const own = await natsStandInConnect({ name: "current-row", servers });
    own.publish("current.unexpected");

    // The current row's own publish stays in view, expected or not.
    expect(heard).toEqual(["current.unexpected"]);
    expect(natsState.published.map(({ subject }) => subject)).toEqual(["current.unexpected"]);
  } finally {
    resetNatsStandIn();
    advanceRowGeneration();
  }
});

test("a reconnect of an ended row tells the next row's status readers nothing", async () => {
  advanceRowGeneration();
  resetNatsStandIn();
  // The reconnect's status push waits on a timer, which Bun's fake clock holds until the row moves
  // it, once the next row is the current one.
  jest.useFakeTimers();
  try {
    const ended = await natsStandInConnect({ name: "ended-row", servers });
    // The reconnect runs while its row is the current one.
    await ended.reconnect();

    advanceRowGeneration();
    const own = await natsStandInConnect({ name: "current-row", servers });
    const statuses = own.status()[Symbol.asyncIterator]();
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
    // A timer set now runs after the reconnect's, which was set first with the same delay.
    await new Promise((settled) => setTimeout(settled, 0));
    // The ended row's reconnect pushes `reconnect`; this row's own push is the other status kind.
    pushNatsStatus("disconnect");
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
    // A timer set now runs after the reconnect's, which was set first with the same delay.
    await new Promise((settled) => setTimeout(settled, 0));
    pushNatsStatus("current-row-status");
=======
    jest.advanceTimersByTime(1);
    pushNatsStatus("current-row-status");
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

    expect((await statuses.next()).value).toEqual({ type: "disconnect", server: "stand-in" });
  } finally {
    jest.useRealTimers();
    resetNatsStandIn();
    advanceRowGeneration();
  }
});
