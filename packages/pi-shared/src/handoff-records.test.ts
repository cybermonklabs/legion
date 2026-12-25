import { expect, test } from "bun:test";
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { until } from "@legion/test-fixtures/wait";
import { HANDOFF_ROUTE_RECHECK_MS, handoffRecords } from "./handoff-records";

const ATTEMPT = { messageId: "message-1", attempt: 1 };

function rig(answers: (call: number) => Error | undefined) {
  let now = 1_000_000;
  const asked: string[] = [];
  const cleared: string[] = [];
  const warnings: string[] = [];
  const retries: (() => void)[] = [];
  const client = {
    recordMessageDeliveryHandoff: async (id: string, attempt: number, input: unknown) => {
      asked.push(`${id}#${attempt} ${JSON.stringify(input)}`);
      const refusal = answers(asked.length);
      if (refusal !== undefined) throw refusal;
      return {};
    },
    clearMessageDeliveryHandoff: async (id: string, attempt: number) => {
      cleared.push(`${id}#${attempt}`);
      const refusal = answers(asked.length + cleared.length);
      if (refusal !== undefined) throw refusal;
      return {};
    },
  } as unknown as DispatchClient;
  const records = handoffRecords({
    host: "the host",
    dispatch: async () => client,
    warn: (text) => warnings.push(text),
    now: () => now,
    retryAfter: (retry) => retries.push(retry),
  });
  return {
    records,
    asked,
    cleared,
    warnings,
    retries,
    advance: (ms: number) => {
      now += ms;
    },
  };
}

const unavailable = () => new DispatchServiceError("UNAVAILABLE", 503, "Dispatch is restarting");
const noRoute = () => new DispatchServiceError("NO_ROUTE", 404, "no route for POST");
const notFound = () => new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found");

test("a Send's handoff is recorded as the accepting session, and a record Dispatch cannot take yet holds the Send until it does", async () => {
  const run = rig((call) => (call === 1 ? unavailable() : undefined));
  const send = run.records.record(ATTEMPT, "session-1", { owed: () => true, owned: () => true });
  expect(await send.step()).toBe("held");
  const paused = send.pause();
  expect(run.retries).toHaveLength(1);
  run.retries[0]?.();
  await paused;
  expect(await send.step()).toBe("recorded");
  expect(run.asked).toEqual([
    'message-1#1 {"actor":{"kind":"session","id":"session-1"}}',
    'message-1#1 {"actor":{"kind":"session","id":"session-1"}}',
  ]);
  expect(run.warnings).toHaveLength(2);
  expect(run.warnings[0]).toContain("waits for its handoff record");
  expect(run.warnings[1]).toContain("which waited for it: it goes to the host in its order");
});

test("a record Dispatch refuses for good gives the Send up", async () => {
  const run = rig(() => notFound());
  const send = run.records.record(ATTEMPT, "session-1", { owed: () => true, owned: () => true });
  expect(await send.step()).toBe("refused");
  expect(run.warnings[0]).toContain("is given up and never goes to the host");
});

test("an owed record that Dispatch's router answers 404 NO_ROUTE holds the Send for HANDOFF_ROUTE_RECHECK_MS, then the Send goes with none and its record is asked again until Dispatch takes it", async () => {
  let routed = false;
  const run = rig(() => (routed ? undefined : noRoute()));
  const send = run.records.record(ATTEMPT, "session-1", { owed: () => true, owned: () => true });
  expect(await send.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 1);
  expect(await send.step()).toBe("held");
  expect(run.records.served()).toBe(true);
  run.advance(1);
  expect(await send.step()).toBe("unrecorded");
  expect(run.records.served()).toBe(false);
  expect(run.asked).toHaveLength(3);
  await until("the late ask's first pause", () => run.retries.length === 1);
  run.retries.shift()?.();
  await until("the late ask's second pause", () => run.retries.length === 1);
  expect(run.asked).toHaveLength(4);
  routed = true;
  run.retries.shift()?.();
  await until("the record taken late", () =>
    run.warnings.some((line) => line.includes("late, after it went to the host"))
  );
  expect(run.asked).toHaveLength(5);
  expect(run.records.served()).toBe(true);
});

test("a Send whose record is not owed goes with none at the route's first 404 NO_ROUTE, and for HANDOFF_ROUTE_RECHECK_MS no record is asked and no accept asks Dispatch to hold a handoff pending", async () => {
  const run = rig(() => noRoute());
  const first = run.records.record(ATTEMPT, "session-1", { owed: () => false, owned: () => true });
  expect(await first.step()).toBe("unrecorded");
  expect(run.records.served()).toBe(false);
  const second = run.records.record({ messageId: "message-2", attempt: 1 }, "session-1", {
    owed: () => false,
    owned: () => true,
  });
  expect(await second.step()).toBe("unrecorded");
  expect(run.asked).toHaveLength(1);
  run.advance(HANDOFF_ROUTE_RECHECK_MS);
  expect(run.records.served()).toBe(true);
});

test("an accept that answered its handoff pending starts the route's ten minutes again", async () => {
  const run = rig(() => noRoute());
  const send = run.records.record(ATTEMPT, "session-1", { owed: () => true, owned: () => true });
  expect(await send.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 1);
  run.records.acceptedPending();
  run.advance(1);
  expect(await send.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS);
  expect(await send.step()).toBe("unrecorded");
});

test("a clear Dispatch cannot take is said, and one its router has no route for is not", async () => {
  const quiet = rig(() => noRoute());
  await quiet.records.clear(ATTEMPT, "session-1");
  expect(quiet.cleared).toEqual(["message-1#1"]);
  expect(quiet.warnings).toEqual([]);
  const failed = rig(() => unavailable());
  await failed.records.clear(ATTEMPT, "session-1");
  expect(failed.warnings).toHaveLength(1);
  expect(failed.warnings[0]).toContain("could not clear the handoff record of attempt 1");
});
