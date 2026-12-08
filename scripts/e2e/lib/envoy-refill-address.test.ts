import { beforeAll, expect } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { expectNoMissingHelpers, nameMissingHelpers, scriptFunctions } from "./script-functions";

const envoy = join(import.meta.dir, "..", "..", "..", "packages", "envoy");
const script = join(envoy, "scripts", "e2e-refill.sh");
const library = join(envoy, "scripts", "lib", "nats-host.sh");
const fn = scriptFunctions(script);
const bash = hostTool("bash");
const go = hostTool("go");
const curl = hostTool("curl");
const gate = hostGate({
  programs: ["bash", "go", "curl", "setsid"],
  reason:
    process.platform === "linux"
      ? ""
      : "This row needs Linux's claimed loopback address to differ from 127.0.0.1.",
});
const dir = temporaryDirectory("envoy-refill-address");
const bin = join(dir, "bin");
const natsd = join(bin, "natsd");
const calls = join(dir, "curl-calls");
let goCache = "";
let goModCache = "";

type Output = { status: number; out: string; err: string };

function environment() {
  if (go === null || curl === null) throw new Error("the host gate requires go and curl");
  return {
    PATH: `${bin}:${dirname(go)}:${process.env.PATH ?? ""}`,
    HOME: process.env.HOME,
    GOCACHE: goCache,
    GOMODCACHE: goModCache,
    GOWORK: join(envoy, "go.work"),
    TMPDIR: join(dir, "tmp"),
    WORK: dir,
    NATIVE_NATSD: natsd,
    REAL_CURL: curl,
    CURL_CALLS: calls,
  };
}

async function run(command: string[]): Promise<Output> {
  const child = Bun.spawn(command, {
    cwd: envoy,
    env: environment(),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [status, out, err] = await settled(
      `${command[0]} to finish, including its output`,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { status, out, err };
  } finally {
    if (child.exitCode === null && child.signalCode === null) {
      child.kill("SIGTERM");
      await settled("the child to exit after TERM and run its cleanup", child.exited);
    }
  }
}

beforeAll(async () => {
  if (gate.missing) return;
  if (go === null) throw new Error("the host gate requires go");
  const caches = Bun.spawnSync([go, "env", "GOCACHE", "GOMODCACHE"], {
    cwd: envoy,
    stdout: "pipe",
    stderr: "pipe",
  });
  if (caches.exitCode !== 0) {
    throw new Error(
      `go env GOCACHE GOMODCACHE: ${caches.stdout.toString()}${caches.stderr.toString()}`
    );
  }
  [goCache = "", goModCache = ""] = caches.stdout.toString().trim().split("\n");
  mkdirSync(bin);
  mkdirSync(join(dir, "tmp"));
  mkdirSync(join(dir, "run"));
  writeFileSync(calls, "");
  // Replace -a's value, rather than dropping it: without -a, native natsd claims another host.
  // exec leaves the real server at the exact pid start_nats records and stop_nats reaps.
  writeFileSync(
    join(bin, "wrong-host-natsd"),
    `#!/usr/bin/env bash
set -euo pipefail
args=()
while (($#)); do
  case "$1" in
    -a) args+=(-a 127.0.0.1); shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
exec "$NATIVE_NATSD" "\${args[@]}"
`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(bin, "curl"),
    `#!/usr/bin/env bash
printf 'curl\\n' >>"$CURL_CALLS"
exec "$REAL_CURL" "$@"
`,
    { mode: 0o755 }
  );
  const build = await run([go, "build", "-o", natsd, "./internal/testnats/cmd/natsd"]);
  if (build.status !== 0) throw new Error(`build native natsd: ${build.out}${build.err}`);
});

gate.test("refill refuses a server outside its claimed host before probing it", async () => {
  if (bash === null) throw new Error("the host gate requires bash");
  const result = await run([
    bash,
    "-c",
    `set -euo pipefail
${nameMissingHelpers(script)}
. ${JSON.stringify(library)}
${["say", "start_nats", "stop_nats"].map(fn).join("\n")}
nats_starts=0 nats_pid= nats_url= nats_port=-1
run_dir=$WORK/run nats_store_dir=$WORK/store natsd_binary=$WORK/bin/wrong-host-natsd
trap 'stop_nats; release_nats_host' EXIT
trap 'exit 143' TERM
claim_nats_host "$WORK/helpers"
printf 'claim=%s owner=%s\\n' "$nats_host" "$$"
status=0
start_nats || status=$?
printf 'status=%s\\nurl=%s\\n' "$status" "$nats_url"
`,
  ]);
  expectNoMissingHelpers(result.out, result.err);
  expect(result.status, `the harness printed:\n${result.out}${result.err}`).toBe(0);
  const host = /^claim=(\S+) owner=\d+$/m.exec(result.out)?.[1] ?? "";
  expect(host, "the harness really claimed a Linux loopback address").toMatch(
    /^127\.\d+\.\d+\.\d+$/
  );
  expect(host).not.toBe("127.0.0.1");
  const log = readFileSync(join(dir, "run", "nats-1.log"), "utf8");
  expect(log, "the wrapper must start the actual native server").toContain("Server is ready");
  expect(log, "the wrapper replaces the requested -a with 127.0.0.1").toMatch(
    /Listening for client connections on 127\.0\.0\.1:\d+/
  );
  const url = /^url=(.*)$/m.exec(result.out)?.[1];
  expect(url, `refill must not accept an endpoint outside its claim:\n${result.out}`).toBe("");
  const status = /^status=(\d+)$/m.exec(result.out)?.[1];
  expect(status, "start_nats must return a refusal").toBe("1");
  expect(result.err, "the refusal names the claimed host").toContain(host);
  expect(result.err, "the refusal names the host native natsd actually used").toContain(
    "127.0.0.1"
  );
  expect(readFileSync(calls, "utf8"), "refill must refuse the host before any curl probe").toBe("");
});
