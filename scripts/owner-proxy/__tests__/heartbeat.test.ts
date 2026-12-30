import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { datadogMonitoring } from "../../../skills/owner-proxy/scripts/lib/datadog-monitoring.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { heartbeatSeries } from "../../../skills/owner-proxy/scripts/lib/heartbeat.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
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

function createHeartbeatFixture() {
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
  const config = {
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
  };
  for (const path of [log, calls, sourceCalls, markers, comment]) writeFileSync(path, "");
  writeFileSync(configPath, JSON.stringify(config));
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
  appendFileSync(process.env.DOWNTIME_LOG, "publish:" + marker[2] + ":" + nonce + "\\n");
  if (process.env.FIXTURE_PUBLISH_FAIL === marker[2]) return new Response(null, { status: 503 });
  return Response.json({ messageIds: ["demo-publication"] });
};
`
  );
  writeFileSync(
    join(dir, "agent-secrets"),
    `#!/bin/sh
case "$1" in
  request) printf '%s\\n' '{"request_id":"grant-1","state":"granted"}' ;;
  self) printf '%s\\n' '{"pending_requests":[],"grants":[{"request_id":"grant-1","grant_id":"read-grant","expires_at":null}]}' ;;
  EXAMPLE_DISPATCH=DISPATCH_TOKEN)
    printf '%s\\n' "\${!#}" >> "$SOURCE_LOG"
    case "\${!#}" in
      /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
      *) printf '%s\\n' '[]' ;;
    esac ;;
  DATADOG_HOST_INTAKE=DD_API_KEY)
    printf '%s\\n' "heartbeat:$FIXTURE_INTAKE_STATUS" >> "$DOWNTIME_LOG"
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
const { COMMENT_LOG, DOWNTIME_LOG, LEDGER_FILE, MARKER_LOG, OMP_SESSION_ID, DISPATCH_TOKEN_BROKER } = process.env;
if (command === "api") {
  if (DISPATCH_TOKEN_BROKER !== "1" || !issue.startsWith("/api/v1/issues/ALERTS-92/events?")) process.exit(2);
  if (process.env.FIXTURE_MARKER_READ_FAIL === "1") process.exit(3);
  const bodies = readFileSync(MARKER_LOG, "utf8").trim().split("\\n").filter(Boolean);
  console.log(JSON.stringify(bodies.map((body, i) => ({
    seq: i + 1, type: "comment.created", issue_key: "ALERTS-92",
    created_at: process.env.FIXTURE_MARKER_AT,
    actor: {kind: "session", id: OMP_SESSION_ID, proven: true}, payload: {body},
  })).filter(({payload}) => process.env.FIXTURE_HIDE_MARKER !== payload.body.split(" ")[2]).reverse()));
} else if (command === "comment" && option === "--issue") {
  if (issue !== "ALERTS-92" || DISPATCH_TOKEN_BROKER !== "1") process.exit(2);
  const body = await Bun.stdin.text();
  const [, , action, , route] = body.split(" ");
  if (process.env.FIXTURE_MARKER_FAIL === action) {
    appendFileSync(DOWNTIME_LOG, "marker-failed:" + action + "\\n");
    process.exit(3);
  }
  if (action === "stop" && !readFileSync(LEDGER_FILE, "utf8").includes('"type":"stop"')) {
    appendFileSync(DOWNTIME_LOG, "stop-before-ledger\\n");
  }
  appendFileSync(DOWNTIME_LOG, "marker:" + action + ":" + route + "\\n");
  appendFileSync(MARKER_LOG, body + "\\n");
} else {
  appendFileSync(COMMENT_LOG, process.argv.slice(2).join("\\n") + "\\n" + await Bun.stdin.text());
}
`,
    { mode: 0o700 }
  );
  writeFileSync(join(dir, "envoy"), "#!/bin/sh\nexit 0\n", { mode: 0o700 });
  const run = (
    action: string,
    options: {
      intakeStatus?: number;
      downtimeIssue?: string;
      publishFail?: "start" | "stop";
      markerFail?: "route" | "start" | "stop";
      markerReadFail?: boolean;
      hideMarker?: "route" | "start" | "stop";
      markerAt?: string;
    } = {}
  ) => {
    const result = Bun.spawnSync(
      [
        process.execPath,
        "--no-env-file",
        "--preload",
        preload,
        entrypoint.pathname,
        action,
        "--config",
        configPath,
      ],
      {
        env: {
          HOME: dir,
          PATH: `${dir}:/usr/bin:/bin`,
          XDG_CONFIG_HOME: dir,
          XDG_STATE_HOME: dir,
          OMP_SESSION_ID: session,
          AGENT_SESSION_POD_NAME: "fixture-pod",
          AGENT_SESSION_NODE_NAME: "fixture-node",
          ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
          OWNER_PROXY_DOWNTIME_ISSUE: options.downtimeIssue ?? "ALERTS-92",
          METRIC_LOG: log,
          COMMENT_LOG: comment,
          MARKER_LOG: markers,
          LEDGER_FILE: ledger,
          DOWNTIME_LOG: calls,
          SOURCE_LOG: sourceCalls,
          FIXTURE_INTAKE_STATUS: String(options.intakeStatus ?? 0),
          FIXTURE_PUBLISH_FAIL: options.publishFail ?? "",
          FIXTURE_MARKER_FAIL: options.markerFail ?? "",
          FIXTURE_MARKER_READ_FAIL: options.markerReadFail ? "1" : "0",
          FIXTURE_HIDE_MARKER: options.hideMarker ?? "",
          FIXTURE_MARKER_AT: options.markerAt ?? "",
        },
      }
    );
    const stdout = result.stdout.toString();
    if (!stdout) throw new Error(`${action} produced no output: ${result.stderr.toString()}`);
    return { exit: result.exitCode, output: JSON.parse(stdout) };
  };
  const read = (path: string) => readFileSync(path, "utf8");
  const lines = (path: string) => read(path).trim().split("\n").filter(Boolean);
  return {
    [Symbol.dispose]() {
      rmSync(dir, { recursive: true, force: true });
    },
    session,
    run,
    config,
    configPath,
    saveConfig: () => writeFileSync(configPath, JSON.stringify(config)),
    ledger: () => read(ledger),
    comments: () => read(comment),
    seedMarker: (body: string) => writeFileSync(markers, `${body}\n`),
    markers: () => lines(markers),
    trace: () => lines(calls),
    points: () => lines(log),
    sourceReads: () => lines(sourceCalls),
  };
}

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
}, 30_000);

test("the CLI retries a rejected route write without sending an unrouteable point", () => {
  using fixture = createHeartbeatFixture();
  const { run, trace, points } = fixture;
  expect(run("start", { markerFail: "route" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(points()).toHaveLength(0);
  expect(run("wake").exit).toBe(0);
  expect(trace()).toEqual([
    "marker-failed:route",
    "marker:route:ALERTS-91",
    "heartbeat:0",
    "marker:start:ALERTS-91",
    expect.stringMatching(/^publish:start:/),
  ]);
}, 30_000);

test.each([
  { action: "route" as const, firstTurn: ["marker:route:ALERTS-91"] },
  {
    action: "start" as const,
    firstTurn: ["marker:route:ALERTS-91", "heartbeat:0", "marker:start:ALERTS-91"],
  },
])(
  "the CLI waits for the proven $action marker to become visible",
  ({ action, firstTurn }) => {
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
  },
  30_000
);

test("the CLI resumes a start after intake and publication fail across all-kinds-off wakes", () => {
  using fixture = createHeartbeatFixture();
  const { run, config, saveConfig, markers, trace, sourceReads } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("stop").exit).toBe(0);
  const previousStop = markers().at(-1) ?? "";
  expect(previousStop).toMatch(/^owner-proxy example-owner stop /);
  config.kinds.questions = "off";
  config.report_to = "dispatch://ALERTS-93";
  saveConfig();
  const reads = sourceReads();
  expect(reads.length).toBeGreaterThan(0);
  expect(run("start", { intakeStatus: 1 }).exit).toBe(1);
  expect(
    markers()
      .filter((row) => !row.includes(" route "))
      .at(-1)
  ).toBe(previousStop);

  const beforeRetry = trace().length;
  expect(run("wake", { publishFail: "start" })).toMatchObject({
    exit: 0,
    output: { stopped: false, sources: {} },
  });
  expect(trace().slice(beforeRetry)).toEqual([
    "heartbeat:0",
    "marker:start:ALERTS-93",
    expect.stringMatching(/^publish:start:/),
  ]);
  const published = trace().at(-1) ?? "";
  const beforeReceipt = trace().length;
  expect(run("wake").exit).toBe(0);
  expect(run("wake").exit).toBe(0);
  expect(trace().slice(beforeReceipt)).toEqual([
    "heartbeat:0",
    published,
    "heartbeat:0",
    published,
  ]);
  expect(sourceReads()).toEqual(reads);
}, 30_000);

test("an ordinary wake republishes an accepted clear request that the sink never applied", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace } = fixture;
  const accepted = run("start");
  expect(accepted.exit).toBe(0);
  const startMarkers = markers();
  const clear = trace().at(-1) ?? "";
  expect(clear).toMatch(/^publish:start:/);

  // The first publish returns a message ID but nobody applies it. The next
  // wake must put the same proven request back on the sink's subscription.
  const beforeWake = trace().length;
  expect(run("wake").exit).toBe(0);
  expect(trace().slice(beforeWake)).toEqual(["heartbeat:0", clear]);
  expect(markers()).toEqual(startMarkers);
});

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

test("the CLI retries a stop whose marker input failed, then retries its rejected publication", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, sourceReads, comments } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("wake").output.sources).toMatchObject({ questions: { ok: true, count: 0 } });
  const reads = sourceReads();
  expect(run("stop", { markerFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("Dispatch lifecycle marker exited 3") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner start /);
  expect(run("status").output).toMatchObject({ active: true, stopped: false });
  const beforeUnproven = trace().length;
  expect(run("wake", { hideMarker: "stop" }).output).toMatchObject({ stopped: true, sources: {} });
  expect(trace().slice(beforeUnproven)).toEqual([
    "stop-before-ledger",
    "marker:stop:ALERTS-91",
    "heartbeat:0",
  ]);
  const beforeRetry = trace().length;
  expect(run("wake", { publishFail: "stop" }).output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([expect.stringMatching(/^publish:stop:/)]);
  const publish = trace().at(-1) ?? "";
  const beforeReceipt = trace().length;
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeReceipt)).toEqual([publish]);
  expect(markers().filter((row) => row.includes(" stop "))).toHaveLength(1);
  expect(sourceReads()).toEqual(reads);
  expect(comments()).toBe("");
}, 60_000);

test("the CLI retries a rejected stop publish even when the ledger already says stopped", () => {
  using fixture = createHeartbeatFixture();
  const { run, markers, trace, comments } = fixture;
  expect(run("start").exit).toBe(0);
  expect(run("stop", { publishFail: "stop" })).toMatchObject({
    exit: 1,
    output: { error: expect.stringContaining("publish returned HTTP 503") },
  });
  expect(markers().at(-1) ?? "").toMatch(/^owner-proxy example-owner stop /);
  const publish = trace().at(-1) ?? "";
  const beforeRetry = trace().length;
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(trace().slice(beforeRetry)).toEqual([publish]);
  expect(comments()).toBe("");
}, 30_000);

test.each([true, false])(
  "the CLI recovers only a matching legacy stop marker (matching: %s)",
  async (matching) => {
    using fixture = createHeartbeatFixture();
    const { config, run, seedMarker, session, trace } = fixture;
    const ledger = openLedger(config.ledger);
    const now = Date.now();
    const actor = { kind: "proxy", session, actor: session };
    await ledger.append(
      newEntry({
        ...actor,
        type: "start",
        state: "running",
        at: new Date(now - 4000).toISOString(),
      })
    );
    await ledger.append(
      newEntry({
        ...actor,
        type: "stop",
        state: "stopped",
        at: new Date(now - 3000).toISOString(),
        reason: matching ? "Owner requested stop" : "invalid YAML",
      })
    );
    const nonce = "10000000-0000-4000-8000-000000000001";
    seedMarker(`owner-proxy example-owner stop ${nonce} ALERTS-91`);
    const markerAt = new Date(now - (matching ? 2000 : 5000)).toISOString();
    expect(run("wake", { markerAt }).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
    expect(run("wake", { markerAt }).output).toMatchObject({ stopped: true });
    expect(trace()).toEqual(matching ? [`publish:stop:${nonce}`] : []);
  },
  30_000
);

test("the CLI pulses once during a quiet wake and updates the route with all kinds off", () => {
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

test("a malformed config stops the proxy without proving an owner-requested stop", () => {
  using fixture = createHeartbeatFixture();
  const { run, configPath, saveConfig, markers, trace } = fixture;
  expect(run("start").exit).toBe(0);
  const expectedMarkers = markers();
  const expectedTrace = trace();
  writeFileSync(configPath, "[");
  expect(run("wake").output).toMatchObject({ stopped: true, error: expect.any(String) });
  saveConfig();
  expect(run("wake").output).toMatchObject({ stopped: true });
  expect(markers()).toEqual(expectedMarkers);
  expect(trace()).toEqual(expectedTrace);
}, 30_000);
