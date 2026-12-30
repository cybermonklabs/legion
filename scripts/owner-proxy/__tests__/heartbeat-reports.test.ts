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
  expect(run("wake", options).exit).toBe(0);
  expect(reports()).toBe(2);
});
