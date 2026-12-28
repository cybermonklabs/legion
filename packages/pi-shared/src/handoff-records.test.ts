import { expect, test } from "bun:test";
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { until } from "@legion/test-fixtures/wait";
import { HANDOFF_ROUTE_RECHECK_MS, handoffRecords } from "./handoff-records";

const ATTEMPT = { messageId: "message-1", attempt: 1 };

function rig(
  answers: (
    call: number
  ) => Error | { readonly answered: true } | { readonly write_receipt: "written" | "taken" } | undefined
) {
  let now = 1_000_000;
  let client: DispatchClient | undefined;
  const asked: string[] = [];
  const warnings: string[] = [];
  const retries: (() => void)[] = [];
  const waits: number[] = [];
  client = {
    recordMessageDeliveryHandoff: async (id: string, attempt: number, input: unknown) => {
      asked.push(`${id}#${attempt} ${JSON.stringify(input)}`);
      const answer = answers(asked.length);
      if (answer instanceof Error) throw answer;
      return answer ?? { handoff: "recorded" };
    },
  } as unknown as DispatchClient;
  const records = handoffRecords({
    host: "the host",
    dispatch: async () => client,
    warn: (text) => warnings.push(text),
    now: () => now,
    retryAfter: (retry, ms) => {
      waits.push(ms);
      retries.push(retry);
    },
  });
  return {
    records,
    asked,
    warnings,
    retries,
    waits,
    advance: (ms: number) => {
      now += ms;
    },
    unconfigure: () => {
      client = undefined;
    },
  };
}

const unavailable = () => new DispatchServiceError("UNAVAILABLE", 503, "Dispatch is restarting");
const noRoute = () => new DispatchServiceError("NO_ROUTE", 404, "no route for POST");
const notFound = () => new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found");
const owned = () => true;

test("a Send's handoff is recorded as the accepting session, and a record Dispatch cannot take yet holds the Send until it does", async () => {
  const run = rig((call) => (call === 1 ? unavailable() : undefined));
  const send = run.records.record(ATTEMPT, "session-1", owned);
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

test("a session with no Dispatch client holds the Send as any other failed record does", async () => {
  const run = rig(() => undefined);
  run.unconfigure();
  const send = run.records.record(ATTEMPT, "session-1", owned);
  expect(await send.step()).toBe("held");
  expect(run.warnings[0]).toContain("Dispatch is not configured to record a handoff");
});

test("a record Dispatch refuses for good gives the Send up", async () => {
  const run = rig(() => notFound());
  const send = run.records.record(ATTEMPT, "session-1", owned);
  expect(await send.step()).toBe("refused");
  expect(run.warnings[0]).toContain("is given up and never goes to the host");
});

test("a record Dispatch answers for an attempt it already settled stops the Send's handoff", async () => {
  const run = rig(() => ({ answered: true }));
  const send = run.records.record(ATTEMPT, "session-1", owned);
  expect(await send.step()).toBe("settled");
});

test("a record that Dispatch's router answers 404 NO_ROUTE holds the Send for HANDOFF_ROUTE_RECHECK_MS, then the Send goes with none and its record is asked again until Dispatch takes it", async () => {
  let routed = false;
  const run = rig(() => (routed ? undefined : noRoute()));
  const send = run.records.record(ATTEMPT, "session-1", owned);
  expect(await send.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 1);
  expect(await send.step()).toBe("held");
  run.advance(1);
  expect(await send.step()).toBe("unrecorded");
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
});

test("the route's ten minutes run on one clock for the plugin, and start again only once Dispatch takes a record or answers an accept with its handoff pending", async () => {
  const run = rig(() => noRoute());
  const first = run.records.record(ATTEMPT, "session-1", owned);
  expect(await first.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 1);
  const second = run.records.record({ messageId: "message-2", attempt: 1 }, "session-1", owned);
  expect(await second.step()).toBe("held");
  run.advance(1);
  expect(await second.step()).toBe("unrecorded");
  run.records.acceptedPending();
  const third = run.records.record({ messageId: "message-3", attempt: 1 }, "session-1", owned);
  expect(await third.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 1);
  expect(await third.step()).toBe("held");
});

for (const receipt of ["written", "taken"] as const) {
  test(`a ${receipt} receipt received before handoff prevents a second offer`, async () => {
    const run = rig(() => ({ write_receipt: receipt }));
    const send = run.records.record(ATTEMPT, "session-1", owned);
    expect(await send.step()).toBe("settled");
  });
}

test("a wait for a record that Dispatch's router answers 404 NO_ROUTE ends no later than the route's ten minutes", async () => {
  const run = rig(() => noRoute());
  const send = run.records.record(ATTEMPT, "session-1", owned);
  expect(await send.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS - 400);
  for (let pause = 0; pause < 6; pause++) {
    const paused = send.pause();
    run.retries.shift()?.();
    await paused;
  }
  expect(run.waits).toEqual([400, 400, 400, 400, 400, 400]);
  run.advance(400);
  expect(await send.step()).toBe("unrecorded");
});

test("once the route's ten minutes have passed, every wait for a record, the late asks' included, backs off and is never zero", async () => {
  const run = rig((call) => (call === 1 ? noRoute() : call === 2 ? unavailable() : noRoute()));
  const first = run.records.record(ATTEMPT, "session-1", owned);
  expect(await first.step()).toBe("held");
  run.advance(HANDOFF_ROUTE_RECHECK_MS);
  const second = run.records.record({ messageId: "message-2", attempt: 1 }, "session-1", owned);
  expect(await second.step()).toBe("held");
  const paused = second.pause();
  run.retries.shift()?.();
  await paused;
  expect(await second.step()).toBe("unrecorded");
  for (let late = 0; late < 3; late++) {
    await until("a late ask's pause", () => run.retries.length === 1);
    run.retries.shift()?.();
  }
  await until("the fourth late pause", () => run.retries.length === 1);
  expect(run.waits).toEqual([1000, 2000, 4000, 8000, 16000]);
});
