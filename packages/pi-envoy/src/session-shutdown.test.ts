import { expect, test } from "bun:test";
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  deregisterAndDrain,
  HOST_SHUTDOWN_HANDLER_MS,
  SHUTDOWN_DEADLINE_MS,
  SHUTDOWN_DELETE_MS,
  SHUTDOWN_RELEASE_MS,
  type ShutdownWarn,
} from "./session-shutdown";

function shutdownRace(deregistration: Promise<void>, draining: Promise<void> = Promise.resolve()) {
  const warned: {
    readonly message: string;
    readonly sessionID: string;
    readonly detail: string;
  }[] = [];
  const warn: ShutdownWarn = (message, context) => warned.push({ message, ...context });
  const deadline = Promise.withResolvers<void>();
  const ran = deregisterAndDrain({
    sessionID: "ses_shutdown",
    deregistration,
    draining,
    deadline: deadline.promise,
    warn,
  });
  return { warned, deadline, ran };
}

// If this test fails because it is brittle, delete it.
test("the shutdown deadline falls inside the host's limit, and holds the release, the settle and the DELETE's own budget", () => {
  expect(SHUTDOWN_DEADLINE_MS).toBeLessThan(HOST_SHUTDOWN_HANDLER_MS);
  expect(SHUTDOWN_DEADLINE_MS).toBeGreaterThanOrEqual(
    SHUTDOWN_RELEASE_MS + SHUTDOWN_SETTLE_MS + SHUTDOWN_DELETE_MS
  );
});

test("a DELETE still pending at the deadline is given up and logged at warn with the session id", async () => {
  const deletion = Promise.withResolvers<void>();
  const race = shutdownRace(deletion.promise);
  race.deadline.resolve();
  await race.ran;
  expect(race.warned).toEqual([
    {
      message: "envoy: this session's deregistration was given up at the shutdown deadline",
      sessionID: "ses_shutdown",
      detail: `the DELETE was still pending ${SHUTDOWN_DEADLINE_MS} ms into the shutdown, so the session reads live until the listener's live window passes`,
    },
  ]);
  deletion.reject(new Error("aborted at its own deadline"));
  await turn();
  expect(race.warned).toHaveLength(1);
});

test("a DELETE that fails is logged at warn with the session id and its error", async () => {
  const race = shutdownRace(Promise.reject(new Error("listener cleanup failed")));
  await race.ran;
  expect(race.warned).toEqual([
    {
      message: "envoy: this session could not be deregistered at shutdown",
      sessionID: "ses_shutdown",
      detail: "listener cleanup failed",
    },
  ]);
});

test("a DELETE that lands logs nothing, and the race waits for the drain beside it", async () => {
  const drain = Promise.withResolvers<void>();
  const race = shutdownRace(Promise.resolve(), drain.promise);
  let ended = false;
  void race.ran.then(() => {
    ended = true;
  });
  await turn();
  expect(ended).toBe(false);
  drain.resolve();
  await race.ran;
  expect(race.warned).toEqual([]);
});
