import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { datadogMonitoring } from "../../../skills/owner-proxy/scripts/lib/datadog-monitoring.ts";
import { heartbeatSeries } from "../../../skills/owner-proxy/scripts/lib/heartbeat.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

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
  const dir = mkdtempSync(join(tmpdir(), "proxy-heartbeat-"));
  const configPath = join(dir, "owner-proxy.yaml");
  const ledger = join(dir, "ledger.md");
  const session = "00000000-0000-0000-0000-000000000001";
  const entrypoint = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url);
  const log = join(dir, "datadog.jsonl");
  const comment = join(dir, "comment.txt");
  const calls = join(dir, "downtime.txt");
  const sourceCalls = join(dir, "source-calls.txt");
  const markers = join(dir, "markers.txt");
  try {
    writeFileSync(sourceCalls, "");
    writeFileSync(markers, "");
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
    const preload = join(dir, "downtime-fetch.mjs");
    writeFileSync(
      preload,
      `import assert from "node:assert/strict";
import { appendFileSync, readFileSync } from "node:fs";
const workloadToken = "fixture-workload-token";
globalThis.fetch = async (url, init) => {
  if (url === "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token") {
    assert.equal(init.headers["Metadata-Flavor"], "Google");
    return Response.json({ access_token: workloadToken });
  }
  assert.equal(url, "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish");
  assert.equal(init.headers.Authorization, "Bearer " + workloadToken);
  const [row] = JSON.parse(init.body).messages;
  const { owner, nonce } = JSON.parse(Buffer.from(row.data, "base64"));
  assert.equal(row.orderingKey, owner);
  const marker = readFileSync(process.env.MARKER_LOG, "utf8").trim().split("\\n")
    .map(line => line.split(" ")).find(words => words[3] === nonce);
  assert.ok(marker);
  assert.equal(marker[1], owner);
  appendFileSync(process.env.DOWNTIME_LOG, marker[2] + "\\n");
  if (process.env.FIXTURE_PUBLISH_FAIL === "1") return new Response(null, { status: 503 });
  return Response.json({ messageIds: ["demo-publication"] });
};
`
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
  *) exit 2 ;;
esac
`.replace("#!/bin/sh", "#!/bin/bash"),
      { mode: 0o700 }
    );
    writeFileSync(
      join(dir, "dispatch"),
      `#!${process.execPath}
import { appendFileSync, readFileSync } from "node:fs";
const [command, option, issue] = process.argv.slice(2);
const { COMMENT_LOG, MARKER_LOG, OMP_SESSION_ID, DISPATCH_TOKEN_BROKER } = process.env;
if (command === "api") {
  if (DISPATCH_TOKEN_BROKER !== "1" || !issue.startsWith("/api/v1/issues/ALERTS-92/events?")) process.exit(2);
  const bodies = readFileSync(MARKER_LOG, "utf8").trim().split("\\n").filter(Boolean);
  console.log(JSON.stringify(bodies.map((body, i) => ({
    seq: i + 1, type: "comment.created", issue_key: "ALERTS-92",
    actor: {kind: "session", id: OMP_SESSION_ID, proven: true}, payload: {body},
  })).reverse()));
} else if (command === "comment" && option === "--issue") {
  if (issue !== "ALERTS-92" || DISPATCH_TOKEN_BROKER !== "1") process.exit(2);
  appendFileSync(MARKER_LOG, (await Bun.stdin.text()) + "\\n");
} else {
  appendFileSync(COMMENT_LOG, process.argv.slice(2).join("\\n") + "\\n" + await Bun.stdin.text());
}
`,
      { mode: 0o700 }
    );
    writeFileSync(join(dir, "envoy"), "#!/bin/sh\nexit 0\n", { mode: 0o700 });
    const run = (action: string, status = 0, downtimeIssue = "ALERTS-92", publishFail = false) => {
      const result = Bun.spawnSync(
        [
          process.execPath,
          "--preload",
          preload,
          entrypoint.pathname,
          action,
          "--config",
          configPath,
        ],
        {
          env: {
            ...process.env,
            PATH: `${dir}:${process.env.PATH}`,
            XDG_STATE_HOME: dir,
            OMP_SESSION_ID: session,
            AGENT_SESSION_POD_NAME: "fixture-pod",
            AGENT_SESSION_NODE_NAME: "fixture-node",
            ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
            OWNER_PROXY_DOWNTIME_ISSUE: downtimeIssue,
            METRIC_LOG: log,
            COMMENT_LOG: comment,
            MARKER_LOG: markers,
            DOWNTIME_LOG: calls,
            SOURCE_LOG: sourceCalls,
            FIXTURE_INTAKE_STATUS: String(status),
            FIXTURE_PUBLISH_FAIL: publishFail ? "1" : "0",
          },
        }
      );
      const stdout = result.stdout.toString();
      if (!stdout) throw new Error(`${action} produced no output: ${result.stderr.toString()}`);
      return { exit: result.exitCode, output: JSON.parse(stdout) };
    };
    expect(run("start", 0, "")).toMatchObject({
      exit: 1,
      output: { error: expect.stringContaining("OWNER_PROXY_DOWNTIME_ISSUE") },
    });
    expect(readFileSync(ledger, "utf8")).toContain("downtime_failed");
    expect(readFileSync(comment, "utf8")).toContain("OWNER_PROXY_DOWNTIME_ISSUE");
    writeFileSync(log, "");
    writeFileSync(calls, "");
    expect(run("start", 0, "ALERTS-92", true)).toMatchObject({
      exit: 1,
      output: { error: expect.stringContaining("publish returned HTTP 503") },
    });
    expect(readFileSync(calls, "utf8").match(/^(?:heartbeat|start)$/gm)).toEqual([
      "heartbeat",
      "start",
    ]);
    expect(run("wake")).toMatchObject({
      exit: 0,
      output: { sources: { questions: { ok: true, count: 0 } } },
    });
    const firstMarker = readFileSync(markers, "utf8").trim();
    expect(firstMarker).toMatch(/^owner-proxy example-owner start [\w-]+ ALERTS-91$/);
    expect(readFileSync(calls, "utf8").trim().split("\n")).toEqual([
      "heartbeat",
      "start",
      "heartbeat",
      "start",
    ]);
    const points = readFileSync(log, "utf8").trim().split("\n");
    expect(points).toHaveLength(2);
    const point = JSON.parse(points[1] ?? "").series[0];
    expect(point.tags).toContain("pod:fixture-pod");
    expect(point.tags).toContain("node:fixture-node");
    expect(point.tags).toContain(`session:${session}`);

    const config = JSON.parse(readFileSync(configPath, "utf8"));
    config.kinds.questions = "off";
    config.report_to = "dispatch://ALERTS-93";
    writeFileSync(configPath, JSON.stringify(config));
    const beforeAllOff = readFileSync(ledger, "utf8");
    const readsBeforeAllOff = readFileSync(sourceCalls, "utf8");
    expect(readsBeforeAllOff).not.toBe("");
    expect(run("wake")).toMatchObject({ exit: 0, output: { sources: {} } });
    expect(readFileSync(log, "utf8").trim().split("\n")).toHaveLength(3);
    expect(readFileSync(ledger, "utf8")).toBe(beforeAllOff);
    expect(readFileSync(sourceCalls, "utf8")).toBe(readsBeforeAllOff);
    const [unchangedStart, route] = readFileSync(markers, "utf8").trim().split("\n");
    expect(unchangedStart).toBe(firstMarker);
    expect(route).toMatch(/^owner-proxy example-owner route [\w-]+ ALERTS-93$/);

    expect(run("heartbeat", 1)).toMatchObject({
      exit: 1,
      output: { error: expect.stringContaining("Datadog call exited 1") },
    });
    expect(readFileSync(ledger, "utf8")).toContain("heartbeat_failed");
    expect(readFileSync(comment, "utf8")).toContain("dispatch://ALERTS-93");
    expect(run("stop")).toMatchObject({ exit: 0, output: { stopped: true } });
    expect(run("wake")).toMatchObject({ exit: 0, output: { stopped: true } });
    expect(readFileSync(log, "utf8").trim().split("\n")).toHaveLength(4);
    expect(readFileSync(calls, "utf8").trim().split("\n")).toEqual([
      "heartbeat",
      "start",
      "heartbeat",
      "start",
      "heartbeat",
      "start",
      "heartbeat",
      "stop",
    ]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}, 30_000);
