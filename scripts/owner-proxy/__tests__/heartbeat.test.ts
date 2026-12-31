import { expect, test } from "bun:test";
import { datadogMonitoring } from "../../../skills/owner-proxy/scripts/lib/datadog-monitoring.ts";
import { heartbeatSeries } from "../../../skills/owner-proxy/scripts/lib/heartbeat.ts";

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
