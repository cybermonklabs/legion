import { expect, test } from "bun:test";
import { dirname, join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test("the CLI publishes the route before intake and authorizes start only after a successful point", async () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, comments } = fixture;
  expect(await run("start", { intakeStatus: 1 })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Datadog call exited 1") },
  });
  expect(trace()).toEqual(["marker:route:ALERTS-91", "heartbeat:1"]);
  expect(markers()).toEqual([
    expect.stringMatching(/^owner-proxy example-owner route [\w-]+ ALERTS-91$/),
  ]);
  expect(comments()).toContain("heartbeat_failed");
});

test("moving the report destination from an issue to a file proves a session-only alert route", async () => {
  using fixture = createHeartbeatFixture();
  const { run, config, configPath, saveConfig, markers, trace, comments } = fixture;
  expect((await run("start")).exit).toBe(0);
  expect(markers()[0]).toMatch(/^owner-proxy example-owner route [\w-]+ ALERTS-91$/);

  config.report_to = `file:${join(dirname(configPath), "failure-report.md")}`;
  saveConfig();
  const previous = trace().length;
  expect((await run("wake")).exit).toBe(0);
  expect(markers().at(-1)).toMatch(/^owner-proxy example-owner route [\w-]+ -$/);
  expect(trace().slice(previous, previous + 2)).toEqual(["marker:route:-", "heartbeat:0"]);
  expect(comments()).toBe("");
});

test("a hidden in-flight route uses the same marker and key after process restart", async () => {
  using fixture = createHeartbeatFixture();
  const hidden = { hideMarker: "route", routeInFlight: true } as const;
  expect((await fixture.run("start", hidden)).exit).toBe(1);
  fixture.restartWorker();
  expect((await fixture.run("wake", hidden)).exit).toBe(0);
  const attempts = fixture.markerAttempts().filter(({ body }) => body.includes(" route "));
  expect(attempts).toHaveLength(2);
  expect(attempts[0]?.key).toMatch(/^owner-proxy:[a-f0-9]{64}$/);
  expect(attempts[1]).toEqual(attempts[0]);
  expect(fixture.markers().filter((marker) => marker.includes(" route "))).toHaveLength(1);
  expect((await fixture.run("wake")).exit).toBe(0);
  expect(fixture.markerAttempts().filter(({ body }) => body.includes(" route "))).toEqual(attempts);
});

test("a file destination replaces an expired route without replaying the old marker", async () => {
  await Promise.all(
    [true, false].map(async (alreadyWritten) => {
      using fixture = createHeartbeatFixture();
      const identity = { kind: "proxy", session: fixture.session, actor: fixture.session };
      const start = "10000000-0000-4000-8000-000000000004";
      const old = fixture.expiredMarkerCheckpoint(
        "route",
        "10000000-0000-4000-8000-000000000005",
        "ALERTS-93"
      );
      await openLedger(fixture.config.ledger).appendBatch([
        newEntry({ ...identity, type: "start", state: "running", downtime_nonce: start }),
        newEntry({ ...identity, type: "report", downtime_published: start }),
        old.entry,
      ]);
      fixture.seedMarker(`owner-proxy example-owner start ${start} ALERTS-91`);
      fixture.seedMarker(
        "owner-proxy example-owner route 10000000-0000-4000-8000-000000000006 ALERTS-91"
      );
      if (alreadyWritten) fixture.seedMarker(old.body);
      fixture.config.report_to = `file:${join(dirname(fixture.configPath), "new-report.md")}`;
      fixture.saveConfig();

      expect((await fixture.run("wake")).exit).toBe(0);
      expect(fixture.markers().at(-1)).toMatch(/^owner-proxy example-owner route [\w-]+ -$/);
      const routes = fixture.markerAttempts().filter(({ body }) => body.includes(" route "));
      expect(routes).toHaveLength(1);
      expect(routes[0]?.key).not.toBe(old.key);
      expect(fixture.markers().filter((body) => body === old.body)).toHaveLength(
        alreadyWritten ? 1 : 0
      );
    })
  );
});

test.each([true, false])(
  "a committed route without a receipt is reconciled against native history (marker visible: %s)",
  async (visible) => {
    using fixture = createHeartbeatFixture();
    const result = await fixture.run("start", {
      routeCommitted: true,
      ...(visible ? {} : { hideMarker: "route" }),
    });
    expect(result.exit).toBe(visible ? 0 : 1);
    const unattributed = () =>
      fixture.ledger().split('"failure_type":"dispatch_committed_unattributed"').length - 1;
    expect(unattributed()).toBe(visible ? 0 : 1);
    if (!visible) {
      expect((await fixture.run("wake", { hideMarker: "route" })).exit).toBe(0);
      expect(unattributed()).toBe(1);
      expect((await fixture.run("wake")).exit).toBe(0);
      expect(fixture.points()).toHaveLength(1);
    }
    const routes = fixture.markerAttempts().filter(({ body }) => body.includes(" route "));
    expect(routes).toHaveLength(1);
    expect(fixture.markers().filter((marker) => marker.includes(" route "))).toHaveLength(1);
  }
);

test("the CLI retries a rejected route write without sending an unrouteable point", async () => {
  using fixture = createHeartbeatFixture();
  const { run, trace, points } = fixture;
  expect(await run("start", { markerFail: "route" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(points()).toHaveLength(0);
  expect((await run("wake")).exit).toBe(0);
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
])(
  "the CLI waits for the proven $action marker to become visible",
  async ({ action, firstTurn }) => {
    using fixture = createHeartbeatFixture();
    const { run, markers, trace } = fixture;
    expect(await run("start", { hideMarker: action })).toMatchObject({
      exit: 1,
      output: {
        error: expect.stringContaining(`Dispatch did not show the proven ${action} marker`),
      },
    });
    expect(trace()).toEqual([...firstTurn]);
    const beforeRetry = trace().length;
    expect((await run("wake")).exit).toBe(0);
    const retry = trace().slice(beforeRetry);
    expect(retry.filter((step) => step.startsWith("heartbeat:"))).toEqual(["heartbeat:0"]);
    const start = markers().filter((marker) => marker.includes(" start "));
    expect(start).toHaveLength(1);
    expect(retry.at(-1)).toBe(`publish:start:${start[0]?.split(" ")[3]}`);
    expect(markers().filter((marker) => marker.includes(" route "))).toHaveLength(1);
  }
);
