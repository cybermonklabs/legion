import { expect, test } from "bun:test";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

test.each([
  { type: "heartbeat_failed", options: { intakeStatus: 1 } },
  { type: "downtime_failed", options: { markerReadFail: true } },
])("ordinary wakes report one $type per failure streak", ({ type, options }) => {
  using fixture = createHeartbeatFixture();
  const { run, config, saveConfig, comments } = fixture;
  config.kinds.questions = "off";
  saveConfig();
  expect(run("start").exit).toBe(0);
  const reports = () => comments().split(`Owner proxy reported ${type} at `).length - 1;
  expect(reports()).toBe(0);
  for (let wake = 0; wake < 3; wake++) expect(run("wake", options).exit).toBe(0);
  expect(reports()).toBe(1);
  expect(run("wake").exit).toBe(0);
  expect(reports()).toBe(1);
  fixture.advancePostWindow();
  expect(run("wake", options).exit).toBe(0);
  expect(reports()).toBe(2);
});

test("the CLI pulses during a quiet wake, reports failed intake and stops pulsing after stop", () => {
  using fixture = createHeartbeatFixture();
  const { run, config, saveConfig, ledger, comments, markers, points, session, sourceReads } =
    fixture;
  expect(run("start", { downtimeIssue: "" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("OWNER_PROXY_DOWNTIME_ISSUE") },
  });
  expect(ledger()).toContain("downtime_failed");
  expect(comments()).toContain("OWNER_PROXY_DOWNTIME_ISSUE");
  expect(run("wake")).toMatchObject({
    exit: 0,
    output: { sources: { questions: { ok: true, count: 0 } } },
  });
  expect(points()).toHaveLength(1);
  const point = JSON.parse(points()[0] ?? "").series[0];
  expect(point.tags).toContain("pod:fixture-pod");
  expect(point.tags).toContain("node:fixture-node");
  expect(point.tags).toContain(`session:${session}`);

  config.kinds.questions = "off";
  config.report_to = "dispatch://ALERTS-93";
  saveConfig();
  const beforeRoute = markers();
  const reads = sourceReads();
  expect(reads.length).toBeGreaterThan(0);
  expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
  expect(points()).toHaveLength(2);
  expect(sourceReads()).toEqual(reads);
  expect(markers()).toEqual(beforeRoute);
  expect(ledger()).toContain('"delivery_omitted":true');

  fixture.advancePostWindow();
  expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
  expect(points()).toHaveLength(3);
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner route [\w-]+ ALERTS-93$/);
  const beforeAllOff = ledger();
  expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
  expect(ledger()).toBe(beforeAllOff);
  expect(sourceReads()).toEqual(reads);

  expect(run("wake", { markerReadFail: true }).exit).toBe(0);
  expect(points()).toHaveLength(5);

  expect(run("heartbeat", { intakeStatus: 1 })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Datadog call exited 1") },
  });
  expect(ledger()).toContain("heartbeat_failed");
  expect(comments()).toContain("dispatch://ALERTS-93");
  fixture.advancePostWindow();
  expect(run("stop").exit).toBe(0);
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(points()).toHaveLength(6);
});
