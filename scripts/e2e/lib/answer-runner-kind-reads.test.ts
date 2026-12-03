import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const reads = join(import.meta.dir, "answer-runner-kind-reads.sh");

// Only the fields used by the reads are needed from the captures.
const podUID = "e3a7ef76-83ff-4396-98af-c4c951dbc61e";
const slice = {
  apiVersion: "discovery.k8s.io/v1",
  kind: "EndpointSlice",
  metadata: { name: "answer-daemon-8q86m" },
  endpoints: [
    { targetRef: { uid: podUID }, conditions: { ready: true, serving: true, terminating: false } },
  ],
};
const readyEvent = { type: "ADDED", object: slice };
const unreadyEvent = {
  type: "MODIFIED",
  object: { ...slice, endpoints: [{ targetRef: { uid: podUID }, conditions: { ready: false } }] },
};
const absentEvent = { type: "MODIFIED", object: { ...slice, endpoints: [] } };
const recoveredEvent = { type: "MODIFIED", object: slice };

const serviceSamples = `2026-12-03T02:21:54.464Z runner.ready=true runner.started=true runner.restartCount=0 endpoint.ready=true GET /healthz HTTP 200
2026-12-03T02:21:55.457Z runner.ready=true runner.started=true runner.restartCount=0 endpoint.ready=false GET /healthz HTTP 000
2026-12-03T02:21:56.355Z runner.ready=true runner.started=true runner.restartCount=1 endpoint.ready=true GET /healthz HTTP 200
`;
const podStatus = JSON.stringify({
  status: {
    containerStatuses: [
      { name: "daemon", state: { running: { startedAt: "2026-12-03T02:19:16Z" } } },
    ],
    initContainerStatuses: [
      {
        name: "runner",
        ready: true,
        started: true,
        restartCount: 1,
        state: { running: { startedAt: "2026-12-03T02:21:55Z" } },
      },
    ],
  },
});

function bash(script: string, args: string[] = [], input = "", env = process.env) {
  const proc = Bun.spawnSync(
    ["bash", "-c", `set -Eeuo pipefail; source "$1"; shift; ${script}`, "bash", reads, ...args],
    { stdin: Buffer.from(input), env }
  );
  return { status: proc.exitCode, stdout: proc.stdout.toString(), stderr: proc.stderr.toString() };
}

const eventStream = (...events: object[]) =>
  events.map((event) => JSON.stringify(event)).join("\n");

function endpointDrop(events: string, start = 0) {
  const recorded = bash('record_service_endpoint_events "$1"', [podUID], events);
  expect(recorded.status).toBe(0);
  expect(recorded.stderr).toBe("");
  return bash('require_endpoint_slice_drop /dev/stdin "$1"', [String(start)], recorded.stdout);
}

function getDrop(samples: string) {
  return bash(
    `samples=$(while IFS= read -r line; do
      status=$(service_http_status "\${line##* }") || exit 1
      printf '%s %s\\n' "\${line% *}" "$status"
    done)
    require_service_get_drop /dev/stdin <<<"$samples"`,
    [],
    samples
  );
}

function recovery(firstReadySample: string, recoveredSample: string) {
  const epochUs = (stamp: string) => String(Date.parse(stamp) * 1000);
  return bash(
    `pod_sample_at=$2
    from=$(runner_ready_at_us "$1" 0)
    elapsed=$(($3 - from))
    service_recovered_on_time "$elapsed" 30 || {
      printf 'Service recovery after runner readiness in pod status took %s us (limit 30000000)\\n' "$elapsed"
      exit 1
    }
    printf '%s\\n' "$elapsed"`,
    [podStatus, epochUs(firstReadySample), epochUs(recoveredSample)]
  );
}

const passed = { status: 0, stdout: "", stderr: "" };

test("EndpointSlice watch command requests JSON events and the captured drop passes", () => {
  const dir = mkdtempSync(join(tmpdir(), "answer-runner-kind-reads."));
  try {
    writeFileSync(join(dir, "kubectl"), '#!/bin/bash\nprintf "%s\\n" "$@" >&2\ncat\n', {
      mode: 0o700,
    });
    const stream = eventStream(readyEvent, unreadyEvent, recoveredEvent);
    const watched = bash(
      'watch_service_endpoints "$@"',
      ["cluster.conf", "kind-proof", "answer-daemon"],
      stream,
      { ...process.env, PATH: `${dir}:${process.env.PATH}` }
    );
    expect(watched).toEqual({
      status: 0,
      stdout: stream,
      stderr: [
        "--kubeconfig",
        "cluster.conf",
        "--context",
        "kind-proof",
        "-n",
        "legion",
        "get",
        "endpointslices",
        "-l",
        "kubernetes.io/service-name=answer-daemon",
        "--watch",
        "--output-watch-events",
        "-o",
        "json",
        "",
      ].join("\n"),
    });
    expect(endpointDrop(watched.stdout)).toEqual(passed);
  } finally {
    rmSync(dir, { recursive: true });
  }
});

test("EndpointSlice fails when only the Service GET showed an outage", () => {
  const unrelated = {
    ...absentEvent,
    object: { ...absentEvent.object, metadata: { name: "other-slice" } },
  };
  expect(endpointDrop(eventStream(readyEvent, unrelated, recoveredEvent))).toEqual({
    status: 1,
    stdout:
      "no EndpointSlice watch event showed the Service leaving the daemon out during the overrun\n",
    stderr: "",
  });
  expect(getDrop(serviceSamples)).toEqual(passed);
});

test("EndpointSlice recognizes an absent endpoint but ignores drops before the overrun", () => {
  const stream = eventStream(readyEvent, absentEvent, recoveredEvent);
  expect(endpointDrop(stream)).toEqual(passed);
  expect(endpointDrop(stream, Number.MAX_SAFE_INTEGER).status).toBe(1);
});

test("Service GET /healthz observed a non-200 during the captured overrun", () => {
  expect(getDrop(serviceSamples)).toEqual(passed);
});

test("Service GET /healthz fails when only EndpointSlice showed an outage", () => {
  expect(getDrop(serviceSamples.replace("HTTP 000", "HTTP 200"))).toEqual({
    status: 1,
    stdout: "no Service GET /healthz sample showed a non-200 response during the overrun\n",
    stderr: "",
  });
});

test("Service GET /healthz distinguishes an empty probe from HTTP 000", () => {
  expect(bash('service_http_status ""').status).toBe(1);
  expect(bash("service_http_status 000")).toEqual({ ...passed, stdout: "000\n" });
});

test("the captured Service recovery is within 30 s of runner readiness in pod status", () => {
  expect(recovery("2026-12-03T02:21:56.100Z", "2026-12-03T02:21:56.355Z")).toEqual({
    ...passed,
    stdout: "1355000\n",
  });
});

test("Service recovery at 31 s fails from runner readiness in pod status, not the first sample", () => {
  expect(recovery("2026-12-03T02:22:00Z", "2026-12-03T02:22:26Z")).toEqual({
    status: 1,
    stdout:
      "Service recovery after runner readiness in pod status took 31000000 us (limit 30000000)\n",
    stderr: "",
  });
});
