import { appendFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { dispatchCreateKey } from "../../../../skills/owner-proxy/scripts/lib/commands.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { ownerProxyWorker } from "./cli-worker.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

export function createHeartbeatFixture() {
  const dir = mkdtempSync(join(memoryRoot(), "proxy-heartbeat-"));
  const configPath = join(dir, "owner-proxy.yaml");
  const ledger = join(dir, "ledger.md");
  const session = "00000000-0000-0000-0000-000000000001";
  const log = join(dir, "datadog.jsonl");
  const comment = join(dir, "comment.txt");
  const calls = join(dir, "downtime.txt");
  const sourceCalls = join(dir, "source-calls.txt");
  const markers = join(dir, "markers.txt");
  const markerAttempts = join(dir, "marker-attempts.jsonl");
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
  for (const path of [log, calls, sourceCalls, markers, markerAttempts, comment])
    writeFileSync(path, "");
  writeFileSync(configPath, JSON.stringify(config));
  const environment = {
    HOME: dir,
    PATH: `${dir}:/usr/bin:/bin`,
    TMPDIR: dir,
    XDG_CONFIG_HOME: dir,
    XDG_STATE_HOME: dir,
    OMP_SESSION_ID: session,
    AGENT_SESSION_POD_NAME: "fixture-pod",
    AGENT_SESSION_NODE_NAME: "fixture-node",
    ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
    METRIC_LOG: log,
    COMMENT_LOG: comment,
    MARKER_LOG: markers,
    LEDGER_FILE: ledger,
    DOWNTIME_LOG: calls,
    SOURCE_LOG: sourceCalls,
    MARKER_ATTEMPTS: markerAttempts,
  };
  let worker = ownerProxyWorker(environment, "heartbeat");
  const run = (
    action: string,
    options: {
      intakeStatus?: number;
      downtimeIssue?: string;
      publishFail?: "start" | "stop";
      markerFail?: "route" | "start" | "stop";
      refuseStop?: boolean;
      markerReadFail?: boolean;
      hideMarker?: "route" | "start" | "stop";
      routeInFlight?: boolean;
      routeCommitted?: boolean;
      markerAt?: string;
    } = {}
  ) =>
    worker.run([action, "--config", configPath], {
      OWNER_PROXY_DOWNTIME_ISSUE: options.downtimeIssue ?? "ALERTS-92",
      FIXTURE_INTAKE_STATUS: String(options.intakeStatus ?? 0),
      FIXTURE_PUBLISH_FAIL: options.publishFail ?? "",
      FIXTURE_MARKER_FAIL: options.markerFail ?? "",
      FIXTURE_REFUSE_STOP: options.refuseStop ? "1" : "0",
      FIXTURE_MARKER_READ_FAIL: options.markerReadFail ? "1" : "0",
      FIXTURE_HIDE_MARKER: options.hideMarker ?? "",
      FIXTURE_ROUTE_IN_FLIGHT: options.routeInFlight ? "1" : "0",
      FIXTURE_ROUTE_COMMITTED: options.routeCommitted ? "1" : "0",
      FIXTURE_MARKER_AT: options.markerAt ?? "",
    });
  const read = (path: string) => readFileSync(path, "utf8");
  const lines = (path: string) => read(path).trim().split("\n").filter(Boolean);
  return {
    [Symbol.dispose]() {
      worker[Symbol.dispose]();
      rmSync(dir, { recursive: true, force: true });
    },
    session,
    run,
    restartWorker() {
      worker[Symbol.dispose]();
      worker = ownerProxyWorker(environment, "heartbeat");
    },
    expiredMarkerCheckpoint(
      action: "route" | "stop",
      nonce: string,
      reportTo: string,
      state: "sending" | "receipt" | "committed" = "sending"
    ) {
      const issue = "ALERTS-92";
      const owner = config.owner.github;
      const key = dispatchCreateKey("lifecycle-marker", issue, owner, action, nonce);
      const at = new Date(Date.now() - 25 * 60 * 60 * 1000).toISOString();
      return {
        key,
        body: `owner-proxy ${owner} ${action} ${nonce} ${reportTo}`,
        entry: newEntry({
          type: "report",
          kind: "proxy",
          session,
          actor: session,
          downtime_marker: {
            action,
            issue,
            owner,
            nonce,
            reportTo,
            key,
            at,
            state,
            ...(state === "receipt" && { receipt: "marker-1" }),
          },
        }),
      };
    },
    config,
    configPath,
    saveConfig: () => writeFileSync(configPath, JSON.stringify(config)),
    ledger: () => read(ledger),
    comments: () => read(comment),
    seedMarker: (body: string) => appendFileSync(markers, `${body}\n`),
    markers: () => lines(markers),
    markerAttempts: () =>
      lines(markerAttempts).map((line): { key: string | null; body: string } => JSON.parse(line)),
    trace: () => lines(calls),
    points: () => lines(log),
    sourceReads: () => lines(sourceCalls),
  };
}
