import assert from "node:assert/strict";
import { appendFileSync, readFileSync } from "node:fs";
import { installCommandFixture } from "./cli-transport.ts";

function file(name: string) {
  const path = process.env[name];
  assert.ok(path, `Missing heartbeat fixture file ${name}`);
  return path;
}

const markerBodies = () =>
  readFileSync(file("MARKER_LOG"), "utf8").trim().split("\n").filter(Boolean);

export function installHeartbeatTransport() {
  const workloadToken = "fixture-workload-token";
  const fixtureFetch = async (
    url: Parameters<typeof fetch>[0],
    init?: Parameters<typeof fetch>[1]
  ) => {
    const headers = new Headers(init?.headers);
    if (
      url ===
      "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
    ) {
      assert.equal(headers.get("Metadata-Flavor"), "Google");
      return Response.json({ access_token: workloadToken });
    }
    assert.equal(
      url,
      "https://us-central1-pubsub.googleapis.com/v1/projects/theorem-agent-infra/topics/owner-proxy-downtime:publish"
    );
    assert.equal(headers.get("Authorization"), `Bearer ${workloadToken}`);
    const [row] = JSON.parse(String(init?.body)).messages;
    const { owner, nonce } = JSON.parse(Buffer.from(row.data, "base64").toString());
    assert.equal(row.orderingKey, owner);
    const marker = markerBodies()
      .map((line) => line.split(" "))
      .find((words) => words[3] === nonce);
    assert.ok(marker);
    assert.equal(marker[1], owner);
    appendFileSync(file("DOWNTIME_LOG"), `publish:${marker[2]}:${nonce}\n`);
    if (process.env.FIXTURE_PUBLISH_FAIL === marker[2]) return new Response(null, { status: 503 });
    return Response.json({ messageIds: ["demo-publication"] });
  };
  globalThis.fetch = Object.assign(fixtureFetch, { preconnect: globalThis.fetch.preconnect });

  const reports: {
    id: string;
    issue_key: string;
    body: string;
    artifact_id: null;
    author: unknown;
  }[] = [];
  installCommandFixture(([command, ...args], env, input) => {
    const [subcommand, , destination] = args;
    const routeIssue = "ALERTS-92";
    const commentsPath = `/api/v1/issues/${routeIssue}/comments`;
    const fixtureAuthor = { kind: "session", id: env.OMP_SESSION_ID, proven: true };
    const indexedMarkers = () =>
      markerBodies().map((body, index) => ({
        id: `marker-${index + 1}`,
        issue_key: routeIssue,
        body,
        author: fixtureAuthor,
        edited_at: null,
      }));
    if (command === "agent-secrets") {
      switch (subcommand) {
        case "request":
          return { stdout: JSON.stringify({ request_id: "grant-1", state: "granted" }) };
        case "self":
          return {
            stdout:
              '{"pending_requests":[],"grants":[{"request_id":"grant-1","grant_id":"read-grant","expires_at":null}]}',
          };
        case "EXAMPLE_DISPATCH=DISPATCH_TOKEN":
          appendFileSync(file("SOURCE_LOG"), `${args.at(-1)}\n`);
          return { stdout: args.at(-1) === "/auth/whoami" ? '{"event_head":"0"}' : "[]" };
        case "DATADOG_HOST_INTAKE=DD_API_KEY":
          appendFileSync(file("DOWNTIME_LOG"), `heartbeat:${env.FIXTURE_INTAKE_STATUS}\n`);
          appendFileSync(file("METRIC_LOG"), `${input}\n`);
          return { code: Number(env.FIXTURE_INTAKE_STATUS) };
      }
    }
    if (command === "dispatch") {
      if (subcommand === "api" && destination === commentsPath) {
        if (env.DISPATCH_TOKEN_BROKER !== "1") return { code: 2 };
        if (args[3] !== "--method") return { stdout: JSON.stringify(indexedMarkers()) };
        if (
          args[4] !== "POST" ||
          args[5] !== "--idempotency-key" ||
          !args[6] ||
          args[7] !== "--keyed-outcome" ||
          args[8] !== "--body-file" ||
          args[9] !== "-"
        )
          return { code: 2 };
        const key = args[6];
        const { body, mentions } = JSON.parse(input);
        assert.deepEqual(mentions, []);
        const attempts = readFileSync(file("MARKER_ATTEMPTS"), "utf8")
          .trim()
          .split("\n")
          .filter(Boolean)
          .map((line) => JSON.parse(line));
        appendFileSync(file("MARKER_ATTEMPTS"), `${JSON.stringify({ key, body })}\n`);
        const [, , action, , route] = body.split(" ");
        if (env.FIXTURE_REFUSE_STOP === "1" && action === "stop") {
          return { code: 1, stdout: '{"status":"refused","code":"INVALID_COMMENT"}' };
        }
        if (env.FIXTURE_MARKER_FAIL === action) {
          appendFileSync(file("DOWNTIME_LOG"), `marker-failed:${action}\n`);
          return { code: 3 };
        }
        const replay =
          attempts.some((attempt) => attempt.key === key && attempt.body === body) &&
          markerBodies().includes(body);
        if (!replay) {
          if (
            action === "stop" &&
            !readFileSync(file("LEDGER_FILE"), "utf8").includes('"type":"stop"')
          ) {
            appendFileSync(file("DOWNTIME_LOG"), "stop-before-ledger\n");
          }
          appendFileSync(file("DOWNTIME_LOG"), `marker:${action}:${route}\n`);
          appendFileSync(file("MARKER_LOG"), `${body}\n`);
        }
        if (env.FIXTURE_ROUTE_IN_FLIGHT === "1" && action === "route") {
          return { stdout: '{"status":"in_flight"}' };
        }
        if (env.FIXTURE_ROUTE_COMMITTED === "1" && action === "route") {
          return { stdout: '{"status":"committed_no_receipt"}' };
        }
        const receipt = indexedMarkers().find((marker) => marker.body === body);
        return { stdout: JSON.stringify({ status: replay ? "replayed" : "created", receipt }) };
      }
      const reportIssue = /^\/api\/v1\/issues\/(ALERTS-9[13])\/comments$/.exec(
        destination ?? ""
      )?.[1];
      if (subcommand === "api" && reportIssue) {
        if (args[3] !== "--method")
          return { stdout: JSON.stringify(reports.filter((row) => row.issue_key === reportIssue)) };
        assert.equal(args[4], "POST");
        assert.equal(args[5], "--idempotency-key");
        assert.ok(args[6]);
        const { body, actor } = JSON.parse(input);
        assert.deepEqual(actor, { kind: "session", id: env.OMP_SESSION_ID });
        const receipt = {
          id: `report-${reports.length + 1}`,
          issue_key: reportIssue,
          artifact_id: null,
          author: fixtureAuthor,
          body,
        };
        reports.push(receipt);
        appendFileSync(file("COMMENT_LOG"), `dispatch://${reportIssue}\n${body}\n`);
        return { stdout: JSON.stringify({ status: "created", receipt }) };
      }
      if (subcommand === "api") {
        if (
          env.DISPATCH_TOKEN_BROKER !== "1" ||
          !destination?.startsWith(`/api/v1/issues/${routeIssue}/events?`)
        )
          return { code: 2 };
        if (env.FIXTURE_MARKER_READ_FAIL === "1") return { code: 3 };
        const events = indexedMarkers().map((marker, index) => ({
          id: index + 1,
          seq: index + 1,
          type: "comment.created",
          issue_key: routeIssue,
          created_at: env.FIXTURE_MARKER_AT,
          actor: fixtureAuthor,
          payload: marker,
        }));
        return {
          stdout: JSON.stringify(
            events
              .filter(({ payload }) => env.FIXTURE_HIDE_MARKER !== payload.body.split(" ")[2])
              .reverse()
          ),
        };
      }
      if (subcommand === "comment") {
        appendFileSync(file("COMMENT_LOG"), `${args.join("\n")}\n${input}`);
        return {};
      }
    }
    if (command === "envoy") return {};
    return { code: 2, stderr: `Unexpected heartbeat fixture command ${command} ${args.join(" ")}` };
  });
}
