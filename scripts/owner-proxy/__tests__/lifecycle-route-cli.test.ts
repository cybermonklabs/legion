import { expect, test } from "bun:test";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test("the CLI publishes the route before intake and authorizes start only after a successful point", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, comments } = fixture;
  expect(run("start", { intakeStatus: 1 })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Datadog call exited 1") },
  });
  expect(trace()).toEqual(["marker:route:ALERTS-91", "heartbeat:1"]);
  expect(markers()).toEqual([
    expect.stringMatching(/^owner-proxy example-owner route [\w-]+ ALERTS-91$/),
  ]);
  expect(comments()).toContain("heartbeat_failed");
});

test("the CLI retries a rejected route write without sending an unrouteable point", () => {
  using fixture = createHeartbeatFixture();
  const { run, trace, points } = fixture;
  expect(run("start", { markerFail: "route" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(points()).toHaveLength(0);
  fixture.advancePostWindow();
  expect(run("wake").exit).toBe(0);
  expect(trace()).toEqual([
    "marker-failed:route",
    "marker:route:ALERTS-91",
    "heartbeat:0",
    "marker:start:ALERTS-91",
    expect.stringMatching(/^publish:start:/),
  ]);
});

test.each([
  { action: "route" as const, firstTurn: ["marker:route:ALERTS-91"] },
  {
    action: "start" as const,
    firstTurn: ["marker:route:ALERTS-91", "heartbeat:0", "marker:start:ALERTS-91"],
  },
])("the CLI waits for the proven $action marker to become visible", ({ action, firstTurn }) => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace } = fixture;
  expect(run("start", { hideMarker: action })).toMatchObject({
    exit: 1,
    output: {
      error: expect.stringContaining(`Dispatch did not show the proven ${action} marker`),
    },
  });
  expect(trace()).toEqual([...firstTurn]);
  const beforeRetry = trace().length;
  expect(run("wake").exit).toBe(0);
  const retry = trace().slice(beforeRetry);
  expect(retry.filter((step) => step.startsWith("heartbeat:"))).toEqual(["heartbeat:0"]);
  const start = markers().filter((marker) => marker.includes(" start "));
  expect(start).toHaveLength(1);
  expect(retry.at(-1)).toBe(`publish:start:${start[0]?.split(" ")[3]}`);
  expect(markers().filter((marker) => marker.includes(" route "))).toHaveLength(1);
});
