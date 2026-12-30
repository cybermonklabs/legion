import { expect, test } from "bun:test";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { datadogMonitoring } from "../../../skills/owner-proxy/scripts/lib/datadog-monitoring.ts";
import { heartbeatSeries } from "../../../skills/owner-proxy/scripts/lib/heartbeat.ts";
import { createHeartbeatFixture } from "./fixtures/heartbeat.ts";

const identity = {
  owner: "example-owner",
  pod: "agent-session-01",
  session: "conversation-01",
  node: "node-a",
};
const at = Date.parse("2026-01-01T01:02:03.876Z");

test("submits one attributed gauge to the Datadog series API", async () => {
  const send = datadogMonitoring({ intake: "test-intake-key" }, async (url, init) => {
    expect(url.href).toBe("https://api.us3.datadoghq.com/api/v2/series");
    expect(init?.method).toBe("POST");
    expect(new Headers(init?.headers).get("DD-API-KEY")).toBe("test-intake-key");
    expect(new Headers(init?.headers).has("Authorization")).toBe(false);
    expect(JSON.parse(String(init?.body))).toEqual({
      series: [
        {
          metric: "owner_proxy.heartbeat",
          type: 3,
          points: [{ timestamp: 1767229323, value: 1 }],
          tags: [
            "owner:example-owner",
            "pod:agent-session-01",
            "session:conversation-01",
            "node:node-a",
          ],
        },
      ],
    });
    return Response.json({ errors: [] }, { status: 202 });
  });
  await send.heartbeat(heartbeatSeries(identity, at));
});

test("a rejected series intake cannot be counted as a successful heartbeat", async () => {
  const send = datadogMonitoring({ intake: "test-intake-key" }, async () =>
    Response.json({ errors: ["invalid series"] }, { status: 202 })
  );
  await expect(send.heartbeat(heartbeatSeries(identity, at))).rejects.toThrow(
    "Datadog rejected the heartbeat"
  );
});

test("the CLI pulses during a quiet wake, reports failed intake and stops pulsing after stop", () => {
  useRowGuard(30_000);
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
  const beforeAllOff = ledger();
  const reads = sourceReads();
  expect(reads.length).toBeGreaterThan(0);
  expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
  expect(points()).toHaveLength(2);
  expect(ledger()).toBe(beforeAllOff);
  expect(sourceReads()).toEqual(reads);
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner route [\w-]+ ALERTS-93$/);

  expect(run("wake", { markerReadFail: true }).exit).toBe(0);
  expect(points()).toHaveLength(3);

  expect(run("heartbeat", { intakeStatus: 1 })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Datadog call exited 1") },
  });
  expect(ledger()).toContain("heartbeat_failed");
  expect(comments()).toContain("dispatch://ALERTS-93");
  expect(run("stop").exit).toBe(0);
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(points()).toHaveLength(4);
}, 30_000);
