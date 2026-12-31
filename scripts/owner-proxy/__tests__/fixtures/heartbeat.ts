import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

export function createHeartbeatFixture() {
  const dir = mkdtempSync(join(memoryRoot(), "proxy-heartbeat-"));
  const configPath = join(dir, "owner-proxy.yaml");
  const ledger = join(dir, "ledger.md");
  const session = "00000000-0000-0000-0000-000000000001";
  const entrypoint = new URL(
    "../../../../skills/owner-proxy/scripts/owner-proxy.ts",
    import.meta.url
  );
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
  let postClock = Date.now();
  writeFileSync(
    preload,
    `import assert from "node:assert/strict";
import { appendFileSync, readFileSync } from "node:fs";
Date.now = () => Number(process.env.FIXTURE_POST_CLOCK);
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
          BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
          HOME: dir,
          PATH: `${dir}:/usr/bin:/bin`,
          TMPDIR: dir,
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
          FIXTURE_POST_CLOCK: String(postClock),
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
    advancePostWindow: () => {
      postClock += 5 * 60_000;
    },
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
