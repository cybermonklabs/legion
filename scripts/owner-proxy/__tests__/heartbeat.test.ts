import { expect, test } from "bun:test";
import { datadogMonitoring } from "../../../skills/owner-proxy/scripts/lib/datadog-monitoring.ts";
import { heartbeatSeries } from "../../../skills/owner-proxy/scripts/lib/heartbeat.ts";

const identity = { owner: "example-owner", pod: "agent-session-01", session: "conversation-01", node: "node-a" };
const at = Date.parse("2026-01-01T01:02:03.876Z");

test("submits one attributed gauge to the Datadog series API", async () => {
  const send = datadogMonitoring({ intake: "test-intake-key" }, async (url, init) => {
    expect(url.href).toBe("https://api.us3.datadoghq.com/api/v2/series");
    expect(init?.method).toBe("POST");
    expect(new Headers(init?.headers).get("DD-API-KEY")).toBe("test-intake-key");
    expect(new Headers(init?.headers).has("Authorization")).toBe(false);
    expect(JSON.parse(String(init?.body))).toEqual({ series: [{
      metric: "owner_proxy.heartbeat", type: 3, points: [{ timestamp: 1767229323, value: 1 }],
      tags: ["owner:example-owner", "pod:agent-session-01", "session:conversation-01", "node:node-a"],
    }] });
    return Response.json({ errors: [] }, { status: 202 });
  });
  await send.heartbeat(heartbeatSeries(identity, at));
});

test("a rejected series intake cannot be counted as a successful heartbeat", async () => {
  const send = datadogMonitoring({ intake: "test-intake-key" }, async () =>
    Response.json({ errors: ["invalid series"] }, { status: 202 }));
  await expect(send.heartbeat(heartbeatSeries(identity, at))).rejects.toThrow("Datadog rejected the heartbeat");
});

test("a stop mutes only its monitor across restarts and a start removes only that downtime", async () => {
  const other = {
    id: "separate-change", type: "downtime", attributes: {
      message: "Network maintenance", status: "active", scope: "*", monitor_identifier: { monitor_tags: ["owner-proxy:example-owner"] },
    },
  };
  const active = new Map<string, unknown>([[other.id, other]]);
  const fetchFixture = async (url: URL, init?: RequestInit) => {
    expect(new Headers(init?.headers).get("Authorization")).toBe("Bearer test-downtime-key");
    expect(new Headers(init?.headers).has("DD-API-KEY")).toBe(false);
    switch (`${init?.method} ${url.pathname}`) {
      case "GET /api/v2/downtime":
        expect(url.searchParams.get("current_only")).toBe("true");
        return Response.json({ data: [...active.values()] });
      case "POST /api/v2/downtime": {
        const { data } = JSON.parse(String(init?.body));
        expect(data.type).toBe("downtime");
        expect(data.attributes.monitor_identifier).toEqual({ monitor_tags: ["owner-proxy:example-owner"] });
        expect(data.attributes.scope).toBe("*");
        expect(data.attributes.schedule?.end).toBeUndefined();
        expect(data.attributes.notify_end_types).toEqual([]);
        expect(active.has("owner-stop")).toBe(false);
        const created = { ...data, id: "owner-stop", attributes: { ...data.attributes, status: "active" } };
        active.set("owner-stop", created);
        return Response.json({ data: created });
      }
      case "DELETE /api/v2/downtime/owner-stop":
        expect(active.delete("owner-stop")).toBe(true);
        return new Response(null, { status: 204 });
      default:
        throw new Error(`Unexpected request ${init?.method} ${url.pathname}`);
    }
  };
  await datadogMonitoring({ downtime: "test-downtime-key" }, fetchFixture).stop("example-owner");
  await datadogMonitoring({ downtime: "test-downtime-key" }, fetchFixture).stop("example-owner");
  expect([...active.keys()]).toEqual(["separate-change", "owner-stop"]);
  await datadogMonitoring({ downtime: "test-downtime-key" }, fetchFixture).start("example-owner");
  expect([...active.keys()]).toEqual(["separate-change"]);
});
