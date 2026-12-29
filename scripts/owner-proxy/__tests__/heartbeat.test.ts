import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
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

test("a stop mutes only its monitor across restarts and a start removes only that downtime", async () => {
  const other = {
    id: "separate-change",
    type: "downtime",
    attributes: {
      message: "Network maintenance",
      status: "active",
      scope: "*",
      monitor_identifier: { monitor_tags: ["owner-proxy:example-owner"] },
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
        expect(data.attributes.monitor_identifier).toEqual({
          monitor_tags: ["owner-proxy:example-owner"],
        });
        expect(data.attributes.scope).toBe("*");
        expect(data.attributes.schedule?.end).toBeUndefined();
        expect(data.attributes.notify_end_types).toEqual([]);
        expect(active.has("owner-stop")).toBe(false);
        const created = {
          ...data,
          id: "owner-stop",
          attributes: { ...data.attributes, status: "active" },
        };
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

test("the CLI pulses during a quiet wake, reports failed intake and stops pulsing after stop", () => {
  const dir = mkdtempSync(join(tmpdir(), "proxy-heartbeat-"));
  const configPath = join(dir, "owner-proxy.yaml");
  const ledger = join(dir, "ledger.md");
  const session = "00000000-0000-0000-0000-000000000001";
  const entrypoint = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url);
  const log = join(dir, "datadog.jsonl");
  const comment = join(dir, "comment.txt");
  const calls = join(dir, "downtime.txt");
  const sourceCalls = join(dir, "source-calls.txt");
  try {
    writeFileSync(sourceCalls, "");
    writeFileSync(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "example-model",
        ledger,
        report_to: "dispatch://ALERTS-91",
        credentials: { dispatch: "EXAMPLE_DISPATCH" },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    writeFileSync(
      join(dir, "agent-secrets"),
      `#!/bin/sh
case "$1" in
  request) printf '%s\\n' '{"request_id":"grant-1","state":"granted"}' ;;
  EXAMPLE_DISPATCH=DISPATCH_TOKEN)
    printf '%s\\n' "\${!#}" >> "$SOURCE_LOG"
    case "\${!#}" in
      /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
      *) printf '%s\\n' '[]' ;;
    esac ;;
  DATADOG_HOST_INTAKE=DD_API_KEY)
    printf '%s\\n' heartbeat >> "$DOWNTIME_LOG"
    cat >> "$METRIC_LOG"
    printf '\\n' >> "$METRIC_LOG"
    exit "$FIXTURE_INTAKE_STATUS" ;;
  EXAMPLE_DOWNTIME=DD_DOWNTIME_TOKEN)
    printf '%s\\n' "$@" >> "$DOWNTIME_LOG" ;;
  *) exit 2 ;;
esac
`.replace("#!/bin/sh", "#!/bin/bash"),
      { mode: 0o700 }
    );
    writeFileSync(
      join(dir, "dispatch"),
      '#!/bin/sh\nprintf "%s\\n" "$@" >> "$COMMENT_LOG"\ncat >> "$COMMENT_LOG"\n',
      { mode: 0o700 }
    );
    writeFileSync(join(dir, "envoy"), "#!/bin/sh\nexit 0\n", { mode: 0o700 });
    const run = (action: string, status = 0) => {
      const result = Bun.spawnSync(
        [process.execPath, entrypoint.pathname, action, "--config", configPath],
        {
          env: {
            ...process.env,
            PATH: `${dir}:${process.env.PATH}`,
            XDG_STATE_HOME: dir,
            OMP_SESSION_ID: session,
            AGENT_SESSION_POD_NAME: "fixture-pod",
            AGENT_SESSION_NODE_NAME: "fixture-node",
            DISPATCH_URL: "http://127.0.0.1",
            OWNER_PROXY_DATADOG_DOWNTIME_SECRET: "EXAMPLE_DOWNTIME",
            METRIC_LOG: log,
            COMMENT_LOG: comment,
            DOWNTIME_LOG: calls,
            SOURCE_LOG: sourceCalls,
            FIXTURE_INTAKE_STATUS: String(status),
          },
        }
      );
      const stdout = result.stdout.toString();
      if (!stdout) throw new Error(`${action} produced no output: ${result.stderr.toString()}`);
      return { exit: result.exitCode, output: JSON.parse(stdout) };
    };
    expect(run("start").exit).toBe(0);
    expect(readFileSync(calls, "utf8").match(/^(?:heartbeat|start)$/gm)).toEqual([
      "heartbeat",
      "start",
    ]);
    expect(run("wake")).toMatchObject({
      exit: 0,
      output: { sources: { questions: { ok: true, count: 0 } } },
    });
    const points = readFileSync(log, "utf8").trim().split("\n");
    expect(points).toHaveLength(2);
    const point = JSON.parse(points[1] ?? "").series[0];
    expect(point.tags).toContain("pod:fixture-pod");
    expect(point.tags).toContain("node:fixture-node");
    expect(point.tags).toContain(`session:${session}`);

    const config = JSON.parse(readFileSync(configPath, "utf8"));
    config.kinds.questions = "off";
    writeFileSync(configPath, JSON.stringify(config));
    const beforeAllOff = readFileSync(ledger, "utf8");
    const readsBeforeAllOff = readFileSync(sourceCalls, "utf8");
    expect(readsBeforeAllOff).not.toBe("");
    expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
    expect(readFileSync(log, "utf8").trim().split("\n")).toHaveLength(3);
    expect(readFileSync(ledger, "utf8")).toBe(beforeAllOff);
    expect(readFileSync(sourceCalls, "utf8")).toBe(readsBeforeAllOff);

    expect(run("heartbeat", 1)).toMatchObject({
      exit: 1,
      output: { error: expect.stringContaining("Datadog call exited 1") },
    });
    expect(readFileSync(ledger, "utf8")).toContain("heartbeat_failed");
    expect(readFileSync(comment, "utf8")).toContain("dispatch://ALERTS-91");
    expect(run("stop")).toMatchObject({ exit: 0, output: { stopped: true } });
    expect(run("wake")).toMatchObject({ exit: 0, output: { stopped: true } });
    expect(readFileSync(log, "utf8").trim().split("\n")).toHaveLength(4);
    expect(readFileSync(calls, "utf8").match(/^(?:heartbeat|start|stop)$/gm)).toEqual([
      "heartbeat",
      "start",
      "heartbeat",
      "heartbeat",
      "heartbeat",
      "stop",
    ]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}, 15_000);
