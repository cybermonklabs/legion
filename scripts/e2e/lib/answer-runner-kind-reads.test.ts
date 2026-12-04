import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { scriptFunctions } from "./script-functions";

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

const kindFunction = scriptFunctions(join(import.meta.dir, "..", "answer-runner-kind.sh"));
const readsFunction = scriptFunctions(reads);
const endpointWatchFunctions = [
  ...["start_endpoint_watch", "endpoint_watch_running", "stop_endpoint_watch"].map(kindFunction),
  ...["watch_service_endpoints", "record_service_endpoint_events"].map(readsFunction),
].join("\n");

function runEndpointWatch(event: object, beforeStop: string, exitsOnItsOwn = false) {
  const dir = mkdtempSync(join(tmpdir(), "answer-runner-kind-watch."));
  try {
    writeFileSync(
      join(dir, "kubectl"),
      `#!/bin/bash
trap 'exit 1' TERM
printf '%s\\n' "$WATCH_EVENT"
${
  exitsOnItsOwn
    ? "exit 0"
    : `while ((SECONDS < 8)); do sleep 0.02; done
printf 'stub did not receive SIGTERM\\n' >&2
exit 2`
}
`,
      { mode: 0o700 }
    );
    const proc = Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -Eeuo pipefail
trap 'printf "watch harness failed at line %s\\n" "$LINENO" >&2; exit 2' ERR
${endpointWatchFunctions}
kind_kubeconfig=cluster.conf
kind_context=kind-proof
daemon_service=answer-daemon
evidence=$1
pod_uid=$2
endpoint_events=$evidence/endpoint-watch.jsonl
endpoint_watch_pid=
start_endpoint_watch
watch_pid=$endpoint_watch_pid
trap 'if [[ -e /proc/$watch_pid ]]; then
  kill "$watch_pid" 2>/dev/null || :
  wait "$watch_pid" 2>/dev/null || :
fi
wait "$endpoint_reader_pid" 2>/dev/null || :' EXIT
deadline=$((SECONDS + 5))
until ${beforeStop}; do
  if ((SECONDS >= deadline)); then
    printf 'timed out waiting to stop EndpointSlice watch\\n' >&2
    exit 2
  fi
  sleep 0.02
done
status=0
stop_endpoint_watch || status=$?
[[ ! -e /proc/$watch_pid ]]
exit "$status"`,
        "bash",
        dir,
        podUID,
      ],
      {
        env: {
          ...process.env,
          PATH: `${dir}:${process.env.PATH}`,
          WATCH_EVENT: eventStream(event),
        },
      }
    );
    return {
      status: proc.exitCode,
      stderr: proc.stderr.toString(),
      events: readFileSync(join(dir, "endpoint-watch.jsonl"), "utf8"),
      errors: readFileSync(join(dir, "endpoint-watch-errors.log"), "utf8"),
    };
  } finally {
    rmSync(dir, { recursive: true });
  }
}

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

test("EndpointSlice watch stops a running kubectl", () => {
  const watch = runEndpointWatch(readyEvent, '[[ -s "$endpoint_events" ]]');
  expect(watch).toMatchObject({ status: 0, stderr: "", errors: "" });
  expect(JSON.parse(watch.events)).toMatchObject({ endpoint_ready: true, event: readyEvent });
});

test("EndpointSlice watch rejects kubectl that ended on its own", () => {
  const watch = runEndpointWatch(readyEvent, "[[ ! -e /proc/$watch_pid ]]", true);
  expect(watch).toMatchObject({ status: 1, stderr: "", errors: "" });
  expect(JSON.parse(watch.events)).toMatchObject({ endpoint_ready: true, event: readyEvent });
});

test("EndpointSlice watch rejects a reader that cannot read the stream", () => {
  const watch = runEndpointWatch(
    { type: "ERROR", object: { kind: "Status" } },
    '[[ -s "$evidence/endpoint-watch-errors.log" ]]'
  );
  expect(watch).toMatchObject({ status: 1, stderr: "", events: "" });
  expect(watch.errors).toContain("unexpected EndpointSlice watch event");
  expect(watch.errors).not.toContain("stub did not receive SIGTERM");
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
